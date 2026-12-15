package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/metrics"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/rulebook"
)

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

func (s *NotificationService) evaluateCodeRulebookStep(
	ctx context.Context,
	rb *rulebook.Bundle,
	thread *domain.Thread,
	stepName, ownerID string,
	req *domain.RecordEventCmd,
	canMergeCommit bool,
) (rulebook.Step, *rulebook.Result, error) {
	if canMergeCommit {
		return s.codeRulebooks.EvaluateStepOnly(ctx, rb, thread, req, ownerID)
	}
	result, err := s.codeRulebooks.EvaluateStep(ctx, rb, thread, req, ownerID)
	return rulebook.Step{Name: stepName, Status: req.Status}, result, err
}

func buildCodeRulebookStepNotifications(
	rbName, threadID, stepID, stepName, ownerID string,
	thread *domain.Thread,
	req *domain.RecordEventCmd,
	verdicts []rulebook.Verdict,
	at time.Time,
) []domain.ValidationNotification {
	notifications := ruleViolations(rbName, verdicts)
	for i := range notifications {
		n := &notifications[i]
		n.NotificationID = uuid.New().String()
		n.ThreadID, n.StepID, n.StepName, n.OwnerID = threadID, stepID, stepName, ownerID
		n.RulebookName = thread.RulebookName
		n.StepStatus = req.Status
		n.Status = ValidationStatusViolated
		n.Timestamp = at
	}
	return notifications
}

func (s *NotificationService) applyPostStepCodeRuleActions(
	ctx context.Context,
	rb *rulebook.Bundle,
	thread *domain.Thread,
	threadID, stepID string,
	ruleStep rulebook.Step,
	result *rulebook.Result,
	at time.Time,
) {
	if nextErr := s.codeRulebooks.ApplyNextStepTransition(ctx, threadID, &ruleStep, result.NextSteps, at); nextErr != nil {
		s.logger.Warn("failed to update thread next steps", zap.String("thread_id", threadID), zap.Error(nextErr))
	}
	if result.CloseThread != nil {
		s.applyRuleCloseThread(ctx, threadID, result.CloseThread, at)
		return
	}
	s.scheduleStepAfterRules(ctx, rb, thread, stepID, ruleStep, at)
}

func (s *NotificationService) commitAndFinalizeCodeRulebookStep(
	ctx context.Context,
	rb *rulebook.Bundle,
	thread *domain.Thread,
	threadID, stepID, stepName, ownerID, idempKey, evalKey string,
	depth int,
	ruleStep rulebook.Step,
	result *rulebook.Result,
	notifications []domain.ValidationNotification,
	req *domain.RecordEventCmd,
	at time.Time,
	committer codeRulebookStepCommitter,
	canMergeCommit bool,
) {
	if canMergeCommit && s.jobDispatcher != nil {
		// Outbox: triggered job runs commit with the ruling, then start.
		runs := s.prepareStepJobRuns(ctx, thread, evalKey, stepID, stepName, depth, result.Triggers, result.CloseThread != nil, at)
		if s.processCodeRulebookCommit(ctx, committer, threadID, stepID, stepName, ownerID, idempKey, ruleStep, notifications, thread, req.Status, req, runs) {
			s.jobDispatcher.KickRuns(runs)
		} else {
			return
		}
		s.applyPostStepCodeRuleActions(ctx, rb, thread, threadID, stepID, ruleStep, result, at)
		return
	}
	if canMergeCommit {
		if !s.processCodeRulebookCommit(ctx, committer, threadID, stepID, stepName, ownerID, idempKey, ruleStep, notifications, thread, req.Status, req, nil) {
			return
		}
	} else {
		s.processValidationNotifications(ctx, threadID, stepID, stepName, ownerID, idempKey, notifications, openRulebookGraph(), thread, req.Status, req)
	}
	s.applyPostStepCodeRuleActions(ctx, rb, thread, threadID, stepID, ruleStep, result, at)
	s.dispatchRuleTriggers(ctx, thread, evalKey, string(rulebook.TriggerStep), stepID, stepName, depth, result.Triggers, at)
}

func (s *NotificationService) runCodeRulebookValidation(
	ctx context.Context,
	threadID, stepID, stepName, ownerID string,
	req *domain.RecordEventCmd,
	thread *domain.Thread,
) {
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
	// Resolve the same key for the rule log and archive, including unkeyed reports.
	event := *req
	if event.IdempotencyKey == "" {
		event.IdempotencyKey = stepID
	}
	req = &event
	ruleStep, result, err := s.evaluateCodeRulebookStep(ctx, rb, thread, stepName, ownerID, req, canMergeCommit)
	if err != nil {
		s.logger.Error("rulebook evaluation failed", zap.String("thread_id", threadID), zap.Error(err))
		s.finishWait(ctx, req, stepID, "unavailable", "Rules couldn't be checked", nil, false)
		return
	}

	req.RequiredSteps = result.RequiredSteps
	idempKey := req.IdempotencyKey
	at := recordEventTimestamp(req)
	notifications := buildCodeRulebookStepNotifications(rb.Name(), threadID, stepID, stepName, ownerID, thread, req, result.Verdicts, at)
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
	s.commitAndFinalizeCodeRulebookStep(ctx, rb, thread, threadID, stepID, stepName, ownerID, idempKey, evalKey, depth, ruleStep, result, notifications, req, at, committer, canMergeCommit)
}

