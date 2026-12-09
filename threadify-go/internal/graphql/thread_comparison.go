package graphql

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	shderrors "threadify-go/shared/errors"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/graphql/generated"
	"github.com/threadify/engine/internal/service"
	apperrors "github.com/threadify/engine/internal/utils/errors"
	"github.com/threadify/engine/pkg/rulebook"
)

func (r *queryResolver) threadComparisonFlowQuery(ctx context.Context, threadID string) (*generated.ThreadComparisonFlow, error) {
	authContext, err := getUserInfoFromContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("authentication required: %w", err)
	}
	if r.threadRepo == nil {
		return nil, apperrors.NewInternalError("Thread repository not available", nil)
	}

	thread, err := r.threadRepo.GetThreadWithPermissionCheck(ctx, threadID, authContext.CompanyID)
	if err != nil {
		if errors.Is(err, shderrors.ErrAccessDenied) {
			return nil, fmt.Errorf("access denied: you don't have permission to view this thread")
		}
		if apperrors.IsNotFound(err) {
			return nil, err
		}
		return nil, fmt.Errorf("failed to get thread: %w", err)
	}

	// 1. Load steps using the same hot/cold permission-checked path as Thread.steps.
	steps, err := r.loadComparisonSteps(ctx, thread, authContext.OwnerID, authContext.CompanyID)
	if err != nil {
		return nil, err
	}

	// 2. Load thread notifications (for rule verdicts and violations).
	var notifications []domain.ThreadNotification
	if r.notificationRepo != nil {
		notifs, notifErr := r.notificationRepo.GetThreadNotifications(ctx, thread.ID, &domain.ThreadNotificationQueryOptions{
			ThreadID: thread.ID,
			Limit:    500,
		})
		if notifErr == nil {
			notifications = make([]domain.ThreadNotification, 0, len(notifs))
			for _, n := range notifs {
				if n != nil {
					notifications = append(notifications, *n)
				}
			}
		}
	}

	// 3. Load pinned rulebook bundle (root + transitive imports), denials, omitted steps, and active nextSteps.
	var (
		bundle       *rulebook.Bundle
		denials      []rulebook.StepDenial
		omittedSteps map[string]int64
		nextSteps    []rulebook.NextStepExpectation
	)
	if r.codeRulebooks != nil {
		if thread.ContractName != "" {
			if b, bErr := r.codeRulebooks.ForThread(ctx, thread); bErr == nil {
				bundle = b
			}
		}
		if d, dErr := r.codeRulebooks.ListDenials(ctx, thread.ID); dErr == nil {
			denials = d
		}
		if o, oErr := r.codeRulebooks.GetOmittedSteps(ctx, thread.ID); oErr == nil {
			omittedSteps = o
		}
		if ns, nErr := r.codeRulebooks.GetNextSteps(ctx, thread.ID); nErr == nil {
			nextSteps = ns
		}
	}

	// 4. Load workflow runs triggered by this thread and specs for referenced/run workflows.
	var (
		workflowRuns  []domain.WorkflowRun
		workflowSpecs map[string]service.ComparisonWorkflowSpec
	)
	if r.workflows != nil {
		if code, body := r.workflows.ListRuns(ctx, authContext.CompanyID, domain.WorkflowRunFilter{
			ThreadID: thread.ID,
			Limit:    100,
		}); code == 200 {
			if m, ok := body.(map[string]any); ok {
				if runs, ok := m["runs"].([]domain.WorkflowRun); ok {
					workflowRuns = runs
				}
			}
		}

		wfNamesSet := map[string]struct{}{}
		if bundle != nil {
			for _, m := range bundle.Members {
				if m.Rulebook == nil {
					continue
				}
				for _, rule := range m.Rulebook.Rules {
					for _, wfName := range rule.Triggers {
						if trimmed := strings.TrimSpace(wfName); trimmed != "" {
							wfNamesSet[trimmed] = struct{}{}
						}
					}
				}
			}
		}
		for _, run := range workflowRuns {
			if trimmed := strings.TrimSpace(run.WorkflowName); trimmed != "" {
				wfNamesSet[trimmed] = struct{}{}
			}
		}
		if len(wfNamesSet) > 0 {
			wfNames := make([]string, 0, len(wfNamesSet))
			for name := range wfNamesSet {
				wfNames = append(wfNames, name)
			}
			workflowSpecs = r.workflows.LookupWorkflowSpecs(ctx, authContext.CompanyID, wfNames)
		}
	}

	flow := service.BuildThreadComparisonFlow(service.ThreadComparisonInput{
		Thread:        thread,
		Steps:         steps,
		Notifications: notifications,
		Denials:       denials,
		OmittedSteps:  omittedSteps,
		NextSteps:     nextSteps,
		Bundle:        bundle,
		WorkflowRuns:  workflowRuns,
		WorkflowSpecs: workflowSpecs,
		Now:           time.Now().UTC(),
	})

	return toGraphThreadComparisonFlow(flow), nil
}

