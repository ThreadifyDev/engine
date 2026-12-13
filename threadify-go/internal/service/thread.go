package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/rbac"
	"threadify-go/shared/teams"

	shderrors "threadify-go/shared/errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/database"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/metrics"
	"github.com/threadify/engine/internal/perf"
	natsrepo "github.com/threadify/engine/internal/repository/nats"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/internal/retention"
	"github.com/threadify/engine/internal/workerpool"
	"github.com/threadify/engine/pkg/ledger"
	"github.com/threadify/engine/pkg/rulebook"
	"go.uber.org/zap"
)

// ErrInviteRequired is returned when a caller tries to join or target another
// team's thread using a plain threadId instead of an invitation token.
var ErrInviteRequired = errors.New("invite_required: joining another team's thread requires an invite token")

// fallbackValidRoles is used when the RBAC loader is unavailable.
var fallbackValidRoles = map[string]bool{
	"owner":       true,
	"participant": true,
	"observer":    true,
	"external":    true,
}

// ThreadService orchestrates thread operations across multiple repositories.
type ThreadService struct {
	dbPool                *pgxpool.Pool
	threadMirror          *postgres.ThreadMirrorStore
	liveNotifier          *postgres.LiveNotifier
	natsClient            *natsrepo.Client
	threadKey             *ThreadKeyService
	waitRepo              domain.WaitRepository
	repo                  domain.ThreadRepository
	accessRepo            domain.AccessRepository
	activityRepo          domain.ActivityRepository
	stepEventService      domain.StepEventProcessor
	cacheManager          domain.CacheManager
	connectionMgr         domain.ConnectionManager
	codeRulebooks         *CodeRulebookService
	authService           *AuthService
	accessService         *ThreadAccessService
	validationService     *ValidationService
	notificationService   *NotificationService
	invitationService     *InvitationTokenService
	scopeResolver         *ScopeResolver
	notificationConsumer  *NotificationConsumer
	planService           domain.PlanService
	natsArchivalPublisher *natsrepo.ArchivalPublisher
	rbacLoader            *rbac.Loader
	writeBackPool         *workerpool.Pool
	logger                *zap.Logger
	threadHasTeamFn       func(ctx context.Context, threadID, teamID string) (bool, error)
	threadHasWriteTeamFn  func(ctx context.Context, threadID, teamID string) (bool, error)
	timeoutMonitor        interface{ Stop() }
	stopOnce              sync.Once
	monitorStopOnce       sync.Once
	consumerStopOnce      sync.Once
	backgroundMu          sync.Mutex
	backgroundPending     int
	backgroundStopped     bool
	backgroundDone        chan struct{}
}

// Stop prevents new detached work and stops the service's recurring producers.
// Call after request handlers have drained, then WaitBackground before closing
// the broker or database connections.
func (s *ThreadService) Stop() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.StopContext(ctx); err != nil && s.logger != nil {
		s.logger.Warn("thread service shutdown incomplete", zap.Error(err))
	}
}

// StopContext stops recurring producers within the caller's shutdown deadline.
// It may be called again to wait for producers that outlived an earlier deadline.
func (s *ThreadService) StopContext(ctx context.Context) error {
	s.stopOnce.Do(func() {
		s.backgroundMu.Lock()
		s.backgroundStopped = true
		s.backgroundDone = make(chan struct{})
		if s.backgroundPending == 0 {
			close(s.backgroundDone)
		}
		s.backgroundMu.Unlock()
	})
	var err error
	if s.timeoutMonitor != nil {
		if monitor, ok := s.timeoutMonitor.(interface{ StopContext(context.Context) error }); ok {
			err = errors.Join(err, monitor.StopContext(ctx))
		} else {
			s.monitorStopOnce.Do(s.timeoutMonitor.Stop)
		}
	}
	if s.notificationConsumer != nil {
		if consumer, ok := any(s.notificationConsumer).(interface{ StopContext(context.Context) error }); ok {
			err = errors.Join(err, consumer.StopContext(ctx))
		} else {
			s.consumerStopOnce.Do(s.notificationConsumer.Stop)
		}
	}
	return err
}

// WaitBackground waits for accepted detached publications to finish. A deadline
// does not discard unfinished work; callers can wait again with another context.
func (s *ThreadService) WaitBackground(ctx context.Context) error {
	stopErr := s.StopContext(ctx)
	s.backgroundMu.Lock()
	done := s.backgroundDone
	s.backgroundMu.Unlock()
	select {
	case <-done:
		return stopErr
	case <-ctx.Done():
		return errors.Join(stopErr, ctx.Err())
	}
}

func (s *ThreadService) runBackground(fn func()) bool {
	s.backgroundMu.Lock()
	if s.backgroundStopped {
		s.backgroundMu.Unlock()
		if s.logger != nil {
			s.logger.Warn("background work rejected after thread service shutdown")
		}
		return false
	}
	s.backgroundPending++
	s.backgroundMu.Unlock()
	go func() {
		defer func() {
			s.backgroundMu.Lock()
			s.backgroundPending--
			if s.backgroundStopped && s.backgroundPending == 0 {
				close(s.backgroundDone)
			}
			s.backgroundMu.Unlock()
		}()
		fn()
	}()
	return true
}

// NewThreadService creates a ThreadService using the builder pattern.
// natsPublisher and natsArchivalPublisher may be nil for graceful degradation.
// workerPools may be nil in tests (unbounded goroutines will be used).
func NewThreadService(
	cfg *config.Config,
	db *database.PostgresDB,
	stepEventService *StepEventService,
	threadRepo domain.ThreadRepository,
	rulebookTTLSeconds int,
	natsClient *natsrepo.Client,
	natsPublisher domain.NotificationPublisher,
	natsArchivalPublisher *natsrepo.ArchivalPublisher,
	authService *AuthService,
	planService domain.PlanService,
	cacheManager domain.CacheManager,
	workerPools *workerpool.Pools,
	logger *zap.Logger,
) *ThreadService {
	svc, err := NewThreadServiceBuilder().
		WithConfig(cfg).
		WithDatabase(db).
		WithStepEventService(stepEventService).
		WithThreadRepository(threadRepo).
		WithRulebookTTL(rulebookTTLSeconds).
		WithNATSClient(natsClient).
		WithNATSPublisher(natsPublisher).
		WithNATSArchivalPublisher(natsArchivalPublisher).
		WithAuthService(authService).
		WithPlanService(planService).
		WithCacheManager(cacheManager).
		WithWorkerPools(workerPools).
		WithLogger(logger).
		Build()
	if err != nil {
		logger.Fatal("failed to build ThreadService", zap.Error(err))
	}
	return svc
}

func (s *ThreadService) GetNotificationConsumer() domain.NotificationConsumer {
	return s.notificationConsumer
}

func (s *ThreadService) HandleConnect(ctx context.Context, req *domain.ConnectCmd) *domain.ConnectResponse {
	if req.ApiKey == "" {
		return &domain.ConnectResponse{Action: ActionConnect, Status: StepStatusError, Message: "API key is required"}
	}

	userInfo, err := s.authService.ValidateApiKey(req.ApiKey)
	if err != nil {
		return &domain.ConnectResponse{Action: ActionConnect, Status: StepStatusError, Message: "authentication failed"}
	}
	resp := s.connectAuthenticated(ctx, userInfo.OwnerID, userInfo.CompanyID, req.ApiKey, req.ServiceName)
	if resp.Status == StepStatusSuccess {
		roles := userInfo.Roles
		if len(roles) == 0 && userInfo.Role != "" {
			roles = []string{userInfo.Role}
		}
		resp.Roles = roles
		resp.TeamID = userInfo.TeamID
		resp.IsDefaultTeam = userInfo.IsDefaultTeam
	}
	return resp
}

// HandleBrowserConnect registers a service principal whose short-lived grant
// has already been verified by the WebSocket handler. No service key is stored.
func (s *ThreadService) HandleBrowserConnect(ctx context.Context, ownerID, companyID, serviceName string) *domain.ConnectResponse {
	if ownerID == "" || companyID == "" {
		return &domain.ConnectResponse{Action: ActionConnect, Status: StepStatusError, Message: "authentication failed"}
	}
	return s.connectAuthenticated(ctx, ownerID, companyID, "", serviceName)
}

func (s *ThreadService) connectAuthenticated(ctx context.Context, ownerID, companyID, apiKey, serviceName string) *domain.ConnectResponse {
	// Verify Registry license access before establishing a thread session.
	if err := s.planService.CheckCompany(ctx, companyID); err != nil {
		s.logger.Error("failed to verify license during connect", zap.Error(err), zap.String("company_id", companyID))
		return &domain.ConnectResponse{
			Action:  ActionConnect,
			Status:  StepStatusError,
			Message: "Threadify license verification is unavailable. Please try again later.",
		}
	}

	if err := s.connectionMgr.ConnectWithOwnerAndCompany(ownerID, apiKey, serviceName, companyID); err != nil {
		return &domain.ConnectResponse{Action: ActionConnect, Status: StepStatusError, Message: "failed to establish connection"}
	}

	return &domain.ConnectResponse{
		Action:    ActionConnect,
		Status:    StepStatusSuccess,
		Message:   "Connected successfully",
		OwnerID:   ownerID,
		CompanyID: companyID,
	}
}

func (s *ThreadService) HandleStartThread(ctx context.Context, req *domain.StartThreadCmd, ownerID, companyID string) *domain.StartThreadResponse {
	if req != nil && req.Action == "thread" && strings.TrimSpace(req.ThreadKey) == "" {
		return &domain.StartThreadResponse{Action: "thread", Status: StepStatusError, Message: "threadKey must be a non-empty string"}
	}
	// Reserved SDK correlation refs opt into the atomic threadKey resolver.
	if threadSvcHasThreadKey(req) {
		if !s.canStartCorrelatedThread(ownerID, companyID) {
			return &domain.StartThreadResponse{Action: ActionStartThread, Status: StepStatusError, Message: "correlated starts unavailable"}
		}
		return s.threadKey.StartKeyedThread(ctx, req, ownerID, companyID)
	}
	return s.startThread(ctx, req, ownerID, companyID, true)
}

func threadSvcHasThreadKey(req *domain.StartThreadCmd) bool {
	return req != nil && (req.ThreadKey != "" || req.Refs["threadify.thread_key"] != "")
}

func (s *ThreadService) canStartCorrelatedThread(ownerID, companyID string) bool {
	return s.threadKey != nil && ownerID != "" && companyID != "" && s.connectionMgr.IsConnected(ownerID)
}

// StartThreadForIngestion reuses the normal thread creation path for requests
// already authenticated at the HTTP boundary.
func (s *ThreadService) StartThreadForIngestion(ctx context.Context, req *domain.StartThreadCmd, ownerID, companyID string) *domain.StartThreadResponse {
	return s.startThread(ctx, req, ownerID, companyID, false)
}

