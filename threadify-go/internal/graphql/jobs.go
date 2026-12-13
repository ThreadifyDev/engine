package graphql

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/vektah/gqlparser/v2/gqlerror"

	sharedauth "threadify-go/shared/auth"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/graphql/generated"
	"github.com/threadify/engine/internal/service"
	"github.com/threadify/engine/pkg/job"
)

const jobReadPermission = "rulebook.read.*"

func (r *Resolver) jobReader(ctx context.Context, requireService bool) (string, error) {
	auth, err := getUserInfoFromContext(ctx)
	if err != nil {
		return "", fmt.Errorf("authentication required: %w", err)
	}
	if requireService && r.jobs == nil {
		return "", gqlerror.Errorf("Jobs aren't available on this engine")
	}
	if granted, _ := ctx.Value(sharedauth.CtxOAuthAccess).(bool); granted {
		claims, _ := ctx.Value(sharedauth.CtxClaims).(*sharedauth.TokenClaims)
		if claims == nil || !sharedauth.OAuthCanUse(ctx, claims, jobReadPermission) {
			return "", gqlerror.Errorf("OAuth scope does not permit reading jobs")
		}
		return auth.CompanyID, nil
	}
	if r.rbac != nil {
		if err := r.requirePermission(ctx, jobReadPermission); err != nil {
			return "", err
		}
	}
	return auth.CompanyID, nil
}

func (r *queryResolver) jobsSdkTypes(ctx context.Context) (*generated.JobsSdk, error) {
	if _, err := r.jobReader(ctx, false); err != nil {
		return nil, err
	}
	types := job.TypeDefinitions()
	sum := sha256.Sum256([]byte(types))
	return &generated.JobsSdk{
		Etag:  `"` + hex.EncodeToString(sum[:8]) + `"`,
		Types: types,
	}, nil
}

func positiveIntOrDefault(val *int, fallback int) int {
	if val != nil && *val > 0 {
		return *val
	}
	return fallback
}

func derefString(val *string) string {
	if val == nil {
		return ""
	}
	return *val
}

func (r *queryResolver) jobList(ctx context.Context, search, team *string, limit, offset *int) (*generated.JobList, error) {
	companyID, err := r.jobReader(ctx, true)
	if err != nil {
		return nil, err
	}
	lim := positiveIntOrDefault(limit, 50)
	off := positiveIntOrDefault(offset, 0)
	code, body := r.jobs.ListJobs(ctx, companyID, derefString(search), derefString(team), lim, off)
	if code != 200 {
		return nil, rulebookError(code, body)
	}
	res, ok := body.(service.JobListResponse)
	if !ok {
		return nil, gqlerror.Errorf("Failed to list jobs")
	}
	items := make([]*generated.JobDef, 0, len(res.Items))
	for _, it := range res.Items {
		items = append(items, toGraphJobDef(it))
	}
	return &generated.JobList{
		Items:      items,
		TotalCount: res.TotalCount,
	}, nil
}

func (r *queryResolver) jobOne(ctx context.Context, name string, version *int, status *string) (*generated.JobWithVersion, error) {
	companyID, err := r.jobReader(ctx, true)
	if err != nil {
		return nil, err
	}
	st := ""
	if status != nil {
		st = strings.TrimSpace(*status)
	}
	code, body := r.jobs.GetJob(ctx, companyID, name, version, st)
	if code != 200 {
		return nil, rulebookError(code, body)
	}
	res, ok := body.(service.JobDetailResponse)
	if !ok {
		return nil, gqlerror.Errorf("Failed to load job")
	}
	return &generated.JobWithVersion{
		Job:     toGraphJobDef(res.Job),
		Version: toGraphJobVersion(res.Version),
	}, nil
}

func (r *queryResolver) jobRunList(ctx context.Context, jobName, threadID, status *string, limit *int) ([]*generated.JobRunInfo, error) {
	companyID, err := r.jobReader(ctx, true)
	if err != nil {
		return nil, err
	}
	var filter domain.JobRunFilter
	if jobName != nil {
		filter.JobName = *jobName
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
	code, body := r.jobs.ListRuns(ctx, companyID, filter)
	if code != 200 {
		return nil, rulebookError(code, body)
	}
	m, ok := body.(map[string]any)
	if !ok {
		return nil, gqlerror.Errorf("Failed to list job runs")
	}
	runs, _ := m["runs"].([]domain.JobRun)
	out := make([]*generated.JobRunInfo, 0, len(runs))
	for _, run := range runs {
		out = append(out, toGraphJobRun(run))
	}
	return out, nil
}

func (r *queryResolver) jobFlowGraphQuery(ctx context.Context, rulebook *string, includeDrafts *bool) (*generated.JobFlowGraph, error) {
	companyID, err := r.jobReader(ctx, true)
	if err != nil {
		return nil, err
	}
	incDrafts := includeDrafts != nil && *includeDrafts
	code, body := r.jobs.FlowGraph(ctx, companyID, derefString(rulebook), incDrafts)
	if code != 200 {
		return nil, rulebookError(code, body)
	}
	res, ok := body.(service.FlowGraphResponse)
	if !ok {
		return nil, gqlerror.Errorf("Failed to build job flow graph")
	}
	return toGraphFlowGraph(res), nil
}

func toGraphFlowGraph(res service.FlowGraphResponse) *generated.JobFlowGraph {
	return &generated.JobFlowGraph{
		Rulebook:      nonEmptyPtr(res.RulebookFilter),
		IncludeDrafts: res.IncludeDrafts,
		Nodes:         toGraphFlowGraphNodes(res.Nodes),
		Edges:         toGraphFlowGraphEdges(res.Edges),
		Warnings:      toGraphFlowGraphWarnings(res.Warnings),
		Summary: &generated.FlowGraphSummary{
			Rulebooks: res.Summary.Rulebooks,
			Rules:     res.Summary.Rules,
			Jobs:      res.Summary.Jobs,
			Inputs:    res.Summary.Inputs,
			Steps:     res.Summary.Steps,
		},
	}
}

func toGraphFlowGraphNodes(in []service.FlowGraphNode) []*generated.FlowGraphNode {
	nodes := make([]*generated.FlowGraphNode, 0, len(in))
	for _, n := range in {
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
			Rulebook: nonEmptyPtr(n.Rulebook),
			Status:   nonEmptyPtr(n.Status),
			Version:  ver,
			Metadata: meta,
		})
	}
	return nodes
}

