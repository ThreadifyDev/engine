package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/rulebook"
)

// ErrNotCodeRulebookGraph is returned where a Gherkin rulebook graph is asked
// for while code rulebooks are checking steps. Callers treat it as "no graph":
// code rulebooks don't define parties, transitions or terminal steps.
var ErrNotCodeRulebookGraph = errors.New("code rulebooks have no legacy rulebook graph")

// codeRulebookStepCommitter is implemented by Postgres LiveStepStateRepository
// to commit step log, live step state, waitFor result, and pg_notify in one CTE.
type codeRulebookStepCommitter interface {
	CommitCodeRulebookStep(
		ctx context.Context,
		params domain.ValidateStepParams,
		ruleStep rulebook.Step,
		waitResult domain.WaitResult,
		clearBarrier bool,
	) (*domain.StepStateResult, error)
}

// PerformCodeRulebookValidation checks a recorded step with the thread's code
// rulebook. When the step-state store supports single-CTE commits (PostgreSQL
// LiveStepStateRepository), step log append + state update + waitFor completion
// + pg_notify execute in one atomic round-trip; unit-test mocks without
// CommitCodeRulebookStep fall back to the multi-call path.
func (s *NotificationService) PerformCodeRulebookValidation(threadID, stepID, stepName, ownerID string, req *domain.RecordEventCmd, thread *domain.Thread) {
	submitted := s.submitThreadValidation(threadID, func(ctx context.Context) {
		if thread == nil || thread.RulebookName == "" || s.codeRulebooks == nil {
			s.handleNoRulebookStep(ctx, threadID, stepID, stepName, ownerID, req, thread)
			return
		}
		rb, err := s.codeRulebooks.ForThread(ctx, thread)
		if err != nil {
			s.logger.Error("rulebook unavailable", zap.String("thread_id", threadID), zap.Error(err))
			s.finishWait(ctx, req, stepID, "unavailable", "Rulebook unavailable", nil, false)
			return
		}
		committer, canMergeCommit := s.stepStateRepo.(codeRulebookStepCommitter)
		var ruleStep rulebook.Step
		var result *rulebook.Result
		if canMergeCommit {
			ruleStep, result, err = s.codeRulebooks.EvaluateStepOnly(ctx, rb, thread, req, ownerID)
		} else {
			result, err = s.codeRulebooks.EvaluateStep(ctx, rb, thread, req, ownerID)
			ruleStep = rulebook.Step{Name: stepName, Status: req.Status}
		}
		if err != nil {
			s.logger.Error("rulebook evaluation failed", zap.String("thread_id", threadID), zap.Error(err))
			s.finishWait(ctx, req, stepID, "unavailable", "Rules couldn't be checked", nil, false)
			return
		}

		idempKey := req.IdempotencyKey
		if idempKey == "" {
			idempKey = stepID
		}
		at := recordEventTimestamp(req)
		notifications := ruleViolations(rb.Name(), result.Verdicts)
		for i := range notifications {
			n := &notifications[i]
			n.NotificationID = uuid.New().String()
			n.ThreadID, n.StepID, n.StepName, n.OwnerID = threadID, stepID, stepName, ownerID
			n.RulebookName = thread.RulebookName
			n.StepStatus = req.Status
			n.Status = ValidationStatusViolated
			n.Timestamp = at
		}
		s.logger.Debug("rulebook checked step",
			zap.String("thread_id", threadID),
			zap.String("step", stepName),
			zap.Int("rules", len(result.Verdicts)),
			zap.Int("violations", len(notifications)),
		)
		depth := s.causationDepthForStep(stepID, req)
		evalKey := stepID
		if evalKey == "" {
			evalKey = stepName + ":" + at.UTC().Format(time.RFC3339Nano)
		}
		if canMergeCommit && s.jobDispatcher != nil {
			// Outbox: triggered job runs commit with the ruling, then start.
			runs := s.prepareStepJobRuns(ctx, thread, evalKey, stepID, stepName, depth, result.Triggers, result.CloseThread != nil, at)
			if s.processCodeRulebookCommit(ctx, committer, threadID, stepID, stepName, ownerID, idempKey, ruleStep, notifications, thread, req.Status, req, runs) {
				s.jobDispatcher.KickRuns(runs)
			}
			if nextErr := s.codeRulebooks.ApplyNextStepTransition(ctx, threadID, &ruleStep, result.NextSteps, at); nextErr != nil {
				s.logger.Warn("failed to update thread next steps", zap.String("thread_id", threadID), zap.Error(nextErr))
			}
			if result.CloseThread != nil {
				s.applyRuleCloseThread(ctx, threadID, result.CloseThread, at)
			} else {
				s.scheduleStepAfterRules(ctx, rb, thread, stepID, ruleStep, at)
			}
			return
		}
		if canMergeCommit {
			s.processCodeRulebookCommit(ctx, committer, threadID, stepID, stepName, ownerID, idempKey, ruleStep, notifications, thread, req.Status, req, nil)
			if nextErr := s.codeRulebooks.ApplyNextStepTransition(ctx, threadID, &ruleStep, result.NextSteps, at); nextErr != nil {
				s.logger.Warn("failed to update thread next steps", zap.String("thread_id", threadID), zap.Error(nextErr))
			}
			if result.CloseThread != nil {
				s.applyRuleCloseThread(ctx, threadID, result.CloseThread, at)
			} else {
				s.scheduleStepAfterRules(ctx, rb, thread, stepID, ruleStep, at)
			}
			s.dispatchRuleTriggers(ctx, thread, evalKey, string(rulebook.TriggerStep), stepID, stepName, depth, result.Triggers, at)
			return
		}
		s.processValidationNotifications(ctx, threadID, stepID, stepName, ownerID, idempKey, notifications, openRulebookGraph(), thread, req.Status, req)
		if nextErr := s.codeRulebooks.ApplyNextStepTransition(ctx, threadID, &ruleStep, result.NextSteps, at); nextErr != nil {
			s.logger.Warn("failed to update thread next steps", zap.String("thread_id", threadID), zap.Error(nextErr))
		}
		if result.CloseThread != nil {
			s.applyRuleCloseThread(ctx, threadID, result.CloseThread, at)
		} else {
			s.scheduleStepAfterRules(ctx, rb, thread, stepID, ruleStep, at)
		}
		s.dispatchRuleTriggers(ctx, thread, evalKey, string(rulebook.TriggerStep), stepID, stepName, depth, result.Triggers, at)
	})
	if !submitted {
		s.finishWait(context.Background(), req, stepID, "unavailable", "Validation queue is full; event has not been validated", nil, false)
		s.logger.Warn("job dropped due to backpressure", zap.String("thread_id", threadID), zap.String("step", stepName))
	}
}