func threadSvcStartErr(msg string) *domain.StartThreadResponse {
	return &domain.StartThreadResponse{Action: ActionStartThread, Status: StepStatusError, Message: msg}
}

func (s *ThreadService) startThread(ctx context.Context, req *domain.StartThreadCmd, ownerID, companyID string, requireConnection bool) *domain.StartThreadResponse {
	start := perf.Now()
	startedAt, errResp := s.validateStartThreadRequest(ctx, req, ownerID, companyID, requireConnection)
	if errResp != nil {
		return errResp
	}

	parsedRulebookName, rulebookVersion, errResp := s.resolveStartRulebook(ctx, req.RulebookName, companyID)
	if errResp != nil {
		return errResp
	}

	thread := threadSvcBuildNewThread(req, ownerID, companyID, parsedRulebookName, "", rulebookVersion, startedAt)
	creatorRole := req.Role
	if creatorRole == "" {
		creatorRole = "owner"
	}

	// Thread creator always gets "owner" runtime_role (invariant)
	runtimeRole := "owner"
	access, errResp := s.persistNewThread(ctx, thread, ownerID, creatorRole, runtimeRole)
	if errResp != nil {
		return errResp
	}

	s.cacheManager.SetThread(thread.ID, thread)
	s.runStartThreadPostCreate(ctx, thread, req, ownerID, companyID, access, runtimeRole)

	perf.LogStructured("HandleStartThread COMPLETE", zap.Duration("duration", perf.Since(start)), zap.Bool("success", true))
	metrics.ThreadsCreated.Inc()

	return &domain.StartThreadResponse{
		Action:   ActionStartThread,
		Status:   StepStatusSuccess,
		Message:  "Thread started successfully",
		ThreadID: thread.ID,
	}
}

func (s *ThreadService) isStartThreadAuthenticated(ownerID, companyID string, requireConnection bool) bool {
	if ownerID == "" || companyID == "" {
		return false
	}
	return !requireConnection || s.connectionMgr.IsConnected(ownerID)
}

func threadSvcParseStartedAt(raw string) (time.Time, error) {
	if raw == "" {
		return time.Now(), nil
	}
	return time.Parse(time.RFC3339Nano, raw)
}

func (s *ThreadService) validateStartThreadRequest(ctx context.Context, req *domain.StartThreadCmd, ownerID, companyID string, requireConnection bool) (time.Time, *domain.StartThreadResponse) {
	if req == nil {
		return time.Time{}, threadSvcStartErr("Invalid request")
	}
	perf.LogStructured("HandleStartThread BEGIN", zap.String("owner", ownerID), zap.String("rulebook", req.RulebookName))

	if !s.isStartThreadAuthenticated(ownerID, companyID, requireConnection) {
		return time.Time{}, threadSvcStartErr("Not authenticated. Please connect first.")
	}
	if req.RulebookName != "" && req.Role == "" {
		return time.Time{}, threadSvcStartErr("Role is required when a rulebook name is provided")
	}

	startedAt, err := threadSvcParseStartedAt(req.StartedAt)
	if err != nil {
		return time.Time{}, threadSvcStartErr("Invalid startedAt")
	}

	// Verify Registry license access before starting a new thread.
	if err := s.planService.CheckCompany(ctx, companyID); err != nil {
		return time.Time{}, threadSvcStartErr("Cannot start thread: " + err.Error())
	}
	return startedAt, nil
}

func (s *ThreadService) resolveStartRulebook(ctx context.Context, rulebookName, companyID string) (string, int, *domain.StartThreadResponse) {
	if rulebookName == "" {
		return "", 0, nil
	}
	parsedRulebookName, rulebookVersion := parseRulebookIdentifier(rulebookName)
	t := time.Now()
	actualVersion, _, err := s.codeRulebooks.Resolve(ctx, parsedRulebookName, rulebookVersion, companyID)
	metrics.OperationDuration.WithLabelValues(ActionStartThread, "rulebook_load").Observe(time.Since(t).Seconds())
	if err != nil {
		s.logger.Warn("failed to load rulebook", zap.String("rulebook", parsedRulebookName), zap.Error(err))
		return "", 0, threadSvcStartErr("Failed to load rulebook: " + err.Error())
	}
	return parsedRulebookName, actualVersion, nil
}

func threadSvcBuildNewThread(req *domain.StartThreadCmd, ownerID, companyID, parsedRulebookName, rulebookUUID string, rulebookVersion int, startedAt time.Time) *domain.Thread {
	threadID := req.ThreadID
	if threadID == "" {
		threadID = uuid.New().String()
	}
	var rulebookIDPtr *string
	if rulebookUUID != "" {
		rulebookIDPtr = &rulebookUUID
	}
	var rulebookVersionPtr *int
	if parsedRulebookName != "" && rulebookVersion > 0 {
		rulebookVersionPtr = &rulebookVersion
	}
	return &domain.Thread{
		ID:              threadID,
		Label:           StartThreadLabel(req),
		RulebookID:      rulebookIDPtr,
		RulebookName:    parsedRulebookName,
		RulebookVersion: rulebookVersionPtr,
		OwnerID:         ownerID,
		CompanyID:       companyID,
		Status:          domain.ThreadStatusActive,
		Refs:            req.Refs,
		Tags:            req.Tags,
		StartedAt:       startedAt,
	}
}

func (s *ThreadService) persistNewThread(ctx context.Context, thread *domain.Thread, ownerID, creatorRole, runtimeRole string) (*domain.UserAccess, *domain.StartThreadResponse) {
	createCtx, createCancel := context.WithTimeout(ctx, 10*time.Second)
	defer createCancel()

	// Serialize thread to JSON using explicit mapping for storage
	threadDataBytes, err := json.Marshal(map[string]interface{}{
		"id":              thread.ID,
		"rulebookId":      thread.RulebookID,
		"rulebookVersion": thread.RulebookVersion,
		"rulebookName":    thread.RulebookName,
		"refs":            thread.Refs,
		"ownerId":         thread.OwnerID,
		"companyId":       thread.CompanyID,
		"label":           thread.Label,
		"createdBy":       thread.CreatedBy,
		"status":          string(thread.Status),
		"lastHash":        thread.LastHash,
		"startedAt":       thread.StartedAt,
		"completedAt":     thread.CompletedAt,
		"error":           thread.Error,
		"tags":            thread.Tags,
	})
	if err != nil {
		return nil, threadSvcStartErr("Failed to serialize thread")
	}
	threadDataStr := string(threadDataBytes)
	threadTTLSeconds := 18000 // 5 hours

	t := time.Now()
	access, err := s.accessService.GrantAccessWithThreadCreation(
		createCtx, thread.ID, ownerID, creatorRole, runtimeRole, &threadDataStr, &threadTTLSeconds,
	)
	metrics.OperationDuration.WithLabelValues(ActionStartThread, "thread_create").Observe(time.Since(t).Seconds())
	if err != nil {
		s.logger.Error("failed to create thread", zap.String("thread_id", thread.ID), zap.Error(err))
		return nil, threadSvcStartErr("Failed to create thread")
	}
	return access, nil
}

func (s *ThreadService) runStartThreadPostCreate(ctx context.Context, thread *domain.Thread, req *domain.StartThreadCmd, ownerID, companyID string, access *domain.UserAccess, runtimeRole string) {
	s.evaluateThreadStartRules(ctx, thread)

	if s.notificationService != nil && s.codeRulebooks != nil && thread.RulebookName != "" {
		startedThread := *thread
		s.runBackground(func() {
			timerCtx, timerCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer timerCancel()
			s.notificationService.ScheduleThreadStartAfterRules(timerCtx, &startedThread)
		})
	}

	// Consolidate archival publication into a single sequential goroutine to minimize race conditions in the archiver.
	s.runBackground(func() {
		s.publishThreadInitialArchivalAsync(thread.ID, ownerID, companyID, thread, req.Role, req.ServiceName, access, runtimeRole)
	})

	// Process refs if provided
	if len(req.Refs) > 0 {
		refsCtx, refsCancel := context.WithTimeout(ctx, 5*time.Second)
		if err := s.repo.AddRefs(refsCtx, thread.ID, req.Refs); err != nil {
			s.logger.Warn("failed to store refs", zap.String("thread", thread.ID), zap.Error(err))
		}
		refsCancel()
	}
}

func (s *ThreadService) evaluateThreadStartRules(ctx context.Context, thread *domain.Thread) {
	if s.codeRulebooks == nil || thread.RulebookName == "" {
		return
	}
	rb, rbErr := s.codeRulebooks.ForThread(ctx, thread)
	if rbErr != nil || rb == nil || !rb.HasThreadStartRules() {
		return
	}
	startRes, startErr := s.codeRulebooks.EvaluateThreadStart(ctx, rb, thread)
	if startErr != nil {
		s.logger.Warn("thread start rules failed", zap.String("thread_id", thread.ID), zap.Error(startErr))
		return
	}
	if len(startRes.NextSteps) > 0 {
		if nextErr := s.codeRulebooks.ApplyNextStepTransition(ctx, thread.ID, nil, startRes.NextSteps, thread.StartedAt); nextErr != nil {
			s.logger.Warn("failed to store initial next steps", zap.String("thread_id", thread.ID), zap.Error(nextErr))
		}
	}
}

func StartThreadLabel(req *domain.StartThreadCmd) string {
	if req == nil {
		return ""
	}
	label := req.Label
	if label == "" && req.Refs != nil {
		label = req.Refs["label"]
	}
	return label
}

func (s *ThreadService) HandleRecordEvent(ctx context.Context, req *domain.RecordEventCmd, ownerID, companyID string) *domain.RecordEventResponse {
	return s.recordEvent(ctx, req, ownerID, companyID, true)
}

// RecordEventForIngestion reuses the normal step write path for requests
// already authenticated at the HTTP boundary.
func (s *ThreadService) RecordEventForIngestion(ctx context.Context, req *domain.RecordEventCmd, ownerID, companyID string) *domain.RecordEventResponse {
	return s.recordEventWithInput(ctx, req, ownerID, companyID, false, false)
}

func (s *ThreadService) recordEvent(ctx context.Context, req *domain.RecordEventCmd, ownerID, companyID string, requireConnection bool) *domain.RecordEventResponse {
	return s.recordEventWithInput(ctx, req, ownerID, companyID, requireConnection, false)
}

func threadSvcRecordErr(msg string) *domain.RecordEventResponse {
	return &domain.RecordEventResponse{Action: ActionRecordThreadEvent, Status: StepStatusError, Message: msg}
}

