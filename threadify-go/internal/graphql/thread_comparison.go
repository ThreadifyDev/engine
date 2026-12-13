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

	notifications := r.loadComparisonNotifications(ctx, thread.ID)
	bundle, denials, omittedSteps, nextSteps := r.loadComparisonRulebookState(ctx, thread)
	jobRuns, jobSpecs := r.loadComparisonJobData(ctx, authContext.CompanyID, thread.ID, bundle)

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

func (r *queryResolver) loadComparisonNotifications(ctx context.Context, threadID string) []domain.ThreadNotification {
	if r.notificationRepo == nil {
		return nil
	}
	notifs, err := r.notificationRepo.GetThreadNotifications(ctx, threadID, &domain.ThreadNotificationQueryOptions{
		ThreadID: threadID,
		Limit:    500,
	})
	if err != nil {
		return nil
	}
	var notifications []domain.ThreadNotification
	for _, n := range notifs {
		if n != nil {
			notifications = append(notifications, *n)
		}
	}
	return notifications
}

func (r *queryResolver) loadComparisonRulebookState(ctx context.Context, thread *domain.Thread) (*rulebook.Bundle, []rulebook.StepDenial, map[string]int64, []rulebook.NextStepExpectation) {
	if r.codeRulebooks == nil {
		return nil, nil, nil, nil
	}
	var bundle *rulebook.Bundle
	if thread.RulebookName != "" {
		bundle, _ = r.codeRulebooks.ForThread(ctx, thread)
	}
	denials, _ := r.codeRulebooks.ListDenials(ctx, thread.ID)
	omittedSteps, _ := r.codeRulebooks.GetOmittedSteps(ctx, thread.ID)
	nextSteps, _ := r.codeRulebooks.GetNextSteps(ctx, thread.ID)
	return bundle, denials, omittedSteps, nextSteps
}

func (r *queryResolver) loadComparisonJobData(ctx context.Context, companyID, threadID string, bundle *rulebook.Bundle) ([]domain.JobRun, map[string]service.ComparisonJobSpec) {
	if r.jobs == nil {
		return nil, nil
	}
	var jobRuns []domain.JobRun
	if code, body := r.jobs.ListRuns(ctx, companyID, domain.JobRunFilter{
		ThreadID: threadID,
		Limit:    100,
	}); code == 200 {
		if m, ok := body.(map[string]any); ok {
			jobRuns, _ = m["runs"].([]domain.JobRun)
		}
	}
	var jobSpecs map[string]service.ComparisonJobSpec
	if wfNames := collectComparisonJobNames(bundle, jobRuns); len(wfNames) > 0 {
		jobSpecs = r.jobs.LookupJobSpecs(ctx, companyID, wfNames)
	}
	return jobRuns, jobSpecs
}

func (r *queryResolver) tryLoadAccessCheckedSteps(ctx context.Context, threadID, ownerID, companyID string) ([]*domain.StepStateInfo, bool) {
	if r.accessRepo == nil || r.stepStateRepo == nil {
		return nil, false
	}
	permCheck, err := r.accessRepo.CheckUserReadPermission(ctx, threadID, ownerID)
	if err != nil || permCheck == nil {
		return nil, false
	}
	if permCheck.RuntimeRole != "" && !permCheck.HasAccess {
		return []*domain.StepStateInfo{}, true
	}
	if !permCheck.HasAccess {
		return nil, false
	}
	steps, sErr := r.stepStateRepo.GetStepsWithPermissionCheck(ctx, threadID, ownerID, companyID, permCheck, nil, nil, nil)
	if sErr != nil {
		return nil, false
	}
	return steps, true
}

