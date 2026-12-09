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
	otelTrace             *OTelTraceService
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
	contractTTLSeconds int,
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
		WithContractTTL(contractTTLSeconds).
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
	// Reserved SDK correlation refs opt into the same resolver used by OTLP.
	if req != nil && (req.ThreadKey != "" || req.Refs["threadify.thread_key"] != "" || req.Refs["otel_trace_id"] != "") {
		if s.otelTrace == nil || ownerID == "" || companyID == "" || !s.connectionMgr.IsConnected(ownerID) {
			return &domain.StartThreadResponse{Action: ActionStartThread, Status: StepStatusError, Message: "correlated starts unavailable"}
		}
		return s.otelTrace.startSDKThread(ctx, req, ownerID, companyID)
	}
	return s.startThread(ctx, req, ownerID, companyID, true)
}

// StartThreadForIngestion reuses the normal thread creation path for requests
// already authenticated at the HTTP boundary.
func (s *ThreadService) StartThreadForIngestion(ctx context.Context, req *domain.StartThreadCmd, ownerID, companyID string) *domain.StartThreadResponse {
	return s.startThread(ctx, req, ownerID, companyID, false)
}

func (s *ThreadService) startThread(ctx context.Context, req *domain.StartThreadCmd, ownerID, companyID string, requireConnection bool) *domain.StartThreadResponse {
	errResp := func(msg string) *domain.StartThreadResponse {
		return &domain.StartThreadResponse{Action: ActionStartThread, Status: StepStatusError, Message: msg}
	}
	if req == nil {
		return errResp("Invalid request")
	}

	start := perf.Now()
	perf.LogStructured("HandleStartThread BEGIN", zap.String("owner", ownerID), zap.String("contract", req.ContractName))

	if ownerID == "" || companyID == "" || (requireConnection && !s.connectionMgr.IsConnected(ownerID)) {
		return errResp("Not authenticated. Please connect first.")
	}
	if req.ContractName != "" && req.Role == "" {
		return errResp("Role is required when contract name is provided")
	}

	startedAt := time.Now()
	if req.StartedAt != "" {
		var err error
		startedAt, err = time.Parse(time.RFC3339Nano, req.StartedAt)
		if err != nil {
			return errResp("Invalid startedAt")
		}
	}

	// Verify Registry license access before starting a new thread.
	if err := s.planService.CheckCompany(ctx, companyID); err != nil {
		return errResp("Cannot start thread: " + err.Error())
	}

	var contractVersion int
	var parsedContractName, contractUUID string

	if req.ContractName != "" {
		parsedContractName, contractVersion = parseContractIdentifier(req.ContractName)
		t := time.Now()
		actualVersion, _, err := s.codeRulebooks.Resolve(ctx, parsedContractName, contractVersion, companyID)
		metrics.OperationDuration.WithLabelValues(ActionStartThread, "contract_load").Observe(time.Since(t).Seconds())
		if err != nil {
			s.logger.Warn("failed to load rulebook", zap.String("contract", parsedContractName), zap.Error(err))
			return errResp("Failed to load rulebook: " + err.Error())
		}
		contractVersion = actualVersion
	}

	threadID := req.ThreadID
	if threadID == "" {
		threadID = uuid.New().String()
	}

	label := StartThreadLabel(req)

	var contractIDPtr *string
	if contractUUID != "" {
		contractIDPtr = &contractUUID
	}
	var contractVersionPtr *int
	if parsedContractName != "" && contractVersion > 0 {
		contractVersionPtr = &contractVersion
	}

	thread := &domain.Thread{
		ID:              threadID,
		Label:           label,
		ContractID:      contractIDPtr,
		ContractName:    parsedContractName,
		ContractVersion: contractVersionPtr,
		OwnerID:         ownerID,
		CompanyID:       companyID,
		Status:          domain.ThreadStatusActive,
		Refs:            req.Refs,
		Tags:            req.Tags,
		StartedAt:       startedAt,
	}

	creatorRole := req.Role
	if creatorRole == "" {
		creatorRole = "owner"
	}

	createCtx, createCancel := context.WithTimeout(ctx, 10*time.Second)
	defer createCancel()

	// Thread creator always gets "owner" runtime_role (invariant)
	runtimeRole := "owner"

	// Serialize thread to JSON using explicit mapping for storage
	threadDataBytes, err := json.Marshal(map[string]interface{}{
		"id":              thread.ID,
		"contractId":      thread.ContractID,
		"contractVersion": thread.ContractVersion,
		"contractName":    thread.ContractName,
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
		return errResp("Failed to serialize thread")
	}
	threadDataStr := string(threadDataBytes)
	threadTTLSeconds := 18000 // 5 hours

	t := time.Now()
	access, err := s.accessService.GrantAccessWithThreadCreation(
		createCtx, threadID, ownerID, creatorRole, runtimeRole, &threadDataStr, &threadTTLSeconds,
	)
	metrics.OperationDuration.WithLabelValues(ActionStartThread, "thread_create").Observe(time.Since(t).Seconds())
	if err != nil {
		s.logger.Error("failed to create thread", zap.String("thread_id", threadID), zap.Error(err))
		return errResp("Failed to create thread")
	}

	s.cacheManager.SetThread(threadID, thread)

	if s.codeRulebooks != nil && thread.ContractName != "" {
		if rb, rbErr := s.codeRulebooks.ForThread(ctx, thread); rbErr == nil && rb != nil && rb.HasThreadStartRules() {
			if startRes, startErr := s.codeRulebooks.EvaluateThreadStart(ctx, rb, thread); startErr != nil {
				s.logger.Warn("thread start rules failed", zap.String("thread_id", threadID), zap.Error(startErr))
			} else if len(startRes.NextSteps) > 0 {
				if nextErr := s.codeRulebooks.ApplyNextStepTransition(ctx, threadID, nil, startRes.NextSteps, thread.StartedAt); nextErr != nil {
					s.logger.Warn("failed to store initial next steps", zap.String("thread_id", threadID), zap.Error(nextErr))
				}
			}
		}
	}

	if s.notificationService != nil && s.codeRulebooks != nil && thread.ContractName != "" {
		startedThread := *thread
		s.runBackground(func() {
			timerCtx, timerCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer timerCancel()
			s.notificationService.ScheduleThreadStartAfterRules(timerCtx, &startedThread)
		})
	}

	// Consolidate archival publication into a single sequential goroutine to minimize race conditions in the archiver.
	s.runBackground(func() {
		s.publishThreadInitialArchivalAsync(threadID, ownerID, companyID, thread, req.Role, req.ServiceName, access, runtimeRole)
	})

	// Process refs if provided
	if len(req.Refs) > 0 {
		refsCtx, refsCancel := context.WithTimeout(ctx, 5*time.Second)
		if err := s.repo.AddRefs(refsCtx, threadID, req.Refs); err != nil {
			s.logger.Warn("failed to store refs", zap.String("thread", threadID), zap.Error(err))
		}
		refsCancel()
	}

	perf.LogStructured("HandleStartThread COMPLETE", zap.Duration("duration", perf.Since(start)), zap.Bool("success", true))
	metrics.ThreadsCreated.Inc()

	return &domain.StartThreadResponse{
		Action:   ActionStartThread,
		Status:   StepStatusSuccess,
		Message:  "Thread started successfully",
		ThreadID: threadID,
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
	return s.recordEventWithInput(ctx, req, ownerID, companyID, false, req != nil && req.Type == "otel_span")
}

func (s *ThreadService) recordEvent(ctx context.Context, req *domain.RecordEventCmd, ownerID, companyID string, requireConnection bool) *domain.RecordEventResponse {
	return s.recordEventWithInput(ctx, req, ownerID, companyID, requireConnection, false)
}

func (s *ThreadService) recordEventWithInput(ctx context.Context, req *domain.RecordEventCmd, ownerID, companyID string, requireConnection, classifyInput bool) *domain.RecordEventResponse {
	errResp := func(msg string) *domain.RecordEventResponse {
		return &domain.RecordEventResponse{Action: ActionRecordThreadEvent, Status: StepStatusError, Message: msg}
	}
	if req == nil {
		return errResp("Invalid request")
	}

	start := perf.Now()
	perf.LogStructured("HandleRecordEvent BEGIN",
		zap.String("owner", ownerID),
		zap.String("thread", req.ThreadID),
		zap.String("step", req.StepName),
	)

	if ownerID == "" || companyID == "" || (requireConnection && !s.connectionMgr.IsConnected(ownerID)) {
		return errResp("Not authenticated. Please connect first.")
	}
	if err := validateRecordEventRequest(req); err != nil {
		return errResp(err.Error())
	}

	// Verify Registry license access before recording step events.
	if err := s.planService.CheckCompany(ctx, companyID); err != nil {
		return errResp("Threadify license unavailable: " + err.Error())
	}

	t := time.Now()
	thread, err := s.repo.Get(ctx, req.ThreadID, domain.ThreadReadOptions{WriteBack: true})
	metrics.OperationDuration.WithLabelValues(ActionRecordThreadEvent, "thread_fetch").Observe(time.Since(t).Seconds())
	if err != nil {
		if s.isThreadDeleted(ctx, req.ThreadID) {
			return errResp("thread_deleted: Thread was deleted")
		}
		return errResp("Thread not found: " + req.ThreadID)
	}

	t = time.Now()
	hasAccess, err := s.accessService.CheckThreadAccess(ctx, req.ThreadID, ownerID, "thread.write.*", thread)
	metrics.OperationDuration.WithLabelValues(ActionRecordThreadEvent, "permission_check").Observe(time.Since(t).Seconds())
	if err != nil || !hasAccess {
		return errResp("Access denied: You don't have write permission for this thread")
	}

	if err := writableThread(thread); err != nil {
		return errResp(err.Error())
	}
	if err := validateThreadKeyRefs(thread, req.Refs); err != nil {
		return errResp(err.Error())
	}

	// Enforce rulebook step scope (allow/ignore/onUnknown) before allocating step
	// rows, hash-chain entries, or rulebook evaluations.
	if thread.ContractName != "" && s.codeRulebooks != nil {
		if rb, rbErr := s.codeRulebooks.ForThread(ctx, thread); rbErr == nil && rb != nil {
			scopeCheck := rb.CheckStepScope(req.StepName)
			switch scopeCheck.Action {
			case rulebook.StepScopeIgnore:
				if _, omitErr := s.codeRulebooks.RecordOmittedStep(ctx, thread.ID, req.StepName); omitErr != nil {
					s.logger.Warn("failed to record omitted step counter",
						zap.String("thread_id", thread.ID),
						zap.String("step", req.StepName),
						zap.Error(omitErr),
					)
				}
				return &domain.RecordEventResponse{
					Action:   ActionRecordThreadEvent,
					Status:   StepStatusSuccess,
					Code:     "step_omitted",
					Message:  fmt.Sprintf("Step %q omitted by rulebook step scope", req.StepName),
					ThreadID: req.ThreadID,
				}
			case rulebook.StepScopeDeny:
				now := time.Now().UTC().Format(time.RFC3339Nano)
				if denyErr := s.codeRulebooks.RecordDenial(ctx, thread.ID, rulebook.StepDenial{
					Step:    req.StepName,
					Rule:    scopeCheck.Rule,
					Message: scopeCheck.Message,
					Actor:   ownerID,
					Count:   1,
					FirstAt: now,
					LastAt:  now,
				}); denyErr != nil {
					s.logger.Warn("failed to record step-scope denial",
						zap.String("thread_id", thread.ID),
						zap.String("step", req.StepName),
						zap.Error(denyErr),
					)
				}
				return &domain.RecordEventResponse{
					Action:   ActionRecordThreadEvent,
					Status:   StepStatusError,
					Code:     "step_not_allowed",
					Message:  scopeCheck.Message,
					ThreadID: req.ThreadID,
				}
			}
			// Enforce active `threadify.STRICT` next-step expectations: the very next
			// non-ignored step in the thread MUST match the expected next step(s).
			if nextSteps, nextErr := s.codeRulebooks.GetNextSteps(ctx, thread.ID); nextErr == nil && len(nextSteps) > 0 {
				if strictCheck := rulebook.CheckStrictNextStep(nextSteps, req.StepName); strictCheck.Action == rulebook.StepScopeDeny {
					now := time.Now().UTC().Format(time.RFC3339Nano)
					if denyErr := s.codeRulebooks.RecordDenial(ctx, thread.ID, rulebook.StepDenial{
						Step:    req.StepName,
						Rule:    strictCheck.Rule,
						Message: strictCheck.Message,
						Actor:   ownerID,
						Count:   1,
						FirstAt: now,
						LastAt:  now,
					}); denyErr != nil {
						s.logger.Warn("failed to record strict-next denial",
							zap.String("thread_id", thread.ID),
							zap.String("step", req.StepName),
							zap.Error(denyErr),
						)
					}
					return &domain.RecordEventResponse{
						Action:   ActionRecordThreadEvent,
						Status:   StepStatusError,
						Code:     "unexpected_next_step",
						Message:  strictCheck.Message,
						ThreadID: req.ThreadID,
					}
				}
			}
		}
	}

	_ = classifyInput

	t = time.Now()
	contextInterface := convertContext(req.Context)
	contentHash := ledger.ContentHashFromMap(contextInterface)
	metrics.OperationDuration.WithLabelValues(ActionRecordThreadEvent, "context_hash").Observe(time.Since(t).Seconds())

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
		t = time.Now()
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

	stepID := uuid.New().String()
	serviceName := req.ServiceName
	if serviceName == "" {
		if client, exists := s.connectionMgr.GetClient(ownerID); exists {
			serviceName = client.ServiceName
		}
	}
	if serviceName == "" {
		serviceName = "unknown"
	}
	// Async validation builds the durable step snapshot from this command.
	// Preserve the connection-resolved name there as well as in the event log.
	req.ServiceName = serviceName

	finishedAtTime, err := time.Parse(time.RFC3339Nano, req.FinishedAt)
	if err != nil {
		s.logger.Warn("failed to parse FinishedAt, falling back to time.Now()",
			zap.String("thread_id", req.ThreadID),
			zap.String("finished_at", req.FinishedAt),
			zap.Error(err),
		)
		finishedAtTime = time.Now()
	}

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
		Timestamp:      finishedAtTime,
		IdempotencyKey: req.IdempotencyKey,
		ContentHash:    contentHash,
		Metadata:       req.ThreadifyMetadata,
	}

	// No-contract threads have no rules or waitFor permissions, so skip wait barrier writes when unbound.
	needsWaitBarrier := s.waitRepo != nil && (thread.ContractName != "" || req.InvocationID != "")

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
	_, isLiveWait := s.waitRepo.(*postgres.LiveWaitRepository)
	_, isLiveRepo := s.repo.(*postgres.LiveThreadRepository)
	combinedProc, hasCombinedProc := s.stepEventService.(combinedStepEventProcessor)
	canCombineStepSQL := hasCombinedProc && combinedProc.CanCombineWaitAndRefs() &&
		(!needsWaitBarrier || isLiveWait) &&
		(len(req.Refs) == 0 || isLiveRepo)

	t = time.Now()
	if canCombineStepSQL {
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
				return errResp("Unable to register invocation for validation: " + err.Error())
			}
			return errResp("failed to process step event")
		}
		metrics.OperationDuration.WithLabelValues(ActionRecordThreadEvent, "step_event_process").Observe(time.Since(t).Seconds())
		if len(req.Refs) > 0 {
			s.logger.Info("stored refs", zap.Int("count", len(req.Refs)), zap.String("thread", req.ThreadID))
			s.publishRefsToNATS(req.ThreadID, req.Refs)
		}
	} else {
		if needsWaitBarrier {
			if err := s.waitRepo.Begin(ctx, req, stepID, ownerID); err != nil {
				return errResp("Unable to register invocation for validation: " + err.Error())
			}
		}
		if err := s.stepEventService.RecordStepEventDirect(ctx, stepEvent, ownerID, serviceName, req.SubSteps); err != nil {
			if needsWaitBarrier {
				_ = s.waitRepo.Complete(ctx, domain.WaitResult{ThreadID: req.ThreadID, StepID: stepID, StepName: req.StepName, InvocationID: req.InvocationID, StepStatus: req.Status, Decision: "unavailable", Message: "Event recording failed"}, true)
			}
			return errResp("failed to process step event")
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
	}

	if req.Status == StepStatusSuccess || req.Status == StepStatusFailed || req.Status == StepStatusError {
		if s.notificationService != nil {
			depth := 0
			if req.ThreadifyMetadata != nil {
				depth = parseDepthValue(req.ThreadifyMetadata["causation_depth"])
			}
			s.notificationService.RecordStepCausation(stepID, depth)
		}
		s.notificationService.PerformCodeRulebookValidation(req.ThreadID, stepID, req.StepName, ownerID, req, thread)
	} else if needsWaitBarrier {
		_ = s.waitRepo.Complete(ctx, domain.WaitResult{ThreadID: req.ThreadID, StepID: stepID, StepName: req.StepName, InvocationID: req.InvocationID, StepStatus: req.Status, Decision: "unvalidated", Message: "This status does not trigger contract validation"}, true)
	}

	perf.LogStructured("HandleRecordEvent COMPLETE", zap.Duration("duration", perf.Since(start)), zap.Bool("success", true))

	return &domain.RecordEventResponse{
		Action:   ActionRecordThreadEvent,
		Status:   StepStatusSuccess,
		Message:  "Step Event recorded successfully",
		ThreadID: req.ThreadID,
		StepID:   stepID,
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

	threadID := strings.TrimSpace(req.ThreadID)
	if threadID == "" {
		if len(threadIDs) == 0 {
			return nil, shderrors.ErrNoActiveThread
		}
		threadID = threadIDs[0]
	}

	thread, err := s.getThread(threadID)
	if err != nil {
		if s.isThreadDeleted(ctx, threadID) {
			return nil, fmt.Errorf("thread_deleted: Thread was deleted")
		}
		return nil, shderrors.ErrThreadNotFound
	}
	if companyID != "" && thread.CompanyID != companyID {
		return nil, shderrors.ErrAccessDenied
	}

	if ctx == nil {
		ctx = context.Background()
	}
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	hasInviteAccess, err := s.accessService.CheckThreadAccess(checkCtx, threadID, ownerID, "thread.invite", thread)
	if err != nil || !hasInviteAccess {
		return nil, shderrors.ErrAccessDenied
	}

	inTeam, checked, teamErr := s.threadHasCallerTeam(checkCtx, threadID, ownerID)
	if teamErr != nil || (checked && !inTeam) {
		return nil, shderrors.ErrAccessDenied
	}

	return s.buildInviteResponse(threadID, ownerID, req.Role, accessLevel, expiry)
}

func (s *ThreadService) HandleJoinThread(ctx context.Context, req *domain.JoinThreadCmd, ownerID, companyID string) (*domain.JoinThreadResponse, error) {
	if ownerID == "" || companyID == "" {
		return nil, fmt.Errorf("authentication required")
	}
	var threadID, role, accessLevel, invitedBy string
	var thread *domain.Thread

	switch {
	case req.ThreadToken != "":
		claims, err := s.invitationService.ValidateToken(req.ThreadToken)
		if err != nil {
			return nil, ErrInvalidThreadToken
		}
		if claims.AccessLevel == domain.AccessLevelOwner {
			return nil, fmt.Errorf("owner access level cannot be assigned via invitation token")
		}
		threadID = claims.ThreadID
		role = claims.Role
		accessLevel = claims.AccessLevel
		invitedBy = claims.InvitedBy

	case req.ThreadID != "":
		var err error
		thread, err = s.getThread(req.ThreadID)
		if err != nil {
			if s.isThreadDeleted(ctx, req.ThreadID) {
				return nil, fmt.Errorf("thread_deleted: Thread was deleted")
			}
			return nil, shderrors.ErrThreadNotFound
		}
		if thread.CompanyID != companyID {
			return nil, fmt.Errorf("can only join threads from same company")
		}
		inTeam, checked, teamErr := s.threadHasCallerWriteTeam(ctx, req.ThreadID, ownerID)
		if teamErr != nil {
			return nil, fmt.Errorf("failed to verify team access")
		}
		if checked && !inTeam {
			return nil, ErrInviteRequired
		}

		// Auto-resolve role from service identity if not explicitly provided
		if req.Role == "" {
			req.Role = s.resolveRoleFromService(ownerID, thread)
		}
		threadID = req.ThreadID
		role = req.Role
		invitedBy = companyID

	default:
		return nil, fmt.Errorf("either threadToken or (threadId + role) is required")
	}

	if thread == nil {
		var err error
		thread, err = s.getThread(threadID)
		if err != nil {
			if s.isThreadDeleted(ctx, threadID) {
				return nil, fmt.Errorf("thread_deleted: Thread was deleted")
			}
			return nil, shderrors.ErrThreadNotFound
		}
	}

	// Owner invariant: creator can never be downgraded via join.
	// Avoid a cold DB pre-read when joining via LiveAccessRepository as a non-creator
	// (LiveAccessRepository.GrantOrUpdateAccess also preserves runtime_role = 'owner' atomically in SQL).
	_, isLiveAccess := s.accessRepo.(*postgres.LiveAccessRepository)
	var existingAccess *domain.UserAccess
	var accessErr error
	if s.threadMirror != nil {
		if cachedMap, ok := s.threadMirror.GetCleanAccess(threadID); ok {
			if acc, found := cachedMap[ownerID]; found {
				accCopy := acc
				existingAccess = &accCopy
			}
		} else if !isLiveAccess || thread.OwnerID == "" || thread.OwnerID == ownerID {
			existingAccess, accessErr = s.accessRepo.GetUserAccess(ctx, threadID, ownerID)
		}
	} else if !isLiveAccess || thread.OwnerID == "" || thread.OwnerID == ownerID {
		existingAccess, accessErr = s.accessRepo.GetUserAccess(ctx, threadID, ownerID)
	}
	if accessErr == nil && existingAccess != nil && existingAccess.RuntimeRole == domain.AccessLevelOwner {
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

	var explicitScope *string
	if req.ThreadToken != "" {
		if companyID != thread.CompanyID {
			// External company joining via token: respect observer and participant,
			// cap anything higher at external.
			switch accessLevel {
			case domain.AccessLevelObserver, domain.AccessLevelParticipant:
				explicitScope = &accessLevel
			default:
				ext := domain.AccessLevelExternal
				explicitScope = &ext
				accessLevel = domain.AccessLevelExternal
			}
		} else {
			// Same company joining via token: respect the token's access level.
			if accessLevel != "" {
				explicitScope = &accessLevel
			}
		}
	} else {
		// Direct join: force participant runtime_role.
		participant := domain.AccessLevelParticipant
		explicitScope = &participant
	}
	if err := s.GrantOrUpdateThreadAccess(threadID, ownerID, role, invitedBy, false, explicitScope); err != nil {
		s.logger.Error("failed to grant access",
			zap.String("user_id", ownerID), zap.String("thread_id", threadID), zap.Error(err))
		if strings.Contains(err.Error(), "ROLE_ALREADY_ASSIGNED") {
			return nil, fmt.Errorf("role %q is already assigned on this thread", role)
		}
		if strings.Contains(err.Error(), "invalid scope:") {
			return nil, fmt.Errorf("requested access scope is not configured on this Engine")
		}
		return nil, fmt.Errorf("failed to grant access")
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
	skipAccessCheck  bool
	enforceTeamScope bool
	allowClosed      bool
	companyID        string
	skipArchival     bool
	skipEndRules     bool
	waitMessage      string
}

type threadWaitCanceller interface {
	CancelThreadWaits(ctx context.Context, threadID, decision, message string) error
}

// EndThread marks a thread as cancelled or completed and records the activity.
// Contract-linked threads auto-complete on terminal state; manual completion is rejected for them.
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
		skipAccessCheck: true,
		allowClosed:     true,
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
	if s.cacheManager != nil {
		if batchCache, ok := s.cacheManager.(interface{ ClearThreadsBatch([]string) }); ok {
			batchCache.ClearThreadsBatch(threadIDs)
		} else {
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
	}
	if s.threadMirror != nil {
		for _, id := range threadIDs {
			if id != "" {
				s.threadMirror.Evict(id)
			}
		}
	}
	if s.liveNotifier != nil {
		_ = s.liveNotifier.NotifyEvictBatch(ctx, threadIDs)
	}
	if s.natsClient != nil && s.natsClient.Conn() != nil {
		conn := s.natsClient.Conn()
		payload := []byte(`{"type":"thread.deleted"}`)
		for _, id := range threadIDs {
			if id != "" {
				_ = conn.Publish(natsrepo.ThreadUpdateSubject(id), payload)
			}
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

	var (
		thread *domain.Thread
		err    error
	)
	type teamScopedThreadGetter interface {
		GetThreadWithPermissionCheck(ctx context.Context, threadID, companyID string) (*domain.Thread, error)
	}
	if permRepo, ok := s.repo.(teamScopedThreadGetter); ok && opts.enforceTeamScope && opts.companyID != "" {
		thread, err = permRepo.GetThreadWithPermissionCheck(ctx, threadID, opts.companyID)
		if err != nil {
			if errors.Is(err, shderrors.ErrThreadNotFound) || errors.Is(err, shderrors.ErrAccessDenied) {
				return shderrors.ErrThreadNotFound
			}
			return ErrFailedToGetThread
		}
	} else {
		thread, err = s.repo.Get(ctx, threadID)
		if err != nil {
			if errors.Is(err, shderrors.ErrThreadNotFound) {
				return shderrors.ErrThreadNotFound
			}
			return ErrFailedToGetThread
		}
		if opts.companyID != "" && thread.CompanyID != opts.companyID {
			return shderrors.ErrThreadNotFound
		}
		if opts.enforceTeamScope {
			scope := postgres.TeamScopeFromContext(ctx)
			if !scope.All && s.dbPool != nil {
				visible, visErr := scope.ThreadVisible(ctx, s.dbPool, threadID)
				if visErr != nil {
					return ErrFailedToGetThread
				}
				if !visible {
					return shderrors.ErrThreadNotFound
				}
			}
		}
	}
	if !opts.skipAccessCheck && s.accessService != nil && actorID != "" {
		allowed, err := s.accessService.CheckThreadAccess(ctx, threadID, actorID, "thread.end", thread)
		if err != nil || !allowed {
			return fmt.Errorf("insufficient permissions: thread.end required")
		}
	}

	// Early exit if the thread is already terminal.
	if !thread.Status.CanEnd() {
		s.logger.Debug("thread already terminal, rejecting EndThread",
			zap.String("thread_id", threadID),
			zap.String("current_status", thread.Status.String()))
		return ErrThreadAlreadyEnded
	}

	// 1. Update thread status (and resolve pending waits/grants when supported) atomically in PostgreSQL.
	waitMsg := opts.waitMessage
	if waitMsg == "" {
		waitMsg = "Thread " + status.String()
		if reason != "" {
			waitMsg += ": " + reason
		}
	}
	type terminalStatusWithWaitsUpdater interface {
		UpdateTerminalStatusAndWaits(ctx context.Context, threadID string, status domain.ThreadStatus, waitMessage string, timestamp time.Time) error
	}
	waitsCancelledInline := false
	if combined, ok := s.repo.(terminalStatusWithWaitsUpdater); ok {
		if err := combined.UpdateTerminalStatusAndWaits(ctx, threadID, status, waitMsg, recordedAt); err != nil {
			return fmt.Errorf("failed to update thread status: %w", err)
		}
		waitsCancelledInline = true
	} else {
		if err := s.repo.UpdateThreadStatus(ctx, threadID, status, recordedAt); err != nil {
			return fmt.Errorf("failed to update thread status: %w", err)
		}
	}

	// 2. Archive thread metadata.
	if !opts.skipArchival && s.natsArchivalPublisher != nil {
		pubCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()

		if err := s.natsArchivalPublisher.PublishThreadMetadata(pubCtx, map[string]interface{}{
			"threadId":    threadID,
			"ownerId":     actorID,
			"companyId":   thread.CompanyID,
			"status":      status.String(),
			"startedAt":   recordedAt.Format(time.RFC3339Nano),
			"completedAt": recordedAt.Format(time.RFC3339Nano),
		}); err != nil {
			return fmt.Errorf("failed to publish thread completion: %w", err)
		}
	}

	// 3. Archive activity log.
	if !opts.skipArchival && s.natsArchivalPublisher != nil {
		pubCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()

		activityType := "thread_cancelled"
		switch status {
		case domain.ThreadStatusCompleted:
			activityType = "thread_completed"
		case domain.ThreadStatusClosed:
			activityType = "thread_closed"
		}

		if err := s.natsArchivalPublisher.PublishActivityLog(pubCtx, map[string]interface{}{
			"threadId":     threadID,
			"type":         activityType,
			"actor":        actorID,
			"actorService": actorService,
			"timestamp":    recordedAt.Format(time.RFC3339Nano),
			"payload":      map[string]interface{}{"reason": reason, "status": status.String()},
		}); err != nil {
			s.logger.Warn("failed to publish end activity", zap.String("threadId", threadID), zap.Error(err))
		}
	}

	// 4. Notify via worker pool.
	if s.notificationService != nil {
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
			ContractName:     thread.ContractName,
			Timestamp:        recordedAt,
			StepStatus:       status.String(),
			Status:           "none",
			Severity:         "info",
			Message:          "Thread " + status.String() + ": " + reason,
			Source:           notificationSource,
			NotificationType: notificationType,
		})
	}
	if s.notificationService != nil && thread.ContractName != "" {
		cancelCtx, cancelTimer := context.WithTimeout(context.Background(), 5*time.Second)
		s.notificationService.CancelThreadAfterRules(cancelCtx, threadID, "thread "+status.String())
		cancelTimer()
	}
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
	if !opts.skipEndRules && s.codeRulebooks != nil && thread.ContractName != "" {
		ended := *thread
		ended.Status = status
		s.runBackground(func() { s.publishThreadEndVerdicts(&ended, actorID, recordedAt) })
	}

	return nil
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

// JoinThreadForIngestion redeems an invitation token for stateless OTLP ingestion,
// granting thread access and recording the caller's team in thread_teams.
func (s *ThreadService) JoinThreadForIngestion(ctx context.Context, threadToken, ownerID, companyID string) (string, error) {
	if s.invitationService != nil {
		claims, err := s.invitationService.ValidateToken(threadToken)
		if err != nil {
			return "", &permanentOTelError{err: ErrInvalidThreadToken}
		}
		if claims.AccessLevel == domain.AccessLevelObserver {
			return "", &permanentOTelError{err: errors.New("observer invitation token cannot be used for telemetry ingestion")}
		}
	}
	resp, err := s.HandleJoinThread(ctx, &domain.JoinThreadCmd{
		Action:      ActionJoinThread,
		ThreadToken: threadToken,
	}, ownerID, companyID)
	if err != nil {
		if errors.Is(err, ErrInvalidThreadToken) ||
			errors.Is(err, shderrors.ErrThreadNotFound) ||
			errors.Is(err, shderrors.ErrAccessDenied) ||
			errors.Is(err, ErrInviteRequired) ||
			strings.Contains(err.Error(), "thread_deleted") ||
			strings.Contains(err.Error(), "owner access level") ||
			strings.Contains(err.Error(), "already assigned") ||
			strings.Contains(err.Error(), "not configured on this Engine") ||
			strings.Contains(err.Error(), "authentication required") {
			return "", &permanentOTelError{err: err}
		}
		return "", err
	}
	if resp == nil || resp.ThreadID == "" {
		return "", errors.New("failed to resolve thread from invitation token")
	}
	return resp.ThreadID, nil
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
		scope := postgres.TeamScopeFromContext(ctx)
		knownTeamID := ""
		if !scope.All && len(scope.TeamIDs) == 1 && scope.TeamIDs[0] != "" {
			knownTeamID = scope.TeamIDs[0]
		} else if cached, ok := ctx.Value(otelResolvedTeamCtxKey{}).(otelResolvedTeam); ok && cached.ownerID == ownerID && cached.teamID != "" {
			knownTeamID = cached.teamID
		} else if tid := sharedauth.CallerTeamID(ctx); tid != "" {
			knownTeamID = tid
		}
		if knownTeamID != "" {
			if tc, ok := s.repo.(cachedThreadTeamChecker); ok {
				if hitInTeam, hit := tc.CheckCachedThreadTeam(threadID, knownTeamID, requireWrite); hit {
					return hitInTeam, true, nil
				}
			}
			var ok bool
			if requireWrite {
				ok, err = teams.ThreadHasWriteTeam(ctx, s.dbPool, threadID, knownTeamID)
			} else {
				ok, err = teams.ThreadHasTeam(ctx, s.dbPool, threadID, knownTeamID)
			}
			if err != nil {
				return false, true, err
			}
			return ok, true, nil
		}
		if ownerID == "" {
			return true, false, nil
		}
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
	var ok bool
	if requireWrite {
		ok, err = teams.ThreadHasWriteTeam(ctx, s.dbPool, threadID, teamID)
	} else {
		ok, err = teams.ThreadHasTeam(ctx, s.dbPool, threadID, teamID)
	}
	if err != nil {
		return false, true, err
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

// ValidateThreadForIngestion verifies an explicit OTLP thread target before a
// trace correlation is persisted.
func (s *ThreadService) ValidateThreadForIngestion(ctx context.Context, threadID, ownerID, companyID string) error {
	thread, err := s.getThread(threadID)
	if err != nil {
		return shderrors.ErrThreadNotFound
	}
	if thread.CompanyID != companyID {
		return shderrors.ErrAccessDenied
	}
	hasAccess, err := s.accessService.CheckThreadAccess(ctx, threadID, ownerID, "thread.write.*", thread)
	if err != nil || !hasAccess {
		return shderrors.ErrAccessDenied
	}
	return nil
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

// SetWorkflowTrigger wires workflow event dispatch onto the thread notification service.
func (s *ThreadService) SetWorkflowTrigger(fn func(ctx context.Context, event domain.WorkflowTriggerEvent)) {
	if s != nil && s.notificationService != nil {
		s.notificationService.SetWorkflowTrigger(fn)
	}
}

// SetWorkflowDispatcher wires durable workflow dispatch (runs committed with
// the step's ruling) onto the thread notification service.
func (s *ThreadService) SetWorkflowDispatcher(d WorkflowDispatcher) {
	if s != nil && s.notificationService != nil {
		s.notificationService.SetWorkflowDispatcher(d)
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

	contractVersion := "0"
	if thread.ContractVersion != nil {
		contractVersion = fmt.Sprintf("%d", *thread.ContractVersion)
	}
	contractID := ""
	if thread.ContractID != nil {
		contractID = *thread.ContractID
	}

	if s.natsArchivalPublisher == nil {
		return
	}

	pubCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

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
		"contractId":      contractID,
		"contractName":    thread.ContractName,
		"contractVersion": contractVersion,
		"status":          string(thread.Status),
		"error":           "",
		"startedAt":       thread.StartedAt.Format(time.RFC3339Nano),
		"tags":            tagsJSON,
	}); err != nil {
		s.logger.Error("failed to publish thread metadata to NATS", zap.Error(err))
	}

	if len(thread.Refs) > 0 {
		s.publishRefsToNATSWithContext(pubCtx, threadID, thread.Refs)
	}

	// 2. Publish Owner Access (subject: access.thread)
	if access != nil {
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

	// 3. Publish Activity Log (subject: activity.log)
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
		"contractId":      contractID,
		"contractName":    thread.ContractName,
		"contractVersion": contractVersion,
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

// parseContractIdentifier parses "name" or "name:version" into its parts.
// Returns version 0 if no valid version suffix is present.
func parseContractIdentifier(identifier string) (name string, version int) {
	if idx := strings.LastIndex(identifier, ":"); idx != -1 {
		if v, err := strconv.Atoi(identifier[idx+1:]); err == nil && v > 0 {
			return identifier[:idx], v
		}
	}
	return identifier, 0
}

// ParseContractIdentifier is an exported wrapper around parseContractIdentifier (primarily for tests).
func ParseContractIdentifier(identifier string) (name string, version int) {
	return parseContractIdentifier(identifier)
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
