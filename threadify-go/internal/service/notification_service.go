package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"threadify-go/shared/rbac"

	"github.com/google/uuid"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/perf"
	natsrepo "github.com/threadify/engine/internal/repository/nats"
	"github.com/threadify/engine/internal/workerpool"
	"github.com/threadify/engine/pkg/rulebook"
	"go.uber.org/zap"
)

// NotificationService orchestrates async validation and notification archival.
// It handles non-blocking validation processing, stores validation results in streams,
// and manages the archival of validation notifications without blocking main execution.
type NotificationService struct {
	waitRepo              domain.WaitRepository
	validationService     *ValidationService
	activityRepo          domain.ActivityRepository
	stepStateRepo         domain.StepStateRepository
	codeRulebooks         *CodeRulebookService // set when code rulebooks check steps
	threadRepo            domain.ThreadRepository
	ledgerHashStore       domain.LedgerHashStore
	cacheManager          domain.CacheManager
	natsPublisher         domain.NotificationPublisher
	natsArchivalPublisher *natsrepo.ArchivalPublisher
	threadAccessService   *ThreadAccessService
	rbacLoader            *rbac.Loader
	validationPool        *workerpool.Pool
	notificationPool      *workerpool.Pool
	timeoutMonitor        domain.TimeoutMonitor
	threadCloser          func(ctx context.Context, threadID string, status domain.ThreadStatus, reason string, recordedAt time.Time) (bool, error)
	jobTrigger            func(ctx context.Context, event domain.JobTriggerEvent)
	jobDispatcher         JobDispatcher
	stepCausation         sync.Map // stepID -> int
	threadValMu           sync.Mutex
	threadValQueues       map[string]*threadValidationQueue
	logger                *zap.Logger
}

type threadValidationQueue struct {
	running  bool
	jobs     []func(context.Context)
	onAborts []func()
}

// submitThreadValidation serializes rulebook evaluations per threadID in FIFO
// arrival order while running distinct threads concurrently on validationPool.
func (s *NotificationService) submitThreadValidation(threadID string, job func(context.Context)) bool {
	if s.validationPool == nil {
		return false
	}
	if threadID == "" {
		return s.validationPool.Submit(job)
	}
	q, enqueued := s.enqueueThreadValidationJob(threadID, job)
	if enqueued {
		return true
	}

	// The receipt is already committed. Wait for queue capacity instead of
	// abandoning a pending validation (and any followers for this thread).
	// SubmitWait also wakes on pool shutdown. The request can disconnect
	// without cancelling work for an accepted step.
	err := s.validationPool.SubmitWait(context.Background(), func(ctx context.Context) {
		s.runThreadValidationQueue(ctx, threadID, q)
	})
	if err != nil {
		s.abortThreadValidationQueue(threadID, q)
	}
	return err == nil
}

func (s *NotificationService) enqueueThreadValidationJob(threadID string, job func(context.Context)) (*threadValidationQueue, bool) {
	s.threadValMu.Lock()
	defer s.threadValMu.Unlock()
	if s.threadValQueues == nil {
		s.threadValQueues = make(map[string]*threadValidationQueue)
	}
	if q, exists := s.threadValQueues[threadID]; exists && q.running {
		q.jobs = append(q.jobs, job)
		return q, true
	}
	q := &threadValidationQueue{running: true, jobs: []func(context.Context){job}}
	s.threadValQueues[threadID] = q
	return q, false
}

func (s *NotificationService) runThreadValidationQueue(ctx context.Context, threadID string, q *threadValidationQueue) {
	for {
		next := s.popThreadValidationJob(threadID, q)
		if next == nil {
			return
		}
		next(ctx)
	}
}

func (s *NotificationService) popThreadValidationJob(threadID string, q *threadValidationQueue) func(context.Context) {
	s.threadValMu.Lock()
	defer s.threadValMu.Unlock()
	if len(q.jobs) == 0 {
		q.running = false
		if s.threadValQueues[threadID] == q {
			delete(s.threadValQueues, threadID)
		}
		return nil
	}
	next := q.jobs[0]
	q.jobs[0] = nil
	q.jobs = q.jobs[1:]
	return next
}

func (s *NotificationService) abortThreadValidationQueue(threadID string, q *threadValidationQueue) {
	s.threadValMu.Lock()
	q.running = false
	aborts := q.onAborts
	q.onAborts = nil
	if s.threadValQueues[threadID] == q {
		delete(s.threadValQueues, threadID)
	}
	s.threadValMu.Unlock()
	for _, fn := range aborts {
		fn()
	}
}

// DrainThreadValidations waits for all step validations already queued for
// threadID to finish committing before a terminal transition (such as EndThread)
// marks the thread completed or cancelled. Returns immediately when idle.
func (s *NotificationService) DrainThreadValidations(ctx context.Context, threadID string) error {
	if s == nil || threadID == "" {
		return nil
	}
	s.threadValMu.Lock()
	q, exists := s.threadValQueues[threadID]
	if !exists || !q.running {
		s.threadValMu.Unlock()
		return nil
	}
	done := make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(done) }) }
	q.jobs = append(q.jobs, func(context.Context) { finish() })
	q.onAborts = append(q.onAborts, finish)
	s.threadValMu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// SetLedgerHashStore overrides the LedgerHashStore used to chain and PQ-seal
// archived validation_result violation events.
func (s *NotificationService) SetLedgerHashStore(store domain.LedgerHashStore) {
	s.ledgerHashStore = store
}

// SetThreadCloser registers the callback used by rulebook actions (e.g. ctx.closeThread)
// to atomically close and seal an active thread.
func (s *NotificationService) SetThreadCloser(fn func(ctx context.Context, threadID string, status domain.ThreadStatus, reason string, recordedAt time.Time) (bool, error)) {
	s.threadCloser = fn
}

// SetJobTrigger registers the callback used to dispatch hosted jobs
// invoked by rulebooks via ctx.triggerStep(...).
func (s *NotificationService) SetJobTrigger(fn func(ctx context.Context, event domain.JobTriggerEvent)) {
	s.jobTrigger = fn
}

// JobDispatcher turns rule triggers into durable job runs. On the
// step path, prepared runs are written in the same transaction as the ruling
// and started after it commits.
type JobDispatcher interface {
	PrepareRuns(ctx context.Context, events []domain.JobTriggerEvent) []domain.JobRun
	KickRuns(runs []domain.JobRun)
	ThreadCausationDepth(ctx context.Context, threadID string) int
}

// SetJobDispatcher registers the durable job dispatcher.
func (s *NotificationService) SetJobDispatcher(d JobDispatcher) {
	s.jobDispatcher = d
}

// threadCausationDepth is the causation depth for thread-level events (thread
// end): one more than the deepest job run that wrote to the thread.
func (s *NotificationService) threadCausationDepth(ctx context.Context, threadID string) int {
	if s == nil || s.jobDispatcher == nil {
		return 0
	}
	return s.jobDispatcher.ThreadCausationDepth(ctx, threadID)
}

// RecordStepCausation records the causation depth for a job-recorded step.
func (s *NotificationService) RecordStepCausation(stepID string, depth int) {
	if s == nil {
		return
	}
	if stepID != "" && depth > 0 {
		s.stepCausation.Store(stepID, depth)
	}
}