// processCodeRulebookCommit executes the merged single-round-trip Postgres commit
// for a code-rulebook step and then dispatches notifications and NATS archival.
func (s *NotificationService) processCodeRulebookCommit(
	ctx context.Context,
	committer codeRulebookStepCommitter,
	threadID, stepID, stepName, ownerID, idempotencyKey string,
	ruleStep rulebook.Step,
	notifications []domain.ValidationNotification,
	thread *domain.Thread,
	originalStatus string,
	req *domain.RecordEventCmd,
	jobRuns []domain.JobRun,
) (committed bool) {
	hasCriticalViolation := false
	var existingViolations []domain.Violation
	allViolations := make([]map[string]interface{}, 0, len(notifications))
	for _, notif := range notifications {
		allViolations = append(allViolations, map[string]interface{}{
			"type": notif.ViolationType, "severity": notif.Severity,
			"message": notif.Message, "details": notif.Details,
		})
		if notif.Severity == string(domain.SeverityCritical) {
			hasCriticalViolation = true
			existingViolations = append(existingViolations, domain.Violation{
				Type:     notif.ViolationType,
				Severity: notif.Severity,
				Message:  notif.Message,
				Details:  notif.Details,
			})
		}
	}

	finalDetails := make(map[string]interface{})
	var finalStatus, finalMessage, violationType, severity string
	if len(allViolations) > 0 {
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
		} else {
			finalMessage = fmt.Sprintf("Step %q completed with %d violations", stepName, len(allViolations))
			finalDetails["violations"] = allViolations
		}
	} else {
		finalStatus = ValidationStatusPassed
		finalMessage = fmt.Sprintf("Step %q completed successfully", stepName)
	}

	eventTimestamp := recordEventTimestamp(req)
	params := buildValidateStepParams(threadID, stepID, stepName, idempotencyKey, originalStatus, ownerID, false, existingViolations, openRulebookGraph(), eventTimestamp)
	params.InvocationID = req.InvocationID
	if len(jobRuns) > 0 {
		raw, err := postgres.JobRunInsertRows(jobRuns)
		if err != nil {
			s.logger.Error("failed to encode triggered job runs", zap.String("thread_id", threadID), zap.Error(err))
		}
		params.JobRunsJSON = raw
	}

	waitResult := domain.WaitResult{
		ThreadID:     threadID,
		StepID:       stepID,
		StepName:     stepName,
		InvocationID: req.InvocationID,
		StepStatus:   originalStatus,
		Decision:     finalStatus,
		Message:      fmt.Sprintf("Rulebook validation %s (reported execution: %s)", finalStatus, originalStatus),
		Violations:   existingViolations,
	}

	result, err := committer.CommitCodeRulebookStep(ctx, params, ruleStep, waitResult, true)
	if err != nil {
		s.finishWait(ctx, req, stepID, "unavailable", "Validation storage unavailable", nil, false)
		s.logger.Error("error committing code rulebook step", zap.Error(err))
		return false
	}
	for _, violation := range result.Violations {
		if violation.Type == "thread_already_terminal" {
			s.finishWait(ctx, req, stepID, "violated", violation.Message, result.Violations, true)
			return false
		}
	}
	committed = true

	finalDetails["idempotencyKey"] = idempotencyKey
	executionNotif := domain.ValidationNotification{
		NotificationID: uuid.New().String(),
		ThreadID:       threadID,
		StepID:         stepID,
		StepName:       stepName,
		OwnerID:        ownerID,
		RulebookName:   thread.RulebookName,
		StepStatus:     originalStatus,
		Status:         ValidationStatusNone,
		Severity:       string(domain.SeverityInfo),
		Message:        fmt.Sprintf("Step %q execution %s", stepName, originalStatus),
		Details: map[string]interface{}{
			"context":        req.Context,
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
		RulebookName:   thread.RulebookName,
		Source:         domain.NotificationSourceRule,
		StepStatus:     originalStatus,
		Status:         finalStatus,
		ViolationType:  violationType,
		Severity:       severity,
		Message:        finalMessage,
		Details:        finalDetails,
		Timestamp:      eventTimestamp,
	}
	if finalStatus == ValidationStatusViolated {
		validationNotif.NotificationType = domain.NotificationTypeRuleViolated
	} else {
		validationNotif.NotificationType = domain.NotificationTypeRulePassed
	}

	if finalStatus == ValidationStatusViolated || severity == string(domain.SeverityWarning) {
		if err := s.archiveNotification(ctx, validationNotif); err != nil {
			s.logger.Error("failed to archive hashed validation result", zap.String("thread_id", threadID), zap.Error(err))
		}
	}

	if s.natsPublisher != nil {
		go s.publishDualNotifications(context.Background(), executionNotif, validationNotif)
	}

	status := result.Status
	if status == "" {
		status = ValidationStatusPassed
	}
	if err := s.activityRepo.ArchiveValidationResults(ctx, threadID, stepID, stepName, idempotencyKey, notifications, status, hasCriticalViolation || result.HasCriticalViolation); err != nil {
		s.logger.Error("failed to archive validation results", zap.Error(err))
	}

	firstSeenAt := result.FirstSeenAt
	if firstSeenAt == "" {
		firstSeenAt = eventTimestamp.Format(time.RFC3339Nano)
	}
	snapshot := buildStepStateSnapshot(stepID, threadID, stepName, idempotencyKey, result.Status, ownerID, req, result.RetryCount, firstSeenAt, extractStepName(result.PreviousStep))
	if result.Status == StepStatusSuccess && !result.HasCriticalViolation {
		snapshot.SuccessOrder = result.SuccessOrder
		if rawCtx, marshalErr := json.Marshal(req.Context); marshalErr == nil {
			snapshot.SuccessContext = string(rawCtx)
		}
	}
	if err := s.activityRepo.ArchiveStepState(ctx, snapshot); err != nil {
		s.logger.Error("failed to archive step state", zap.Error(err))
	}
	s.cacheManager.ClearThreadCache(threadID)
	return committed
}