// PerformCodeRulebookValidation checks a recorded step with the thread's code
// rulebook. When the step-state store supports single-CTE commits (PostgreSQL
// LiveStepStateRepository), step log append + state update + waitFor completion
// + pg_notify execute in one atomic round-trip; unit-test mocks without
// CommitCodeRulebookStep fall back to the multi-call path.
func (s *NotificationService) PerformCodeRulebookValidation(threadID, stepID, stepName, ownerID string, req *domain.RecordEventCmd, thread *domain.Thread) {
	submitted := s.submitThreadValidation(threadID, func(ctx context.Context) {
		s.runCodeRulebookValidation(ctx, threadID, stepID, stepName, ownerID, req, thread)
	})
	if !submitted {
		s.finishWait(context.Background(), req, stepID, "unavailable", "Validation worker unavailable; event has not been validated", nil, false)
		s.logger.Warn("validation worker unavailable", zap.String("thread_id", threadID), zap.String("step", stepName))
	}
}

type codeRulebookViolationSummary struct {
	hasCritical        bool
	existingViolations []domain.Violation
	finalStatus        string
	finalMessage       string
	violationType      string
	severity           string
	finalDetails       map[string]interface{}
}

func summarizeCodeRulebookViolations(stepName string, notifications []domain.ValidationNotification) codeRulebookViolationSummary {
	summary := codeRulebookViolationSummary{
		finalDetails: make(map[string]interface{}),
	}
	allViolations := make([]map[string]interface{}, 0, len(notifications))
	for _, notif := range notifications {
		allViolations = append(allViolations, map[string]interface{}{
			"type": notif.ViolationType, "severity": notif.Severity,
			"message": notif.Message, "details": notif.Details,
		})
		if notif.Severity == string(domain.SeverityCritical) {
			summary.hasCritical = true
			summary.existingViolations = append(summary.existingViolations, domain.Violation{
				Type:     notif.ViolationType,
				Severity: notif.Severity,
				Message:  notif.Message,
				Details:  notif.Details,
			})
		}
	}
	if len(allViolations) == 0 {
		summary.finalStatus = ValidationStatusPassed
		summary.finalMessage = fmt.Sprintf("Step %q completed successfully", stepName)
		return summary
	}
	summary.finalStatus = ValidationStatusViolated
	summary.severity = highestViolationSeverity(allViolations)
	if len(allViolations) == 1 {
		v := allViolations[0]
		summary.violationType = v["type"].(string)
		summary.severity = v["severity"].(string)
		summary.finalMessage = v["message"].(string)
		if details, ok := v["details"].(map[string]interface{}); ok {
			for k, val := range details {
				summary.finalDetails[k] = val
			}
		}
		return summary
	}
	summary.finalMessage = fmt.Sprintf("Step %q completed with %d violations", stepName, len(allViolations))
	summary.finalDetails["violations"] = allViolations
	return summary
}

func buildCodeRulebookCommitNotifications(
	threadID, stepID, stepName, ownerID, rulebookName, originalStatus, idempotencyKey string,
	reqContext map[string]string,
	summary codeRulebookViolationSummary,
	eventTimestamp time.Time,
) (domain.ValidationNotification, domain.ValidationNotification) {
	summary.finalDetails["idempotencyKey"] = idempotencyKey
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
		NotificationID:   uuid.New().String(),
		ThreadID:         threadID,
		StepID:           stepID,
		StepName:         stepName,
		OwnerID:          ownerID,
		RulebookName:     rulebookName,
		Source:           domain.NotificationSourceRule,
		StepStatus:       originalStatus,
		Status:           summary.finalStatus,
		ViolationType:    summary.violationType,
		Severity:         summary.severity,
		Message:          summary.finalMessage,
		Details:          summary.finalDetails,
		Timestamp:        eventTimestamp,
		NotificationType: domain.NotificationTypeRulePassed,
	}
	if summary.finalStatus == ValidationStatusViolated {
		validationNotif.NotificationType = domain.NotificationTypeRuleViolated
	}
	return executionNotif, validationNotif
}

func hasTerminalThreadViolation(violations []domain.Violation) (domain.Violation, bool) {
	for _, violation := range violations {
		if violation.Type == "thread_already_terminal" {
			return violation, true
		}
	}
	return domain.Violation{}, false
}