// ShouldReceiveNotification exports shouldReceiveNotification for use in tests and other packages.
func (s *NotificationService) ShouldReceiveNotification(
	userPerms, requiredPerms []string,
	userID, stepOwnerID string,
) bool {
	return s.shouldReceiveNotification(userPerms, requiredPerms, userID, stepOwnerID)
}

// ScheduleThreadMaxDurationTimeout exports scheduleThreadMaxDurationTimeout for tests.
func (s *NotificationService) ScheduleThreadMaxDurationTimeout(ctx context.Context, threadID string, graph *domain.RulebookGraph, thread *domain.Thread, now time.Time) {
	s.scheduleThreadMaxDurationTimeout(ctx, threadID, graph, thread, now)
}

// CancelThreadMaxDurationTimeout exports cancelThreadMaxDurationTimeout for tests.
func (s *NotificationService) CancelThreadMaxDurationTimeout(ctx context.Context, threadID string) {
	s.cancelThreadMaxDurationTimeout(ctx, threadID)
}

// HandleNoRulebookStep exports handleNoRulebookStep for tests.
func (s *NotificationService) HandleNoRulebookStep(ctx context.Context, threadID, stepID, stepName, ownerID string, req *domain.RecordEventCmd, thread *domain.Thread) {
	s.handleNoRulebookStep(ctx, threadID, stepID, stepName, ownerID, req, thread)
}

// GetRequiredPermissionsForNotification exports getRequiredPermissionsForNotification.
func GetRequiredPermissionsForNotification(status, stepStatus, severity, violationType string) []string {
	return getRequiredPermissionsForNotification(status, stepStatus, severity, violationType)
}

// NewNotificationService creates a new notification service.
func NewNotificationService(
	validationService *ValidationService,
	activityRepo domain.ActivityRepository,
	stepStateRepo domain.StepStateRepository,
	threadRepo domain.ThreadRepository,
	cacheManager domain.CacheManager,
	natsPublisher domain.NotificationPublisher,
	natsArchivalPublisher *natsrepo.ArchivalPublisher,
	threadAccessService *ThreadAccessService,
	rbacLoader *rbac.Loader,
	validationPool *workerpool.Pool,
	notificationPool *workerpool.Pool,
	timeoutMonitor domain.TimeoutMonitor,
	logger *zap.Logger,
) *NotificationService {
	ledgerHashStore, _ := threadRepo.(domain.LedgerHashStore)
	return &NotificationService{
		validationService:     validationService,
		activityRepo:          activityRepo,
		stepStateRepo:         stepStateRepo,
		threadRepo:            threadRepo,
		ledgerHashStore:       ledgerHashStore,
		cacheManager:          cacheManager,
		natsPublisher:         natsPublisher,
		natsArchivalPublisher: natsArchivalPublisher,
		threadAccessService:   threadAccessService,
		rbacLoader:            rbacLoader,
		validationPool:        validationPool,
		notificationPool:      notificationPool,
		timeoutMonitor:        timeoutMonitor,
		logger:                logger,
	}
}

// PerformAsyncValidation runs all non-blocking validations via worker pool.
func (s *NotificationService) PerformAsyncValidation(
	threadID string,
	stepID string,
	stepName string,
	ownerID string,
	req *domain.RecordEventCmd,
	thread *domain.Thread,
	graph *domain.RulebookGraph,
	stepNode domain.GraphNode,
) {
	submitted := s.validationPool.Submit(func(ctx context.Context) {
		s.executeAsyncValidation(ctx, threadID, stepID, stepName, ownerID, req, thread, graph, stepNode)
	})

	if !submitted {
		s.finishWait(context.Background(), req, stepID, "unavailable", "Validation queue is full; event has not been validated", nil, false)
		s.logger.Warn("job dropped due to backpressure",
			zap.String("thread_id", threadID),
			zap.String("step", stepName),
		)
	}
}

func (s *NotificationService) executeAsyncValidation(
	ctx context.Context,
	threadID, stepID, stepName, ownerID string,
	req *domain.RecordEventCmd,
	thread *domain.Thread,
	graph *domain.RulebookGraph,
	stepNode domain.GraphNode,
) {
	s.logger.Info("starting validation",
		zap.String("thread", threadID),
		zap.String("step_uuid", stepID),
		zap.String("step_name", stepName),
	)

	// Cancel any pending timeouts waiting for this step to start
	if s.timeoutMonitor != nil && graph != nil {
		s.cancelPendingTimeoutsForStep(ctx, threadID, stepName, graph)
	}

	if graph == nil {
		s.handleNoRulebookStep(ctx, threadID, stepID, stepName, ownerID, req, thread)
		return
	}

	notifications := s.performNonBlockingValidations(ctx, thread, req, stepNode, graph, stepID, ownerID)

	s.logger.Debug("generated notifications",
		zap.Int("count", len(notifications)),
		zap.String("thread_id", threadID),
	)

	idempKey := req.IdempotencyKey
	if idempKey == "" {
		idempKey = stepID
		s.logger.Debug("no idempotency key provided, using stepID", zap.String("step_id", stepID))
	}

	if !s.processValidationNotifications(ctx, threadID, stepID, stepName, ownerID, idempKey, notifications, graph, thread, req.Status, req) {
		return
	}

	// Schedule transition timeouts AFTER validations complete (inside worker pool)
	// This ensures scheduling happens in the same async context as cancellation
	if req.Status == StepStatusSuccess && s.timeoutMonitor != nil && !notifSvcHasCriticalNotification(notifications) {
		s.scheduleTransitionTimeouts(ctx, threadID, stepName, req, graph, thread)
	}

	s.logger.Debug("completed validation", zap.String("thread_id", threadID))
}

func notifSvcHasCriticalNotification(notifications []domain.ValidationNotification) bool {
	for _, notif := range notifications {
		if notif.Severity == "critical" {
			return true
		}
	}
	return false
}

// handleNoRulebookStep handles steps on threads with no rulebook: emits an execution
// notification and archives step state, then returns without validation.
func (s *NotificationService) handleNoRulebookStep(
	ctx context.Context,
	threadID, stepID, stepName, ownerID string,
	req *domain.RecordEventCmd,
	thread *domain.Thread,
) {
	// Only complete a wait barrier when the thread had a rulebook or an explicit invocationId.
	if (thread != nil && thread.RulebookName != "") || (req != nil && req.InvocationID != "") {
		s.finishWait(ctx, req, stepID, "unvalidated", "Thread has no rulebook", nil, true)
	}
	rulebookName := ""
	if thread != nil {
		rulebookName = thread.RulebookName
	}

	idempKey := req.IdempotencyKey
	if idempKey == "" {
		idempKey = stepID
	}

	eventTimestamp := recordEventTimestamp(req)
	executionNotif := domain.ValidationNotification{
		NotificationID: uuid.New().String(),
		ThreadID:       threadID,
		StepID:         stepID,
		StepName:       stepName,
		OwnerID:        ownerID,
		RulebookName:   rulebookName,
		StepStatus:     req.Status,
		Status:         ValidationStatusNone,
		Severity:       string(domain.SeverityInfo),
		Message:        notifSvcNoRulebookMessage(stepName, req.Status),
		Details: map[string]interface{}{
			"context":        req.Context,
			"idempotencyKey": idempKey,
		},
		Timestamp: eventTimestamp,
	}

	if s.natsPublisher != nil {
		s.submitNotificationJob(executionNotif)
	}

	// The live step was committed with the ledger before this job was queued.
	if err := s.activityRepo.ArchiveStepState(ctx, buildStepStateSnapshot(
		stepID, threadID, stepName, idempKey, req.Status, ownerID, req, 0, "", "", eventTimestamp,
	)); err != nil {
		s.logger.Error("failed to archive step state (no rulebook)", zap.Error(err))
	}

	s.logger.Debug("completed validation (no rulebook)", zap.String("thread_id", threadID))
}