// handleCodeCan answers a `can` request with the thread's `before` rules (judging
// the step data in req.Context), then reserves the step for the invocation.
func (s *ThreadService) handleCodeCan(ctx context.Context, req domain.WaitRequest, owner string, thread *domain.Thread, reply *domain.WaitResult) *domain.WaitResult {
	deny := func(message string) *domain.WaitResult { reply.Message = message; return reply }
	rb, err := s.codeRulebooks.ForThread(ctx, thread)
	if err != nil {
		reply.Decision = "unavailable"
		return deny("Rulebook unavailable")
	}
	if !req.Cancel {
		if !thread.AcceptsSteps() {
			return deny("Thread is not active")
		}
		result, err := s.codeRulebooks.EvaluateBefore(ctx, rb, thread, req.StepName, owner, req.Context)
		if err != nil {
			reply.Decision = "unavailable"
			return deny("Rules couldn't be checked")
		}
		if len(result.NextSteps) > 0 {
			reply.NextSteps = result.NextSteps
		}
		switch result.Decision {
		case rulebook.DecisionDeny:
			now := time.Now().UTC().Format(time.RFC3339Nano)
			for _, v := range result.Verdicts {
				if v.Outcome == rulebook.OutcomeDenied {
					details := map[string]interface{}{"rule": v.Rule, "rulebook": rb.Name()}
					if v.SourceRulebook != "" && v.SourceRulebook != rb.Name() {
						details["sourceRulebook"] = v.SourceRulebook
						if v.SourceVersion > 0 {
							details["sourceVersion"] = v.SourceVersion
						}
					}
					reply.Violations = append(reply.Violations, domain.Violation{
						Type: "rule_denied", Severity: v.Severity, Message: v.Message,
						Details: details,
					})
					s.recordAndSealDenial(ctx, thread.ID, rulebook.StepDenial{
						Step:    req.StepName,
						Rule:    v.Rule,
						Message: v.Message,
						Actor:   owner,
						Count:   1,
						FirstAt: now,
						LastAt:  now,
					}, "rule_denied")
				}
			}
			return deny(reply.Violations[0].Message)
		case rulebook.DecisionError:
			reply.Decision = "unavailable"
			for _, v := range result.Verdicts {
				if v.Outcome == rulebook.OutcomeError {
					return deny(fmt.Sprintf("Rule %q couldn't run: %s", v.Rule, v.Message))
				}
			}
			return deny("Rules couldn't be checked")
		}
	}
	claimResult, err := s.waitRepo.Claim(ctx, req, owner)
	if err != nil {
		reply.Decision = "unavailable"
		return deny("Live validation state unavailable")
	}
	if len(reply.NextSteps) > 0 && len(claimResult.NextSteps) == 0 {
		claimResult.NextSteps = reply.NextSteps
	}
	return claimResult
}