func (s *ThreadService) recordEventWithInput(ctx context.Context, req *domain.RecordEventCmd, ownerID, companyID string, requireConnection, classifyInput bool) *domain.RecordEventResponse {
	start := perf.Now()
	if errResp := s.validateRecordEventAuthAndPlan(ctx, req, ownerID, companyID, requireConnection); errResp != nil {
		return errResp
	}

	thread, errResp := s.loadAndAuthorizeRecordEventThread(ctx, req, ownerID)
	if errResp != nil {
		return errResp
	}

	// Enforce rulebook step scope (allow/ignore/onUnknown) before allocating step
	// rows, hash-chain entries, or rulebook evaluations.
	if scopeResp := s.checkRecordEventRulebookScope(ctx, thread, req, ownerID); scopeResp != nil {
		return scopeResp
	}
	_ = classifyInput

	t := time.Now()
	contextInterface := convertContext(req.Context)
	contentHash := ledger.ContentHashFromMap(contextInterface)
	metrics.OperationDuration.WithLabelValues(ActionRecordThreadEvent, "context_hash").Observe(time.Since(t).Seconds())

	if dupResp := s.resolveAndCheckEventIdempotency(ctx, req, contentHash); dupResp != nil {
		return dupResp
	}

	stepID := uuid.New().String()
	serviceName := s.resolveEventServiceName(req, ownerID)
	// Async validation builds the durable step snapshot from this command.
	// Preserve the connection-resolved name there as well as in the event log.
	req.ServiceName = serviceName

	stepEvent := domain.StepEvent{
		StepID:         stepID,
		ThreadID:       req.ThreadID,
		StepName:       req.StepName,
		ServiceName:    serviceName,
		Type:           req.Type,
		Status:         req.Status,
		Context:        contextInterface,
		StartedAt:      req.StartedAt,
		FinishedAt:     req.FinishedAt,
		Timestamp:      threadSvcParseFinishedAt(s.logger, req.ThreadID, req.FinishedAt),
		IdempotencyKey: req.IdempotencyKey,
		ContentHash:    contentHash,
		Metadata:       req.ThreadifyMetadata,
	}

	// No-rulebook threads have no rules or waitFor permissions, so skip wait barrier writes when unbound.
	needsWaitBarrier := s.waitRepo != nil && (thread.RulebookName != "" || req.InvocationID != "")
	if errResp := s.persistStepEvent(ctx, stepEvent, req, ownerID, serviceName, stepID, needsWaitBarrier); errResp != nil {
		return errResp
	}

	s.triggerRecordEventValidation(ctx, req, thread, stepID, ownerID, needsWaitBarrier)
	perf.LogStructured("HandleRecordEvent COMPLETE", zap.Duration("duration", perf.Since(start)), zap.Bool("success", true))

	return &domain.RecordEventResponse{
		Action:   ActionRecordThreadEvent,
		Status:   StepStatusSuccess,
		Message:  "Step Event recorded successfully",
		ThreadID: req.ThreadID,
		StepID:   stepID,
	}
}

func (s *ThreadService) validateRecordEventAuthAndPlan(ctx context.Context, req *domain.RecordEventCmd, ownerID, companyID string, requireConnection bool) *domain.RecordEventResponse {
	if req == nil {
		return threadSvcRecordErr("Invalid request")
	}
	perf.LogStructured("HandleRecordEvent BEGIN",
		zap.String("owner", ownerID),
		zap.String("thread", req.ThreadID),
		zap.String("step", req.StepName),
	)
	if ownerID == "" || companyID == "" || (requireConnection && !s.connectionMgr.IsConnected(ownerID)) {
		return threadSvcRecordErr("Not authenticated. Please connect first.")
	}
	if err := validateRecordEventRequest(req); err != nil {
		return threadSvcRecordErr(err.Error())
	}
	// Verify Registry license access before recording step events.
	if err := s.planService.CheckCompany(ctx, companyID); err != nil {
		return threadSvcRecordErr("Threadify license unavailable: " + err.Error())
	}
	return nil
}

func (s *ThreadService) loadAndAuthorizeRecordEventThread(ctx context.Context, req *domain.RecordEventCmd, ownerID string) (*domain.Thread, *domain.RecordEventResponse) {
	t := time.Now()
	thread, err := s.repo.Get(ctx, req.ThreadID, domain.ThreadReadOptions{WriteBack: true})
	metrics.OperationDuration.WithLabelValues(ActionRecordThreadEvent, "thread_fetch").Observe(time.Since(t).Seconds())
	if err != nil {
		if s.isThreadDeleted(ctx, req.ThreadID) {
			return nil, threadSvcRecordErr("thread_deleted: Thread was deleted")
		}
		return nil, threadSvcRecordErr("Thread not found: " + req.ThreadID)
	}

	t = time.Now()
	hasAccess, err := s.accessService.CheckThreadAccess(ctx, req.ThreadID, ownerID, "thread.write.*", thread)
	metrics.OperationDuration.WithLabelValues(ActionRecordThreadEvent, "permission_check").Observe(time.Since(t).Seconds())
	if err != nil || !hasAccess {
		return nil, threadSvcRecordErr("Access denied: You don't have write permission for this thread")
	}

	if err := writableThread(thread); err != nil {
		return nil, threadSvcRecordErr(err.Error())
	}
	if err := validateThreadKeyRefs(thread, req.Refs); err != nil {
		return nil, threadSvcRecordErr(err.Error())
	}
	return thread, nil
}

func (s *ThreadService) handleOmittedRecordEventStep(ctx context.Context, threadID, reqThreadID, stepName string) *domain.RecordEventResponse {
	if _, omitErr := s.codeRulebooks.RecordOmittedStep(ctx, threadID, stepName); omitErr != nil {
		s.logger.Warn("failed to record omitted step counter",
			zap.String("thread_id", threadID),
			zap.String("step", stepName),
			zap.Error(omitErr),
		)
	}
	return &domain.RecordEventResponse{
		Action:   ActionRecordThreadEvent,
		Status:   StepStatusSuccess,
		Code:     "step_omitted",
		Message:  fmt.Sprintf("Step %q omitted by rulebook step scope", stepName),
		ThreadID: reqThreadID,
	}
}

func (s *ThreadService) checkStrictNextStep(ctx context.Context, threadID, reqThreadID, stepName, ownerID string) *domain.RecordEventResponse {
	nextSteps, nextErr := s.codeRulebooks.GetNextSteps(ctx, threadID)
	if nextErr != nil || len(nextSteps) == 0 {
		return nil
	}
	if strictCheck := rulebook.CheckStrictNextStep(nextSteps, stepName); strictCheck.Action == rulebook.StepScopeDeny {
		return s.denyRecordEventStep(ctx, threadID, reqThreadID, stepName, ownerID, strictCheck.Rule, strictCheck.Message, "unexpected_next_step")
	}
	return nil
}

func (s *ThreadService) checkRecordEventRulebookScope(ctx context.Context, thread *domain.Thread, req *domain.RecordEventCmd, ownerID string) *domain.RecordEventResponse {
	if thread.RulebookName == "" || s.codeRulebooks == nil {
		return nil
	}
	rb, rbErr := s.codeRulebooks.ForThread(ctx, thread)
	if rbErr != nil || rb == nil {
		return nil
	}
	scopeCheck := rb.CheckStepScope(req.StepName)
	switch scopeCheck.Action {
	case rulebook.StepScopeIgnore:
		return s.handleOmittedRecordEventStep(ctx, thread.ID, req.ThreadID, req.StepName)
	case rulebook.StepScopeDeny:
		return s.denyRecordEventStep(ctx, thread.ID, req.ThreadID, req.StepName, ownerID, scopeCheck.Rule, scopeCheck.Message, "step_not_allowed")
	}
	// Enforce active `threadify.STRICT` next-step expectations: the very next
	// non-ignored step in the thread MUST match the expected next step(s).
	return s.checkStrictNextStep(ctx, thread.ID, req.ThreadID, req.StepName, ownerID)
}

func (s *ThreadService) denyRecordEventStep(ctx context.Context, threadID, reqThreadID, stepName, ownerID, rule, message, code string) *domain.RecordEventResponse {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	s.recordAndSealDenial(ctx, threadID, rulebook.StepDenial{
		Step:    stepName,
		Rule:    rule,
		Message: message,
		Actor:   ownerID,
		Count:   1,
		FirstAt: now,
		LastAt:  now,
	}, code)
	return &domain.RecordEventResponse{
		Action:   ActionRecordThreadEvent,
		Status:   StepStatusError,
		Code:     code,
		Message:  message,
		ThreadID: reqThreadID,
	}
}

func (s *ThreadService) resolveAndCheckEventIdempotency(ctx context.Context, req *domain.RecordEventCmd, contentHash string) *domain.RecordEventResponse {
	idempotencyKey := req.IdempotencyKey
	if idempotencyKey == "" {
		// Scoped to thread + step + content to prevent broad collisions
		hashInput := fmt.Sprintf("%s:%s:%s", req.ThreadID, req.StepName, contentHash)
		hash := sha256.Sum256([]byte(hashInput))
		idempotencyKey = fmt.Sprintf("sha256:%x", hash)
		s.logger.Debug("auto-generated idempotency key", zap.String("key", idempotencyKey))
	}

	if idempotencyKey != "" {
		idempCtx, idempCancel := context.WithTimeout(ctx, 5*time.Second)
		t := time.Now()
		existingStatus, err := s.repo.GetStepStatus(idempCtx, domain.StepStatusQuery{
			ThreadID:       req.ThreadID,
			StepName:       req.StepName,
			ExpectedStatus: req.Status,
			IdempotencyKey: idempotencyKey,
		}, domain.ThreadReadOptions{WriteBack: true})
		idempCancel()
		metrics.OperationDuration.WithLabelValues(ActionRecordThreadEvent, "idempotency_check").Observe(time.Since(t).Seconds())
		if err == nil && existingStatus != "" {
			return &domain.RecordEventResponse{
				Action:      ActionRecordThreadEvent,
				Status:      StepStatusError,
				Message:     "Step with this signature already recorded",
				IsDuplicate: true,
			}
		}
	}

	if req.IdempotencyKey == "" && idempotencyKey != "" {
		req.IdempotencyKey = idempotencyKey
	}
	return nil
}

func (s *ThreadService) resolveEventServiceName(req *domain.RecordEventCmd, ownerID string) string {
	serviceName := req.ServiceName
	if serviceName == "" {
		if client, exists := s.connectionMgr.GetClient(ownerID); exists {
			serviceName = client.ServiceName
		}
	}
	if serviceName == "" {
		return "unknown"
	}
	return serviceName
}

func threadSvcParseFinishedAt(logger *zap.Logger, threadID, finishedAt string) time.Time {
	finishedAtTime, err := time.Parse(time.RFC3339Nano, finishedAt)
	if err != nil {
		logger.Warn("failed to parse FinishedAt, falling back to time.Now()",
			zap.String("thread_id", threadID),
			zap.String("finished_at", finishedAt),
			zap.Error(err),
		)
		return time.Now()
	}
	return finishedAtTime
}

type combinedStepEventProcessor interface {
	CanCombineWaitAndRefs() bool
	RecordStepEventWithExtras(
		ctx context.Context,
		event domain.StepEvent,
		ownerID, serviceName string,
		subSteps []domain.SubStepCmd,
		extras *postgres.LiveStepAdvanceExtras,
	) error
}