func notifSvcNoRulebookMessage(stepName, status string) string {
	switch status {
	case StepStatusSuccess:
		return fmt.Sprintf("Step %q completed successfully (no rulebook)", stepName)
	case StepStatusFailed:
		return fmt.Sprintf("Step %q failed (no rulebook)", stepName)
	case StepStatusError:
		return fmt.Sprintf("Step %q encountered an error (no rulebook)", stepName)
	default:
		return fmt.Sprintf("Step %q recorded with status %q (no rulebook)", stepName, status)
	}
}

// performNonBlockingValidations executes all validation checks and returns notifications.
func (s *NotificationService) performNonBlockingValidations(
	ctx context.Context,
	thread *domain.Thread,
	req *domain.RecordEventCmd,
	stepNode domain.GraphNode,
	graph *domain.RulebookGraph,
	stepID string,
	ownerID string,
) []domain.ValidationNotification {
	notifications := make([]domain.ValidationNotification, 0, 5)
	now := recordEventTimestamp(req)

	// 1. Step Timeout Exceeded (Critical)
	if violation := s.validationService.CheckStepTimeout(stepNode, req.StartedAt, req.FinishedAt); violation != nil {
		details := ensureDetails(violation.Details)
		details["duration"] = violation.Duration
		details["limit"] = violation.Limit
		notifications = append(notifications, domain.ValidationNotification{
			NotificationID: uuid.New().String(),
			ThreadID:       req.ThreadID,
			StepID:         stepID,
			StepName:       req.StepName,
			OwnerID:        ownerID,
			RulebookName:   thread.RulebookName,
			StepStatus:     req.Status,
			Status:         ValidationStatusViolated,
			ViolationType:  string(domain.ViolationStepTimeoutExceeded),
			Severity:       string(domain.SeverityCritical),
			Message:        violation.Message,
			Details:        details,
			Timestamp:      now,
		})
	}

	// 2. Max Duration Exceeded (Critical)
	if violation := s.validationService.CheckMaxDuration(thread, graph, now); violation != nil {
		details := ensureDetails(violation.Details)
		details["duration"] = violation.Duration
		details["limit"] = violation.Limit
		notifications = append(notifications, domain.ValidationNotification{
			NotificationID: uuid.New().String(),
			ThreadID:       req.ThreadID,
			StepID:         stepID,
			StepName:       req.StepName,
			OwnerID:        ownerID,
			RulebookName:   thread.RulebookName,
			StepStatus:     req.Status,
			Status:         ValidationStatusViolated,
			ViolationType:  string(domain.ViolationMaxDurationExceeded),
			Severity:       string(domain.SeverityCritical),
			Message:        violation.Message,
			Details:        details,
			Timestamp:      now,
		})
	}

	// 3. Multiple Terminal States — handled atomically by live step-state transaction.
	// 4. Retry Limit Exceeded   — handled atomically by live step-state transaction.
	// 5. Invalid Transition     — handled atomically by live step-state transaction.

	return notifications
}

// processValidationNotifications stores notifications and updates step state atomically in PostgreSQL.
func (s *NotificationService) processValidationNotifications(
	ctx context.Context,
	threadID, stepID, stepName, ownerID, idempotencyKey string,
	notifications []domain.ValidationNotification,
	graph *domain.RulebookGraph,
	thread *domain.Thread,
	originalStatus string,
	req *domain.RecordEventCmd,
) bool {
	s.logger.Debug("processing Go violations",
		zap.Int("count", len(notifications)),
		zap.String("thread_id", threadID),
		zap.String("step", stepName),
	)

	existingViolations, hasCriticalViolation := s.collectCriticalViolations(notifications)
	isTerminal := slices.Contains(graph.Graph.TerminalSteps, stepName)
	eventTimestamp := recordEventTimestamp(req)

	params, result, ok := s.validateAndPersistStepState(ctx, threadID, stepID, stepName, ownerID, idempotencyKey, originalStatus, isTerminal, existingViolations, graph, req, eventTimestamp)
	if !ok {
		return false
	}

	allViolations := notifSvcMergeViolations(notifications, result.Violations)
	status := result.Status
	if status == "" {
		status = ValidationStatusPassed
	}
	hasCriticalViolation = hasCriticalViolation || result.HasCriticalViolation

	finalStatus, finalMessage, violationType, severity, finalDetails := notifSvcSummarizeOutcome(stepName, allViolations)
	s.finishWait(ctx, req, stepID, finalStatus, fmt.Sprintf("Rulebook validation %s (reported execution: %s)", finalStatus, originalStatus), result.Violations, true)
	finalDetails["idempotencyKey"] = idempotencyKey

	executionNotif, validationNotif := notifSvcBuildDualNotifications(threadID, stepID, stepName, ownerID, idempotencyKey, originalStatus, thread.RulebookName, finalStatus, violationType, severity, finalMessage, finalDetails, req.Context, eventTimestamp)
	s.archiveDualNotifications(ctx, executionNotif, validationNotif)

	// Intentional detached context: this goroutine outlives the request lifecycle.
	if s.natsPublisher != nil {
		go s.publishDualNotifications(context.Background(), executionNotif, validationNotif)
	}

	// NOTE: Timeout scheduling moved to PerformAsyncValidation worker pool
	// to prevent race conditions with cancellation logic

	if isTerminal && result.Status == StepStatusSuccess && !result.HasCriticalViolation {
		s.completeTerminalStepThread(ctx, threadID, stepID, stepName, ownerID, originalStatus, thread, eventTimestamp)
	}

	s.archiveStepValidationOutputs(ctx, threadID, stepID, stepName, ownerID, idempotencyKey, req, params, result, notifications, status, hasCriticalViolation, eventTimestamp)
	s.cacheManager.ClearThreadCache(threadID)

	return !hasCriticalViolation
}

func (s *NotificationService) collectCriticalViolations(notifications []domain.ValidationNotification) ([]domain.Violation, bool) {
	hasCriticalViolation := false
	var existingViolations []domain.Violation
	for _, notif := range notifications {
		if notif.Severity == string(domain.SeverityCritical) {
			s.logger.Info("found critical violation",
				zap.String("type", notif.ViolationType),
				zap.String("message", notif.Message),
			)
			hasCriticalViolation = true
			existingViolations = append(existingViolations, domain.Violation{
				Type:     notif.ViolationType,
				Severity: notif.Severity,
				Message:  notif.Message,
				Details:  notif.Details,
			})
		}
	}
	return existingViolations, hasCriticalViolation
}

