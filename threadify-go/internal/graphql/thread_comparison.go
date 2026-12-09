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

	steps, err := r.loadComparisonSteps(ctx, thread, authContext.OwnerID, authContext.CompanyID)
	if err != nil {
		return nil, err
	}

	var notifications []domain.ThreadNotification
	if r.notificationRepo != nil {
		if notifs, nErr := r.notificationRepo.GetThreadNotifications(ctx, thread.ID, &domain.ThreadNotificationQueryOptions{
			ThreadID: thread.ID,
			Limit:    500,
		}); nErr == nil {
			for _, n := range notifs {
				if n != nil {
					notifications = append(notifications, *n)
				}
			}
		}
	}

	var (
		bundle       *rulebook.Bundle
		denials      []rulebook.StepDenial
		omittedSteps map[string]int64
		nextSteps    []rulebook.NextStepExpectation
	)
	if r.codeRulebooks != nil {
		if thread.ContractName != "" {
			bundle, _ = r.codeRulebooks.ForThread(ctx, thread)
		}
		denials, _ = r.codeRulebooks.ListDenials(ctx, thread.ID)
		omittedSteps, _ = r.codeRulebooks.GetOmittedSteps(ctx, thread.ID)
		nextSteps, _ = r.codeRulebooks.GetNextSteps(ctx, thread.ID)
	}

	var (
		jobRuns  []domain.JobRun
		jobSpecs map[string]service.ComparisonJobSpec
	)
	if r.jobs != nil {
		if code, body := r.jobs.ListRuns(ctx, authContext.CompanyID, domain.JobRunFilter{
			ThreadID: thread.ID,
			Limit:    100,
		}); code == 200 {
			if m, ok := body.(map[string]any); ok {
				jobRuns, _ = m["runs"].([]domain.JobRun)
			}
		}
		wfNames := collectComparisonJobNames(bundle, jobRuns)
		if len(wfNames) > 0 {
			jobSpecs = r.jobs.LookupJobSpecs(ctx, authContext.CompanyID, wfNames)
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
		JobRuns:       jobRuns,
		JobSpecs:      jobSpecs,
		Now:           time.Now().UTC(),
	})
	return toGraphThreadComparisonFlow(flow), nil
}

func (r *queryResolver) loadComparisonSteps(ctx context.Context, thread *domain.Thread, ownerID, companyID string) ([]*domain.StepStateInfo, error) {
	if r.accessRepo != nil && r.stepStateRepo != nil {
		if permCheck, err := r.accessRepo.CheckUserReadPermission(ctx, thread.ID, ownerID); err == nil && permCheck != nil {
			if permCheck.RuntimeRole != "" && !permCheck.HasAccess {
				return []*domain.StepStateInfo{}, nil
			}
			if permCheck.HasAccess {
				if steps, sErr := r.stepStateRepo.GetStepsWithPermissionCheck(ctx, thread.ID, ownerID, companyID, permCheck, nil, nil, nil); sErr == nil {
					return steps, nil
				}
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

func collectComparisonJobNames(bundle *rulebook.Bundle, runs []domain.JobRun) []string {
	seen := map[string]struct{}{}
	if bundle != nil {
		for _, m := range bundle.Members {
			if m.Rulebook == nil {
				continue
			}
			for _, rule := range m.Rulebook.Rules {
				for _, name := range rule.Triggers {
					if trimmed := strings.TrimSpace(name); trimmed != "" {
						seen[trimmed] = struct{}{}
					}
				}
			}
		}
	}
	for _, run := range runs {
		if trimmed := strings.TrimSpace(run.JobName); trimmed != "" {
			seen[trimmed] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	return out
}

func toGraphThreadComparisonFlow(flow *service.ThreadComparisonFlow) *generated.ThreadComparisonFlow {
	var contractVer *int
	if flow.ContractVersion > 0 {
		v := flow.ContractVersion
		contractVer = &v
	}

	rulebooks := make([]*generated.ComparisonRulebookInfo, 0, len(flow.Rulebooks))
	for _, rb := range flow.Rulebooks {
		var scope any
		if rb.StepScope != nil {
			scope = rb.StepScope
		}
		rulebooks = append(rulebooks, &generated.ComparisonRulebookInfo{
			Name: rb.Name, Version: rb.Version, IsRoot: rb.IsRoot,
			MaxDuration: nonEmptyPtr(rb.MaxDuration), StepScope: scope, RuleCount: rb.RuleCount,
		})
	}

	nodes := make([]*generated.ComparisonFlowNode, 0, len(flow.Nodes))
	for _, n := range flow.Nodes {
		var meta any
		if len(n.Metadata) > 0 {
			meta = n.Metadata
		}
		nodes = append(nodes, &generated.ComparisonFlowNode{
			ID: n.ID, Kind: n.Kind, Label: n.Label, Subtitle: nonEmptyPtr(n.Subtitle),
			Status: n.Status, Expected: n.Expected, Actual: n.Actual, Metadata: meta,
		})
	}

	edges := make([]*generated.ComparisonFlowEdge, 0, len(flow.Edges))
	for _, e := range flow.Edges {
		edges = append(edges, &generated.ComparisonFlowEdge{
			ID: e.ID, From: e.From, To: e.To, Kind: e.Kind,
			Label: nonEmptyPtr(e.Label), Status: e.Status, Animated: e.Animated,
		})
	}

	denials := make([]*generated.StepDenial, 0, len(flow.Denials))
	for _, d := range flow.Denials {
		denials = append(denials, &generated.StepDenial{
			Step: d.Step, Rule: d.Rule, Message: d.Message, Actor: d.Actor,
			Count: d.Count, FirstAt: d.FirstAt, LastAt: d.LastAt,
		})
	}

	nextSteps := make([]*generated.NextStepExpectation, 0, len(flow.NextSteps))
	for _, ns := range flow.NextSteps {
		nextSteps = append(nextSteps, &generated.NextStepExpectation{
			Steps: append([]string{}, ns.Steps...), Mode: string(ns.Mode),
			Reason: nonEmptyPtr(ns.Reason), Rule: nonEmptyPtr(ns.Rule),
			Rulebook: nonEmptyPtr(ns.Rulebook), SetAt: nonEmptyPtr(ns.SetAt),
		})
	}

	timers := make([]*generated.ComparisonTimer, 0, len(flow.Timers))
	for _, t := range flow.Timers {
		timers = append(timers, &generated.ComparisonTimer{
			Rule: t.Rule, Rulebook: t.Rulebook, Wait: t.Wait,
			TriggerStep: nonEmptyPtr(t.TriggerStep), DeadlineAt: nonEmptyPtr(t.DeadlineAt),
			Status: t.Status, Message: nonEmptyPtr(t.Message),
		})
	}

	wfRuns := make([]*generated.JobRunInfo, 0, len(flow.JobRuns))
	for _, run := range flow.JobRuns {
		wfRuns = append(wfRuns, toGraphJobRun(run))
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
		Nodes:           nodes,
		Edges:           edges,
		Denials:         denials,
		OmittedSteps:    omitted,
		NextSteps:       nextSteps,
		Timers:          timers,
		JobRuns:         wfRuns,
	}
}