// publishThreadEndVerdicts runs thread-event rules (`on: "$thread.*"` etc.) and publishes a
// rule.violated notification for each rule that didn't pass, or one
// rule.passed when every rule passed.
func (s *ThreadService) publishThreadEndVerdicts(thread *domain.Thread, actorID string, at time.Time) {
	if s.notificationService == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rb, err := s.codeRulebooks.ForThread(ctx, thread)
	if err != nil {
		s.logger.Warn("rulebook unavailable at thread end", zap.String("thread_id", thread.ID), zap.Error(err))
		return
	}
	result, err := s.codeRulebooks.EvaluateThreadEnd(ctx, rb, thread)
	if err != nil {
		s.logger.Error("thread end rules failed", zap.String("thread_id", thread.ID), zap.Error(err))
		return
	}
	if len(result.Triggers) > 0 {
		depth := s.notificationService.threadCausationDepth(ctx, thread.ID)
		s.notificationService.dispatchRuleTriggers(ctx, thread, "thread_end:"+string(thread.Status), string(rulebook.TriggerThreadEnd), "", "", depth, result.Triggers, at)
	}
	if len(result.Verdicts) == 0 {
		return
	}
	base := domain.ValidationNotification{
		ThreadID:     thread.ID,
		StepName:     "global",
		OwnerID:      actorID,
		RulebookName: thread.RulebookName,
		StepStatus:   string(thread.Status),
		Timestamp:    at,
		Source:       domain.NotificationSourceRule,
	}
	violations := ruleViolations(rb.Name(), result.Verdicts)
	if len(violations) == 0 {
		n := base
		n.NotificationID = uuid.New().String()
		n.Status = ValidationStatusPassed
		n.NotificationType = domain.NotificationTypeRulePassed
		n.Severity = string(domain.SeverityInfo)
		n.Message = fmt.Sprintf("Thread %s: all end-of-thread rules passed", thread.Status)
		n.Details = map[string]interface{}{"rulebook": rb.Name()}
		s.notificationService.submitNotificationJob(n)
		return
	}
	archived := make([]domain.ValidationNotification, 0, len(violations))
	hasCritical := false
	for _, v := range violations {
		n := base
		n.NotificationID = uuid.New().String()
		n.Status = ValidationStatusViolated
		n.NotificationType = domain.NotificationTypeRuleViolated
		n.ViolationType, n.Severity, n.Message, n.Details = v.ViolationType, v.Severity, v.Message, v.Details
		if n.Severity == string(domain.SeverityCritical) {
			hasCritical = true
		}
		archived = append(archived, n)
		if err := s.notificationService.archiveNotification(ctx, n); err != nil {
			s.logger.Error("failed to archive hashed thread-end violation", zap.String("thread_id", thread.ID), zap.Error(err))
		}
		s.notificationService.submitNotificationJob(n)
	}
	if s.notificationService.activityRepo != nil && len(archived) > 0 {
		if err := s.notificationService.activityRepo.ArchiveValidationResults(ctx, thread.ID, "global", "global", "", archived, ValidationStatusViolated, hasCritical); err != nil {
			s.logger.Error("failed to archive thread-end validation results", zap.String("thread_id", thread.ID), zap.Error(err))
		}
	}
}