func (s *NotificationService) validateAndPersistStepState(
	ctx context.Context,
	threadID, stepID, stepName, ownerID, idempotencyKey, originalStatus string,
	isTerminal bool,
	existingViolations []domain.Violation,
	graph *domain.RulebookGraph,
	req *domain.RecordEventCmd,
	eventTimestamp time.Time,
) (domain.ValidateStepParams, *domain.StepStateResult, bool) {
	params := buildValidateStepParams(threadID, stepID, stepName, idempotencyKey, originalStatus, ownerID, isTerminal, existingViolations, graph, eventTimestamp)
	rawContext, err := json.Marshal(req.Context)
	if err != nil {
		s.logger.Error("failed to encode reference context", zap.Error(err))
		return params, nil, false
	}
	params.RawContext = string(rawContext)
	params.InvocationID = req.InvocationID

	txStart := perf.Now()
	result, err := s.stepStateRepo.ValidateAndUpdateStepState(ctx, params)
	txDuration := perf.Since(txStart)

	stepEventID := threadID + ":" + stepName + ":" + idempotencyKey
	perf.LogStructured("Validation STEP_STATE_TX",
		zap.String("step_event_id", stepEventID),
		zap.Duration("duration", txDuration),
		zap.Bool("success", err == nil),
	)

	if err != nil {
		s.finishWait(ctx, req, stepID, "unavailable", "Validation storage unavailable", nil, false)
		s.logger.Error("error validating and updating step state", zap.Error(err))
		return params, nil, false
	}
	if msg, rejected := notifSvcFindTerminalRejection(result.Violations); rejected {
		// Rejection must not be archived as a new step state or schedule work
		// on a thread that completed while this validation was queued.
		s.finishWait(ctx, req, stepID, "violated", msg, result.Violations, true)
		return params, nil, false
	}

	s.logger.Debug("step state updated",
		zap.String("status", result.Status),
		zap.Int("violations", len(result.Violations)),
		zap.Int("retry_count", result.RetryCount),
	)
	return params, result, true
}

func notifSvcFindTerminalRejection(violations []domain.Violation) (string, bool) {
	for _, violation := range violations {
		if violation.Type == "thread_already_terminal" {
			return violation.Message, true
		}
	}
	return "", false
}

func notifSvcMergeViolations(notifications []domain.ValidationNotification, storeViolations []domain.Violation) []map[string]interface{} {
	allViolations := make([]map[string]interface{}, 0, len(notifications)+len(storeViolations))
	for _, notif := range notifications {
		allViolations = append(allViolations, map[string]interface{}{
			"type": notif.ViolationType, "severity": notif.Severity,
			"message": notif.Message, "details": notif.Details,
		})
	}
	for _, v := range storeViolations {
		allViolations = append(allViolations, map[string]interface{}{
			"type": v.Type, "severity": v.Severity,
			"message": v.Message, "details": v.Details,
		})
	}
	return allViolations
}

func notifSvcSummarizeOutcome(stepName string, allViolations []map[string]interface{}) (finalStatus, finalMessage, violationType, severity string, finalDetails map[string]interface{}) {
	finalDetails = make(map[string]interface{})
	if len(allViolations) == 0 {
		return ValidationStatusPassed, fmt.Sprintf("Step %q completed successfully", stepName), "", "", finalDetails
	}
	finalStatus = ValidationStatusViolated
	severity = highestViolationSeverity(allViolations)
	if len(allViolations) == 1 {
		v := allViolations[0]
		violationType = v["type"].(string)
		severity = v["severity"].(string)
		finalMessage = v["message"].(string)
		if details, ok := v["details"].(map[string]interface{}); ok {
			for k, val := range details {
				finalDetails[k] = val
			}
		}
		return finalStatus, finalMessage, violationType, severity, finalDetails
	}
	finalMessage = fmt.Sprintf("Step %q completed with %s violations", stepName, strconv.Itoa(len(allViolations)))
	finalDetails["violations"] = allViolations
	return finalStatus, finalMessage, violationType, severity, finalDetails
}

func notifSvcBuildDualNotifications(
	threadID, stepID, stepName, ownerID, idempotencyKey, originalStatus, rulebookName string,
	finalStatus, violationType, severity, finalMessage string,
	finalDetails map[string]interface{},
	reqContext map[string]string,
	eventTimestamp time.Time,
) (domain.ValidationNotification, domain.ValidationNotification) {
	executionNotif := domain.ValidationNotification{
		NotificationID: uuid.New().String(),
		ThreadID:       threadID,
		StepID:         stepID,
		StepName:       stepName,
		OwnerID:        ownerID,
		RulebookName:   rulebookName,
		StepStatus:     originalStatus,
		Status:         ValidationStatusNone,
		Severity:       string(domain.SeverityInfo),
		Message:        fmt.Sprintf("Step %q execution %s", stepName, originalStatus),
		Details: map[string]interface{}{
			"context":        reqContext,
			"idempotencyKey": idempotencyKey,
		},
		Timestamp: eventTimestamp,
	}

	validationNotif := domain.ValidationNotification{
		NotificationID: uuid.New().String(),
		ThreadID:       threadID,
		StepID:         stepID,
		StepName:       stepName,
		OwnerID:        ownerID,
		RulebookName:   rulebookName,
		StepStatus:     originalStatus,
		Status:         finalStatus,
		ViolationType:  violationType,
		Severity:       severity,
		Message:        finalMessage,
		Details:        finalDetails,
		Timestamp:      eventTimestamp,
	}
	return executionNotif, validationNotif
}

func (s *NotificationService) archiveDualNotifications(ctx context.Context, executionNotif, validationNotif domain.ValidationNotification) {
	if s.natsArchivalPublisher == nil {
		return
	}
	if executionNotif.Severity == "warning" {
		if err := s.archiveNotification(ctx, executionNotif); err != nil {
			s.logger.Error("failed to archive execution warning", zap.Error(err))
		}
	}
	if validationNotif.Status == ValidationStatusViolated || validationNotif.Severity == "warning" {
		if err := s.archiveNotification(ctx, validationNotif); err != nil {
			s.logger.Error("failed to archive validation result", zap.Error(err))
		}
	}
}

func (s *NotificationService) completeTerminalStepThread(
	ctx context.Context,
	threadID, stepID, stepName, ownerID, originalStatus string,
	thread *domain.Thread,
	eventTimestamp time.Time,
) {
	s.logger.Info("thread marked as COMPLETED", zap.String("thread_id", threadID))

	// Cancel thread max duration timeout
	s.cancelThreadMaxDurationTimeout(ctx, threadID)

	// Update thread status to "completed" synchronously.
	// This is critical: it must happen before any SDK session disconnect can call EndThread.
	if s.threadRepo != nil {
		if err := s.threadRepo.UpdateThreadStatus(ctx, threadID, domain.ThreadStatusCompleted, eventTimestamp); err != nil {
			s.logger.Error("failed to update thread status",
				zap.String("thread_id", threadID), zap.Error(err))
		} else {
			s.logger.Info("thread status updated to completed",
				zap.String("thread_id", threadID))
		}
	}

	if s.natsPublisher != nil {
		completionNotif := domain.ValidationNotification{
			NotificationID: uuid.New().String(),
			ThreadID:       threadID,
			StepID:         stepID,
			StepName:       stepName,
			OwnerID:        ownerID,
			RulebookName:   thread.RulebookName,
			StepStatus:     originalStatus,
			Status:         ValidationStatusPassed,
			Severity:       "",
			Message:        fmt.Sprintf("Thread completed successfully at terminal step %q", stepName),
			Timestamp:      eventTimestamp,
		}
		go s.publishToAuthorizedMembers(ctx, completionNotif)
	}

	completedAt := eventTimestamp
	thread.CompletedAt = &completedAt

	if err := s.activityRepo.ArchiveThreadMetadata(ctx, &domain.Thread{
		ID:              threadID,
		OwnerID:         thread.OwnerID,
		CompanyID:       thread.CompanyID,
		RulebookID:      thread.RulebookID,
		RulebookName:    thread.RulebookName,
		RulebookVersion: thread.RulebookVersion,
		LastHash:        thread.LastHash,
		StartedAt:       thread.StartedAt,
		CompletedAt:     thread.CompletedAt,
	}, domain.ThreadStatusCompleted); err != nil {
		s.logger.Error("failed to archive thread metadata", zap.Error(err))
	}
}