func toGraphFlowGraphEdges(in []service.FlowGraphEdge) []*generated.FlowGraphEdge {
	edges := make([]*generated.FlowGraphEdge, 0, len(in))
	for _, e := range in {
		edges = append(edges, &generated.FlowGraphEdge{
			From:     e.From,
			To:       e.To,
			Kind:     e.Kind,
			Label:    nonEmptyPtr(e.Label),
			Rulebook: nonEmptyPtr(e.Rulebook),
		})
	}
	return edges
}

func toGraphFlowGraphWarnings(in []service.FlowGraphWarning) []*generated.FlowGraphWarning {
	warnings := make([]*generated.FlowGraphWarning, 0, len(in))
	for _, w := range in {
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
	return warnings
}

func toGraphJobDef(w service.JobDTO) *generated.JobDef {
	var team *generated.TeamRef
	if w.Team != nil {
		team = &generated.TeamRef{ID: w.Team.ID, Name: w.Team.Name, Slug: w.Team.Slug}
	}
	kind := w.Kind
	if kind == "" {
		kind = domain.JobKindHosted
	}
	services := append([]string{}, w.Services...)
	if services == nil {
		services = []string{}
	}
	var inputSchema any
	if len(w.InputSchema) > 0 {
		_ = json.Unmarshal(w.InputSchema, &inputSchema)
	}
	return &generated.JobDef{
		ID:            w.ID,
		Name:          w.Name,
		Kind:          kind,
		Description:   nonEmptyPtr(w.Description),
		LatestVersion: w.LatestVersion,
		LiveVersion:   w.LiveVersion,
		Team:          team,
		Services:      services,
		OnlineWorkers: w.OnlineWorkers,
		WorkerVersion: nonEmptyPtr(w.WorkerVersion),
		LastSeenAt:    w.LastSeenAt,
		InputSchema:   inputSchema,
		CreatedBy:     w.CreatedBy,
		CreatedAt:     w.CreatedAt,
		UpdatedAt:     w.UpdatedAt,
	}
}

func toGraphJobVersion(v service.JobVersionDTO) *generated.JobDefVersion {
	steps := append([]string{}, v.DeclaredSteps...)
	if steps == nil {
		steps = []string{}
	}
	return &generated.JobDefVersion{
		ID:            v.ID,
		JobID:         v.JobID,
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

func unmarshalJSONValue(raw []byte) any {
	if len(raw) == 0 {
		return nil
	}
	var out any
	_ = json.Unmarshal(raw, &out)
	return out
}

func optionalTimeString(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := timeString(*t)
	return &s
}

func toGraphJobRunSteps(in []domain.JobRunStep) []*generated.JobRunStepInfo {
	steps := make([]*generated.JobRunStepInfo, 0, len(in))
	for _, st := range in {
		steps = append(steps, &generated.JobRunStepInfo{
			RunID:          st.RunID,
			Seq:            st.Seq,
			StepName:       st.StepName,
			IdempotencyKey: st.IdempotencyKey,
			Status:         st.Status,
			Output:         unmarshalJSONValue(st.OutputJSON),
			Context:        unmarshalJSONValue(st.ContextJSON),
			Refs:           unmarshalJSONValue(st.RefsJSON),
			Error:          nonEmptyPtr(st.Error),
			CreatedAt:      timeString(st.CreatedAt),
		})
	}
	return steps
}

func toGraphJobRun(run domain.JobRun) *generated.JobRunInfo {
	kind := run.Kind
	if kind == "" {
		kind = domain.JobKindHosted
	}
	maxAttempts := run.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = domain.MaxJobRunAttempts
	}
	return &generated.JobRunInfo{
		ID:              run.ID,
		Kind:            kind,
		JobID:           run.JobID,
		JobName:         run.JobName,
		JobVersion:      run.JobVersion,
		TriggerThreadID: run.TriggerThreadID,
		TargetThreadID:  run.TargetThreadID,
		TriggerType:     run.TriggerType,
		TriggerEventID:  run.TriggerEventID,
		TriggerPayload:  unmarshalJSONValue(run.TriggerPayloadJSON),
		CausationDepth:  run.CausationDepth,
		Status:          run.Status,
		AttemptCount:    run.AttemptCount,
		MaxAttempts:     maxAttempts,
		Error:           nonEmptyPtr(run.Error),
		Output:          unmarshalJSONValue(run.OutputJSON),
		DeadlineAt:      optionalTimeString(run.DeadlineAt),
		WorkerService:   nonEmptyPtr(run.WorkerService),
		WorkerVersion:   nonEmptyPtr(run.WorkerVersion),
		VersionMismatch: run.VersionMismatch,
		AttemptHistory:  unmarshalJSONValue(run.AttemptHistoryJSON),
		StartedAt:       optionalTimeString(run.StartedAt),
		CompletedAt:     optionalTimeString(run.CompletedAt),
		CreatedAt:       timeString(run.CreatedAt),
		Steps:           toGraphJobRunSteps(run.Steps),
	}
}