func (r *queryResolver) loadComparisonSteps(ctx context.Context, thread *domain.Thread, ownerID, companyID string) ([]*domain.StepStateInfo, error) {
	if r.accessRepo != nil && r.stepStateRepo != nil {
		permCheck, err := r.accessRepo.CheckUserReadPermission(ctx, thread.ID, ownerID)
		if err == nil && permCheck != nil && permCheck.RuntimeRole != "" && !permCheck.HasAccess {
			return []*domain.StepStateInfo{}, nil
		}
		if err == nil && permCheck != nil && permCheck.HasAccess {
			if steps, sErr := r.stepStateRepo.GetStepsWithPermissionCheck(ctx, thread.ID, ownerID, companyID, permCheck, nil, nil, nil); sErr == nil {
				return steps, nil
			}
		}
	}
	if r.stepStatePostgres != nil {
		steps, err := r.stepStatePostgres.GetStepsWithPermissionCheck(ctx, thread.ID, companyID, nil, nil, nil, nil)
		if err != nil {
			return nil, fmt.Errorf("failed to list steps for thread %s: %w", thread.ID, err)
		}
		return steps, nil
	}
	return []*domain.StepStateInfo{}, nil
}

func toGraphThreadComparisonFlow(flow *service.ThreadComparisonFlow) *generated.ThreadComparisonFlow {
	var contractVer *int
	if flow.ContractVersion > 0 {
		v := flow.ContractVersion
		contractVer = &v
	}

	rulebooks := make([]*generated.ComparisonRulebookInfo, 0, len(flow.Rulebooks))
	for _, rb := range flow.Rulebooks {
		var scope *generated.ComparisonStepScope
		if rb.StepScope != nil {
			allow := append([]string{}, rb.StepScope.Allow...)
			ignore := append([]string{}, rb.StepScope.Ignore...)
			scope = &generated.ComparisonStepScope{
				AllowMode: string(rb.StepScope.AllowMode),
				Allow:     allow,
				Ignore:    ignore,
				OnUnknown: nonEmptyPtr(string(rb.StepScope.OnUnknown)),
			}
		}
		rulebooks = append(rulebooks, &generated.ComparisonRulebookInfo{
			Name:        rb.Name,
			Version:     rb.Version,
			IsRoot:      rb.IsRoot,
			MaxDuration: nonEmptyPtr(rb.MaxDuration),
			StepScope:   scope,
			RuleCount:   rb.RuleCount,
		})
	}

	nodes := make([]*generated.ComparisonFlowNode, 0, len(flow.Nodes))
	for _, n := range flow.Nodes {
		var rbVer *int
		if n.RulebookVersion > 0 {
			v := n.RulebookVersion
			rbVer = &v
		}
		var meta any
		if len(n.Metadata) > 0 {
			meta = n.Metadata
		}
		nodes = append(nodes, &generated.ComparisonFlowNode{
			ID:              n.ID,
			Kind:            n.Kind,
			Label:           n.Label,
			Subtitle:        nonEmptyPtr(n.Subtitle),
			Status:          n.Status,
			Expected:        n.Expected,
			Actual:          n.Actual,
			Rulebook:        nonEmptyPtr(n.Rulebook),
			RulebookVersion: rbVer,
			Severity:        nonEmptyPtr(n.Severity),
			StepName:        nonEmptyPtr(n.StepName),
			IdempotencyKey:  nonEmptyPtr(n.IdempotencyKey),
			StepStatus:      nonEmptyPtr(n.StepStatus),
			ActorService:    nonEmptyPtr(n.ActorService),
			RetryCount:      n.RetryCount,
			StartedAt:       nonEmptyPtr(n.StartedAt),
			FinishedAt:      nonEmptyPtr(n.FinishedAt),
			ViolationCount:  n.ViolationCount,
			DenialCount:     n.DenialCount,
			RunCount:        n.RunCount,
			TimerDeadlineAt: nonEmptyPtr(n.TimerDeadlineAt),
			TimerWait:       nonEmptyPtr(n.TimerWait),
			NextMode:        nonEmptyPtr(n.NextMode),
			NextReason:      nonEmptyPtr(n.NextReason),
			Metadata:        meta,
		})
	}

	edges := make([]*generated.ComparisonFlowEdge, 0, len(flow.Edges))
	for _, e := range flow.Edges {
		edges = append(edges, &generated.ComparisonFlowEdge{
			ID:       e.ID,
			From:     e.From,
			To:       e.To,
			Kind:     e.Kind,
			Label:    nonEmptyPtr(e.Label),
			Status:   e.Status,
			Expected: e.Expected,
			Actual:   e.Actual,
			Animated: e.Animated,
		})
	}

	denials := make([]*generated.StepDenial, 0, len(flow.Denials))
	for _, d := range flow.Denials {
		denials = append(denials, &generated.StepDenial{
			Step:    d.Step,
			Rule:    d.Rule,
			Message: d.Message,
			Actor:   d.Actor,
			Count:   d.Count,
			FirstAt: d.FirstAt,
			LastAt:  d.LastAt,
		})
	}

	nextSteps := make([]*generated.NextStepExpectation, 0, len(flow.NextSteps))
	for _, ns := range flow.NextSteps {
		nextSteps = append(nextSteps, &generated.NextStepExpectation{
			Steps:    append([]string{}, ns.Steps...),
			Mode:     string(ns.Mode),
			Reason:   nonEmptyPtr(ns.Reason),
			Rule:     nonEmptyPtr(ns.Rule),
			Rulebook: nonEmptyPtr(ns.Rulebook),
			SetAt:    nonEmptyPtr(ns.SetAt),
		})
	}

	timers := make([]*generated.ComparisonTimer, 0, len(flow.Timers))
	for _, t := range flow.Timers {
		timers = append(timers, &generated.ComparisonTimer{
			Rule:        t.Rule,
			Rulebook:    t.Rulebook,
			Severity:    t.Severity,
			Wait:        t.Wait,
			TriggerStep: nonEmptyPtr(t.TriggerStep),
			DeadlineAt:  nonEmptyPtr(t.DeadlineAt),
			Status:      t.Status,
			Message:     nonEmptyPtr(t.Message),
		})
	}

	wfRuns := make([]*generated.WorkflowRunInfo, 0, len(flow.WorkflowRuns))
	for _, run := range flow.WorkflowRuns {
		wfRuns = append(wfRuns, toGraphWorkflowRun(run))
	}

	var omitted any
	if len(flow.OmittedSteps) > 0 {
		omitted = flow.OmittedSteps
	}

	return &generated.ThreadComparisonFlow{
		ThreadID:        flow.ThreadID,
		ThreadStatus:    flow.ThreadStatus,
		ContractName:    nonEmptyPtr(flow.ContractName),
		ContractVersion: contractVer,
		HasRulebook:     flow.HasRulebook,
		Rulebooks:       rulebooks,
		Summary: &generated.ComparisonSummary{
			ExpectedSteps:         flow.Summary.ExpectedSteps,
			MatchedSteps:          flow.Summary.MatchedSteps,
			UnreachedSteps:        flow.Summary.UnreachedSteps,
			UnexpectedSteps:       flow.Summary.UnexpectedSteps,
			ViolatedSteps:         flow.Summary.ViolatedSteps,
			FailedSteps:           flow.Summary.FailedSteps,
			RulesTotal:            flow.Summary.RulesTotal,
			RulesPassed:           flow.Summary.RulesPassed,
			RulesViolated:         flow.Summary.RulesViolated,
			RulesDenied:           flow.Summary.RulesDenied,
			RulesNotTriggered:     flow.Summary.RulesNotTriggered,
			WorkflowsExpected:     flow.Summary.WorkflowsExpected,
			WorkflowsTriggered:    flow.Summary.WorkflowsTriggered,
			WorkflowsCompleted:    flow.Summary.WorkflowsCompleted,
			WorkflowsFailed:       flow.Summary.WorkflowsFailed,
			WorkflowsNotTriggered: flow.Summary.WorkflowsNotTriggered,
			DenialsCount:          flow.Summary.DenialsCount,
			OmittedCount:          flow.Summary.OmittedCount,
			PendingNextCount:      flow.Summary.PendingNextCount,
			PendingTimersCount:    flow.Summary.PendingTimersCount,
		},
		Nodes:        nodes,
		Edges:        edges,
		Denials:      denials,
		OmittedSteps: omitted,
		NextSteps:    nextSteps,
		Timers:       timers,
		WorkflowRuns: wfRuns,
	}
}