func (s *ThreadService) persistStepEvent(ctx context.Context, stepEvent domain.StepEvent, req *domain.RecordEventCmd, ownerID, serviceName, stepID string, needsWaitBarrier bool) *domain.RecordEventResponse {
	_, isLiveWait := s.waitRepo.(*postgres.LiveWaitRepository)
	_, isLiveRepo := s.repo.(*postgres.LiveThreadRepository)
	combinedProc, hasCombinedProc := s.stepEventService.(combinedStepEventProcessor)
	canCombineStepSQL := hasCombinedProc && combinedProc.CanCombineWaitAndRefs() &&
		(!needsWaitBarrier || isLiveWait) &&
		(len(req.Refs) == 0 || isLiveRepo)

	if canCombineStepSQL {
		return s.persistStepEventCombined(ctx, combinedProc, stepEvent, req, ownerID, serviceName, stepID, needsWaitBarrier)
	}
	return s.persistStepEventDirect(ctx, stepEvent, req, ownerID, serviceName, stepID, needsWaitBarrier)
}

func (s *ThreadService) persistStepEventCombined(ctx context.Context, combinedProc combinedStepEventProcessor, stepEvent domain.StepEvent, req *domain.RecordEventCmd, ownerID, serviceName, stepID string, needsWaitBarrier bool) *domain.RecordEventResponse {
	t := time.Now()
	var extras *postgres.LiveStepAdvanceExtras
	if needsWaitBarrier || len(req.Refs) > 0 {
		extras = &postgres.LiveStepAdvanceExtras{
			NeedsWaitBarrier: needsWaitBarrier,
			StepID:           stepID,
			StepName:         req.StepName,
			InvocationID:     req.InvocationID,
			OwnerID:          ownerID,
			StepStatus:       req.Status,
			Refs:             req.Refs,
		}
	}
	if err := combinedProc.RecordStepEventWithExtras(ctx, stepEvent, ownerID, serviceName, req.SubSteps, extras); err != nil {
		if errors.Is(err, postgres.ErrWaitUnknownInvocation) || errors.Is(err, postgres.ErrWaitInvocationUnavailable) {
			return threadSvcRecordErr("Unable to register invocation for validation: " + err.Error())
		}
		return threadSvcRecordErr("failed to process step event")
	}
	metrics.OperationDuration.WithLabelValues(ActionRecordThreadEvent, "step_event_process").Observe(time.Since(t).Seconds())
	if len(req.Refs) > 0 {
		s.logger.Info("stored refs", zap.Int("count", len(req.Refs)), zap.String("thread", req.ThreadID))
		s.publishRefsToNATS(req.ThreadID, req.Refs)
	}
	return nil
}

func (s *ThreadService) persistStepEventDirect(ctx context.Context, stepEvent domain.StepEvent, req *domain.RecordEventCmd, ownerID, serviceName, stepID string, needsWaitBarrier bool) *domain.RecordEventResponse {
	t := time.Now()
	if needsWaitBarrier {
		if err := s.waitRepo.Begin(ctx, req, stepID, ownerID); err != nil {
			return threadSvcRecordErr("Unable to register invocation for validation: " + err.Error())
		}
	}
	if err := s.stepEventService.RecordStepEventDirect(ctx, stepEvent, ownerID, serviceName, req.SubSteps); err != nil {
		if needsWaitBarrier {
			_ = s.waitRepo.Complete(ctx, domain.WaitResult{ThreadID: req.ThreadID, StepID: stepID, StepName: req.StepName, InvocationID: req.InvocationID, StepStatus: req.Status, Decision: "unavailable", Message: "Event recording failed"}, true)
		}
		return threadSvcRecordErr("failed to process step event")
	}
	metrics.OperationDuration.WithLabelValues(ActionRecordThreadEvent, "step_event_process").Observe(time.Since(t).Seconds())

	if len(req.Refs) > 0 {
		refsCtx, refsCancel := context.WithTimeout(ctx, 5*time.Second)
		err := s.repo.AddRefs(refsCtx, req.ThreadID, req.Refs)
		refsCancel()
		if err != nil {
			s.logger.Warn("failed to store refs", zap.String("thread", req.ThreadID), zap.Error(err))
		} else {
			s.logger.Info("stored refs", zap.Int("count", len(req.Refs)), zap.String("thread", req.ThreadID))
			s.publishRefsToNATS(req.ThreadID, req.Refs)
		}
	}
	return nil
}

func (s *ThreadService) triggerRecordEventValidation(ctx context.Context, req *domain.RecordEventCmd, thread *domain.Thread, stepID, ownerID string, needsWaitBarrier bool) {
	if req.Status == StepStatusSuccess || req.Status == StepStatusFailed || req.Status == StepStatusError {
		if s.notificationService != nil {
			depth := 0
			if req.ThreadifyMetadata != nil {
				depth = parseDepthValue(req.ThreadifyMetadata["causation_depth"])
			}
			s.notificationService.RecordStepCausation(stepID, depth)
		}
		s.notificationService.PerformCodeRulebookValidation(req.ThreadID, stepID, req.StepName, ownerID, req, thread)
		return
	}
	if needsWaitBarrier {
		_ = s.waitRepo.Complete(ctx, domain.WaitResult{ThreadID: req.ThreadID, StepID: stepID, StepName: req.StepName, InvocationID: req.InvocationID, StepStatus: req.Status, Decision: "unvalidated", Message: "This status does not trigger rule validation"}, true)
	}
}

func (s *ThreadService) prepareInvite(req *domain.InvitePartyCmd) (string, time.Duration, error) {
	accessLevel := req.AccessLevel
	if accessLevel == "" {
		accessLevel = domain.AccessLevelExternal
	}
	if err := s.invitationService.ValidateAccessLevel(accessLevel); err != nil {
		return "", 0, err
	}
	if accessLevel == domain.AccessLevelOwner {
		return "", 0, fmt.Errorf("owner access level cannot be assigned via invitation token")
	}
	expiry, err := s.invitationService.ParseExpiry(req.ExpiresIn)
	if err != nil {
		return "", 0, fmt.Errorf("invalid expiry format: %v", err)
	}
	return accessLevel, expiry, nil
}

func (s *ThreadService) buildInviteResponse(threadID, actorID, role, accessLevel string, expiry time.Duration) (*domain.InvitePartyResponse, error) {
	threadToken, err := s.invitationService.CreateToken(threadID, actorID, role, accessLevel, expiry)
	if err != nil {
		s.logger.Error("failed to create invitation token", zap.Error(err))
		return nil, fmt.Errorf("failed to create invitation token")
	}
	return &domain.InvitePartyResponse{
		Action:      ActionInviteParty,
		Status:      StepStatusSuccess,
		ThreadToken: threadToken,
		Role:        role,
		AccessLevel: accessLevel,
		ExpiresAt:   time.Now().Add(expiry).Unix(),
		Message:     "Invitation token created successfully",
	}, nil
}

// CreateThreadInvite mints an invitation token for a thread by ID (used by the
// dashboard REST route after team/RBAC authorization).
func (s *ThreadService) CreateThreadInvite(ctx context.Context, threadID, actorID, companyID string, req *domain.InvitePartyCmd) (*domain.InvitePartyResponse, error) {
	accessLevel, expiry, err := s.prepareInvite(req)
	if err != nil {
		return nil, err
	}
	thread, err := s.getThread(threadID)
	if err != nil {
		return nil, shderrors.ErrThreadNotFound
	}
	if thread.CompanyID != companyID {
		return nil, shderrors.ErrAccessDenied
	}
	return s.buildInviteResponse(threadID, actorID, req.Role, accessLevel, expiry)
}

// CreateThreadInviteVerified mints an invitation token when the caller has already verified
// that threadID exists and belongs to the caller's company and write-eligible team.
func (s *ThreadService) CreateThreadInviteVerified(threadID, actorID string, req *domain.InvitePartyCmd) (*domain.InvitePartyResponse, error) {
	accessLevel, expiry, err := s.prepareInvite(req)
	if err != nil {
		return nil, err
	}
	return s.buildInviteResponse(threadID, actorID, req.Role, accessLevel, expiry)
}

func (s *ThreadService) HandleInviteParty(ctx context.Context, req *domain.InvitePartyCmd, ownerID, companyID string, threadIDs []string) (*domain.InvitePartyResponse, error) {
	accessLevel, expiry, err := s.prepareInvite(req)
	if err != nil {
		return nil, err
	}
	threadID, err := threadSvcResolveInviteThreadID(req, threadIDs)
	if err != nil {
		return nil, err
	}
	if err := s.authorizeInviteThread(ctx, threadID, ownerID, companyID); err != nil {
		return nil, err
	}
	return s.buildInviteResponse(threadID, ownerID, req.Role, accessLevel, expiry)
}

func threadSvcResolveInviteThreadID(req *domain.InvitePartyCmd, threadIDs []string) (string, error) {
	threadID := strings.TrimSpace(req.ThreadID)
	if threadID != "" {
		return threadID, nil
	}
	if len(threadIDs) == 0 {
		return "", shderrors.ErrNoActiveThread
	}
	return threadIDs[0], nil
}

func (s *ThreadService) authorizeInviteThread(ctx context.Context, threadID, ownerID, companyID string) error {
	thread, err := s.loadThreadOrDeletedErr(ctx, threadID)
	if err != nil {
		return err
	}
	if companyID != "" && thread.CompanyID != companyID {
		return shderrors.ErrAccessDenied
	}

	if ctx == nil {
		ctx = context.Background()
	}
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	hasInviteAccess, err := s.accessService.CheckThreadAccess(checkCtx, threadID, ownerID, "thread.invite", thread)
	if err != nil || !hasInviteAccess {
		return shderrors.ErrAccessDenied
	}
	inTeam, checked, teamErr := s.threadHasCallerTeam(checkCtx, threadID, ownerID)
	if teamErr != nil || (checked && !inTeam) {
		return shderrors.ErrAccessDenied
	}
	return nil
}

func (s *ThreadService) loadThreadOrDeletedErr(ctx context.Context, threadID string) (*domain.Thread, error) {
	thread, err := s.getThread(threadID)
	if err != nil {
		if s.isThreadDeleted(ctx, threadID) {
			return nil, fmt.Errorf("thread_deleted: Thread was deleted")
		}
		return nil, shderrors.ErrThreadNotFound
	}
	return thread, nil
}