func (s *NotificationService) archiveStepValidationOutputs(
	ctx context.Context,
	threadID, stepID, stepName, ownerID, idempotencyKey string,
	req *domain.RecordEventCmd,
	params domain.ValidateStepParams,
	result *domain.StepStateResult,
	notifications []domain.ValidationNotification,
	status string,
	hasCriticalViolation bool,
	eventTimestamp time.Time,
) {
	if err := s.activityRepo.ArchiveValidationResults(ctx, threadID, stepID, stepName, idempotencyKey, notifications, status, hasCriticalViolation); err != nil {
		s.logger.Error("failed to archive validation results", zap.Error(err))
	} else {
		s.logger.Debug("validation results archived", zap.String("step", stepName))
	}

	now := eventTimestamp.Format(time.RFC3339Nano)
	firstSeenAt := result.FirstSeenAt
	if firstSeenAt == "" {
		firstSeenAt = now
	}

	previousStepName := extractStepName(result.PreviousStep)
	convertedCtx := convertContext(req.Context)
	contextJSON := marshalContext(convertedCtx)

	snapshot := buildStepStateSnapshot(stepID, threadID, stepName, idempotencyKey, result.Status, ownerID, req, result.RetryCount, firstSeenAt, previousStepName, eventTimestamp)
	if result.Status == StepStatusSuccess && !result.HasCriticalViolation {
		snapshot.SuccessOrder = result.SuccessOrder
		snapshot.SuccessContext = params.RawContext
	}
	if err := s.activityRepo.ArchiveStepState(ctx, snapshot); err != nil {
		s.logger.Error("failed to archive step state", zap.Error(err))
	} else {
		s.logger.Debug("step state archived", zap.String("step", stepName))
	}
	_ = contextJSON // used inside buildStepStateSnapshot via req
}

// getRequiredPermissionsForNotification returns the permission strings needed to receive
// a notification of a given type/status/severity.
func getRequiredPermissionsForNotification(status, stepStatus, severity, violationType string) []string {
	if status == "none" {
		switch stepStatus {
		case "cancelled", "completed":
			return []string{fmt.Sprintf("notification.thread.%s.*", stepStatus)}
		case "failed", "error":
			return []string{"notification.step.failed.*", "notification.step.failed.own"}
		case "success":
			return []string{"notification.step.success.*", "notification.step.success.own"}
		default:
			return nil
		}
	}

	switch status {
	case "violated":
		base := []string{"notification.rule.violated.*", "notification.rule.violated.own"}
		switch violationType {
		case "step_timeout_exceeded":
			return append(base, "notification.rule.violated.timeout.*", "notification.rule.violated.timeout.own")
		case "retry_limit_exceeded":
			return append(base, "notification.rule.violated.retry_limit.*", "notification.rule.violated.retry_limit.own")
		}
		if severity == "critical" {
			return append(base, "notification.rule.violated.critical")
		}
		return base

	case "passed":
		return []string{"notification.rule.passed.*", "notification.rule.passed.own"}

	default:
		return nil
	}
}

// submitNotificationJob submits a notification publishing job to the notification worker pool.
func (s *NotificationService) submitNotificationJob(notification domain.ValidationNotification) {
	if s.notificationPool == nil || s.natsPublisher == nil {
		return
	}
	s.notificationPool.Submit(func(ctx context.Context) {
		s.publishToAuthorizedMembers(ctx, notification)
	})
}

// publishToAuthorizedMembers publishes a notification to all thread members with appropriate permissions.
func (s *NotificationService) publishToAuthorizedMembers(ctx context.Context, notification domain.ValidationNotification) {
	notifSvcNormalizeSourceAndType(&notification)

	requiredPerms := getRequiredPermissionsForNotification(
		notification.Status, notification.StepStatus, notification.Severity, notification.ViolationType,
	)
	if len(requiredPerms) == 0 {
		s.logger.Debug("no permissions required for notification type")
		return
	}

	users, err := s.threadAccessService.GetUsersByPermissions(ctx, notification.ThreadID, requiredPerms)
	if err != nil {
		s.logger.Error("failed to get authorized users", zap.Error(err))
		return
	}
	if len(users) == 0 {
		s.logger.Debug("no users found with required permissions")
		return
	}

	publishedCount := 0
	for _, user := range users {
		if !s.shouldReceiveNotification(user.Permissions, requiredPerms, user.UserID, notification.OwnerID) {
			continue
		}
		userNotif := notification
		userNotif.OwnerID = user.UserID
		if err := s.natsPublisher.PublishNotification(ctx, userNotif); err != nil {
			s.logger.Error("failed to publish to user", zap.String("user_id", user.UserID), zap.Error(err))
			continue
		}
		publishedCount++
	}

	s.logger.Debug("published to users",
		zap.Int("published_count", publishedCount),
		zap.Int("total_users", len(users)),
		zap.Strings("perms", requiredPerms),
	)
}

func notifSvcNormalizeSourceAndType(notification *domain.ValidationNotification) {
	if notification.Source == "" {
		if notification.Status == ValidationStatusNone {
			notification.Source = domain.NotificationSourceStep
		} else {
			notification.Source = domain.NotificationSourceRule
		}
	}
	if notification.NotificationType != "" {
		return
	}
	if notification.Status == ValidationStatusNone {
		notification.NotificationType = notifSvcStepNotificationType(notification.StepStatus)
	} else {
		notification.NotificationType = notifSvcRuleNotificationType(notification.Status)
	}
}

func notifSvcStepNotificationType(stepStatus string) domain.NotificationType {
	switch stepStatus {
	case "started":
		return domain.NotificationTypeStepStarted
	case "success":
		return domain.NotificationTypeStepSuccess
	case "failed":
		return domain.NotificationTypeStepFailed
	case "error":
		return domain.NotificationTypeStepError
	case "cancelled":
		return domain.NotificationTypeStepCancelled
	case "skipped":
		return domain.NotificationTypeStepSkipped
	default:
		return domain.NotificationType(fmt.Sprintf("step.%s", stepStatus))
	}
}

func notifSvcRuleNotificationType(status string) domain.NotificationType {
	switch status {
	case "passed":
		return domain.NotificationTypeRulePassed
	case "violated":
		return domain.NotificationTypeRuleViolated
	default:
		return domain.NotificationType(fmt.Sprintf("rule.%s", status))
	}
}

// recipientsFor returns the members who should receive notification, using the same
// permission rules as publishToAuthorizedMembers. It only reads thread_access.
func (s *NotificationService) recipientsFor(ctx context.Context, notification domain.ValidationNotification) []string {
	if s.threadAccessService == nil {
		return nil
	}
	requiredPerms := getRequiredPermissionsForNotification(
		notification.Status, notification.StepStatus, notification.Severity, notification.ViolationType,
	)
	if len(requiredPerms) == 0 {
		return nil
	}
	users, err := s.threadAccessService.GetUsersByPermissions(ctx, notification.ThreadID, requiredPerms)
	if err != nil {
		s.logger.Error("failed to get authorized users", zap.String("thread_id", notification.ThreadID), zap.Error(err))
		return nil
	}
	recipients := make([]string, 0, len(users))
	for _, user := range users {
		if s.shouldReceiveNotification(user.Permissions, requiredPerms, user.UserID, notification.OwnerID) {
			recipients = append(recipients, user.UserID)
		}
	}
	return recipients
}