func (s *NotificationService) archiveCodeRulebookCommit(
	ctx context.Context,
	threadID, stepID, stepName, ownerID, idempotencyKey string,
	req *domain.RecordEventCmd,
	eventTimestamp time.Time,
	notifications []domain.ValidationNotification,
	result *domain.StepStateResult,
	hasCriticalViolation bool,
	executionNotif, validationNotif domain.ValidationNotification,
) {
	if validationNotif.Status == ValidationStatusViolated || validationNotif.Severity == string(domain.SeverityWarning) {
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
	s.archiveCodeRulebookStepSnapshot(ctx, threadID, stepID, stepName, ownerID, idempotencyKey, req, eventTimestamp, result)
	s.cacheManager.ClearThreadCache(threadID)
}

func (s *NotificationService) archiveCodeRulebookStepSnapshot(
	ctx context.Context,
	threadID, stepID, stepName, ownerID, idempotencyKey string,
	req *domain.RecordEventCmd,
	eventTimestamp time.Time,
	result *domain.StepStateResult,
) {
	firstSeenAt := result.FirstSeenAt
	if firstSeenAt == "" {
		firstSeenAt = eventTimestamp.Format(time.RFC3339Nano)
	}
	snapshot := buildStepStateSnapshot(stepID, threadID, stepName, idempotencyKey, result.Status, ownerID, req, result.RetryCount, firstSeenAt, extractStepName(result.PreviousStep), eventTimestamp)
	if result.Status == StepStatusSuccess && !result.HasCriticalViolation {
		snapshot.SuccessOrder = result.SuccessOrder
		if rawCtx, marshalErr := json.Marshal(req.Context); marshalErr == nil {
			snapshot.SuccessContext = string(rawCtx)
		}
	}
	if err := s.activityRepo.ArchiveStepState(ctx, snapshot); err != nil {
		s.logger.Error("failed to archive step state", zap.Error(err))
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
	summary := summarizeCodeRulebookViolations(stepName, notifications)
	eventTimestamp := recordEventTimestamp(req)
	params := buildValidateStepParams(threadID, stepID, stepName, idempotencyKey, originalStatus, ownerID, false, summary.existingViolations, openRulebookGraph(), eventTimestamp)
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
		Decision:     summary.finalStatus,
		Message:      fmt.Sprintf("Rulebook validation %s (reported execution: %s)", summary.finalStatus, originalStatus),
		Violations:   summary.existingViolations,
	}

	result, err := committer.CommitCodeRulebookStep(ctx, params, ruleStep, waitResult, true)
	if err == nil && result.AlreadyCommitted {
		return false
	}
	if err != nil {
		s.finishWait(ctx, req, stepID, "unavailable", "Validation storage unavailable", nil, false)
		s.logger.Error("error committing code rulebook step", zap.Error(err))
		return false
	}
	if terminalViolation, ok := hasTerminalThreadViolation(result.Violations); ok {
		s.finishWait(ctx, req, stepID, "violated", terminalViolation.Message, result.Violations, true)
		return false
	}

	if len(result.GrantRequirements) > 0 {
		var combined rulebook.Result
		combined.AddRequirements(result.GrantRequirements)
		combined.AddRequirements(req.RequiredSteps)
		req.RequiredSteps = combined.RequiredSteps
	}
	executionNotif, validationNotif := buildCodeRulebookCommitNotifications(
		threadID, stepID, stepName, ownerID, thread.RulebookName, originalStatus, idempotencyKey, req.Context, summary, eventTimestamp,
	)
	s.archiveCodeRulebookCommit(ctx, threadID, stepID, stepName, ownerID, idempotencyKey, req, eventTimestamp, notifications, result, summary.hasCritical, executionNotif, validationNotif)
	return true
}

func (s *ThreadService) applyCodeCanDeniedVerdicts(
	ctx context.Context,
	rbName string,
	req domain.WaitRequest,
	owner string,
	thread *domain.Thread,
	verdicts []rulebook.Verdict,
	reply *domain.WaitResult,
) *domain.WaitResult {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, v := range verdicts {
		if v.Outcome != rulebook.OutcomeDenied {
			continue
		}
		details := map[string]interface{}{"rule": v.Rule, "rulebook": rbName}
		if v.SourceRulebook != "" && v.SourceRulebook != rbName {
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
	reply.Message = reply.Violations[0].Message
	return reply
}

func codeCanErrorMessage(verdicts []rulebook.Verdict) string {
	for _, v := range verdicts {
		if v.Outcome == rulebook.OutcomeError {
			return fmt.Sprintf("Rule %q couldn't run: %s", v.Rule, v.Message)
		}
	}
	return "Rules couldn't be checked"
}

type grantLookup interface {
	LookupGrant(ctx context.Context, req domain.WaitRequest, owner string, requireEvidence bool) (*domain.WaitResult, error)
}

// If resolution failed, there may be no inputs. Retain the pinned scope
// so that only readers of those profiles can see the diagnostic.
func decisionTeams(rb *rulebook.Bundle, step string, inputs []domain.ResolvedProfileInput) []string {
	if len(inputs) > 0 {
		return nil
	}
	var ids []string
	for _, m := range rb.MatchingBeforeProfileReads(step) {
		id := m.Read.ProfileTeamID
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

func buildProfileDecisionRecord(rb *rulebook.Bundle, req domain.WaitRequest, owner string, thread *domain.Thread, decision string, asOf time.Time, stepCount int, inputs []domain.ResolvedProfileInput, verdicts []rulebook.Verdict, msg string) domain.ProfileDecisionRecord {
	if inputs == nil {
		inputs = []domain.ResolvedProfileInput{}
	}
	if verdicts == nil {
		verdicts = []rulebook.Verdict{}
	}
	stepCtx := req.Context
	if stepCtx == nil {
		stepCtx = map[string]any{}
	}
	return domain.ProfileDecisionRecord{
		ThreadID: thread.ID, InvocationID: req.InvocationID, StepName: req.StepName, Actor: owner,
		Decision: decision, RulebookName: rb.Name(), RulebookVersion: rb.Root.Version,
		MemberVersions: memberVersionsMap(rb), AsOf: asOf.UTC(), StepCount: stepCount,
		StepContext: stepCtx, Inputs: inputs, Verdicts: verdicts, Message: msg,
		ProfileTeamIDs: decisionTeams(rb, req.StepName, inputs),
	}
}

func (s *ThreadService) recordBestEffortProfileDecision(ctx context.Context, rec domain.ProfileDecisionRecord) {
	if err := s.codeRulebooks.RecordProfileDecision(ctx, rec); err != nil && s.logger != nil {
		s.logger.Warn("failed to record profile decision", zap.String("thread_id", rec.ThreadID), zap.String("step", rec.StepName), zap.Error(err))
	}
}

func (s *ThreadService) lookupExistingProfileGrant(ctx context.Context, req domain.WaitRequest, owner string, reply *domain.WaitResult, hasProfileReads bool) (*domain.WaitResult, bool) {
	if !hasProfileReads || req.InvocationID == "" {
		return nil, false
	}
	gl, ok := s.waitRepo.(grantLookup)
	if !ok {
		return nil, false
	}
	existing, err := gl.LookupGrant(ctx, req, owner, !s.codeRulebooks.ObserveProfileDecisions())
	if err != nil {
		reply.Decision, reply.Message = "unavailable", "Live validation state unavailable"
		return reply, true
	}
	return existing, existing != nil
}

func (s *ThreadService) handleCodeCanBeforeError(ctx context.Context, rb *rulebook.Bundle, req domain.WaitRequest, owner string, thread *domain.Thread, reply *domain.WaitResult, hasProfileReads bool, err error) *domain.WaitResult {
	if s.logger != nil {
		s.logger.Warn("before-rule evaluation unavailable", zap.String("thread_id", thread.ID), zap.String("step", req.StepName), zap.Error(err))
	}
	reply.Decision, reply.Message = "unavailable", "Rules couldn't be checked"
	var profErr *ProfileDecisionError
	if errors.As(err, &profErr) && profErr.Message != "" {
		reply.Message = profErr.Message
	}
	if hasProfileReads {
		asOf := s.codeRulebooks.decisionNow().UTC().Truncate(time.Microsecond)
		s.recordBestEffortProfileDecision(ctx, buildProfileDecisionRecord(rb, req, owner, thread, "unavailable", asOf, 0, nil, nil, reply.Message))
	}
	return reply
}

type codeCanProfileOutcome struct {
	snap     *ProfileDecisionSnapshot
	verdicts []rulebook.Verdict
	decision string // "allowed", "observed_denied", or "observed_unavailable"
	message  string
}

func profileRuleKey(rb string, ver int, rule string) string {
	return fmt.Sprintf("%s\x00%d\x00%s", rb, ver, rule)
}

func profileRuleKeySet(matched []rulebook.MatchedProfileRead) map[string]bool {
	set := make(map[string]bool, len(matched))
	for _, m := range matched {
		set[profileRuleKey(m.Rulebook, m.RulebookVersion, m.Rule)] = true
	}
	return set
}

func partitionProfileVerdicts(verdicts []rulebook.Verdict, profileRules map[string]bool) (enforced, profile []rulebook.Verdict) {
	for _, v := range verdicts {
		if profileRules[profileRuleKey(v.SourceRulebook, v.SourceVersion, v.Rule)] {
			profile = append(profile, v)
		} else {
			enforced = append(enforced, v)
		}
	}
	return enforced, profile
}

func firstVerdictWithOutcome(verdicts []rulebook.Verdict, outcome string) (string, bool) {
	for _, v := range verdicts {
		if v.Outcome == outcome {
			return v.Message, true
		}
	}
	return "", false
}

func classifyProfileOutcome(snap *ProfileDecisionSnapshot, profileVerdicts []rulebook.Verdict) (decision, msg string) {
	if snap != nil && snap.ObserveError != "" {
		return "unavailable", snap.ObserveError
	}
	if deniedMsg, ok := firstVerdictWithOutcome(profileVerdicts, rulebook.OutcomeDenied); ok {
		return "denied", deniedMsg
	}
	if _, ok := firstVerdictWithOutcome(profileVerdicts, rulebook.OutcomeError); ok {
		return "unavailable", codeCanErrorMessage(profileVerdicts)
	}
	return "allowed", ""
}

func (s *ThreadService) evaluateCodeCanObservedBefore(ctx context.Context, rb *rulebook.Bundle, enforced []rulebook.Verdict, req domain.WaitRequest, owner string, thread *domain.Thread, reply *domain.WaitResult, observed *codeCanProfileOutcome) (*domain.WaitResult, *codeCanProfileOutcome, bool) {
	snap := observed.snap
	if _, ok := firstVerdictWithOutcome(enforced, rulebook.OutcomeDenied); ok {
		denied := s.applyCodeCanDeniedVerdicts(ctx, rb.Name(), req, owner, thread, enforced, reply)
		s.recordBestEffortProfileDecision(ctx, buildProfileDecisionRecord(rb, req, owner, thread, "denied", snap.AsOf, snap.StepCount, snap.Inputs, observed.verdicts, denied.Message))
		return denied, nil, true
	}
	if _, ok := firstVerdictWithOutcome(enforced, rulebook.OutcomeError); ok {
		reply.Decision, reply.Message = "unavailable", codeCanErrorMessage(enforced)
		s.recordBestEffortProfileDecision(ctx, buildProfileDecisionRecord(rb, req, owner, thread, "unavailable", snap.AsOf, snap.StepCount, snap.Inputs, observed.verdicts, reply.Message))
		return reply, nil, true
	}
	if observed.decision != "allowed" {
		observed.decision = "observed_" + observed.decision
	}
	return nil, observed, false
}

func (s *ThreadService) evaluateCodeCanEnforcedBefore(ctx context.Context, rb *rulebook.Bundle, req domain.WaitRequest, owner string, thread *domain.Thread, reply *domain.WaitResult, result *rulebook.Result, snap *ProfileDecisionSnapshot) (*domain.WaitResult, *codeCanProfileOutcome, bool) {
	switch result.Decision {
	case rulebook.DecisionDeny:
		denied := s.applyCodeCanDeniedVerdicts(ctx, rb.Name(), req, owner, thread, result.Verdicts, reply)
		if snap != nil {
			s.recordBestEffortProfileDecision(ctx, buildProfileDecisionRecord(rb, req, owner, thread, "denied", snap.AsOf, snap.StepCount, snap.Inputs, result.Verdicts, denied.Message))
		}
		return denied, nil, true
	case rulebook.DecisionError:
		reply.Decision, reply.Message = "unavailable", codeCanErrorMessage(result.Verdicts)
		if snap != nil {
			s.recordBestEffortProfileDecision(ctx, buildProfileDecisionRecord(rb, req, owner, thread, "unavailable", snap.AsOf, snap.StepCount, snap.Inputs, result.Verdicts, reply.Message))
		}
		return reply, nil, true
	}
	if snap == nil {
		return nil, nil, false
	}
	return nil, &codeCanProfileOutcome{snap: snap, verdicts: result.Verdicts, decision: "allowed"}, false
}

func (s *ThreadService) measureProfileDecision(start time.Time, matched []rulebook.MatchedProfileRead, result *rulebook.Result, snap *ProfileDecisionSnapshot, err error) ([]rulebook.Verdict, *codeCanProfileOutcome) {
	if len(matched) == 0 || (snap == nil && err == nil) {
		return nil, nil
	}
	elapsed := time.Since(start).Seconds()
	mode := "enforce"
	if s.codeRulebooks.ObserveProfileDecisions() {
		mode = "observe"
	}
	if err != nil || result == nil {
		metrics.ProfileDecisionDuration.WithLabelValues(mode, "unavailable").Observe(elapsed)
		return nil, nil
	}
	enforced, profile := partitionProfileVerdicts(result.Verdicts, profileRuleKeySet(matched))
	outcome, msg := classifyProfileOutcome(snap, profile)
	metrics.ProfileDecisionDuration.WithLabelValues(mode, outcome).Observe(elapsed)
	if mode == "enforce" {
		return nil, nil
	}
	return enforced, &codeCanProfileOutcome{snap: snap, verdicts: result.Verdicts, decision: outcome, message: msg}
}

func (s *ThreadService) evaluateCodeCanBeforeWithSnapshot(ctx context.Context, rb *rulebook.Bundle, matched []rulebook.MatchedProfileRead, req domain.WaitRequest, owner string, thread *domain.Thread, reply *domain.WaitResult) (*domain.WaitResult, *codeCanProfileOutcome, bool) {
	if !thread.AcceptsSteps() {
		reply.Message = "Thread is not active"
		return reply, nil, true
	}
	var start time.Time
	if len(matched) > 0 {
		start = time.Now()
	}
	result, snap, err := s.codeRulebooks.EvaluateBeforeWithSnapshot(ctx, rb, thread, req.StepName, owner, req.Context)
	enforced, observed := s.measureProfileDecision(start, matched, result, snap, err)
	if err != nil {
		return s.handleCodeCanBeforeError(ctx, rb, req, owner, thread, reply, len(matched) > 0, err), nil, true
	}
	reply.GrantRequirements = result.RequiredSteps
	if len(result.NextSteps) > 0 {
		reply.NextSteps = result.NextSteps
	}
	if observed != nil {
		return s.evaluateCodeCanObservedBefore(ctx, rb, enforced, req, owner, thread, reply, observed)
	}
	return s.evaluateCodeCanEnforcedBefore(ctx, rb, req, owner, thread, reply, result, snap)
}

func (s *ThreadService) evaluateCodeCanBefore(ctx context.Context, rb *rulebook.Bundle, req domain.WaitRequest, owner string, thread *domain.Thread, reply *domain.WaitResult) (*domain.WaitResult, bool) {
	early, _, stop := s.evaluateCodeCanBeforeWithSnapshot(ctx, rb, rb.MatchingBeforeProfileReads(req.StepName), req, owner, thread, reply)
	return early, stop
}

func (s *ThreadService) logObservedProfileDecision(threadID, stepName, rulebookName, decision, msg string) {
	if s.logger != nil && decision != "allowed" {
		s.logger.Warn("profile-backed before rule observed without enforcement",
			zap.String("thread_id", threadID), zap.String("step", stepName),
			zap.String("rulebook", rulebookName), zap.String("decision", decision), zap.String("message", msg))
	}
}

type profileGrantClaimer interface {
	ClaimProfileGrant(context.Context, domain.WaitRequest, string, domain.ProfileDecisionRecord) (*domain.WaitResult, error)
}

func (s *ThreadService) claimCodeCan(ctx context.Context, rb *rulebook.Bundle, req domain.WaitRequest, owner string, thread *domain.Thread, outcome *codeCanProfileOutcome) (*domain.WaitResult, error) {
	if outcome == nil {
		return s.waitRepo.Claim(ctx, req, owner)
	}
	snap := outcome.snap
	rec := buildProfileDecisionRecord(rb, req, owner, thread, outcome.decision, snap.AsOf, snap.StepCount, snap.Inputs, outcome.verdicts, outcome.message)
	if !s.codeRulebooks.ObserveProfileDecisions() {
		store, ok := s.waitRepo.(profileGrantClaimer)
		if !ok {
			return nil, errors.New("atomic profile grants unavailable")
		}
		return store.ClaimProfileGrant(ctx, req, owner, rec)
	}
	// Observation must not block an otherwise valid grant on an audit write.
	grant, err := s.waitRepo.Claim(ctx, req, owner)
	if err != nil || grant.Decision != "allowed" {
		return grant, err
	}
	if rec.Decision == "allowed" {
		rec.Message = grant.Message
	}
	s.logObservedProfileDecision(thread.ID, req.StepName, rb.Name(), rec.Decision, rec.Message)
	s.recordBestEffortProfileDecision(ctx, rec)
	return grant, nil
}

func carryNextSteps(dst, src *domain.WaitResult) {
	if len(src.NextSteps) > 0 && len(dst.NextSteps) == 0 {
		dst.NextSteps = src.NextSteps
	}
}

// handleCodeCan answers a `can` request with the thread's `before` rules (judging
// the step data in req.Context), then reserves the step for the invocation.
func (s *ThreadService) handleCodeCan(ctx context.Context, req domain.WaitRequest, owner string, thread *domain.Thread, reply *domain.WaitResult) *domain.WaitResult {
	rb, err := s.codeRulebooks.ForThread(ctx, thread)
	if err != nil {
		reply.Decision, reply.Message = "unavailable", "Rulebook unavailable"
		return reply
	}
	var matched []rulebook.MatchedProfileRead
	if !req.Cancel {
		matched = rb.MatchingBeforeProfileReads(req.StepName)
	}
	if existing, stop := s.lookupExistingProfileGrant(ctx, req, owner, reply, len(matched) > 0); stop {
		return existing
	}
	var outcome *codeCanProfileOutcome
	if !req.Cancel {
		var earlyReply *domain.WaitResult
		var stop bool
		if earlyReply, outcome, stop = s.evaluateCodeCanBeforeWithSnapshot(ctx, rb, matched, req, owner, thread, reply); stop {
			return earlyReply
		}
	}
	req.GrantRequirements = reply.GrantRequirements
	claimResult, err := s.claimCodeCan(ctx, rb, req, owner, thread, outcome)
	if err != nil {
		reply.Decision, reply.Message = "unavailable", "Live validation state unavailable"
		if outcome != nil {
			reply.Message = "Decision storage unavailable"
		}
		return reply
	}
	carryNextSteps(claimResult, reply)
	return claimResult
}

func mergeCodeRulebookNotificationDetails(base map[string]interface{}, extra map[string]interface{}) map[string]interface{} {
	if extra == nil {
		return base
	}
	details := make(map[string]interface{}, len(base)+len(extra))
	for k, val := range base {
		details[k] = val
	}
	for k, val := range extra {
		details[k] = val
	}
	return details
}

func (s *ThreadService) archiveAndPublishGlobalViolations(
	ctx context.Context,
	threadID string,
	base domain.ValidationNotification,
	violations []domain.ValidationNotification,
	extraDetails map[string]interface{},
	hashErrLog, archiveErrLog string,
) {
	archived := make([]domain.ValidationNotification, 0, len(violations))
	hasCritical := false
	for _, v := range violations {
		n := base
		n.NotificationID = uuid.New().String()
		n.Status = ValidationStatusViolated
		n.NotificationType = domain.NotificationTypeRuleViolated
		n.ViolationType, n.Severity, n.Message = v.ViolationType, v.Severity, v.Message
		n.Details = mergeCodeRulebookNotificationDetails(v.Details, extraDetails)
		if n.Severity == string(domain.SeverityCritical) {
			hasCritical = true
		}
		archived = append(archived, n)
		if err := s.notificationService.archiveNotification(ctx, n); err != nil {
			s.logger.Error(hashErrLog, zap.String("thread_id", threadID), zap.Error(err))
		}
		s.notificationService.submitNotificationJob(n)
	}
	if s.notificationService.activityRepo != nil && len(archived) > 0 {
		if err := s.notificationService.activityRepo.ArchiveValidationResults(ctx, threadID, "global", "global", "", archived, ValidationStatusViolated, hasCritical); err != nil {
			s.logger.Error(archiveErrLog, zap.String("thread_id", threadID), zap.Error(err))
		}
	}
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
	s.archiveAndPublishGlobalViolations(ctx, thread.ID, base, violations, nil, "failed to archive hashed thread-end violation", "failed to archive thread-end validation results")
}

func buildJobOutcomeFromRun(run domain.JobRun) rulebook.JobOutcome {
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
	return rulebook.JobOutcome{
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
}

func (s *ThreadService) publishJobOutcomeVerdicts(
	ctx context.Context,
	rbName string,
	thread *domain.Thread,
	run domain.JobRun,
	eventName string,
	verdicts []rulebook.Verdict,
	at time.Time,
) {
	base := domain.ValidationNotification{
		ThreadID:     thread.ID,
		StepName:     "global",
		OwnerID:      "job:" + run.JobName,
		RulebookName: thread.RulebookName,
		StepStatus:   string(thread.Status),
		Timestamp:    at,
		Source:       domain.NotificationSourceRule,
	}
	violations := ruleViolations(rbName, verdicts)
	if len(violations) == 0 {
		n := base
		n.NotificationID = uuid.New().String()
		n.Status = ValidationStatusPassed
		n.NotificationType = domain.NotificationTypeRulePassed
		n.Severity = string(domain.SeverityInfo)
		n.Message = fmt.Sprintf("Job %s %s: all %s rules passed", run.JobName, run.Status, eventName)
		n.Details = map[string]interface{}{"rulebook": rbName, "job": run.JobName, "runId": run.ID}
		s.notificationService.submitNotificationJob(n)
		return
	}
	jobDetails := map[string]interface{}{"job": run.JobName, "runId": run.ID, "event": eventName}
	s.archiveAndPublishGlobalViolations(ctx, thread.ID, base, violations, jobDetails, "failed to archive hashed job-outcome violation", "failed to archive job outcome results")
}

func (s *ThreadService) loadJobOutcomeThreadAndRulebook(ctx context.Context, run domain.JobRun) (*domain.Thread, *rulebook.Bundle, bool) {
	if s == nil || s.notificationService == nil || s.codeRulebooks == nil || run.TriggerThreadID == "" {
		return nil, nil, false
	}
	thread, err := s.GetThread(run.TriggerThreadID)
	if err != nil || thread == nil || thread.RulebookName == "" {
		return nil, nil, false
	}
	rb, err := s.codeRulebooks.ForThread(ctx, thread)
	if err != nil {
		s.logger.Warn("rulebook unavailable for job outcome", zap.String("thread_id", thread.ID), zap.Error(err))
		return nil, nil, false
	}
	return thread, rb, true
}

// PublishJobOutcome runs `$job.*` rules on the thread whose rule
// triggered run, once the run has completed or failed for good. Violations are
// published and archived like thread-end verdicts; jobs these rules
// trigger carry the run's causation depth + 1.
func (s *ThreadService) PublishJobOutcome(ctx context.Context, run domain.JobRun) {
	thread, rb, ok := s.loadJobOutcomeThreadAndRulebook(ctx, run)
	if !ok {
		return
	}
	result, err := s.codeRulebooks.EvaluateJobEvent(ctx, rb, thread, buildJobOutcomeFromRun(run))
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
	s.publishJobOutcomeVerdicts(ctx, rb.Name(), thread, run, eventName, result.Verdicts, at)
}

func (s *NotificationService) scheduleRulebookMaxDuration(ctx context.Context, rb *rulebook.Bundle, thread *domain.Thread, startedAt time.Time) {
	if rb.Root.Rulebook == nil {
		return
	}
	maxDur := rb.Root.Rulebook.MaxDurationValue()
	if maxDur <= 0 {
		return
	}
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

func (s *NotificationService) scheduleMemberStartAfterRules(ctx context.Context, m rulebook.VersionedRulebook, thread *domain.Thread, startedAt time.Time) {
	if m.Rulebook == nil {
		return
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
	s.scheduleRulebookMaxDuration(ctx, rb, thread, startedAt)
	for _, m := range rb.Members {
		s.scheduleMemberStartAfterRules(ctx, m, thread, startedAt)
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

func (s *NotificationService) loadAfterTimeoutRulebook(ctx context.Context, event domain.TimeoutEvent) (*domain.Thread, *rulebook.Bundle, bool, error) {
	if s.codeRulebooks == nil || s.threadRepo == nil {
		return nil, nil, false, nil
	}
	thread, err := s.threadRepo.Get(ctx, event.ThreadID, domain.ThreadReadOptions{WriteBack: true})
	if err != nil || thread == nil {
		return nil, nil, false, nil
	}
	if !thread.AcceptsSteps() || thread.RulebookName == "" {
		return nil, nil, false, nil
	}
	rb, err := s.codeRulebooks.ForThread(ctx, thread)
	if err != nil {
		return nil, nil, false, fmt.Errorf("load rulebook for after timer: %w", err)
	}
	return thread, rb, true, nil
}

func parseAfterTimeoutMetadata(event domain.TimeoutEvent) (ruleName, sourceRulebook, triggerStepID string, triggerStep *rulebook.Step) {
	ruleName, _ = event.Metadata["rule_name"].(string)
	sourceRulebook, _ = event.Metadata["source_rulebook"].(string)
	triggerStepID, _ = event.Metadata["trigger_step_id"].(string)
	if rawStep, ok := event.Metadata["trigger_step"].(string); ok && rawStep != "" {
		var parsed rulebook.Step
		if json.Unmarshal([]byte(rawStep), &parsed) == nil {
			triggerStep = &parsed
		}
	}
	return ruleName, sourceRulebook, triggerStepID, triggerStep
}

func enrichAfterTimeoutViolations(violations []domain.ValidationNotification, thread *domain.Thread, event domain.TimeoutEvent, triggerStepID, stepName string) bool {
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
	return hasCritical
}

func (s *NotificationService) publishAfterTimeoutViolations(
	ctx context.Context,
	threadID, triggerStepID, stepName string,
	event domain.TimeoutEvent,
	violations []domain.ValidationNotification,
	hasCritical bool,
) {
	if s.activityRepo != nil {
		if err := s.activityRepo.ArchiveValidationResults(ctx, threadID, triggerStepID, stepName, event.ID, violations, ValidationStatusViolated, hasCritical); err != nil {
			s.logger.Error("failed to archive after-rule violation", zap.String("thread_id", threadID), zap.Error(err))
		}
	}
	for _, n := range violations {
		if err := s.archiveNotification(ctx, n); err != nil {
			s.logger.Error("failed to archive hashed after-rule violation", zap.String("thread_id", threadID), zap.Error(err))
		}
		if s.notificationPool != nil {
			s.submitNotificationJob(n)
		} else if s.natsPublisher != nil {
			_ = s.natsPublisher.PublishNotification(ctx, n)
		}
	}
}

func (s *NotificationService) applyAfterTimeoutNextSteps(ctx context.Context, threadID string, nextSteps []rulebook.NextStepExpectation, at time.Time) {
	if len(nextSteps) == 0 {
		return
	}
	if nextErr := s.codeRulebooks.ApplyNextStepTransition(ctx, threadID, nil, nextSteps, at); nextErr != nil {
		s.logger.Warn("failed to update thread next steps from after rule", zap.String("thread_id", threadID), zap.Error(nextErr))
	}
}

func (s *NotificationService) recordAfterTimeoutViolations(
	ctx context.Context,
	thread *domain.Thread,
	event domain.TimeoutEvent,
	triggerStepID string,
	violations []domain.ValidationNotification,
) {
	stepName := event.FromStep
	if stepName == "" {
		stepName = "global"
	}
	hasCritical := enrichAfterTimeoutViolations(violations, thread, event, triggerStepID, stepName)
	s.publishAfterTimeoutViolations(ctx, thread.ID, triggerStepID, stepName, event, violations, hasCritical)
}

// EvaluateCodeRulebookAfterTimeout runs the scheduled code-rulebook `after` rule
// when its deadline expires, archiving and publishing any resulting violations.
func (s *NotificationService) EvaluateCodeRulebookAfterTimeout(ctx context.Context, event domain.TimeoutEvent) (bool, error) {
	thread, rb, ok, err := s.loadAfterTimeoutRulebook(ctx, event)
	if err != nil || !ok {
		return false, err
	}
	ruleName, sourceRulebook, triggerStepID, triggerStep := parseAfterTimeoutMetadata(event)

	result, err := s.codeRulebooks.EvaluateAfter(ctx, rb, thread, sourceRulebook, ruleName, triggerStep, event.DeadlineAt)
	if err != nil {
		return false, fmt.Errorf("evaluate after rule %q: %w", ruleName, err)
	}
	deadlineUTC := event.DeadlineAt.UTC()
	s.applyAfterTimeoutNextSteps(ctx, thread.ID, result.NextSteps, deadlineUTC)
	depth := s.causationDepthForStep(triggerStepID, nil)
	violations := ruleViolations(rb.Name(), result.Verdicts)
	hasViolations := len(violations) > 0
	if hasViolations {
		s.recordAfterTimeoutViolations(ctx, thread, event, triggerStepID, violations)
	}
	if result.CloseThread != nil {
		s.applyRuleCloseThread(ctx, thread.ID, result.CloseThread, deadlineUTC)
	}
	s.dispatchRuleTriggers(ctx, thread, event.ID, string(rulebook.TriggerAfter), triggerStepID, event.FromStep, depth, result.Triggers, deadlineUTC)
	if hasViolations && s.cacheManager != nil {
		s.cacheManager.ClearThreadCache(thread.ID)
	}
	return hasViolations, nil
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