func (s *ThreadService) HandleJoinThread(ctx context.Context, req *domain.JoinThreadCmd, ownerID, companyID string) (*domain.JoinThreadResponse, error) {
	if ownerID == "" || companyID == "" {
		return nil, fmt.Errorf("authentication required")
	}

	threadID, role, accessLevel, invitedBy, thread, err := s.resolveJoinTarget(ctx, req, ownerID, companyID)
	if err != nil {
		return nil, err
	}
	if thread == nil {
		thread, err = s.loadThreadOrDeletedErr(ctx, threadID)
		if err != nil {
			return nil, err
		}
	}

	if s.isExistingThreadOwner(ctx, threadID, ownerID, thread) {
		s.logger.Debug("owner re-joining thread, preserving owner runtime_role",
			zap.String("user_id", ownerID), zap.String("thread_id", threadID))
		return &domain.JoinThreadResponse{
			Action:      ActionJoinThread,
			Status:      "success",
			ThreadID:    threadID,
			Role:        role,
			AccessLevel: domain.AccessLevelOwner,
			Message:     "Already owner of thread",
		}, nil
	}

	explicitScope, accessLevel := threadSvcResolveJoinScope(req, companyID, thread, accessLevel)
	if err := s.GrantOrUpdateThreadAccess(threadID, ownerID, role, invitedBy, false, explicitScope); err != nil {
		s.logger.Error("failed to grant access",
			zap.String("user_id", ownerID), zap.String("thread_id", threadID), zap.Error(err))
		return nil, threadSvcMapGrantAccessError(err, role)
	}

	if accessLevel == "" {
		// Direct joins always report participant.
		accessLevel = domain.AccessLevelParticipant
	}

	return &domain.JoinThreadResponse{
		Action:      ActionJoinThread,
		Status:      "success",
		ThreadID:    threadID,
		Role:        role,
		AccessLevel: accessLevel,
		Message:     "Successfully joined thread",
	}, nil
}

func (s *ThreadService) resolveJoinTarget(ctx context.Context, req *domain.JoinThreadCmd, ownerID, companyID string) (threadID, role, accessLevel, invitedBy string, thread *domain.Thread, err error) {
	switch {
	case req.ThreadToken != "":
		return s.resolveJoinByToken(req.ThreadToken)
	case req.ThreadID != "":
		return s.resolveJoinDirect(ctx, req, ownerID, companyID)
	default:
		return "", "", "", "", nil, fmt.Errorf("either threadToken or (threadId + role) is required")
	}
}

func (s *ThreadService) resolveJoinByToken(token string) (threadID, role, accessLevel, invitedBy string, thread *domain.Thread, err error) {
	claims, err := s.invitationService.ValidateToken(token)
	if err != nil {
		return "", "", "", "", nil, ErrInvalidThreadToken
	}
	if claims.AccessLevel == domain.AccessLevelOwner {
		return "", "", "", "", nil, fmt.Errorf("owner access level cannot be assigned via invitation token")
	}
	return claims.ThreadID, claims.Role, claims.AccessLevel, claims.InvitedBy, nil, nil
}

func (s *ThreadService) resolveJoinDirect(ctx context.Context, req *domain.JoinThreadCmd, ownerID, companyID string) (threadID, role, accessLevel, invitedBy string, thread *domain.Thread, err error) {
	thread, err = s.loadThreadOrDeletedErr(ctx, req.ThreadID)
	if err != nil {
		return "", "", "", "", nil, err
	}
	if thread.CompanyID != companyID {
		return "", "", "", "", nil, fmt.Errorf("can only join threads from same company")
	}
	inTeam, checked, teamErr := s.threadHasCallerWriteTeam(ctx, req.ThreadID, ownerID)
	if teamErr != nil {
		return "", "", "", "", nil, fmt.Errorf("failed to verify team access")
	}
	if checked && !inTeam {
		return "", "", "", "", nil, ErrInviteRequired
	}
	// Auto-resolve role from service identity if not explicitly provided
	if req.Role == "" {
		req.Role = s.resolveRoleFromService(ownerID, thread)
	}
	return req.ThreadID, req.Role, "", companyID, thread, nil
}

// isExistingThreadOwner checks the owner invariant (creator can never be downgraded via join),
// avoiding a cold DB pre-read when joining via LiveAccessRepository as a non-creator.
func (s *ThreadService) isExistingThreadOwner(ctx context.Context, threadID, ownerID string, thread *domain.Thread) bool {
	if s.threadMirror != nil {
		if cachedMap, ok := s.threadMirror.GetCleanAccess(threadID); ok {
			acc, found := cachedMap[ownerID]
			return found && acc.RuntimeRole == domain.AccessLevelOwner
		}
	}
	_, isLiveAccess := s.accessRepo.(*postgres.LiveAccessRepository)
	if isLiveAccess && thread.OwnerID != "" && thread.OwnerID != ownerID {
		return false
	}
	existingAccess, err := s.accessRepo.GetUserAccess(ctx, threadID, ownerID)
	return err == nil && existingAccess != nil && existingAccess.RuntimeRole == domain.AccessLevelOwner
}

func threadSvcResolveJoinScope(req *domain.JoinThreadCmd, companyID string, thread *domain.Thread, accessLevel string) (*string, string) {
	if req.ThreadToken == "" {
		// Direct join: force participant runtime_role.
		participant := domain.AccessLevelParticipant
		return &participant, accessLevel
	}
	if companyID != thread.CompanyID {
		// External company joining via token: respect observer and participant,
		// cap anything higher at external.
		switch accessLevel {
		case domain.AccessLevelObserver, domain.AccessLevelParticipant:
			return &accessLevel, accessLevel
		default:
			ext := domain.AccessLevelExternal
			return &ext, domain.AccessLevelExternal
		}
	}
	// Same company joining via token: respect the token's access level.
	if accessLevel != "" {
		return &accessLevel, accessLevel
	}
	return nil, accessLevel
}

func threadSvcMapGrantAccessError(err error, role string) error {
	if strings.Contains(err.Error(), "ROLE_ALREADY_ASSIGNED") {
		return fmt.Errorf("role %q is already assigned on this thread", role)
	}
	if strings.Contains(err.Error(), "invalid scope:") {
		return fmt.Errorf("requested access scope is not configured on this Engine")
	}
	return fmt.Errorf("failed to grant access")
}

func (s *ThreadService) HandleClose(ownerID string) *domain.CloseConnectionResponse {
	if ownerID != "" {
		s.connectionMgr.Disconnect(ownerID)
	}
	return &domain.CloseConnectionResponse{
		Action:  ActionCloseConnection,
		Status:  "success",
		Message: "Connection closed successfully",
	}
}

func (s *ThreadService) HandleAddRefs(ctx context.Context, req *domain.AddRefsCmd, ownerID string) *domain.AddRefsResponse {
	errResp := func(msg string) *domain.AddRefsResponse {
		return &domain.AddRefsResponse{Action: ActionAddRefs, Status: "error", Message: msg}
	}

	if req.ThreadID == "" {
		return errResp("Thread ID is required")
	}
	if len(req.Refs) == 0 {
		return errResp("At least one ref is required")
	}

	authCtx, authCancel := context.WithTimeout(ctx, 5*time.Second)
	defer authCancel()
	thread, err := s.repo.Get(authCtx, req.ThreadID)
	if err != nil {
		if s.isThreadDeleted(ctx, req.ThreadID) {
			return errResp("thread_deleted: Thread was deleted")
		}
		return errResp("Thread not found")
	}

	hasWriteAccess, err := s.accessService.CheckThreadAccess(ctx, req.ThreadID, ownerID, "thread.write.*", thread)
	if err != nil {
		return errResp("Failed to verify permissions")
	}
	if !hasWriteAccess {
		return errResp("Access denied: write permission required")
	}
	if err := writableThread(thread); err != nil {
		return errResp(err.Error())
	}
	if err := validateThreadKeyRefs(thread, req.Refs); err != nil {
		return errResp(err.Error())
	}

	refsCtx, refsCancel := context.WithTimeout(ctx, 5*time.Second)
	defer refsCancel()
	if err := s.repo.AddRefs(refsCtx, req.ThreadID, req.Refs); err != nil {
		return errResp(fmt.Sprintf("Failed to store refs: %v", err))
	}

	s.publishRefsToNATS(req.ThreadID, req.Refs)

	return &domain.AddRefsResponse{
		Action:   ActionAddRefs,
		Status:   "success",
		Message:  fmt.Sprintf("Added %d refs to thread", len(req.Refs)),
		ThreadID: req.ThreadID,
	}
}

type endThreadOptions struct {
	skipAccessCheck     bool
	enforceTeamScope    bool
	allowClosed         bool
	companyID           string
	skipArchival        bool
	skipEndRules        bool
	skipValidationDrain bool
	waitMessage         string
}

type threadWaitCanceller interface {
	CancelThreadWaits(ctx context.Context, threadID, decision, message string) error
}

// EndThread marks a thread as cancelled or completed and records the activity.
// Rulebook-linked threads auto-complete on terminal state; manual completion is rejected for them.
func (s *ThreadService) EndThread(
	ctx context.Context,
	threadID, actorID, actorService string,
	status domain.ThreadStatus,
	reason string,
	recordedAt time.Time,
) error {
	return s.endThreadInternal(ctx, threadID, actorID, actorService, status, reason, recordedAt, endThreadOptions{})
}

// EndThreadByManagement ends a thread on behalf of a dashboard/API operator with app-level thread.end permission.
func (s *ThreadService) EndThreadByManagement(
	ctx context.Context,
	companyID, threadID, actorID string,
	status domain.ThreadStatus,
	reason string,
	recordedAt time.Time,
) error {
	return s.endThreadInternal(ctx, threadID, actorID, ActorServiceRuleEngine, status, reason, recordedAt, endThreadOptions{
		skipAccessCheck:  true,
		enforceTeamScope: true,
		companyID:        companyID,
	})
}