// recipientsForBatch resolves recipients for identical-shape notifications across multiple threads in one SQL query.
func (s *NotificationService) recipientsForBatch(ctx context.Context, threadIDs []string, template domain.ValidationNotification) map[string][]string {
	out := make(map[string][]string, len(threadIDs))
	if s.threadAccessService == nil || len(threadIDs) == 0 {
		return out
	}
	requiredPerms := getRequiredPermissionsForNotification(
		template.Status, template.StepStatus, template.Severity, template.ViolationType,
	)
	if len(requiredPerms) == 0 {
		return out
	}
	usersByThread, err := s.threadAccessService.GetUsersByPermissionsBatch(ctx, threadIDs, requiredPerms)
	if err != nil {
		s.logger.Error("failed to batch get authorized users", zap.Error(err))
		return out
	}
	for tid, users := range usersByThread {
		recipients := make([]string, 0, len(users))
		for _, user := range users {
			if s.shouldReceiveNotification(user.Permissions, requiredPerms, user.UserID, template.OwnerID) {
				recipients = append(recipients, user.UserID)
			}
		}
		out[tid] = recipients
	}
	return out
}

// publishToRecipients sends notification to members resolved earlier with recipientsFor.
func (s *NotificationService) publishToRecipients(ctx context.Context, notification domain.ValidationNotification, recipients []string) {
	if s.natsPublisher == nil {
		return
	}
	for _, userID := range recipients {
		n := notification
		n.OwnerID = userID
		if err := s.natsPublisher.PublishNotification(ctx, n); err != nil {
			s.logger.Error("failed to publish to user", zap.String("user_id", userID), zap.Error(err))
		}
	}
}

// publishDualNotifications sends both execution and validation notifications in a single member query.
func (s *NotificationService) publishDualNotifications(
	ctx context.Context,
	executionNotif, validationNotif domain.ValidationNotification,
) {
	executionNotif.Source = domain.NotificationSourceStep
	executionNotif.NotificationType = domain.NotificationType(fmt.Sprintf("step.%s", executionNotif.StepStatus))
	validationNotif.Source = domain.NotificationSourceRule
	validationNotif.NotificationType = domain.NotificationType(fmt.Sprintf("rule.%s", validationNotif.Status))

	executionPerms := getRequiredPermissionsForNotification(
		executionNotif.Status, executionNotif.StepStatus, executionNotif.Severity, executionNotif.ViolationType,
	)
	validationPerms := getRequiredPermissionsForNotification(
		validationNotif.Status, validationNotif.StepStatus, validationNotif.Severity, validationNotif.ViolationType,
	)

	if len(executionPerms) == 0 && len(validationPerms) == 0 {
		s.logger.Debug("no permissions required for either notification")
		return
	}

	// Build combined perm list without mutating executionPerms.
	allPerms := make([]string, 0, len(executionPerms)+len(validationPerms))
	allPerms = append(allPerms, executionPerms...)
	allPerms = append(allPerms, validationPerms...)

	users, err := s.threadAccessService.GetUsersByPermissions(ctx, executionNotif.ThreadID, allPerms)
	if err != nil {
		s.logger.Error("failed to get authorized users", zap.Error(err))
		return
	}
	if len(users) == 0 {
		s.logger.Debug("no users found with required permissions")
		return
	}

	executionCount, validationCount := 0, 0
	for _, user := range users {
		if s.tryPublishUserNotification(ctx, user, executionPerms, executionNotif, "failed to publish execution notif") {
			executionCount++
		}
		if s.tryPublishUserNotification(ctx, user, validationPerms, validationNotif, "failed to publish validation notif") {
			validationCount++
		}
	}

	s.logger.Debug("published dual notifications",
		zap.Int("execution_count", executionCount),
		zap.Int("validation_count", validationCount),
		zap.Int("total_users", len(users)),
	)
}

func (s *NotificationService) tryPublishUserNotification(
	ctx context.Context,
	user domain.UserPermissionInfo,
	requiredPerms []string,
	notif domain.ValidationNotification,
	errMsg string,
) bool {
	if len(requiredPerms) == 0 || !s.shouldReceiveNotification(user.Permissions, requiredPerms, user.UserID, notif.OwnerID) {
		return false
	}
	n := notif
	n.OwnerID = user.UserID
	if err := s.natsPublisher.PublishNotification(ctx, n); err != nil {
		s.logger.Error(errMsg, zap.String("user_id", user.UserID), zap.Error(err))
		return false
	}
	return true
}

// shouldReceiveNotification reports whether a user should receive a notification
// based on their permissions, handling wildcard and .own permission logic.
func (s *NotificationService) shouldReceiveNotification(
	userPerms, requiredPerms []string,
	userID, stepOwnerID string,
) bool {
	isOwner := userID == stepOwnerID
	for _, userPerm := range userPerms {
		for _, reqPerm := range requiredPerms {
			if notifSvcPermMatches(userPerm, reqPerm, isOwner) {
				return true
			}
		}
	}
	return false
}

func notifSvcPermMatches(userPerm, reqPerm string, isOwner bool) bool {
	// If user has .own, they MUST be the owner for this perm to match.
	if strings.HasSuffix(userPerm, ".own") {
		if !isOwner {
			return false
		}
		ownBase := strings.TrimSuffix(userPerm, ".own")
		return ownBase == reqPerm || ownBase == strings.TrimSuffix(reqPerm, ".*") || ownBase == strings.TrimSuffix(reqPerm, ".own")
	}

	// Global match (exact or wildcard)
	if userPerm == reqPerm {
		return true
	}
	if strings.HasSuffix(userPerm, ".*") {
		return strings.HasPrefix(reqPerm, strings.TrimSuffix(userPerm, ".*"))
	}
	return false
}

// archiveNotification chains and PQ-seals a validation notification into the
// thread's SHA3-256 + Ed25519 + ML-DSA-65 ledger and publishes it to NATS for archival.
func (s *NotificationService) archiveNotification(ctx context.Context, n domain.ValidationNotification) error {
	if s.natsArchivalPublisher == nil {
		return nil
	}
	detailsJSON, _ := json.Marshal(n.Details)

	idempotencyKey := ""
	if n.Details != nil {
		if v, ok := n.Details["idempotencyKey"].(string); ok {
			idempotencyKey = v
		}
	}

	stepID := n.StepName
	if idempotencyKey != "" {
		stepID = n.StepName + ":" + idempotencyKey
	}

	return publishHashedActivity(ctx, s.ledgerHashStore, s.natsArchivalPublisher, ledgerActivityInput{
		ThreadID:     n.ThreadID,
		ActivityType: ActivityTypeValidationResult,
		StepID:       stepID,
		Status:       n.Status,
		Actor:        n.OwnerID,
		ActorService: ActorServiceRuleEngine,
		RecordedAt:   n.Timestamp,
		Payload: map[string]string{
			"notificationId":     n.NotificationID,
			"notificationStepId": n.StepID,
			"source":             string(n.Source),
			"notificationType":   string(n.NotificationType),
			"stepStatus":         n.StepStatus,
			"violationType":      n.ViolationType,
			"severity":           n.Severity,
			"message":            n.Message,
			"details":            string(detailsJSON),
		},
	})
}