func (r *queryResolver) loadComparisonSteps(ctx context.Context, thread *domain.Thread, ownerID, companyID string) ([]*domain.StepStateInfo, error) {
	if steps, handled := r.tryLoadAccessCheckedSteps(ctx, thread.ID, ownerID, companyID); handled {
		return steps, nil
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

func toGraphComparisonRulebooks(in []service.ComparisonRulebookInfo) []*generated.ComparisonRulebookInfo {
	rulebooks := make([]*generated.ComparisonRulebookInfo, 0, len(in))
	for _, rb := range in {
		var scope any
		if rb.StepScope != nil {
			scope = rb.StepScope
		}
		rulebooks = append(rulebooks, &generated.ComparisonRulebookInfo{
			Name: rb.Name, Version: rb.Version, IsRoot: rb.IsRoot,
			MaxDuration: nonEmptyPtr(rb.MaxDuration), StepScope: scope, RuleCount: rb.RuleCount,
		})
	}
	return rulebooks
}

func toGraphComparisonNodes(in []service.ComparisonFlowNode) []*generated.ComparisonFlowNode {
	nodes := make([]*generated.ComparisonFlowNode, 0, len(in))
	for _, n := range in {
		var meta any
		if len(n.Metadata) > 0 {
			meta = n.Metadata
		}
		nodes = append(nodes, &generated.ComparisonFlowNode{
			ID: n.ID, Kind: n.Kind, Label: n.Label, Subtitle: nonEmptyPtr(n.Subtitle),
			Status: n.Status, Expected: n.Expected, Actual: n.Actual, Metadata: meta,
		})
	}
	return nodes
}

func toGraphComparisonEdges(in []service.ComparisonFlowEdge) []*generated.ComparisonFlowEdge {
	edges := make([]*generated.ComparisonFlowEdge, 0, len(in))
	for _, e := range in {
		edges = append(edges, &generated.ComparisonFlowEdge{
			ID: e.ID, From: e.From, To: e.To, Kind: e.Kind,
			Label: nonEmptyPtr(e.Label), Status: e.Status, Animated: e.Animated,
		})
	}
	return edges
}

func toGraphComparisonDenials(in []rulebook.StepDenial) []*generated.StepDenial {
	denials := make([]*generated.StepDenial, 0, len(in))
	for _, d := range in {
		denials = append(denials, &generated.StepDenial{
			Step: d.Step, Rule: d.Rule, Message: d.Message, Actor: d.Actor,
			Count: d.Count, FirstAt: d.FirstAt, LastAt: d.LastAt,
		})
	}
	return denials
}

func toGraphComparisonNextSteps(in []rulebook.NextStepExpectation) []*generated.NextStepExpectation {
	nextSteps := make([]*generated.NextStepExpectation, 0, len(in))
	for _, ns := range in {
		nextSteps = append(nextSteps, &generated.NextStepExpectation{
			Steps: append([]string{}, ns.Steps...), Mode: string(ns.Mode),
			Reason: nonEmptyPtr(ns.Reason), Rule: nonEmptyPtr(ns.Rule),
			Rulebook: nonEmptyPtr(ns.Rulebook), SetAt: nonEmptyPtr(ns.SetAt),
		})
	}
	return nextSteps
}

func toGraphComparisonTimers(in []service.ComparisonTimer) []*generated.ComparisonTimer {
	timers := make([]*generated.ComparisonTimer, 0, len(in))
	for _, t := range in {
		timers = append(timers, &generated.ComparisonTimer{
			Rule: t.Rule, Rulebook: t.Rulebook, Wait: t.Wait,
			TriggerStep: nonEmptyPtr(t.TriggerStep), DeadlineAt: nonEmptyPtr(t.DeadlineAt),
			Status: t.Status, Message: nonEmptyPtr(t.Message),
		})
	}
	return timers
}

func toGraphComparisonJobRuns(in []domain.JobRun) []*generated.JobRunInfo {
	wfRuns := make([]*generated.JobRunInfo, 0, len(in))
	for _, run := range in {
		wfRuns = append(wfRuns, toGraphJobRun(run))
	}
	return wfRuns
}

func toGraphThreadComparisonFlow(flow *service.ThreadComparisonFlow) *generated.ThreadComparisonFlow {
	var rulebookVer *int
	if flow.RulebookVersion > 0 {
		v := flow.RulebookVersion
		rulebookVer = &v
	}
	var omitted any
	if len(flow.OmittedSteps) > 0 {
		omitted = flow.OmittedSteps
	}
	return &generated.ThreadComparisonFlow{
		ThreadID:        flow.ThreadID,
		ThreadStatus:    flow.ThreadStatus,
		RulebookName:    nonEmptyPtr(flow.RulebookName),
		RulebookVersion: rulebookVer,
		HasRulebook:     flow.HasRulebook,
		Rulebooks:       toGraphComparisonRulebooks(flow.Rulebooks),
		Nodes:           toGraphComparisonNodes(flow.Nodes),
		Edges:           toGraphComparisonEdges(flow.Edges),
		Denials:         toGraphComparisonDenials(flow.Denials),
		OmittedSteps:    omitted,
		NextSteps:       toGraphComparisonNextSteps(flow.NextSteps),
		Timers:          toGraphComparisonTimers(flow.Timers),
		JobRuns:         toGraphComparisonJobRuns(flow.JobRuns),
	}
}