// AutoCloseThread closes an active thread from a system lifecycle rule (such as
// rulebook maxDuration expiration or a rule calling ctx.closeThread). It returns
// closed=true if the thread was open and transitioned, or closed=false if the
// thread had already ended or been deleted.
func (s *ThreadService) AutoCloseThread(
	ctx context.Context,
	threadID string,
	status domain.ThreadStatus,
	reason string,
	recordedAt time.Time,
) (bool, error) {
	if status == "" {
		status = domain.ThreadStatusClosed
	}
	if recordedAt.IsZero() {
		recordedAt = time.Now().UTC()
	}
	err := s.endThreadInternal(ctx, threadID, "system", ActorServiceRuleEngine, status, reason, recordedAt, endThreadOptions{
		skipAccessCheck:     true,
		allowClosed:         true,
		skipValidationDrain: true,
	})
	if errors.Is(err, ErrThreadAlreadyEnded) || errors.Is(err, shderrors.ErrThreadNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// RunningDeleteNotice is what PrepareRunningDelete resolves for a running thread that is
// about to be deleted: the cancellation to send and who should receive it.
type RunningDeleteNotice struct {
	threadID     string
	notification domain.ValidationNotification
	recipients   []string
}

// PrepareRunningDelete resolves who should hear that a running thread was cancelled. Call it
// inside the delete transaction, before PurgeThreadsTx removes the thread_access rows. It only
// reads thread_access, never `threads`, so it can't block on the caller's FOR UPDATE locks.
// Nothing is sent and no timer is touched until FinishRunningDelete runs after the commit.
func (s *ThreadService) PrepareRunningDelete(ctx context.Context, threadID, deletedBy string) *RunningDeleteNotice {
	reason := "deleted"
	if deletedBy != "" {
		reason = "deleted by " + deletedBy
	}
	notice := &RunningDeleteNotice{
		threadID: threadID,
		notification: domain.ValidationNotification{
			ThreadID:         threadID,
			StepName:         "global",
			OwnerID:          deletedBy,
			Timestamp:        time.Now().UTC(),
			StepStatus:       domain.ThreadStatusCancelled.String(),
			Status:           "none",
			Severity:         "info",
			Message:          "Thread cancelled: " + reason,
			Source:           domain.NotificationSourceStep,
			NotificationType: domain.NotificationTypeStepCancelled,
		},
	}
	if s.notificationService != nil {
		notice.recipients = s.notificationService.recipientsFor(ctx, notice.notification)
	}
	return notice
}

// PrepareRunningDeletesBatch resolves cancellation recipients for a batch of running threads in a single query.
func (s *ThreadService) PrepareRunningDeletesBatch(ctx context.Context, threadIDs []string, deletedBy string) []*RunningDeleteNotice {
	if len(threadIDs) == 0 {
		return nil
	}
	if len(threadIDs) == 1 {
		return []*RunningDeleteNotice{s.PrepareRunningDelete(ctx, threadIDs[0], deletedBy)}
	}
	reason := "deleted"
	if deletedBy != "" {
		reason = "deleted by " + deletedBy
	}
	now := time.Now().UTC()
	tmpl := domain.ValidationNotification{
		StepName:         "global",
		OwnerID:          deletedBy,
		Timestamp:        now,
		StepStatus:       domain.ThreadStatusCancelled.String(),
		Status:           "none",
		Severity:         "info",
		Message:          "Thread cancelled: " + reason,
		Source:           domain.NotificationSourceStep,
		NotificationType: domain.NotificationTypeStepCancelled,
	}
	var recipientsByThread map[string][]string
	if s.notificationService != nil {
		recipientsByThread = s.notificationService.recipientsForBatch(ctx, threadIDs, tmpl)
	}
	notices := make([]*RunningDeleteNotice, 0, len(threadIDs))
	for _, tid := range threadIDs {
		n := tmpl
		n.ThreadID = tid
		notices = append(notices, &RunningDeleteNotice{
			threadID:     tid,
			notification: n,
			recipients:   recipientsByThread[tid],
		})
	}
	return notices
}

// FinishRunningDelete sends the prepared cancellations and cancels the threads' timers. Call it
// only after the delete has committed, so a failed delete never leaves an active thread whose
// members were told it was cancelled. Notices run in parallel under one shared deadline, so a
// slow broker adds at most that deadline to the request rather than one timeout per thread.
func (s *ThreadService) FinishRunningDelete(notices []*RunningDeleteNotice) {
	if s.notificationService == nil || len(notices) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for _, notice := range notices {
		if notice == nil {
			continue
		}
		wg.Add(1)
		go func(n *RunningDeleteNotice) {
			defer wg.Done()
			s.notificationService.publishToRecipients(ctx, n.notification, n.recipients)
			s.notificationService.CancelThreadAfterRules(ctx, n.threadID, "thread deleted")
		}(notice)
	}
	wg.Wait()
}

// EvictThreadState clears in-memory caches, mirrors, and SSE listeners after a thread is deleted.
func (s *ThreadService) EvictThreadState(ctx context.Context, threadID string) {
	if threadID == "" {
		return
	}
	s.EvictThreadStatesBatch(ctx, []string{threadID})
}

// EvictThreadStatesBatch clears in-memory caches, mirrors, cross-Engine pg_notify channels,
// and SSE listeners for a batch of deleted threads using a single LRU pass and a single SQL NOTIFY query.
func (s *ThreadService) EvictThreadStatesBatch(ctx context.Context, threadIDs []string) {
	if len(threadIDs) == 0 {
		return
	}
	s.evictThreadCachesBatch(threadIDs)
	s.evictThreadMirrorBatch(threadIDs)
	if s.liveNotifier != nil {
		_ = s.liveNotifier.NotifyEvictBatch(ctx, threadIDs)
	}
	s.publishThreadDeletedBatch(threadIDs)
}

func (s *ThreadService) evictThreadCachesBatch(threadIDs []string) {
	if s.cacheManager == nil {
		return
	}
	if batchCache, ok := s.cacheManager.(interface{ ClearThreadsBatch([]string) }); ok {
		batchCache.ClearThreadsBatch(threadIDs)
		return
	}
	stepCache, hasStepCache := s.cacheManager.(interface{ ClearThreadStepStatuses(string) })
	for _, id := range threadIDs {
		if id == "" {
			continue
		}
		s.cacheManager.ClearThreadCache(id)
		s.cacheManager.ClearThreadRoles(id)
		if hasStepCache {
			stepCache.ClearThreadStepStatuses(id)
		}
	}
}

func (s *ThreadService) evictThreadMirrorBatch(threadIDs []string) {
	if s.threadMirror == nil {
		return
	}
	for _, id := range threadIDs {
		if id != "" {
			s.threadMirror.Evict(id)
		}
	}
}

func (s *ThreadService) publishThreadDeletedBatch(threadIDs []string) {
	if s.natsClient == nil || s.natsClient.Conn() == nil {
		return
	}
	conn := s.natsClient.Conn()
	payload := []byte(`{"type":"thread.deleted"}`)
	for _, id := range threadIDs {
		if id != "" {
			_ = conn.Publish(natsrepo.ThreadUpdateSubject(id), payload)
		}
	}
}

func (s *ThreadService) isThreadDeleted(ctx context.Context, threadID string) bool {
	if s.dbPool == nil || threadID == "" {
		return false
	}
	deleted, err := retention.IsDeleted(ctx, s.dbPool, threadID)
	return err == nil && deleted
}

func (s *ThreadService) endThreadInternal(
	ctx context.Context,
	threadID, actorID, actorService string,
	status domain.ThreadStatus,
	reason string,
	recordedAt time.Time,
	opts endThreadOptions,
) error {
	if status == "" {
		status = domain.ThreadStatusCancelled
	}
	if !status.IsValidEndStatus(opts.allowClosed) {
		return ErrInvalidThreadStatus
	}

	thread, err := s.loadAndAuthorizeThreadForEnd(ctx, threadID, actorID, opts)
	if err != nil {
		return err
	}

	// Early exit if the thread is already terminal.
	if !thread.Status.CanEnd() {
		s.logger.Debug("thread already terminal, rejecting EndThread",
			zap.String("thread_id", threadID),
			zap.String("current_status", thread.Status.String()))
		return ErrThreadAlreadyEnded
	}

	s.drainPendingValidationsBeforeEnd(ctx, threadID, opts.skipValidationDrain)

	// 1. Update thread status (and resolve pending waits/grants when supported) atomically in PostgreSQL.
	waitMsg := threadSvcBuildEndWaitMessage(opts.waitMessage, status, reason)
	waitsCancelledInline, err := s.updateTerminalThreadStatus(ctx, threadID, status, waitMsg, recordedAt)
	if err != nil {
		return err
	}

	// 2-3. Archive thread metadata and activity log.
	if !opts.skipArchival {
		if err := s.archiveEndedThread(ctx, thread, threadID, actorID, actorService, status, reason, recordedAt); err != nil {
			return err
		}
	}

	// 4. Notify members, cancel timers/waits, publish NATS update, and run end rules.
	s.finalizeEndedThreadSideEffects(thread, threadID, actorID, status, reason, recordedAt, waitMsg, waitsCancelledInline, opts.skipEndRules)
	return nil
}

func (s *ThreadService) loadAndAuthorizeThreadForEnd(ctx context.Context, threadID, actorID string, opts endThreadOptions) (*domain.Thread, error) {
	thread, err := s.loadThreadForEnd(ctx, threadID, opts)
	if err != nil {
		return nil, err
	}
	if !opts.skipAccessCheck && s.accessService != nil && actorID != "" {
		allowed, err := s.accessService.CheckThreadAccess(ctx, threadID, actorID, "thread.end", thread)
		if err != nil || !allowed {
			return nil, fmt.Errorf("insufficient permissions: thread.end required")
		}
	}
	return thread, nil
}

type threadSvcEndPermGetter interface {
	GetThreadWithPermissionCheck(ctx context.Context, threadID, companyID string) (*domain.Thread, error)
}

func threadSvcGetWithPermCheck(ctx context.Context, permRepo threadSvcEndPermGetter, threadID, companyID string) (*domain.Thread, error) {
	thread, err := permRepo.GetThreadWithPermissionCheck(ctx, threadID, companyID)
	if err != nil {
		if errors.Is(err, shderrors.ErrThreadNotFound) || errors.Is(err, shderrors.ErrAccessDenied) {
			return nil, shderrors.ErrThreadNotFound
		}
		return nil, ErrFailedToGetThread
	}
	return thread, nil
}

func (s *ThreadService) loadThreadForEnd(ctx context.Context, threadID string, opts endThreadOptions) (*domain.Thread, error) {
	if permRepo, ok := s.repo.(threadSvcEndPermGetter); ok && opts.enforceTeamScope && opts.companyID != "" {
		return threadSvcGetWithPermCheck(ctx, permRepo, threadID, opts.companyID)
	}

	thread, err := s.repo.Get(ctx, threadID)
	if err != nil {
		if errors.Is(err, shderrors.ErrThreadNotFound) {
			return nil, shderrors.ErrThreadNotFound
		}
		return nil, ErrFailedToGetThread
	}
	if opts.companyID != "" && thread.CompanyID != opts.companyID {
		return nil, shderrors.ErrThreadNotFound
	}
	if err := s.checkEndThreadTeamVisibility(ctx, threadID, opts.enforceTeamScope); err != nil {
		return nil, err
	}
	return thread, nil
}

func (s *ThreadService) checkEndThreadTeamVisibility(ctx context.Context, threadID string, enforceTeamScope bool) error {
	if !enforceTeamScope || s.dbPool == nil {
		return nil
	}
	scope := postgres.TeamScopeFromContext(ctx)
	if scope.All {
		return nil
	}
	visible, visErr := scope.ThreadVisible(ctx, s.dbPool, threadID)
	if visErr != nil {
		return ErrFailedToGetThread
	}
	if !visible {
		return shderrors.ErrThreadNotFound
	}
	return nil
}

// drainPendingValidationsBeforeEnd waits for any already-submitted step validations
// on this thread to finish committing before flipping the thread to a terminal status.
func (s *ThreadService) drainPendingValidationsBeforeEnd(ctx context.Context, threadID string, skip bool) {
	if skip || s.notificationService == nil {
		return
	}
	if drainErr := s.notificationService.DrainThreadValidations(ctx, threadID); drainErr != nil {
		s.logger.Warn("timed out waiting for pending step validations before ending thread",
			zap.String("thread_id", threadID),
			zap.Error(drainErr))
	}
}

func threadSvcBuildEndWaitMessage(custom string, status domain.ThreadStatus, reason string) string {
	if custom != "" {
		return custom
	}
	waitMsg := "Thread " + status.String()
	if reason != "" {
		waitMsg += ": " + reason
	}
	return waitMsg
}

func (s *ThreadService) updateTerminalThreadStatus(ctx context.Context, threadID string, status domain.ThreadStatus, waitMsg string, recordedAt time.Time) (bool, error) {
	type terminalStatusWithWaitsUpdater interface {
		UpdateTerminalStatusAndWaits(ctx context.Context, threadID string, status domain.ThreadStatus, waitMessage string, timestamp time.Time) error
	}
	if combined, ok := s.repo.(terminalStatusWithWaitsUpdater); ok {
		if err := combined.UpdateTerminalStatusAndWaits(ctx, threadID, status, waitMsg, recordedAt); err != nil {
			return false, fmt.Errorf("failed to update thread status: %w", err)
		}
		return true, nil
	}
	if err := s.repo.UpdateThreadStatus(ctx, threadID, status, recordedAt); err != nil {
		return false, fmt.Errorf("failed to update thread status: %w", err)
	}
	return false, nil
}

func (s *ThreadService) archiveEndedThread(
	ctx context.Context,
	thread *domain.Thread,
	threadID, actorID, actorService string,
	status domain.ThreadStatus,
	reason string,
	recordedAt time.Time,
) error {
	if s.natsArchivalPublisher == nil {
		return nil
	}
	metaCtx, metaCancel := context.WithTimeout(ctx, 5*time.Second)
	defer metaCancel()
	if err := s.natsArchivalPublisher.PublishThreadMetadata(metaCtx, map[string]interface{}{
		"threadId":    threadID,
		"ownerId":     actorID,
		"companyId":   thread.CompanyID,
		"status":      status.String(),
		"startedAt":   recordedAt.Format(time.RFC3339Nano),
		"completedAt": recordedAt.Format(time.RFC3339Nano),
	}); err != nil {
		return fmt.Errorf("failed to publish thread completion: %w", err)
	}

	actCtx, actCancel := context.WithTimeout(ctx, 5*time.Second)
	defer actCancel()
	if err := s.natsArchivalPublisher.PublishActivityLog(actCtx, map[string]interface{}{
		"threadId":     threadID,
		"type":         threadSvcEndActivityType(status),
		"actor":        actorID,
		"actorService": actorService,
		"timestamp":    recordedAt.Format(time.RFC3339Nano),
		"payload":      map[string]interface{}{"reason": reason, "status": status.String()},
	}); err != nil {
		s.logger.Warn("failed to publish end activity", zap.String("threadId", threadID), zap.Error(err))
	}
	return nil
}

func threadSvcEndActivityType(status domain.ThreadStatus) string {
	switch status {
	case domain.ThreadStatusCompleted:
		return "thread_completed"
	case domain.ThreadStatusClosed:
		return "thread_closed"
	default:
		return "thread_cancelled"
	}
}

func (s *ThreadService) finalizeEndedThreadSideEffects(
	thread *domain.Thread,
	threadID, actorID string,
	status domain.ThreadStatus,
	reason string,
	recordedAt time.Time,
	waitMsg string,
	waitsCancelledInline, skipEndRules bool,
) {
	s.notifyEndThreadSubscribers(thread, threadID, actorID, status, reason, recordedAt)

	if !waitsCancelledInline {
		if canceller, ok := s.waitRepo.(threadWaitCanceller); ok {
			waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = canceller.CancelThreadWaits(waitCtx, threadID, status.String(), waitMsg)
			waitCancel()
		}
	}
	if s.natsClient != nil && s.natsClient.Conn() != nil {
		if msg, err := json.Marshal(map[string]string{"type": "thread.ended", "status": status.String()}); err == nil {
			_ = s.natsClient.Conn().Publish(natsrepo.ThreadUpdateSubject(threadID), msg)
		}
	}
	if !skipEndRules && s.codeRulebooks != nil && thread.RulebookName != "" {
		ended := *thread
		ended.Status = status
		s.runBackground(func() { s.publishThreadEndVerdicts(&ended, actorID, recordedAt) })
	}
}

func (s *ThreadService) notifyEndThreadSubscribers(thread *domain.Thread, threadID, actorID string, status domain.ThreadStatus, reason string, recordedAt time.Time) {
	if s.notificationService == nil {
		return
	}
	notificationSource := domain.NotificationSourceThread
	notificationType := domain.NotificationType(fmt.Sprintf("thread.%s", status))
	// Special handling for cancellations: route as step.cancelled for WS subscriptions
	if status == domain.ThreadStatusCancelled {
		notificationSource = domain.NotificationSourceStep
		notificationType = domain.NotificationTypeStepCancelled
	}

	s.notificationService.submitNotificationJob(domain.ValidationNotification{
		ThreadID:         threadID,
		StepName:         "global",
		OwnerID:          actorID,
		RulebookName:     thread.RulebookName,
		Timestamp:        recordedAt,
		StepStatus:       status.String(),
		Status:           "none",
		Severity:         "info",
		Message:          "Thread " + status.String() + ": " + reason,
		Source:           notificationSource,
		NotificationType: notificationType,
	})
	if thread.RulebookName != "" {
		cancelCtx, cancelTimer := context.WithTimeout(context.Background(), 5*time.Second)
		s.notificationService.CancelThreadAfterRules(cancelCtx, threadID, "thread "+status.String())
		cancelTimer()
	}
}

// GetThread retrieves a thread from the live thread repository.
// Egress is metered by default for caller-visible read paths.
func (s *ThreadService) GetThread(threadID string) (*domain.Thread, error) {
	return s.getThread(threadID)
}

// ValidateInviteToken validates an invitation JWT and returns its claims.
func (s *ThreadService) ValidateInviteToken(token string) (*domain.ThreadInvitationClaims, error) {
	if s.invitationService == nil {
		return nil, ErrInvalidThreadToken
	}
	return s.invitationService.ValidateToken(token)
}

// threadHasCallerTeam reports whether the caller's active team is on thread_teams
// for threadID. checked is false when no DB pool or team context is present
// (e.g., legacy unit tests without teams).
func (s *ThreadService) threadHasCallerTeam(ctx context.Context, threadID, ownerID string) (inTeam bool, checked bool, err error) {
	return s.checkCallerThreadTeam(ctx, threadID, ownerID, false)
}

// threadHasCallerWriteTeam reports whether the caller's active team has write-eligible
// membership on thread_teams (excluding joined_observer and joined_external).
func (s *ThreadService) threadHasCallerWriteTeam(ctx context.Context, threadID, ownerID string) (inTeam bool, checked bool, err error) {
	return s.checkCallerThreadTeam(ctx, threadID, ownerID, true)
}

type cachedThreadTeamChecker interface {
	CheckCachedThreadTeam(threadID, teamID string, requireWrite bool) (bool, bool)
}

func (s *ThreadService) checkCallerThreadTeam(ctx context.Context, threadID, ownerID string, requireWrite bool) (inTeam bool, checked bool, err error) {
	// Fast single-query (or 0-query ThreadMirror hit) path when querying PostgreSQL directly without test hook overrides.
	if s.dbPool != nil && s.threadHasTeamFn == nil && s.threadHasWriteTeamFn == nil {
		return s.checkCallerThreadTeamDirect(ctx, threadID, ownerID, requireWrite)
	}

	teamID, _, err := s.callerTeam(ctx, ownerID)
	if err != nil {
		return false, true, err
	}
	if teamID == "" {
		return true, false, nil
	}
	if requireWrite && s.threadHasWriteTeamFn != nil {
		ok, err := s.threadHasWriteTeamFn(ctx, threadID, teamID)
		return ok, true, err
	}
	if s.threadHasTeamFn != nil {
		ok, err := s.threadHasTeamFn(ctx, threadID, teamID)
		return ok, true, err
	}
	if s.dbPool == nil {
		return true, false, nil
	}
	ok, err := s.queryThreadTeamMembership(ctx, threadID, teamID, requireWrite)
	return ok, true, err
}

func (s *ThreadService) checkCallerThreadTeamDirect(ctx context.Context, threadID, ownerID string, requireWrite bool) (bool, bool, error) {
	if knownTeamID := threadSvcKnownTeamIDFromContext(ctx, ownerID); knownTeamID != "" {
		if tc, ok := s.repo.(cachedThreadTeamChecker); ok {
			if hitInTeam, hit := tc.CheckCachedThreadTeam(threadID, knownTeamID, requireWrite); hit {
				return hitInTeam, true, nil
			}
		}
		ok, err := s.queryThreadTeamMembership(ctx, threadID, knownTeamID, requireWrite)
		return ok, true, err
	}
	if ownerID == "" {
		return true, false, nil
	}
	return s.queryPrincipalThreadTeam(ctx, threadID, ownerID, requireWrite)
}

func threadSvcKnownTeamIDFromContext(ctx context.Context, ownerID string) string {
	scope := postgres.TeamScopeFromContext(ctx)
	if !scope.All && len(scope.TeamIDs) == 1 && scope.TeamIDs[0] != "" {
		return scope.TeamIDs[0]
	}
	if cached, ok := ctx.Value(resolvedCallerTeamCtxKey{}).(resolvedCallerTeam); ok && cached.ownerID == ownerID && cached.teamID != "" {
		return cached.teamID
	}
	return sharedauth.CallerTeamID(ctx)
}

func (s *ThreadService) queryThreadTeamMembership(ctx context.Context, threadID, teamID string, requireWrite bool) (bool, error) {
	if requireWrite {
		return teams.ThreadHasWriteTeam(ctx, s.dbPool, threadID, teamID)
	}
	return teams.ThreadHasTeam(ctx, s.dbPool, threadID, teamID)
}

func (s *ThreadService) queryPrincipalThreadTeam(ctx context.Context, threadID, ownerID string, requireWrite bool) (bool, bool, error) {
	var resolvedTeam string
	var ok bool
	err := s.dbPool.QueryRow(ctx, `
		WITH p AS (
			SELECT threadify_principal_team($2::text) AS team_id
		)
		SELECT COALESCE(p.team_id, ''),
		       CASE
		           WHEN p.team_id IS NULL THEN true
		           ELSE EXISTS (
		               SELECT 1 FROM thread_teams tt
		                WHERE tt.thread_id = $1
		                  AND tt.team_id = p.team_id
		                  AND (NOT $3::boolean OR tt.source NOT IN ('joined_observer', 'joined_external'))
		           )
		       END
		FROM p`,
		threadID, ownerID, requireWrite,
	).Scan(&resolvedTeam, &ok)
	if err != nil {
		return false, true, err
	}
	if resolvedTeam == "" {
		return true, false, nil
	}
	return ok, true, nil
}

func (s *ThreadService) callerTeam(ctx context.Context, ownerID string) (string, bool, error) {
	var q teams.Querier
	if s.dbPool != nil {
		q = s.dbPool
	}
	return callerTeamWithQuerier(ctx, q, ownerID)
}

// getThread is an internal variant that can skip egress metering for write-only paths.
// s.repo is backed by ThreadMirrorStore (with cross-instance NOTIFY invalidation),
// so we read directly through s.repo rather than double-caching in cacheManager.
func (s *ThreadService) getThread(threadID string) (*domain.Thread, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	thread, err := s.repo.Get(ctx, threadID, domain.ThreadReadOptions{WriteBack: true})
	if err != nil {
		return nil, fmt.Errorf("failed to load thread: %w", err)
	}
	return thread, nil
}

// GrantOrUpdateThreadAccess resolves a user's runtime_role and grants access.
func (s *ThreadService) GrantOrUpdateThreadAccess(threadID, userID, role, invitedBy string, isCreator bool, explicitScope *string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	runtimeRole, err := s.scopeResolver.ResolveScope(ctx, threadID, userID, role, isCreator, explicitScope)
	if err != nil {
		s.logger.Error("failed to resolve runtime_role",
			zap.String("user_id", userID), zap.String("thread_id", threadID), zap.Error(err))
		return fmt.Errorf("failed to resolve runtime_role: %w", err)
	}

	if runtimeRole == "" && (explicitScope == nil || *explicitScope != "") {
		s.logger.Error("empty runtime_role resolved",
			zap.String("user_id", userID), zap.String("thread_id", threadID),
			zap.Bool("is_creator", isCreator), zap.String("role", role))
		return fmt.Errorf("invalid runtime_role: cannot be empty")
	}

	access, err := s.accessService.GrantOrUpdateAccessReturning(ctx, threadID, userID, []string{role}, runtimeRole, invitedBy)
	if err != nil {
		return fmt.Errorf("failed to grant access: %w", err)
	}

	if s.activityRepo != nil {
		s.runBackground(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			serviceName := ""
			if s.connectionMgr != nil {
				if client, exists := s.connectionMgr.GetClient(userID); exists {
					serviceName = client.ServiceName
				}
			}
			if err := s.activityRepo.RecordAccessGranted(ctx, threadID, userID, access, invitedBy, serviceName, runtimeRole); err != nil {
				s.logger.Warn("failed to record access granted activity", zap.Error(err))
			}
		})
	}

	return nil
}

// IsValidRole reports whether role is a known runtime-level role.
func (s *ThreadService) IsValidRole(role string) bool {
	if role == "" {
		return false
	}
	if s.rbacLoader == nil {
		return fallbackValidRoles[role]
	}
	return slices.Contains(s.rbacLoader.GetAllRuntimeLevelRoles(), role)
}

// resolveRoleFromService derives a role from the connected service name.
// It strips the "-service" suffix (e.g. "merchant-service" -> "merchant") and
// falls back to "participant" if unavailable.
func (s *ThreadService) resolveRoleFromService(ownerID string, _ *domain.Thread) string {
	client, connected := s.connectionMgr.GetClient(ownerID)
	if !connected {
		return "participant"
	}

	candidate := strings.TrimSuffix(client.ServiceName, "-service")
	if candidate == "" {
		return "participant"
	}
	return candidate
}

// GetCodeRulebooks returns the code rulebook evaluation service.
func (s *ThreadService) GetCodeRulebooks() *CodeRulebookService {
	return s.codeRulebooks
}

// SetJobTrigger wires job event dispatch onto the thread notification service.
func (s *ThreadService) SetJobTrigger(fn func(ctx context.Context, event domain.JobTriggerEvent)) {
	if s != nil && s.notificationService != nil {
		s.notificationService.SetJobTrigger(fn)
	}
}

// SetJobDispatcher wires durable job dispatch (runs committed with
// the step's ruling) onto the thread notification service.
func (s *ThreadService) SetJobDispatcher(d JobDispatcher) {
	if s != nil && s.notificationService != nil {
		s.notificationService.SetJobDispatcher(d)
	}
}

// publishThreadInitialArchivalAsync orchestrates the initial archival of thread metadata, access, and activity logs.
// It ensures that metadata is published first to satisfy foreign key constraints in the archiver.
func (s *ThreadService) publishThreadInitialArchivalAsync(threadID, ownerID, companyID string, thread *domain.Thread, role, serviceName string, access *domain.UserAccess, runtimeRole string) {
	defer func() {
		if r := recover(); r != nil {
			s.logger.Error("panic in thread metadata goroutine",
				zap.Any("recover", r), zap.String("thread_id", threadID))
		}
	}()

	if s.natsArchivalPublisher == nil {
		return
	}

	pubCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	rulebookID, rulebookVersion := threadSvcRulebookMetadataStrings(thread)
	s.publishInitialThreadMetadata(pubCtx, threadID, ownerID, companyID, rulebookID, rulebookVersion, thread)

	if len(thread.Refs) > 0 {
		s.publishRefsToNATSWithContext(pubCtx, threadID, thread.Refs)
	}

	// 2. Publish Owner Access (subject: access.thread)
	s.publishInitialOwnerAccess(pubCtx, threadID, ownerID, runtimeRole, access)

	// 3. Publish Activity Log (subject: activity.log)
	s.publishInitialThreadActivity(pubCtx, threadID, ownerID, role, serviceName, rulebookID, rulebookVersion, thread)
}

func threadSvcRulebookMetadataStrings(thread *domain.Thread) (rulebookID, rulebookVersion string) {
	rulebookVersion = "0"
	if thread.RulebookVersion != nil {
		rulebookVersion = fmt.Sprintf("%d", *thread.RulebookVersion)
	}
	if thread.RulebookID != nil {
		rulebookID = *thread.RulebookID
	}
	return rulebookID, rulebookVersion
}

func (s *ThreadService) publishInitialThreadMetadata(pubCtx context.Context, threadID, ownerID, companyID, rulebookID, rulebookVersion string, thread *domain.Thread) {
	var tagsJSON string
	if len(thread.Tags) > 0 {
		tagsBytes, _ := json.Marshal(thread.Tags)
		tagsJSON = string(tagsBytes)
	}
	if err := s.natsArchivalPublisher.PublishThreadMetadata(pubCtx, map[string]interface{}{
		"threadId":        threadID,
		"label":           thread.Label,
		"ownerId":         ownerID,
		"companyId":       companyID,
		"rulebookId":      rulebookID,
		"rulebookName":    thread.RulebookName,
		"rulebookVersion": rulebookVersion,
		"status":          string(thread.Status),
		"error":           "",
		"startedAt":       thread.StartedAt.Format(time.RFC3339Nano),
		"tags":            tagsJSON,
	}); err != nil {
		s.logger.Error("failed to publish thread metadata to NATS", zap.Error(err))
	}
}

func (s *ThreadService) publishInitialOwnerAccess(pubCtx context.Context, threadID, ownerID, runtimeRole string, access *domain.UserAccess) {
	if access == nil {
		return
	}
	rolesJSON, _ := json.Marshal(access.Roles)
	permissionsJSON, _ := json.Marshal(access.Permissions)
	if err := s.natsArchivalPublisher.PublishThreadAccess(pubCtx, map[string]interface{}{
		"threadId":     threadID,
		"userId":       ownerID,
		"roles":        string(rolesJSON),
		"runtime_role": runtimeRole,
		"permissions":  string(permissionsJSON),
		"grantedBy":    "self",
		"grantedAt":    access.GrantedAt,
		"status":       access.Status,
		"eventType":    "access_granted",
	}); err != nil {
		s.logger.Error("failed to publish owner access to NATS", zap.Error(err))
	}
}

func (s *ThreadService) publishInitialThreadActivity(pubCtx context.Context, threadID, ownerID, role, serviceName, rulebookID, rulebookVersion string, thread *domain.Thread) {
	if serviceName == "" {
		if client, exists := s.connectionMgr.GetClient(ownerID); exists {
			serviceName = client.ServiceName
		}
	}
	if err := s.natsArchivalPublisher.PublishActivityLog(pubCtx, map[string]interface{}{
		"type":            "thread_created",
		"threadId":        threadID,
		"ownerId":         ownerID,
		"actor":           ownerID,
		"actorService":    serviceName,
		"rulebookId":      rulebookID,
		"rulebookName":    thread.RulebookName,
		"rulebookVersion": rulebookVersion,
		"role":            role,
		"timestamp":       thread.StartedAt.Format(time.RFC3339Nano),
	}); err != nil {
		s.logger.Error("failed to publish activity log to NATS", zap.Error(err))
	}
}

// publishRefsToNATS spawns a goroutine to publish refs to NATS for archival.
func (s *ThreadService) publishRefsToNATS(threadID string, refs map[string]string) {
	if s.natsArchivalPublisher == nil {
		return
	}
	s.runBackground(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.publishRefsToNATSWithContext(ctx, threadID, refs)
	})
}

