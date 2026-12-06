package graphql

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/vektah/gqlparser/v2/gqlerror"

	sharedauth "threadify-go/shared/auth"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/graphql/generated"
	"github.com/threadify/engine/internal/service"
	"github.com/threadify/engine/pkg/workflow"
)

const workflowReadPermission = "contract.read.*"

func (r *Resolver) workflowReader(ctx context.Context, requireService bool) (string, error) {
	auth, err := getUserInfoFromContext(ctx)
	if err != nil {
		return "", fmt.Errorf("authentication required: %w", err)
	}
	if requireService && r.workflows == nil {
		return "", gqlerror.Errorf("Workflows aren't available on this engine")
	}
	if granted, _ := ctx.Value(sharedauth.CtxOAuthAccess).(bool); granted {
		claims, _ := ctx.Value(sharedauth.CtxClaims).(*sharedauth.TokenClaims)
		if claims == nil || !sharedauth.OAuthCanUse(ctx, claims, workflowReadPermission) {
			return "", gqlerror.Errorf("OAuth scope does not permit reading workflows")
		}
		return auth.CompanyID, nil
	}
	if r.rbac != nil {
		if err := r.requirePermission(ctx, workflowReadPermission); err != nil {
			return "", err
		}
	}
	return auth.CompanyID, nil
}

func (r *queryResolver) workflowsSdkTypes(ctx context.Context) (*generated.WorkflowsSdk, error) {
	if _, err := r.workflowReader(ctx, false); err != nil {
		return nil, err
	}
	types := workflow.TypeDefinitions()
	sum := sha256.Sum256([]byte(types))
	return &generated.WorkflowsSdk{
		Etag:  `"` + hex.EncodeToString(sum[:8]) + `"`,
		Types: types,
	}, nil
}

func (r *queryResolver) workflowList(ctx context.Context, search, team *string, limit, offset *int) (*generated.WorkflowList, error) {
	companyID, err := r.workflowReader(ctx, true)
	if err != nil {
		return nil, err
	}
	lim, off := 50, 0
	if limit != nil && *limit > 0 {
		lim = *limit
	}
	if offset != nil && *offset > 0 {
		off = *offset
	}
	s, t := "", ""
	if search != nil {
		s = *search
	}
	if team != nil {
		t = *team
	}
	code, body := r.workflows.ListWorkflows(ctx, companyID, s, t, lim, off)
	if code != 200 {
		return nil, rulebookError(code, body)
	}
	res, ok := body.(service.WorkflowListResponse)
	if !ok {
		return nil, gqlerror.Errorf("Failed to list workflows")
	}
	items := make([]*generated.WorkflowDef, 0, len(res.Items))
	for _, it := range res.Items {
		items = append(items, toGraphWorkflowDef(it))
	}
	return &generated.WorkflowList{
		Items:      items,
		TotalCount: res.TotalCount,
	}, nil
}

func (r *queryResolver) workflowOne(ctx context.Context, name string, version *int, status *string) (*generated.WorkflowWithVersion, error) {
	companyID, err := r.workflowReader(ctx, true)
	if err != nil {
		return nil, err
	}
	st := ""
	if status != nil {
		st = strings.TrimSpace(*status)
	}
	code, body := r.workflows.GetWorkflow(ctx, companyID, name, version, st)
	if code != 200 {
		return nil, rulebookError(code, body)
	}
	res, ok := body.(service.WorkflowDetailResponse)
	if !ok {
		return nil, gqlerror.Errorf("Failed to load workflow")
	}
	return &generated.WorkflowWithVersion{
		Workflow: toGraphWorkflowDef(res.Workflow),
		Version:  toGraphWorkflowVersion(res.Version),
	}, nil
}

func (r *queryResolver) workflowRunList(ctx context.Context, workflowName, threadID, status *string, limit *int) ([]*generated.WorkflowRunInfo, error) {
	companyID, err := r.workflowReader(ctx, true)
	if err != nil {
		return nil, err
	}
	var filter domain.WorkflowRunFilter
	if workflowName != nil {
		filter.WorkflowName = *workflowName
	}
	if threadID != nil {
		filter.ThreadID = *threadID
	}
	if status != nil {
		filter.Status = *status
	}
	if limit != nil && *limit > 0 {
		filter.Limit = *limit
	}
	code, body := r.workflows.ListRuns(ctx, companyID, filter)
	if code != 200 {
		return nil, rulebookError(code, body)
	}
	m, ok := body.(map[string]any)
	if !ok {
		return nil, gqlerror.Errorf("Failed to list workflow runs")
	}
	runs, _ := m["runs"].([]domain.WorkflowRun)
	out := make([]*generated.WorkflowRunInfo, 0, len(runs))
	for _, run := range runs {
		out = append(out, toGraphWorkflowRun(run))
	}
	return out, nil
}