// PublishJobOutcome runs `$job.*` rules on the thread whose rule
// triggered run, once the run has completed or failed for good. Violations are
// published and archived like thread-end verdicts; jobs these rules
// trigger carry the run's causation depth + 1.
func (s *ThreadService) PublishJobOutcome(ctx context.Context, run domain.JobRun) {
	if s == nil || s.notificationService == nil || s.codeRulebooks == nil || run.TriggerThreadID == "" {
		return
	}
	thread, err := s.GetThread(run.TriggerThreadID)
	if err != nil || thread == nil || thread.RulebookName == "" {
		return
	}
	rb, err := s.codeRulebooks.ForThread(ctx, thread)
	if err != nil {
		s.logger.Warn("rulebook unavailable for job outcome", zap.String("thread_id", thread.ID), zap.Error(err))
		return
	}
	var trig struct {
		Rulebook string `json:"rulebook"`
		Rule     string `json:"rule"`
	}
	if len(run.TriggerContextJSON) > 0 {
		_ = json.Unmarshal(run.TriggerContextJSON, &trig)
	}
	input := map[string]any{}
	if len(run.TriggerPayloadJSON) > 0 {
		_ = json.Unmarshal(run.TriggerPayloadJSON, &input)
	}
	var output any
	if len(run.OutputJSON) > 0 {
		_ = json.Unmarshal(run.OutputJSON, &output)
	}
	outcome := rulebook.JobOutcome{
		Name:          run.JobName,
		RunID:         run.ID,
		Kind:          run.Kind,
		Version:       run.JobVersion,
		WorkerVersion: run.WorkerVersion,
		Status:        run.Status,
		Error:         run.Error,
		Output:        output,
		Attempts:      run.AttemptCount,
		Rule:          trig.Rule,
		Rulebook:      trig.Rulebook,
		Input:         input,
	}
	result, err := s.codeRulebooks.EvaluateJobEvent(ctx, rb, thread, outcome)
	if err != nil {
		s.logger.Error("job outcome rules failed", zap.String("thread_id", thread.ID), zap.String("run_id", run.ID), zap.Error(err))
		return
	}
	at := time.Now().UTC()
	if len(result.NextSteps) > 0 {
		if nextErr := s.codeRulebooks.ApplyNextStepTransition(ctx, thread.ID, nil, result.NextSteps, at); nextErr != nil {
			s.logger.Warn("failed to update thread next steps from job outcome", zap.String("thread_id", thread.ID), zap.Error(nextErr))
		}
	}
	eventName := "$job." + run.Status
	s.notificationService.dispatchRuleTriggers(ctx, thread, "job:"+run.ID+":"+run.Status, string(rulebook.TriggerJob), "", eventName, run.CausationDepth+1, result.Triggers, at)
	if len(result.Verdicts) == 0 {
		return
	}
	jobDetails := map[string]interface{}{"job": run.JobName, "runId": run.ID, "event": eventName}
	base := domain.ValidationNotification{
		ThreadID:     thread.ID,
		StepName:     "global",
		OwnerID:      "job:" + run.JobName,
		RulebookName: thread.RulebookName,
		StepStatus:   string(thread.Status),
		Timestamp:    at,
		Source:       domain.NotificationSourceRule,
	}
	violations := ruleViolations(rb.Name(), result.Verdicts)
	if len(violations) == 0 {
		n := base
		n.NotificationID = uuid.New().String()
		n.Status = ValidationStatusPassed
		n.NotificationType = domain.NotificationTypeRulePassed
		n.Severity = string(domain.SeverityInfo)
		n.Message = fmt.Sprintf("Job %s %s: all %s rules passed", run.JobName, run.Status, eventName)
		n.Details = map[string]interface{}{"rulebook": rb.Name(), "job": run.JobName, "runId": run.ID}
		s.notificationService.submitNotificationJob(n)
		return
	}
	archived := make([]domain.ValidationNotification, 0, len(violations))
	hasCritical := false
	for _, v := range violations {
		n := base
		n.NotificationID = uuid.New().String()
		n.Status = ValidationStatusViolated
		n.NotificationType = domain.NotificationTypeRuleViolated
		n.ViolationType, n.Severity, n.Message = v.ViolationType, v.Severity, v.Message
		details := map[string]interface{}{}
		for k, val := range v.Details {
			details[k] = val
		}
		for k, val := range jobDetails {
			details[k] = val
		}
		n.Details = details
		if n.Severity == string(domain.SeverityCritical) {
			hasCritical = true
		}
		archived = append(archived, n)
		if err := s.notificationService.archiveNotification(ctx, n); err != nil {
			s.logger.Error("failed to archive hashed job-outcome violation", zap.String("thread_id", thread.ID), zap.Error(err))
		}
		s.notificationService.submitNotificationJob(n)
	}
	if s.notificationService.activityRepo != nil && len(archived) > 0 {
		if err := s.notificationService.activityRepo.ArchiveValidationResults(ctx, thread.ID, "global", "global", "", archived, ValidationStatusViolated, hasCritical); err != nil {
			s.logger.Error("failed to archive job outcome results", zap.String("thread_id", thread.ID), zap.Error(err))
		}
	}
}