// publishRefsToNATSWithContext publishes each ref as a NATS event using the provided context.
func (s *ThreadService) publishRefsToNATSWithContext(ctx context.Context, threadID string, refs map[string]string) {
	for key, value := range refs {
		if err := s.natsArchivalPublisher.PublishThreadMetadata(ctx, map[string]interface{}{
			"threadId": threadID,
			"refKey":   key,
			"refValue": value,
			"action":   "ref_added",
		}); err != nil {
			s.logger.Error("failed to publish ref to NATS",
				zap.String("key", key), zap.String("thread_id", threadID), zap.Error(err))
		}
	}
}

// --- package-level helpers ---

// parseRulebookIdentifier parses "name" or "name:version" into its parts.
// Returns version 0 if no valid version suffix is present.
func parseRulebookIdentifier(identifier string) (name string, version int) {
	if idx := strings.LastIndex(identifier, ":"); idx != -1 {
		if v, err := strconv.Atoi(identifier[idx+1:]); err == nil && v > 0 {
			return identifier[:idx], v
		}
	}
	return identifier, 0
}

// ParseRulebookIdentifier is an exported wrapper around parseRulebookIdentifier (primarily for tests).
func ParseRulebookIdentifier(identifier string) (name string, version int) {
	return parseRulebookIdentifier(identifier)
}

// validateRecordEventRequest checks that all required fields are present.
func validateRecordEventRequest(req *domain.RecordEventCmd) error {
	switch {
	case req.ThreadID == "":
		return errors.New("Thread ID is required")
	case req.StepName == "":
		return errors.New("StepName is required")
	case req.Status == "":
		return errors.New("Status is required")
	case req.StartedAt == "":
		return errors.New("StartedAt is required")
	case req.FinishedAt == "":
		return errors.New("FinishedAt is required")
	case req.Context == nil:
		return errors.New("Context is required")
	}
	return nil
}

// ValidateRecordEventRequest is an exported wrapper around validateRecordEventRequest (primarily for tests).
func ValidateRecordEventRequest(req *domain.RecordEventCmd) error {
	return validateRecordEventRequest(req)
}