// --- package-level helpers ---

// buildValidateStepParams constructs the params struct for ValidateAndUpdateStepState.
func buildValidateStepParams(
	threadID, stepID, stepName, idempotencyKey, status, ownerID string,
	isTerminal bool,
	existingViolations []domain.Violation,
	graph *domain.RulebookGraph,
	timestamp time.Time,
) domain.ValidateStepParams {
	maxRetries := 0
	transitionsMap := make(map[string][]string)
	requiredSteps := []string{}
	terminalSteps := []string{}
	allowMultipleTerminals := false

	if graph != nil {
		for _, t := range graph.Transitions {
			transitionsMap[t.From] = t.To
			if t.From == stepName && t.MaxRetries > 0 {
				maxRetries = t.MaxRetries
			}
		}
		if node, ok := graph.Graph.Nodes[stepName]; ok {
			requiredSteps = slices.Clone(node.DependsOn)
		}
		terminalSteps = graph.Graph.TerminalSteps
		if graph.Validation != nil {
			allowMultipleTerminals = graph.Validation.AllowMultipleTerminals
		}
	}

	return domain.ValidateStepParams{
		ThreadID:               threadID,
		StepID:                 stepID,
		StepName:               stepName,
		IdempotencyKey:         idempotencyKey,
		Status:                 status,
		ExistingViolations:     existingViolations,
		IsTerminalStep:         isTerminal,
		Timestamp:              timestamp.Format(time.RFC3339Nano),
		MaxRetries:             maxRetries,
		TransitionsMap:         transitionsMap,
		RequiredSteps:          requiredSteps,
		TerminalSteps:          terminalSteps,
		AllowMultipleTerminals: allowMultipleTerminals,
		Actor:                  ownerID,
	}
}

// buildStepStateSnapshot constructs a StepStateSnapshot for archival.
func buildStepStateSnapshot(
	stepID, threadID, stepName, idempotencyKey, status, ownerID string,
	req *domain.RecordEventCmd,
	retryCount int,
	firstSeenAt, previousStep string,
	eventTimestamp time.Time,
) *domain.StepStateSnapshot {
	if eventTimestamp.IsZero() {
		eventTimestamp = recordEventTimestamp(req)
	}
	now := eventTimestamp.UTC().Format(time.RFC3339Nano)
	if firstSeenAt == "" {
		firstSeenAt = now
	}
	parsedFirstSeen, _ := time.Parse(time.RFC3339Nano, firstSeenAt)
	parsedLastUpdated := eventTimestamp.UTC()
	var startedAt, finishedAt *time.Time
	if req.StartedAt != "" {
		if t, err := time.Parse(time.RFC3339, req.StartedAt); err == nil {
			startedAt = &t
		}
	}
	if req.FinishedAt != "" {
		if t, err := time.Parse(time.RFC3339, req.FinishedAt); err == nil {
			finishedAt = &t
		}
	}

	return &domain.StepStateSnapshot{
		ID:             stepID,
		ThreadID:       threadID,
		StepName:       stepName,
		IdempotencyKey: idempotencyKey,
		Status:         status,
		RetryCount:     retryCount,
		FirstSeenAt:    parsedFirstSeen,
		LastUpdatedAt:  parsedLastUpdated,
		StartedAt:      startedAt,
		FinishedAt:     finishedAt,
		PreviousStep:   previousStep,
		RequiredSteps:  req.RequiredSteps,
		Actor:          ownerID,
		ActorService:   req.ServiceName,
		LatestContext:  marshalContext(convertContext(req.Context)),
	}
}

// recordEventTimestamp returns the producer's authoritative event time when it
// is available (including an OTLP span's end time). Receipt time is only a
// fallback for internal callers that omit or corrupt FinishedAt.
func recordEventTimestamp(req *domain.RecordEventCmd) time.Time {
	if req != nil && req.FinishedAt != "" {
		if timestamp, err := time.Parse(time.RFC3339Nano, req.FinishedAt); err == nil {
			return timestamp
		}
	}
	return time.Now()
}

// extractStepName extracts the step name from a "stepName:idempotencyKey" composite key.
func extractStepName(previousStep string) string {
	if idx := strings.Index(previousStep, ":"); idx > 0 {
		return previousStep[:idx]
	}
	return ""
}

// convertContext converts a map[string]string (SDK wire format) to map[string]any by
// attempting to JSON-parse each string value. Values that are valid JSON become nested
// objects/arrays; values that are not valid JSON are kept as plain strings.
func convertContext(raw map[string]string) map[string]any {
	out := make(map[string]any, len(raw))
	parsedCount := 0
	for k, v := range raw {
		var parsed any
		if err := json.Unmarshal([]byte(v), &parsed); err == nil {
			out[k] = parsed
			parsedCount++
		} else {
			out[k] = v
		}
	}
	return out
}

