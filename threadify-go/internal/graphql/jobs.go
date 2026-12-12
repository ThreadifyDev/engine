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

func (r *queryResolver) jobList(ctx context.Context, search, team *string, limit, offset *int) (*generated.JobList, error) {
	companyID, err := r.jobReader(ctx, true)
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
	code, body := r.jobs.ListJobs(ctx, companyID, s, t, lim, off)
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
	cFilter := ""
	if rulebook != nil {
		cFilter = *rulebook
	}
	incDrafts := includeDrafts != nil && *includeDrafts
	code, body := r.jobs.FlowGraph(ctx, companyID, cFilter, incDrafts)
	if code != 200 {
		return nil, rulebookError(code, body)
	}
	res, ok := body.(service.FlowGraphResponse)
	if !ok {
		return nil, gqlerror.Errorf("Failed to build job flow graph")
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
			Rulebook: nonEmptyPtr(n.Rulebook),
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
			Rulebook: nonEmptyPtr(e.Rulebook),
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
	return &generated.JobFlowGraph{
		Rulebook:      nonEmptyPtr(res.RulebookFilter),
		IncludeDrafts: res.IncludeDrafts,
		Nodes:         nodes,
		Edges:         edges,
		Warnings:      warnings,
		Summary: &generated.FlowGraphSummary{
			Rulebooks: res.Summary.Rulebooks,
			Rules:     res.Summary.Rules,
			Jobs:      res.Summary.Jobs,
			Inputs:    res.Summary.Inputs,
			Steps:     res.Summary.Steps,
		},
	}, nil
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

func toGraphJobRun(run domain.JobRun) *generated.JobRunInfo {
	var payload, output, attemptHistory any
	if len(run.TriggerPayloadJSON) > 0 {
		_ = json.Unmarshal(run.TriggerPayloadJSON, &payload)
	}
	if len(run.OutputJSON) > 0 {
		_ = json.Unmarshal(run.OutputJSON, &output)
	}
	if len(run.AttemptHistoryJSON) > 0 {
		_ = json.Unmarshal(run.AttemptHistoryJSON, &attemptHistory)
	}
	var startedAt, completedAt, deadlineAt *string
	if run.StartedAt != nil {
		s := timeString(*run.StartedAt)
		startedAt = &s
	}
	if run.CompletedAt != nil {
		s := timeString(*run.CompletedAt)
		completedAt = &s
	}
	if run.DeadlineAt != nil {
		s := timeString(*run.DeadlineAt)
		deadlineAt = &s
	}
	kind := run.Kind
	if kind == "" {
		kind = domain.JobKindHosted
	}
	maxAttempts := run.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = domain.MaxJobRunAttempts
	}
	steps := make([]*generated.JobRunStepInfo, 0, len(run.Steps))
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
		steps = append(steps, &generated.JobRunStepInfo{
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
		TriggerPayload:  payload,
		CausationDepth:  run.CausationDepth,
		Status:          run.Status,
		AttemptCount:    run.AttemptCount,
		MaxAttempts:     maxAttempts,
		Error:           nonEmptyPtr(run.Error),
		Output:          output,
		DeadlineAt:      deadlineAt,
		WorkerService:   nonEmptyPtr(run.WorkerService),
		WorkerVersion:   nonEmptyPtr(run.WorkerVersion),
		VersionMismatch: run.VersionMismatch,
		AttemptHistory:  attemptHistory,
		StartedAt:       startedAt,
		CompletedAt:     completedAt,
		CreatedAt:       timeString(run.CreatedAt),
		Steps:           steps,
	}
}
