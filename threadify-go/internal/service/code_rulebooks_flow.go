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
	"github.com/threadify/engine/pkg/rulebook"
)

// ErrNotCodeRulebookGraph is returned where a Gherkin contract graph is asked
// for while code rulebooks are checking steps. Callers treat it as "no graph":
// code rulebooks don't define parties, transitions or terminal steps.
var ErrNotCodeRulebookGraph = errors.New("code rulebooks have no contract graph")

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
	submitted := s.validationPool.Submit(func(ctx context.Context) {
		if thread == nil || thread.ContractName == "" || s.codeRulebooks == nil {
			s.handleNoContractStep(ctx, threadID, stepID, stepName, ownerID, req, thread)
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
			n.ContractName = thread.ContractName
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
		if canMergeCommit {
			s.processCodeRulebookCommit(ctx, committer, threadID, stepID, stepName, ownerID, idempKey, ruleStep, notifications, thread, req.Status, req)
			return
		}
		s.processValidationNotifications(ctx, threadID, stepID, stepName, ownerID, idempKey, notifications, openContractGraph(), thread, req.Status, req)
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
) {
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
	params := buildValidateStepParams(threadID, stepID, stepName, idempotencyKey, originalStatus, ownerID, false, existingViolations, openContractGraph(), eventTimestamp)
	params.InvocationID = req.InvocationID

	waitResult := domain.WaitResult{
		ThreadID:     threadID,
		StepID:       stepID,
		StepName:     stepName,
		InvocationID: req.InvocationID,
		Decision:     finalStatus,
		Message:      fmt.Sprintf("Contract validation %s (reported execution: %s)", finalStatus, originalStatus),
		Violations:   existingViolations,
	}

	result, err := committer.CommitCodeRulebookStep(ctx, params, ruleStep, waitResult, true)
	if err != nil {
		s.finishWait(ctx, req, stepID, "unavailable", "Validation storage unavailable", nil, false)
		s.logger.Error("error committing code rulebook step", zap.Error(err))
		return
	}
	for _, violation := range result.Violations {
		if violation.Type == "thread_already_terminal" {
			s.finishWait(ctx, req, stepID, "violated", violation.Message, result.Violations, true)
			return
		}
	}

	finalDetails["idempotencyKey"] = idempotencyKey
	executionNotif := domain.ValidationNotification{
		NotificationID: uuid.New().String(),
		ThreadID:       threadID,
		StepID:         stepID,
		StepName:       stepName,
		OwnerID:        ownerID,
		ContractName:   thread.ContractName,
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
		ContractName:   thread.ContractName,
		StepStatus:     originalStatus,
		Status:         finalStatus,
		ViolationType:  violationType,
		Severity:       severity,
		Message:        finalMessage,
		Details:        finalDetails,
		Timestamp:      eventTimestamp,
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
}

// handleCodeWaitFor answers a permission request with the thread's `before`
// rules, then claims the invocation in PostgreSQL.
func (s *ThreadService) handleCodeWaitFor(ctx context.Context, req domain.WaitRequest, owner string, thread *domain.Thread, reply *domain.WaitResult) *domain.WaitResult {
	deny := func(message string) *domain.WaitResult { reply.Message = message; return reply }
	rb, err := s.codeRulebooks.ForThread(ctx, thread)
	if err != nil {
		reply.Decision = "unavailable"
		return deny("Rulebook unavailable")
	}
	if !req.Cancel {
		if thread.Status != domain.ThreadStatusActive {
			return deny("Thread is not active")
		}
		result, err := s.codeRulebooks.EvaluateBefore(ctx, rb, thread, req.StepName, owner)
		if err != nil {
			reply.Decision = "unavailable"
			return deny("Rules couldn't be checked")
		}
		switch result.Decision {
		case rulebook.DecisionDeny:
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
	result, err := s.waitRepo.Claim(ctx, req, owner, openWaitGraph(req.StepName))
	if err != nil {
		reply.Decision = "unavailable"
		return deny("Live validation state unavailable")
	}
	return result
}

// publishThreadEndVerdicts runs `atThreadEnd` rules and publishes a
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
	if len(result.Verdicts) == 0 {
		return
	}
	base := domain.ValidationNotification{
		ThreadID:     thread.ID,
		StepName:     "global",
		OwnerID:      actorID,
		ContractName: thread.ContractName,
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
	for _, v := range violations {
		n := base
		n.NotificationID = uuid.New().String()
		n.Status = ValidationStatusViolated
		n.NotificationType = domain.NotificationTypeRuleViolated
		n.ViolationType, n.Severity, n.Message, n.Details = v.ViolationType, v.Severity, v.Message, v.Details
		s.notificationService.submitNotificationJob(n)
	}
}