// marshalContext serialises a context map to a JSON string, returning "{}" on empty input or error.
func marshalContext(ctx map[string]any) string {
	if len(ctx) == 0 {
		return "{}"
	}
	b, err := json.Marshal(ctx)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// ensureDetails returns d if non-nil, otherwise allocates a fresh map.
func ensureDetails(d map[string]interface{}) map[string]interface{} {
	if d != nil {
		return d
	}
	return make(map[string]interface{})
}

// cancelPendingTimeoutsForStep cancels any pending timeouts waiting for this step to start
func (s *NotificationService) cancelPendingTimeoutsForStep(
	ctx context.Context,
	threadID string,
	stepName string,
	graph *domain.RulebookGraph,
) {
	// Find all transitions that have this step as a target
	var incomingTransitions []domain.Transition
	for _, transition := range graph.Transitions {
		for _, toStep := range transition.To {
			if toStep == stepName {
				incomingTransitions = append(incomingTransitions, transition)
				break
			}
		}
	}

	if len(incomingTransitions) == 0 {
		return
	}

	// Cancel timeout for each incoming transition
	for _, transition := range incomingTransitions {
		// Reconstruct the timeout ID that was used when scheduling
		timeoutID := fmt.Sprintf("%s:%s:%s:transition", threadID, transition.From, strings.Join(transition.To, ","))

		if err := s.timeoutMonitor.CancelTimeout(ctx, timeoutID, threadID, fmt.Sprintf("step '%s' started", stepName)); err != nil {
			s.logger.Warn("failed to cancel timeout",
				zap.String("timeout_id", timeoutID),
				zap.String("thread_id", threadID),
				zap.String("from", transition.From),
				zap.String("to_step", stepName),
				zap.Error(err),
			)
		} else {
			s.logger.Debug("cancelled timeout",
				zap.String("timeout_id", timeoutID),
				zap.String("thread_id", threadID),
				zap.String("from", transition.From),
				zap.String("to_step", stepName),
			)
		}
	}
}

// scheduleTransitionTimeouts schedules timeout events for all outgoing transitions from the current step
func (s *NotificationService) scheduleTransitionTimeouts(
	ctx context.Context,
	threadID string,
	stepName string,
	req *domain.RecordEventCmd,
	graph *domain.RulebookGraph,
	thread *domain.Thread,
) {
	// Find transitions from this step
	var outgoingTransitions []domain.Transition
	for _, transition := range graph.Transitions {
		if transition.From == stepName {
			outgoingTransitions = append(outgoingTransitions, transition)
		}
	}

	if len(outgoingTransitions) == 0 {
		return
	}

	// Parse startedAt timestamp
	startedAt, err := time.Parse(time.RFC3339, req.StartedAt)
	if err != nil {
		s.logger.Warn("failed to parse startedAt for timeout scheduling",
			zap.String("thread_id", threadID),
			zap.String("step_name", stepName),
			zap.Error(err),
		)
		return
	}

	// Schedule timeout for each outgoing transition that has a timeout defined
	for _, transition := range outgoingTransitions {
		if transition.Timeout == "" {
			continue
		}

		// Parse timeout duration
		timeout, err := time.ParseDuration(transition.Timeout)
		if err != nil {
			s.logger.Warn("invalid timeout duration format",
				zap.String("thread_id", threadID),
				zap.String("from", transition.From),
				zap.String("timeout", transition.Timeout),
				zap.Error(err),
			)
			continue
		}

		// Calculate deadline: startedAt + timeout
		deadline := startedAt.Add(timeout)

		// Generate timeout ID for deduplication and cancellation
		timeoutID := fmt.Sprintf("%s:%s:%s:transition", threadID, transition.From, strings.Join(transition.To, ","))

		// Create timeout event
		timeoutEvent := domain.TimeoutEvent{
			ID:           timeoutID,
			ThreadID:     threadID,
			Type:         domain.TimeoutTypeTransition,
			FromStep:     transition.From,
			ToStep:       strings.Join(transition.To, ","), // Store as comma-separated for multiple targets
			Timeout:      transition.Timeout,
			ScheduledAt:  time.Now(),
			DeadlineAt:   deadline,
			RulebookName: thread.RulebookName,
			Metadata: map[string]interface{}{
				"owner_id":        thread.OwnerID,
				"step_name":       req.StepName,
				"idempotency_key": req.IdempotencyKey,
			},
		}

		// Schedule the timeout
		if err := s.timeoutMonitor.ScheduleTimeout(ctx, timeoutEvent); err != nil {
			s.logger.Error("failed to schedule transition timeout",
				zap.String("thread_id", threadID),
				zap.String("from", transition.From),
				zap.String("to", strings.Join(transition.To, ",")),
				zap.Error(err),
			)
		} else {
			s.logger.Debug("scheduled transition timeout",
				zap.String("thread_id", threadID),
				zap.String("from", transition.From),
				zap.String("to", strings.Join(transition.To, ",")),
				zap.Duration("timeout", timeout),
				zap.Time("deadline", deadline),
			)
		}
	}
}

func (s *NotificationService) finishWait(ctx context.Context, req *domain.RecordEventCmd, stepID, decision, message string, violations []domain.Violation, clear bool) {
	if s.waitRepo == nil {
		return
	}
	err := s.waitRepo.Complete(ctx, domain.WaitResult{ThreadID: req.ThreadID, StepName: req.StepName, StepID: stepID, InvocationID: req.InvocationID, StepStatus: req.Status, Decision: decision, Message: message, Violations: violations}, clear)
	if err != nil {
		s.logger.Error("failed to publish invocation validation result", zap.Error(err), zap.String("step_id", stepID))
	}
}

// highestViolationSeverity keeps grouped findings visible to severity filters.
func highestViolationSeverity(violations []map[string]interface{}) string {
	ranks := map[string]int{"info": 1, "minor": 2, "warning": 3, "major": 4, "critical": 5}
	highest := ""
	for _, violation := range violations {
		severity, _ := violation["severity"].(string)
		if ranks[severity] > ranks[highest] {
			highest = severity
		}
	}
	return highest
}

// ruleTriggerEvents turns a rule evaluation's ctx.triggerStep(...) calls into
// trigger events with deterministic IDs, so re-evaluating the same step never
// dispatches a job twice.
func ruleTriggerEvents(
	thread *domain.Thread,
	evalKey string,
	triggerType string,
	stepID string,
	stepName string,
	causationDepth int,
	triggers []rulebook.TriggerAction,
	at time.Time,
) []domain.JobTriggerEvent {
	if thread == nil || thread.CompanyID == "" || len(triggers) == 0 {
		return nil
	}
	events := make([]domain.JobTriggerEvent, 0, len(triggers))
	for idx, tr := range triggers {
		wfName := strings.TrimSpace(tr.Job)
		if wfName == "" {
			continue
		}
		eventID := fmt.Sprintf("rule-trigger:%s:%s:%s:%s:%s:%d",
			thread.ID, evalKey, tr.SourceRulebook, tr.Rule, wfName, idx,
		)
		events = append(events, domain.JobTriggerEvent{
			CompanyID:             thread.CompanyID,
			ThreadID:              thread.ID,
			ThreadRulebookName:    thread.RulebookName,
			JobName:               wfName,
			TriggerType:           triggerType,
			EventID:               eventID,
			StepID:                stepID,
			StepName:              stepName,
			RulebookName:          tr.SourceRulebook,
			RulebookVersion:       tr.SourceVersion,
			Rule:                  tr.Rule,
			Input:                 tr.Input,
			CausationDepth:        causationDepth,
			TriggerThreadWritable: triggerType != string(rulebook.TriggerThreadEnd) && writableThread(thread) == nil,
			OccurredAt:            at,
		})
	}
	return events
}

// dispatchRuleTriggers forwards explicit rulebook `ctx.triggerStep(...)` actions
// to the registered hosted job dispatcher.
func (s *NotificationService) dispatchRuleTriggers(
	ctx context.Context,
	thread *domain.Thread,
	evalKey string,
	triggerType string,
	stepID string,
	stepName string,
	causationDepth int,
	triggers []rulebook.TriggerAction,
	at time.Time,
) {
	if s == nil || s.jobTrigger == nil {
		return
	}
	for _, ev := range ruleTriggerEvents(thread, evalKey, triggerType, stepID, stepName, causationDepth, triggers, at) {
		s.jobTrigger(ctx, ev)
	}
}

// prepareStepJobRuns prepares the runs a step's rule evaluation triggers,
// to be inserted by the step-commit transaction.
func (s *NotificationService) prepareStepJobRuns(
	ctx context.Context,
	thread *domain.Thread,
	evalKey, stepID, stepName string,
	causationDepth int,
	triggers []rulebook.TriggerAction,
	threadClosing bool,
	at time.Time,
) []domain.JobRun {
	if s == nil || s.jobDispatcher == nil || len(triggers) == 0 {
		return nil
	}
	events := ruleTriggerEvents(thread, evalKey, string(rulebook.TriggerStep), stepID, stepName, causationDepth, triggers, at)
	if len(events) == 0 {
		return nil
	}
	if threadClosing {
		for i := range events {
			events[i].TriggerThreadWritable = false
		}
	}
	return s.jobDispatcher.PrepareRuns(ctx, events)
}

func (s *NotificationService) causationDepthForStep(stepID string, req *domain.RecordEventCmd) int {
	if req != nil && req.ThreadifyMetadata != nil {
		if d := parseDepthValue(req.ThreadifyMetadata["causation_depth"]); d > 0 {
			return d
		}
	}
	if stepID != "" {
		if v, ok := s.stepCausation.Load(stepID); ok {
			if d, ok := v.(int); ok {
				return d
			}
		}
	}
	return 0
}

func parseDepthValue(v any) int {
	switch t := v.(type) {
	case int:
		return t
	case int64:
		return int(t)
	case float64:
		return int(t)
	default:
		return 0
	}
}
