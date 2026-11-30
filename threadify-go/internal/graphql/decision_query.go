package graphql

import (
	"context"
	"fmt"
	"strings"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/graphql/scalars"
	"github.com/threadify/engine/pkg/rulebook"
)

func optionalString(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}

func (r *queryResolver) evaluateCan(ctx context.Context, threadID string, action, goal *string, _ scalars.JSON) (*domain.CanDecision, error) {
	auth, err := getUserInfoFromContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("authentication required: %w", err)
	}
	thread, err := r.threadRepo.GetThreadWithPermissionCheck(ctx, threadID, auth.CompanyID)
	if err != nil {
		return nil, fmt.Errorf("thread unavailable: %w", err)
	}
	access, err := r.threadAccessService.CheckThreadAccess(ctx, threadID, auth.OwnerID, "thread.write.*", thread)
	if err != nil || !access {
		return nil, fmt.Errorf("thread write access required")
	}
	stepName := optionalString(action)
	if stepName == "" {
		stepName = optionalString(goal)
	}
	if stepName == "" {
		return nil, fmt.Errorf("action is required")
	}
	decision := &domain.CanDecision{
		ThreadID:       threadID,
		StepName:       stepName,
		MatchedBy:      "exact",
		RequiredSteps:  []string{},
		SatisfiedSteps: []string{},
		MissingSteps:   []string{},
	}
	if thread.Status != domain.ThreadStatusActive {
		decision.Allowed = false
		decision.Status = "denied"
		decision.Reason = fmt.Sprintf("thread is %s", thread.Status)
		return decision, nil
	}
	if thread.ContractName == "" || r.codeRulebooks == nil {
		decision.Allowed = true
		decision.Status = "allowed"
		decision.Reason = "thread has no rulebook constraints"
		return decision, nil
	}
	rb, err := r.codeRulebooks.ForThread(ctx, thread)
	if err != nil {
		return nil, fmt.Errorf("rulebook unavailable: %w", err)
	}
	result, err := r.codeRulebooks.EvaluateBefore(ctx, rb, thread, stepName, auth.OwnerID)
	if err != nil {
		return nil, fmt.Errorf("rulebook evaluation failed: %w", err)
	}
	switch result.Decision {
	case rulebook.DecisionDeny:
		decision.Allowed = false
		decision.Status = "denied"
		for _, v := range result.Verdicts {
			if v.Outcome == rulebook.OutcomeDenied {
				decision.Reason = v.Message
				break
			}
		}
		if decision.Reason == "" {
			decision.Reason = "denied by rulebook"
		}
	case rulebook.DecisionError:
		decision.Allowed = false
		decision.Status = "unavailable"
		decision.Reason = "rulebook evaluation error"
	default:
		decision.Allowed = true
		decision.Status = "allowed"
		decision.Reason = "all rulebook constraints are satisfied"
	}
	return decision, nil
}

func (r *queryResolver) evaluateShould(ctx context.Context, threadID string, action, goal *string) (*domain.ShouldDecision, error) {
	can, err := r.evaluateCan(ctx, threadID, action, goal, nil)
	if err != nil {
		return nil, err
	}
	result := &domain.ShouldDecision{
		ThreadID:       threadID,
		StepName:       can.StepName,
		Eligible:       can.Allowed,
		Recommendation: "unavailable",
		Reason:         can.Reason,
	}
	if !can.Allowed {
		result.Recommendation = "no"
		return result, nil
	}
	if r.classifier == nil {
		result.Reason = "classifier is not configured; action is eligible"
		return result, nil
	}
	result.Reason = "action is eligible under the thread's rulebook"
	return result, nil
}

func (r *queryResolver) evaluateNext(ctx context.Context, threadID string) (*domain.NextDecision, error) {
	auth, err := getUserInfoFromContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("authentication required: %w", err)
	}
	thread, err := r.threadRepo.GetThreadWithPermissionCheck(ctx, threadID, auth.CompanyID)
	if err != nil {
		return nil, fmt.Errorf("thread unavailable: %w", err)
	}
	access, err := r.threadAccessService.CheckThreadAccess(ctx, threadID, auth.OwnerID, "thread.write.*", thread)
	if err != nil || !access {
		return nil, fmt.Errorf("thread write access required")
	}
	return &domain.NextDecision{ThreadID: threadID, Paths: []*domain.NextPath{}}, nil
}