// ScheduleThreadStartAfterRules schedules every thread-start `after` rule
// declared in the thread's pinned rulebook bundle (including imports).
func (s *NotificationService) ScheduleThreadStartAfterRules(ctx context.Context, thread *domain.Thread) {
	if s.timeoutMonitor == nil || s.codeRulebooks == nil || thread == nil || thread.RulebookName == "" {
		return
	}
	rb, err := s.codeRulebooks.ForThread(ctx, thread)
	if err != nil {
		s.logger.Warn("rulebook unavailable for thread-start timers", zap.String("thread_id", thread.ID), zap.Error(err))
		return
	}
	startedAt := thread.StartedAt
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	}
	if rb.Root.Rulebook != nil {
		if maxDur := rb.Root.Rulebook.MaxDurationValue(); maxDur > 0 {
			event := domain.TimeoutEvent{
				ID:           fmt.Sprintf("%s:max_duration", thread.ID),
				ThreadID:     thread.ID,
				Type:         domain.TimeoutTypeMaxDuration,
				Timeout:      rb.Root.Rulebook.MaxDuration,
				ScheduledAt:  time.Now().UTC(),
				DeadlineAt:   startedAt.UTC().Add(maxDur),
				RulebookName: thread.RulebookName,
				Metadata: map[string]interface{}{
					"owner_id":   thread.OwnerID,
					"company_id": thread.CompanyID,
					"created_at": startedAt.UTC().Format(time.RFC3339),
				},
			}
			if err := s.timeoutMonitor.ScheduleTimeout(ctx, event); err != nil {
				s.logger.Error("failed to schedule rulebook maxDuration timeout",
					zap.String("thread_id", thread.ID),
					zap.String("max_duration", rb.Root.Rulebook.MaxDuration),
					zap.Error(err),
				)
			}
		}
	}
	for _, m := range rb.Members {
		if m.Rulebook == nil {
			continue
		}
		for _, rule := range m.Rulebook.Rules {
			if rule.After == nil || len(rule.After.Steps) > 0 {
				continue
			}
			wait := rule.After.WaitDuration()
			if wait <= 0 {
				continue
			}
			event := domain.TimeoutEvent{
				ID:           fmt.Sprintf("rule_after:%s:%s:%s", thread.ID, m.Rulebook.Name, rule.Name),
				ThreadID:     thread.ID,
				Type:         domain.TimeoutTypeRuleAfter,
				Timeout:      rule.After.Wait,
				ScheduledAt:  time.Now().UTC(),
				DeadlineAt:   startedAt.UTC().Add(wait),
				RulebookName: thread.RulebookName,
				Metadata: map[string]interface{}{
					"owner_id":        thread.OwnerID,
					"company_id":      thread.CompanyID,
					"rule_name":       rule.Name,
					"source_rulebook": m.Rulebook.Name,
				},
			}
			if err := s.timeoutMonitor.ScheduleTimeout(ctx, event); err != nil {
				s.logger.Error("failed to schedule thread-start after rule",
					zap.String("thread_id", thread.ID),
					zap.String("rule", rule.Name),
					zap.Error(err),
				)
			}
		}
	}
}