func (r *queryResolver) workflowFlowGraphQuery(ctx context.Context, contract *string, includeDrafts *bool) (*generated.WorkflowFlowGraph, error) {
	companyID, err := r.workflowReader(ctx, true)
	if err != nil {
		return nil, err
	}
	cFilter := ""
	if contract != nil {
		cFilter = *contract
	}
	incDrafts := includeDrafts != nil && *includeDrafts
	code, body := r.workflows.FlowGraph(ctx, companyID, cFilter, incDrafts)
	if code != 200 {
		return nil, rulebookError(code, body)
	}
	res, ok := body.(service.FlowGraphResponse)
	if !ok {
		return nil, gqlerror.Errorf("Failed to build workflow flow graph")
	}
	nodes := make([]*generated.FlowGraphNode, 0, len(res.Nodes))
	for _, n := range res.Nodes {
		var ver *int
		if n.Version != 0 {
			v := n.Version
			ver = &v
		}
		var meta any
		if len(n.Metadata) > 0 {
			meta = n.Metadata
		}
		nodes = append(nodes, &generated.FlowGraphNode{
			ID:       n.ID,
			Kind:     n.Kind,
			Label:    n.Label,
			Contract: nonEmptyPtr(n.Contract),
			Status:   nonEmptyPtr(n.Status),
			Version:  ver,
			Metadata: meta,
		})
	}
	edges := make([]*generated.FlowGraphEdge, 0, len(res.Edges))
	for _, e := range res.Edges {
		edges = append(edges, &generated.FlowGraphEdge{
			From:     e.From,
			To:       e.To,
			Kind:     e.Kind,
			Label:    nonEmptyPtr(e.Label),
			Contract: nonEmptyPtr(e.Contract),
		})
	}
	warnings := make([]*generated.FlowGraphWarning, 0, len(res.Warnings))
	for _, w := range res.Warnings {
		wnodes := append([]string{}, w.Nodes...)
		if wnodes == nil {
			wnodes = []string{}
		}
		warnings = append(warnings, &generated.FlowGraphWarning{
			Code:     w.Code,
			Severity: w.Severity,
			Message:  w.Message,
			Nodes:    wnodes,
		})
	}
	return &generated.WorkflowFlowGraph{
		Contract:      nonEmptyPtr(res.ContractFilter),
		IncludeDrafts: res.IncludeDrafts,
		Nodes:         nodes,
		Edges:         edges,
		Warnings:      warnings,
		Summary: &generated.FlowGraphSummary{
			Rulebooks: res.Summary.Rulebooks,
			Rules:     res.Summary.Rules,
			Workflows: res.Summary.Workflows,
			Inputs:    res.Summary.Inputs,
			Steps:     res.Summary.Steps,
		},
	}, nil
}

func toGraphWorkflowDef(w service.WorkflowDTO) *generated.WorkflowDef {
	var team *generated.TeamRef
	if w.Team != nil {
		team = &generated.TeamRef{ID: w.Team.ID, Name: w.Team.Name, Slug: w.Team.Slug}
	}
	return &generated.WorkflowDef{
		ID:            w.ID,
		Name:          w.Name,
		Description:   nonEmptyPtr(w.Description),
		LatestVersion: w.LatestVersion,
		LiveVersion:   w.LiveVersion,
		Team:          team,
		CreatedBy:     w.CreatedBy,
		CreatedAt:     w.CreatedAt,
		UpdatedAt:     w.UpdatedAt,
	}
}

func toGraphWorkflowVersion(v service.WorkflowVersionDTO) *generated.WorkflowDefVersion {
	steps := append([]string{}, v.DeclaredSteps...)
	if steps == nil {
		steps = []string{}
	}
	return &generated.WorkflowDefVersion{
		ID:            v.ID,
		WorkflowID:    v.WorkflowID,
		Name:          v.Name,
		Version:       v.Version,
		Status:        v.Status,
		Origin:        nonEmptyPtr(v.Origin),
		GitCommit:     v.GitCommit,
		Source:        v.Source,
		Compiled:      v.Compiled,
		ContentHash:   v.ContentHash,
		DeclaredSteps: steps,
		CreatedBy:     v.CreatedBy,
		PublishedAt:   v.PublishedAt,
		PublishedBy:   v.PublishedBy,
		CreatedAt:     v.CreatedAt,
	}
}

func toGraphWorkflowRun(run domain.WorkflowRun) *generated.WorkflowRunInfo {
	var payload any
	if len(run.TriggerPayloadJSON) > 0 {
		_ = json.Unmarshal(run.TriggerPayloadJSON, &payload)
	}
	var startedAt, completedAt *string
	if run.StartedAt != nil {
		s := timeString(*run.StartedAt)
		startedAt = &s
	}
	if run.CompletedAt != nil {
		s := timeString(*run.CompletedAt)
		completedAt = &s
	}
	steps := make([]*generated.WorkflowRunStepInfo, 0, len(run.Steps))
	for _, st := range run.Steps {
		var outVal, ctxVal, refsVal any
		if len(st.OutputJSON) > 0 {
			_ = json.Unmarshal(st.OutputJSON, &outVal)
		}
		if len(st.ContextJSON) > 0 {
			_ = json.Unmarshal(st.ContextJSON, &ctxVal)
		}
		if len(st.RefsJSON) > 0 {
			_ = json.Unmarshal(st.RefsJSON, &refsVal)
		}
		steps = append(steps, &generated.WorkflowRunStepInfo{
			RunID:          st.RunID,
			Seq:            st.Seq,
			StepName:       st.StepName,
			IdempotencyKey: st.IdempotencyKey,
			Status:         st.Status,
			Output:         outVal,
			Context:        ctxVal,
			Refs:           refsVal,
			Error:          nonEmptyPtr(st.Error),
			CreatedAt:      timeString(st.CreatedAt),
		})
	}
	return &generated.WorkflowRunInfo{
		ID:              run.ID,
		WorkflowID:      run.WorkflowID,
		WorkflowName:    run.WorkflowName,
		WorkflowVersion: run.WorkflowVersion,
		TriggerThreadID: run.TriggerThreadID,
		TargetThreadID:  run.TargetThreadID,
		TriggerType:     run.TriggerType,
		TriggerEventID:  run.TriggerEventID,
		TriggerPayload:  payload,
		CausationDepth:  run.CausationDepth,
		Status:          run.Status,
		AttemptCount:    run.AttemptCount,
		Error:           nonEmptyPtr(run.Error),
		StartedAt:       startedAt,
		CompletedAt:     completedAt,
		CreatedAt:       timeString(run.CreatedAt),
		Steps:           steps,
	}
}