// scheduleStepAfterRules schedules every step-triggered `after` rule that
// matches the step just recorded on the thread.
func (s *NotificationService) scheduleStepAfterRules(
	ctx context.Context,
	rb *rulebook.Bundle,
	thread *domain.Thread,
	stepID string,
	step rulebook.Step,
	at time.Time,
) {
	if s.timeoutMonitor == nil || rb == nil || thread == nil {
		return
	}
	stepJSON, _ := json.Marshal(step)
	for _, m := range rb.Members {
		if m.Rulebook == nil {
			continue
		}
		for _, rule := range m.Rulebook.Rules {
			if !rule.After.MatchesStep(step.Name, step.Status) {
				continue
			}
			wait := rule.After.WaitDuration()
			if wait <= 0 {
				continue
			}
			event := domain.TimeoutEvent{
				ID:           fmt.Sprintf("rule_after:%s:%s:%s:%s", thread.ID, m.Rulebook.Name, rule.Name, stepID),
				ThreadID:     thread.ID,
				Type:         domain.TimeoutTypeRuleAfter,
				FromStep:     step.Name,
				Timeout:      rule.After.Wait,
				ScheduledAt:  time.Now().UTC(),
				DeadlineAt:   at.UTC().Add(wait),
				RulebookName: thread.RulebookName,
				Metadata: map[string]interface{}{
					"owner_id":        thread.OwnerID,
					"company_id":      thread.CompanyID,
					"rule_name":       rule.Name,
					"source_rulebook": m.Rulebook.Name,
					"trigger_step_id": stepID,
					"trigger_step":    string(stepJSON),
				},
			}
			if err := s.timeoutMonitor.ScheduleTimeout(ctx, event); err != nil {
				s.logger.Error("failed to schedule step after rule",
					zap.String("thread_id", thread.ID),
					zap.String("step", step.Name),
					zap.String("rule", rule.Name),
					zap.Error(err),
				)
			}
		}
	}
}

// CancelThreadAfterRules cancels all pending timers for a thread that reached a terminal state.
func (s *NotificationService) CancelThreadAfterRules(ctx context.Context, threadID, reason string) {
	if s.timeoutMonitor == nil || threadID == "" {
		return
	}
	if err := s.timeoutMonitor.CancelTimeout(ctx, ThreadTimeoutCancellationID(threadID), threadID, reason); err != nil {
		s.logger.Warn("failed to cancel thread after timers", zap.String("thread_id", threadID), zap.Error(err))
	}
}

// EvaluateCodeRulebookAfterTimeout runs the scheduled code-rulebook `after` rule
// when its deadline expires, archiving and publishing any resulting violations.
func (s *NotificationService) EvaluateCodeRulebookAfterTimeout(ctx context.Context, event domain.TimeoutEvent) (bool, error) {
	if s.codeRulebooks == nil || s.threadRepo == nil {
		return false, nil
	}
	thread, err := s.threadRepo.Get(ctx, event.ThreadID, domain.ThreadReadOptions{WriteBack: true})
	if err != nil || thread == nil {
		return false, nil
	}
	if !thread.AcceptsSteps() || thread.RulebookName == "" {
		return false, nil
	}
	rb, err := s.codeRulebooks.ForThread(ctx, thread)
	if err != nil {
		return false, fmt.Errorf("load rulebook for after timer: %w", err)
	}
	ruleName, _ := event.Metadata["rule_name"].(string)
	sourceRulebook, _ := event.Metadata["source_rulebook"].(string)
	triggerStepID, _ := event.Metadata["trigger_step_id"].(string)
	var triggerStep *rulebook.Step
	if rawStep, ok := event.Metadata["trigger_step"].(string); ok && rawStep != "" {
		var parsed rulebook.Step
		if json.Unmarshal([]byte(rawStep), &parsed) == nil {
			triggerStep = &parsed
		}
	}

	result, err := s.codeRulebooks.EvaluateAfter(ctx, rb, thread, sourceRulebook, ruleName, triggerStep, event.DeadlineAt)
	if err != nil {
		return false, fmt.Errorf("evaluate after rule %q: %w", ruleName, err)
	}
	if len(result.NextSteps) > 0 {
		if nextErr := s.codeRulebooks.ApplyNextStepTransition(ctx, thread.ID, nil, result.NextSteps, event.DeadlineAt.UTC()); nextErr != nil {
			s.logger.Warn("failed to update thread next steps from after rule", zap.String("thread_id", thread.ID), zap.Error(nextErr))
		}
	}
	depth := s.causationDepthForStep(triggerStepID, nil)
	violations := ruleViolations(rb.Name(), result.Verdicts)
	if len(violations) == 0 {
		if result.CloseThread != nil {
			s.applyRuleCloseThread(ctx, thread.ID, result.CloseThread, event.DeadlineAt.UTC())
		}
		s.dispatchRuleTriggers(ctx, thread, event.ID, string(rulebook.TriggerAfter), triggerStepID, event.FromStep, depth, result.Triggers, event.DeadlineAt.UTC())
		return false, nil
	}

	stepName := event.FromStep
	if stepName == "" {
		stepName = "global"
	}
	hasCritical := false
	for i := range violations {
		v := &violations[i]
		v.NotificationID = uuid.New().String()
		v.ThreadID = thread.ID
		v.StepID = triggerStepID
		v.StepName = stepName
		v.OwnerID = thread.OwnerID
		v.RulebookName = thread.RulebookName
		v.StepStatus = string(thread.Status)
		v.Status = ValidationStatusViolated
		v.NotificationType = domain.NotificationTypeRuleViolated
		v.Source = domain.NotificationSourceRule
		v.Timestamp = event.DeadlineAt.UTC()
		if v.Details == nil {
			v.Details = map[string]interface{}{}
		}
		v.Details["trigger"] = string(rulebook.TriggerAfter)
		v.Details["wait"] = event.Timeout
		v.Details["deadlineAt"] = event.DeadlineAt.UTC().Format(time.RFC3339Nano)
		if event.FromStep != "" {
			v.Details["fromStep"] = event.FromStep
		}
		if v.Severity == string(domain.SeverityCritical) {
			hasCritical = true
		}
	}

	if s.activityRepo != nil {
		if err := s.activityRepo.ArchiveValidationResults(ctx, thread.ID, triggerStepID, stepName, event.ID, violations, ValidationStatusViolated, hasCritical); err != nil {
			s.logger.Error("failed to archive after-rule violation", zap.String("thread_id", thread.ID), zap.Error(err))
		}
	}
	for _, n := range violations {
		if err := s.archiveNotification(ctx, n); err != nil {
			s.logger.Error("failed to archive hashed after-rule violation", zap.String("thread_id", thread.ID), zap.Error(err))
		}
		if s.notificationPool != nil {
			s.submitNotificationJob(n)
		} else if s.natsPublisher != nil {
			_ = s.natsPublisher.PublishNotification(ctx, n)
		}
	}
	if result.CloseThread != nil {
		s.applyRuleCloseThread(ctx, thread.ID, result.CloseThread, event.DeadlineAt.UTC())
	}
	s.dispatchRuleTriggers(ctx, thread, event.ID, string(rulebook.TriggerAfter), triggerStepID, event.FromStep, depth, result.Triggers, event.DeadlineAt.UTC())
	if s.cacheManager != nil {
		s.cacheManager.ClearThreadCache(thread.ID)
	}
	return true, nil
}

func (s *NotificationService) applyRuleCloseThread(ctx context.Context, threadID string, action *rulebook.CloseThreadAction, at time.Time) {
	if s.threadCloser == nil || action == nil || threadID == "" {
		return
	}
	status := domain.ThreadStatus(action.Status)
	if status == "" {
		status = domain.ThreadStatusClosed
	}
	reason := action.Reason
	if reason == "" && action.Rule != "" {
		reason = fmt.Sprintf("Closed by rule %q", action.Rule)
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if _, err := s.threadCloser(ctx, threadID, status, reason, at); err != nil {
		s.logger.Error("failed to close thread from rule action",
			zap.String("thread_id", threadID),
			zap.String("rule", action.Rule),
			zap.String("status", status.String()),
			zap.Error(err),
		)
	}
}
