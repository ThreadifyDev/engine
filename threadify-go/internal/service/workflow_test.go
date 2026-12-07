package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"threadify-go/shared/actionmapping"
	shderrors "threadify-go/shared/errors"

	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/rulebook"
	"github.com/threadify/engine/pkg/workflow"
)

type memWorkflowStore struct {
	mu       sync.Mutex
	wfs      map[string]*domain.Workflow
	versions map[string]map[int]*domain.WorkflowVersion
	runs     map[string]*domain.WorkflowRun
	runByEv  map[string]string
	runSteps map[string]map[int]domain.WorkflowRunStep
}

func newMemWorkflowStore() *memWorkflowStore {
	return &memWorkflowStore{
		wfs:      map[string]*domain.Workflow{},
		versions: map[string]map[int]*domain.WorkflowVersion{},
		runs:     map[string]*domain.WorkflowRun{},
		runByEv:  map[string]string{},
		runSteps: map[string]map[int]domain.WorkflowRunStep{},
	}
}

func (s *memWorkflowStore) CreateWithVersion(_ context.Context, wf *domain.Workflow, ver *domain.WorkflowVersion) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.wfs {
		if existing.CompanyID == wf.CompanyID && existing.Name == wf.Name && !existing.IsDeleted {
			return domain.ErrWorkflowAlreadyExists
		}
	}
	if wf.TeamID == "" {
		wf.TeamID = "team-1"
	}
	cp := *wf
	vp := *ver
	s.wfs[wf.ID] = &cp
	s.versions[wf.ID] = map[int]*domain.WorkflowVersion{ver.Version: &vp}
	return nil
}

func (s *memWorkflowStore) UpdateAndCreateVersion(_ context.Context, wfID string, expectedLatest int, desc string, nextVer int, liveVer *int, ver *domain.WorkflowVersion, replacePrevLive bool) (*domain.Workflow, *domain.WorkflowVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	wf := s.wfs[wfID]
	if wf == nil || wf.LatestVersion != expectedLatest {
		return nil, nil, fmt.Errorf("concurrent update detected")
	}
	wf.Description = desc
	wf.LatestVersion = nextVer
	if liveVer != nil {
		lv := *liveVer
		wf.LiveVersion = &lv
	}
	if replacePrevLive {
		for _, v := range s.versions[wfID] {
			if v.Status == domain.WorkflowVersionStatusLive {
				v.Status = domain.WorkflowVersionStatusReplaced
			}
		}
	}
	vp := *ver
	s.versions[wfID][ver.Version] = &vp
	cp := *wf
	return &cp, &vp, nil
}

func (s *memWorkflowStore) SetVersionStatus(_ context.Context, wfID string, version int, status string, publishedBy *string, publishedAt *time.Time, setLive bool, _ *int) (*domain.Workflow, *domain.WorkflowVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	wf := s.wfs[wfID]
	v := s.versions[wfID][version]
	if wf == nil || v == nil {
		return nil, nil, domain.ErrWorkflowNotFound
	}
	if setLive {
		for _, prev := range s.versions[wfID] {
			if prev.Status == domain.WorkflowVersionStatusLive && prev.Version != version {
				prev.Status = domain.WorkflowVersionStatusReplaced
			}
		}
		lv := version
		wf.LiveVersion = &lv
	}
	v.Status = status
	v.PublishedBy = publishedBy
	v.PublishedAt = publishedAt
	cp, vp := *wf, *v
	return &cp, &vp, nil
}

func (s *memWorkflowStore) GetByNameAndCompany(_ context.Context, name, companyID string) (*domain.Workflow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, wf := range s.wfs {
		if wf.CompanyID == companyID && wf.Name == name && !wf.IsDeleted {
			cp := *wf
			return &cp, nil
		}
	}
	return nil, domain.ErrWorkflowNotFound
}

func (s *memWorkflowStore) GetWorkflowAndVersionByName(_ context.Context, name, companyID string, version int) (*domain.Workflow, *domain.WorkflowVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, wf := range s.wfs {
		if wf.CompanyID == companyID && wf.Name == name && !wf.IsDeleted {
			cp := *wf
			vNum := version
			if vNum == -1 {
				vNum = wf.LatestVersion
			} else if vNum == 0 {
				if wf.LiveVersion != nil && *wf.LiveVersion > 0 {
					vNum = *wf.LiveVersion
				} else {
					vNum = wf.LatestVersion
				}
			}
			v, ok := s.versions[wf.ID][vNum]
			if !ok {
				return &cp, nil, domain.ErrWorkflowNotFound
			}
			vp := *v
			return &cp, &vp, nil
		}
	}
	return nil, nil, domain.ErrWorkflowNotFound
}

func (s *memWorkflowStore) ListWorkflowsByCompany(_ context.Context, companyID string, opts domain.WorkflowListOptions) ([]*domain.Workflow, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := strings.ToLower(strings.TrimSpace(opts.Search))
	var out []*domain.Workflow
	for _, wf := range s.wfs {
		if wf.CompanyID != companyID || wf.IsDeleted {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(wf.Name), q) && !strings.Contains(strings.ToLower(wf.Description), q) {
			continue
		}
		cp := *wf
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	total := len(out)
	offset := opts.Offset
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		offset = total
	}
	end := total
	if opts.Limit > 0 && offset+opts.Limit < end {
		end = offset + opts.Limit
	}
	return out[offset:end], total, nil
}

func (s *memWorkflowStore) GetByNamesAndCompany(_ context.Context, companyID string, names []string) (map[string]*domain.Workflow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	want := make(map[string]struct{}, len(names))
	for _, n := range names {
		want[n] = struct{}{}
	}
	res := make(map[string]*domain.Workflow, len(names))
	for _, wf := range s.wfs {
		if wf.CompanyID == companyID && !wf.IsDeleted {
			if _, ok := want[wf.Name]; ok {
				cp := *wf
				res[wf.Name] = &cp
			}
		}
	}
	return res, nil
}

func (s *memWorkflowStore) GetVersion(_ context.Context, wfID string, version int) (*domain.WorkflowVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.versions[wfID][version]
	if !ok {
		return nil, domain.ErrWorkflowNotFound
	}
	vp := *v
	return &vp, nil
}

func (s *memWorkflowStore) ListActiveVersions(_ context.Context, companyID string, includeDrafts bool) ([]domain.LiveWorkflowRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.LiveWorkflowRecord
	for _, wf := range s.wfs {
		if wf.CompanyID != companyID || wf.IsDeleted {
			continue
		}
		var ver *domain.WorkflowVersion
		if includeDrafts {
			ver = s.versions[wf.ID][wf.LatestVersion]
			if ver != nil && ver.Status == domain.WorkflowVersionStatusArchived {
				ver = nil
			}
		} else if wf.LiveVersion != nil {
			ver = s.versions[wf.ID][*wf.LiveVersion]
		}
		if ver == nil {
			continue
		}
		out = append(out, domain.LiveWorkflowRecord{Workflow: *wf, Version: *ver})
	}
	return out, nil
}

func (s *memWorkflowStore) CreateRunsIfAbsentBatch(_ context.Context, runs []domain.WorkflowRun) (map[string]bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	created := make(map[string]bool, len(runs))
	for i := range runs {
		run := runs[i]
		key := run.CompanyID + "\x00" + run.WorkflowName + "\x00" + run.TriggerEventID
		if _, exists := s.runByEv[key]; exists {
			continue
		}
		s.runByEv[key] = run.ID
		cp := run
		s.runs[run.ID] = &cp
		created[run.ID] = true
	}
	return created, nil
}

func (s *memWorkflowStore) SetRunTargetThread(_ context.Context, runID, targetThreadID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.runs[runID]; ok {
		t := targetThreadID
		r.TargetThreadID = &t
	}
	return nil
}

func (s *memWorkflowStore) MarkRunCompleted(_ context.Context, runID, status, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.runs[runID]; ok {
		r.Status = status
		r.Error = errMsg
		r.LeaseUntil = nil
		r.NextAttemptAt = nil
		now := time.Now().UTC()
		r.CompletedAt = &now
	}
	return nil
}

func (s *memWorkflowStore) ListRuns(_ context.Context, companyID string, filter domain.WorkflowRunFilter) ([]domain.WorkflowRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.WorkflowRun
	for _, r := range s.runs {
		if r.CompanyID != companyID {
			continue
		}
		if filter.WorkflowName != "" && r.WorkflowName != filter.WorkflowName {
			continue
		}
		if filter.ThreadID != "" && r.TriggerThreadID != filter.ThreadID && (r.TargetThreadID == nil || *r.TargetThreadID != filter.ThreadID) {
			continue
		}
		if filter.Status != "" && r.Status != filter.Status {
			continue
		}
		cp := *r
		for _, st := range s.runSteps[r.ID] {
			cp.Steps = append(cp.Steps, st)
		}
		out = append(out, cp)
	}
	return out, nil
}

func (s *memWorkflowStore) GetRun(_ context.Context, runID string) (*domain.WorkflowRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok {
		return nil, domain.ErrWorkflowRunNotFound
	}
	cp := *r
	return &cp, nil
}

func (s *memWorkflowStore) claimLocked(r *domain.WorkflowRun, lease time.Duration) domain.WorkflowRun {
	now := time.Now().UTC()
	until := now.Add(lease)
	firstStart := r.StartedAt == nil
	r.Status = domain.WorkflowRunStatusRunning
	r.AttemptCount++
	if r.StartedAt == nil {
		r.StartedAt = &now
	}
	r.LeaseUntil = &until
	r.NextAttemptAt = nil
	cp := *r
	cp.FirstStart = firstStart
	return cp
}

func runDue(r *domain.WorkflowRun, now time.Time) bool {
	return r.Status == domain.WorkflowRunStatusQueued && (r.NextAttemptAt == nil || !r.NextAttemptAt.After(now))
}

func (s *memWorkflowStore) ClaimRun(_ context.Context, runID string, lease time.Duration) (*domain.WorkflowRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok || !runDue(r, time.Now().UTC()) {
		return nil, nil
	}
	cp := s.claimLocked(r, lease)
	return &cp, nil
}

func (s *memWorkflowStore) ClaimDueRuns(_ context.Context, limit int, lease time.Duration) ([]domain.WorkflowRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	var out []domain.WorkflowRun
	for _, r := range s.runs {
		if len(out) >= limit {
			break
		}
		expired := r.Status == domain.WorkflowRunStatusRunning && r.LeaseUntil != nil && r.LeaseUntil.Before(now)
		if runDue(r, now) || expired {
			out = append(out, s.claimLocked(r, lease))
		}
	}
	return out, nil
}

func (s *memWorkflowStore) ScheduleRunRetry(_ context.Context, runID, errMsg string, next time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.runs[runID]; ok {
		r.Status = domain.WorkflowRunStatusQueued
		r.Error = errMsg
		n := next
		r.NextAttemptAt = &n
		r.LeaseUntil = nil
	}
	return nil
}

func (s *memWorkflowStore) RequeueFailedRunScoped(ctx context.Context, companyID, runID string) (*domain.WorkflowRun, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok || r.CompanyID != companyID || !postgres.TeamScopeFromContext(ctx).AllowsTeam(r.TeamID) {
		return nil, "", domain.ErrWorkflowRunNotFound
	}
	if r.Status != domain.WorkflowRunStatusFailed || r.WorkflowID == "" {
		return nil, r.Status, domain.ErrWorkflowRunNotFailed
	}
	prior := r.Status
	r.Status = domain.WorkflowRunStatusQueued
	r.AttemptCount = 0
	r.NextAttemptAt = nil
	r.CompletedAt = nil
	cp := *r
	return &cp, prior, nil
}

func (s *memWorkflowStore) MaxCausationDepthForThread(_ context.Context, threadID string) (int, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	depth, found := 0, false
	for _, r := range s.runs {
		if r.TargetThreadID != nil && *r.TargetThreadID == threadID {
			if !found || r.CausationDepth > depth {
				depth = r.CausationDepth
			}
			found = true
		}
	}
	return depth, found, nil
}

func (s *memWorkflowStore) DefaultTeamID(context.Context) (string, error) { return "team-default", nil }

func (s *memWorkflowStore) GetRunStep(_ context.Context, runID string, seq int) (*domain.WorkflowRunStep, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.runSteps[runID]; ok {
		if st, ok := m[seq]; ok {
			cp := st
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *memWorkflowStore) UpsertRunStep(_ context.Context, step domain.WorkflowRunStep) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runSteps[step.RunID] == nil {
		s.runSteps[step.RunID] = map[int]domain.WorkflowRunStep{}
	}
	s.runSteps[step.RunID][step.Seq] = step
	return nil
}

type memLedgerEntry struct {
	stepName       string
	idempotencyKey string
	service        string
	context        map[string]any
	metadata       map[string]any
}

type memWorkflowLedger struct {
	mu              sync.Mutex
	threads         map[string]*domain.Thread
	steps           map[string][]rulebook.Step
	entries         map[string][]memLedgerEntry
	checkpointLoads atomic.Int32
	onStep          func(ctx context.Context, th *domain.Thread, entry memLedgerEntry)
}

func newMemWorkflowLedger() *memWorkflowLedger {
	return &memWorkflowLedger{
		threads: map[string]*domain.Thread{},
		steps:   map[string][]rulebook.Step{},
		entries: map[string][]memLedgerEntry{},
	}
}

func (l *memWorkflowLedger) GetThread(_ context.Context, threadID string) (*domain.Thread, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	th, ok := l.threads[threadID]
	if !ok {
		return nil, shderrors.ErrThreadNotFound
	}
	cp := *th
	return &cp, nil
}

func (l *memWorkflowLedger) ListThreadSteps(_ context.Context, threadID string) ([]rulebook.Step, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]rulebook.Step{}, l.steps[threadID]...), nil
}

func (l *memWorkflowLedger) ThreadTeamIDs(_ context.Context, _ string) ([]string, error) {
	return []string{"team-1"}, nil
}

func (l *memWorkflowLedger) CreateLinkedChildThread(_ context.Context, parent *domain.Thread, workflowName, _ string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	id := "child-" + uuid.NewString()
	refs := map[string]string{"linkedThread:parent": parent.ID}
	for k, v := range parent.Refs {
		if k != "linkedThread:parent" {
			refs[k] = v
		}
	}
	l.threads[id] = &domain.Thread{
		ID:        id,
		CompanyID: parent.CompanyID,
		OwnerID:   parent.OwnerID,
		Status:    domain.ThreadStatusActive,
		Label:     "workflow:" + workflowName,
		Refs:      refs,
		StartedAt: time.Now().UTC(),
	}
	return id, nil
}

func (l *memWorkflowLedger) RecordWorkflowStep(ctx context.Context, targetThreadID, _, ownerID, serviceName, stepName, idempotencyKey string, contextMap map[string]string, refs map[string]string, metadata map[string]any, at time.Time) (string, error) {
	l.mu.Lock()
	th, ok := l.threads[targetThreadID]
	if !ok {
		l.mu.Unlock()
		return "", shderrors.ErrThreadNotFound
	}
	if th.Status != domain.ThreadStatusActive || len(th.IntegritySeal) > 0 {
		l.mu.Unlock()
		return "", fmt.Errorf("cannot write to sealed/terminal thread %s", targetThreadID)
	}
	if th.Refs == nil {
		th.Refs = map[string]string{}
	}
	for k, v := range refs {
		th.Refs[k] = v
	}
	parsedCtx := convertContext(contextMap)
	l.steps[targetThreadID] = append(l.steps[targetThreadID], rulebook.Step{
		Name:    stepName,
		Status:  "success",
		Context: parsedCtx,
		Actor:   ownerID,
		Service: serviceName,
		At:      at.UTC().Format(time.RFC3339Nano),
	})
	entry := memLedgerEntry{
		stepName:       stepName,
		idempotencyKey: idempotencyKey,
		service:        serviceName,
		context:        parsedCtx,
		metadata:       metadata,
	}
	l.entries[targetThreadID] = append(l.entries[targetThreadID], entry)
	cb := l.onStep
	thCopy := *th
	l.mu.Unlock()

	if cb != nil {
		cb(ctx, &thCopy, entry)
	}
	return uuid.NewString(), nil
}

func (l *memWorkflowLedger) LoadWorkflowStepFromLedger(_ context.Context, targetThreadID, stepName, idempotencyKey string) (bool, json.RawMessage, bool, error) {
	l.checkpointLoads.Add(1)
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range l.entries[targetThreadID] {
		if e.stepName == stepName && e.idempotencyKey == idempotencyKey {
			b, _ := json.Marshal(e.context)
			wrapped := false
			if wfMeta, ok := e.metadata["_workflow"].(map[string]any); ok {
				wrapped, _ = wfMeta["wrappedResult"].(bool)
			}
			return true, b, wrapped, nil
		}
	}
	return false, nil, false, nil
}

func TestWorkflowServiceActiveThreadSealedChildAndLedgerResume(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"invoiceId":"inv_99","total":150}`))
	}))
	defer srv.Close()

	store := newMemWorkflowStore()
	ledger := newMemWorkflowLedger()
	// httptest listens on loopback, which workflow egress blocks unless allowlisted.
	svc := NewWorkflowService(store, ledger, nil, nil, nil, nil, loopbackWorkflowsConfig(), zap.NewNop())

	// Seed an active thread and a sealed completed thread.
	ledger.threads["th-active"] = &domain.Thread{
		ID: "th-active", CompanyID: "co-1", ContractName: "orders", OwnerID: "sa-1",
		Status: domain.ThreadStatusActive, Refs: map[string]string{"order_id": "ord_1"}, StartedAt: time.Now().UTC(),
	}
	ledger.threads["th-sealed"] = &domain.Thread{
		ID: "th-sealed", CompanyID: "co-1", ContractName: "orders", OwnerID: "sa-1",
		Status: domain.ThreadStatusCompleted, IntegritySeal: []byte("pq-seal"),
		Refs: map[string]string{"order_id": "ord_2"}, StartedAt: time.Now().UTC(),
	}

	compiled := `const { workflow } = require("@threadify/workflows");
module.exports = workflow("invoice_sync", {
  async run(ctx) {
    const inv = await ctx.step("create_invoice", async () => {
      const r = await ctx.http("` + srv.URL + `/invoice?amount=" + String(ctx.input.amount || 0));
      return r.data;
    }, {
      refs: (res) => ({ invoice_id: res.invoiceId })
    });
    await ctx.step("confirm_invoice", () => ({ confirmed: inv.invoiceId, rule: ctx.trigger.rule }));
  }
});`
	code, _ := svc.SyncWorkflow(context.Background(), "u1", "co-1", "u1", SyncWorkflowRequest{
		Source: compiled, Compiled: compiled, Publish: true,
	})
	require.Equal(t, 200, code)

	// 1. Trigger on active thread via rule -> writes directly onto th-active with service "workflow/invoice_sync" and attaches ref.
	svc.HandleTrigger(context.Background(), domain.WorkflowTriggerEvent{
		CompanyID: "co-1", ThreadID: "th-active", ContractName: "orders",
		WorkflowName: "invoice_sync", TriggerType: "step", EventID: "ev-active-1",
		StepName: "order_paid", RulebookName: "orders", RulebookVersion: 1, Rule: "sync_on_paid",
		Input: map[string]any{"amount": 150},
	})

	require.Eventually(t, func() bool {
		runs, _ := store.ListRuns(context.Background(), "co-1", domain.WorkflowRunFilter{ThreadID: "th-active"})
		return len(runs) == 1 && runs[0].Status == domain.WorkflowRunStatusCompleted
	}, 3*time.Second, 20*time.Millisecond)

	require.Equal(t, int32(1), hits.Load())
	require.Equal(t, int32(0), ledger.checkpointLoads.Load(), "first attempt must skip pre-step ledger checkpoint reads")
	require.Len(t, ledger.steps["th-active"], 2)
	require.Equal(t, "workflow/invoice_sync", ledger.steps["th-active"][0].Service)
	require.Equal(t, "inv_99", ledger.threads["th-active"].Refs["invoice_id"])
	require.Equal(t, map[string]any{"invoiceId": "inv_99", "total": float64(150)}, ledger.steps["th-active"][0].Context)
	require.Equal(t, map[string]any{"confirmed": "inv_99", "rule": "sync_on_paid"}, ledger.steps["th-active"][1].Context)

	// 2. Verify Ledger = Checkpoint resume even when workflow_run_steps is wiped!
	runs, _ := store.ListRuns(context.Background(), "co-1", domain.WorkflowRunFilter{ThreadID: "th-active"})
	runCopy := runs[0]
	delete(store.runSteps, runCopy.ID) // wipe run journal!
	wfCompiled, err := workflow.Compile(compiled, workflow.DefaultLimits)
	require.NoError(t, err)
	ledger.entries["th-active"] = ledger.entries["th-active"][:1] // keep only step 1 on ledger
	svc.executeRun(context.Background(), wfCompiled, &runCopy, workflow.WorkflowTriggerContext{
		Rulebook: "orders", Rule: "sync_on_paid", TriggerType: "step", EventID: "ev-active-1",
	}, map[string]any{"amount": 150})
	require.Equal(t, int32(1), hits.Load(), "step 1 HTTP must not replay when present on thread ledger")
	require.GreaterOrEqual(t, ledger.checkpointLoads.Load(), int32(2), "replay attempt must consult ledger checkpoints")

	// 3. Trigger on completed/sealed thread -> creates linked child thread, never mutates sealed parent.
	svc.HandleTrigger(context.Background(), domain.WorkflowTriggerEvent{
		CompanyID: "co-1", ThreadID: "th-sealed", ContractName: "orders",
		WorkflowName: "invoice_sync", TriggerType: "thread_end", EventID: "ev-sealed-1",
		RulebookName: "orders", RulebookVersion: 1, Rule: "sync_on_end",
	})
	require.Eventually(t, func() bool {
		runs, _ := store.ListRuns(context.Background(), "co-1", domain.WorkflowRunFilter{ThreadID: "th-sealed"})
		return len(runs) == 1 && runs[0].Status == domain.WorkflowRunStatusCompleted
	}, 3*time.Second, 20*time.Millisecond)

	sealedRuns, _ := store.ListRuns(context.Background(), "co-1", domain.WorkflowRunFilter{ThreadID: "th-sealed"})
	require.NotNil(t, sealedRuns[0].TargetThreadID)
	childID := *sealedRuns[0].TargetThreadID
	require.NotEqual(t, "th-sealed", childID)
	require.Empty(t, ledger.steps["th-sealed"], "sealed parent must never be mutated")
	require.Len(t, ledger.steps[childID], 2)
	require.Equal(t, "th-sealed", ledger.threads[childID].Refs["linkedThread:parent"])
	require.Equal(t, "ord_2", ledger.threads[childID].Refs["order_id"])
}

func TestCausationDepthGuardAndShadowIgnore(t *testing.T) {
	store := newMemWorkflowStore()
	ledger := newMemWorkflowLedger()
	svc := NewWorkflowService(store, ledger, nil, nil, nil, nil, config.WorkflowsConfig{}, zap.NewNop())

	ledger.threads["th-loop"] = &domain.Thread{
		ID: "th-loop", CompanyID: "co-1", ContractName: "orders", OwnerID: "sa-1",
		Status: domain.ThreadStatusActive, StartedAt: time.Now().UTC(),
	}

	compiled := `const { workflow } = require("@threadify/workflows");
module.exports = workflow("ping_loop", {
  async run(ctx) {
    await ctx.step("ping", () => ({ depthStep: true }));
  }
});`
	code, _ := svc.SyncWorkflow(context.Background(), "u1", "co-1", "u1", SyncWorkflowRequest{
		Source: compiled, Compiled: compiled, Publish: true,
	})
	require.Equal(t, 200, code)

	var triggerSeq atomic.Int32
	ledger.onStep = func(ctx context.Context, th *domain.Thread, entry memLedgerEntry) {
		depth := parseDepthValue(entry.metadata["causation_depth"])
		n := triggerSeq.Add(1)
		svc.HandleTrigger(ctx, domain.WorkflowTriggerEvent{
			CompanyID: th.CompanyID, ThreadID: th.ID, ContractName: th.ContractName,
			WorkflowName: "ping_loop", TriggerType: "step", EventID: fmt.Sprintf("loop-%d", n),
			StepName: entry.stepName, Rule: "on_ping", CausationDepth: depth,
		})
	}

	// Shadow & backtest events must be ignored completely.
	svc.HandleTrigger(context.Background(), domain.WorkflowTriggerEvent{
		CompanyID: "co-1", ThreadID: "th-loop", ContractName: "orders",
		WorkflowName: "ping_loop", TriggerType: "step", EventID: "shadow-1", StepName: "ping", IsShadow: true,
	})
	svc.HandleTrigger(context.Background(), domain.WorkflowTriggerEvent{
		CompanyID: "co-1", ThreadID: "th-loop", ContractName: "orders",
		WorkflowName: "ping_loop", TriggerType: "step", EventID: "bt-1", StepName: "ping", IsBacktest: true,
	})
	runs, _ := store.ListRuns(context.Background(), "co-1", domain.WorkflowRunFilter{})
	require.Empty(t, runs)

	// Start at depth 0 -> runs depths 0, 1, 2, 3, 4 (5 runs total) and stops at depth 5!
	svc.HandleTrigger(context.Background(), domain.WorkflowTriggerEvent{
		CompanyID: "co-1", ThreadID: "th-loop", ContractName: "orders",
		WorkflowName: "ping_loop", TriggerType: "step", EventID: "loop-start", StepName: "ping", CausationDepth: 0,
	})
	require.Eventually(t, func() bool {
		runs, _ := store.ListRuns(context.Background(), "co-1", domain.WorkflowRunFilter{Status: domain.WorkflowRunStatusCompleted})
		return len(runs) == domain.MaxWorkflowCausationDepth
	}, 3*time.Second, 20*time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	completed, _ := store.ListRuns(context.Background(), "co-1", domain.WorkflowRunFilter{Status: domain.WorkflowRunStatusCompleted})
	require.Len(t, completed, domain.MaxWorkflowCausationDepth)
	// The trigger at the depth limit is recorded as a skipped run, not silently dropped.
	skipped, _ := store.ListRuns(context.Background(), "co-1", domain.WorkflowRunFilter{Status: domain.WorkflowRunStatusSkipped})
	require.Len(t, skipped, 1)
	require.Contains(t, skipped[0].Error, "causation depth limit")
}

func loopbackWorkflowsConfig() config.WorkflowsConfig {
	return config.WorkflowsConfig{HTTP: config.WorkflowHTTPConfig{AllowedHosts: []string{"127.0.0.1"}}}
}

type stubFlowContracts struct {
	domain.ContractRepository
	contracts []*domain.Contract
	versions  map[string]*domain.ContractVersion
}

func (s *stubFlowContracts) ListForFlowGraph(_ context.Context, companyID, contractFilter string, includeDrafts bool, _ int) ([]domain.ContractWithSelectedVersion, error) {
	var out []domain.ContractWithSelectedVersion
	for _, c := range s.contracts {
		if c == nil || c.IsDeleted || (c.CompanyID != "" && c.CompanyID != companyID) {
			continue
		}
		if contractFilter != "" && c.Name != contractFilter {
			continue
		}
		verNum := 0
		if includeDrafts {
			verNum = c.LatestVersion
		} else if c.LiveVersion != nil && *c.LiveVersion > 0 {
			verNum = *c.LiveVersion
		}
		if verNum <= 0 {
			continue
		}
		if v := s.versions[fmt.Sprintf("%s@%d", c.ID, verNum)]; v != nil {
			out = append(out, domain.ContractWithSelectedVersion{Contract: *c, Version: *v})
		}
	}
	return out, nil
}

type stubFlowActionStore struct{ rules []actionmapping.Rule }

func (s *stubFlowActionStore) Load(context.Context, string) (actionmapping.Settings, error) {
	return actionmapping.Settings{Rules: s.rules}, nil
}
func (s *stubFlowActionStore) Save(context.Context, string, string, []actionmapping.Rule) (actionmapping.Settings, error) {
	return actionmapping.Settings{}, nil
}

func TestWorkflowFlowGraphAndDiagnostics(t *testing.T) {
	liveVer := 1
	rbGraph, _ := json.Marshal(codeRulebookGraph{
		Format:   codeRulebookFormat,
		Rulebook: "orders",
		Rules: []rulebook.Rule{
			{Name: "check_paid", On: []string{"order_paid"}, Severity: "major", Triggers: []string{"notify_customer"}},
			{Name: "check_notified", On: []string{"customer_notified"}, Severity: "minor", Triggers: []string{"retrigger_paid", "draft_only_wf", "ghost_wf"}},
		},
	})
	contracts := &stubFlowContracts{
		contracts: []*domain.Contract{
			{ID: "c1", Name: "orders", CompanyID: "co-1", TeamID: "team-1", LatestVersion: 1, LiveVersion: &liveVer},
		},
		versions: map[string]*domain.ContractVersion{
			"c1@1": {ID: "v1", ContractID: "c1", Version: 1, Status: "live", Graph: rbGraph},
		},
	}
	actions := &stubFlowActionStore{
		rules: []actionmapping.Rule{
			{Action: "checkout_submit", Contract: "orders", Version: 1, Step: "order_paid"},
		},
	}

	store := newMemWorkflowStore()
	svc := NewWorkflowService(store, nil, contracts, actions, nil, nil, config.WorkflowsConfig{}, zap.NewNop())

	// Workflow 1: triggered by check_paid -> writes "customer_notified" (evaluates check_notified!)
	wf1 := `const { workflow } = require("@threadify/workflows");
module.exports = workflow("notify_customer", {
  async run(ctx) {
    await ctx.step("customer_notified", async () => ({ ok: true }));
  }
});`
	code, _ := svc.SyncWorkflow(context.Background(), "u1", "co-1", "u1", SyncWorkflowRequest{Source: wf1, Compiled: wf1, Publish: true})
	require.Equal(t, 200, code)

	// Workflow 2: triggered by check_notified -> writes "order_paid" (closes cycle!)
	wf2 := `const { workflow } = require("@threadify/workflows");
module.exports = workflow("retrigger_paid", {
  async run(ctx) {
    await ctx.step("order_paid", async () => ({ retriggered: true }));
  }
});`
	code, _ = svc.SyncWorkflow(context.Background(), "u1", "co-1", "u1", SyncWorkflowRequest{Source: wf2, Compiled: wf2, Publish: true})
	require.Equal(t, 200, code)

	// Workflow 3: draft-only workflow referenced by check_notified -> triggers unpublished_workflow when includeDrafts=false
	wf3 := `const { workflow } = require("@threadify/workflows");
module.exports = workflow("draft_only_wf", {
  async run() {}
});`
	code, _ = svc.SyncWorkflow(context.Background(), "u1", "co-1", "u1", SyncWorkflowRequest{Source: wf3, Compiled: wf3, Publish: false})
	require.Equal(t, 200, code)

	// Workflow 4: live workflow never referenced by any rule -> unused_workflow info diagnostic when unfiltered
	wf4 := `const { workflow } = require("@threadify/workflows");
module.exports = workflow("orphan_wf", {
  async run() {}
});`
	code, _ = svc.SyncWorkflow(context.Background(), "u1", "co-1", "u1", SyncWorkflowRequest{Source: wf4, Compiled: wf4, Publish: true})
	require.Equal(t, 200, code)

	// Filtered live graph (`contract="orders"`, `includeDrafts=false`)
	status, body := svc.FlowGraph(context.Background(), "co-1", "orders", false)
	require.Equal(t, 200, status)
	g := body.(FlowGraphResponse)
	require.Equal(t, 1, g.Summary.Rulebooks)
	require.Equal(t, 2, g.Summary.Rules)
	require.Equal(t, 2, g.Summary.Workflows)
	require.Equal(t, 1, g.Summary.Inputs)

	hasEdge := func(from, to, kind string) bool {
		for _, e := range g.Edges {
			if e.From == from && e.To == to && e.Kind == kind {
				return true
			}
		}
		return false
	}
	require.True(t, hasEdge("input:orders:checkout_submit", "step:orders:order_paid", "maps_to_step"))
	require.True(t, hasEdge("step:orders:order_paid", "rule:orders:check_paid", "evaluates_rule"))
	require.True(t, hasEdge("rule:orders:check_paid", "workflow:notify_customer", "triggers_workflow"))
	require.True(t, hasEdge("workflow:notify_customer", "step:orders:customer_notified", "records_step"))
	require.True(t, hasEdge("step:orders:customer_notified", "rule:orders:check_notified", "evaluates_rule"))
	require.True(t, hasEdge("rule:orders:check_notified", "workflow:retrigger_paid", "triggers_workflow"))
	require.True(t, hasEdge("workflow:retrigger_paid", "step:orders:order_paid", "records_step"))

	warnCodes := map[string]bool{}
	for _, w := range g.Warnings {
		warnCodes[w.Code] = true
	}
	require.True(t, warnCodes["potential_cycle"], "expected potential_cycle warning")
	require.True(t, warnCodes["unpublished_workflow"], "expected unpublished_workflow warning for draft_only_wf")
	require.True(t, warnCodes["missing_workflow"], "expected missing_workflow warning for ghost_wf")

	// Unfiltered with includeDrafts=true -> unused_workflow appears for orphan_wf, unpublished_workflow resolves
	status, bodyAll := svc.FlowGraph(context.Background(), "co-1", "", true)
	require.Equal(t, 200, status)
	gAll := bodyAll.(FlowGraphResponse)
	warnCodesAll := map[string]bool{}
	for _, w := range gAll.Warnings {
		warnCodesAll[w.Code] = true
	}
	require.True(t, warnCodesAll["unused_workflow"], "expected unused_workflow info diagnostic")
	require.False(t, warnCodesAll["unpublished_workflow"])
	require.True(t, warnCodesAll["missing_workflow"])
}

func TestCodeRulebookDispatchRuleTriggers(t *testing.T) {
	store := newMemWorkflowStore()
	ledger := newMemWorkflowLedger()
	wfSvc := NewWorkflowService(store, ledger, nil, nil, nil, nil, config.WorkflowsConfig{}, zap.NewNop())

	compiledWf := `const { workflow } = require("@threadify/workflows");
module.exports = workflow("receipt_wf", {
  async run(ctx) {
    await ctx.step("receipt_sent", () => ({
      orderId: ctx.input.orderId,
      triggeredByRule: ctx.trigger.rule,
      triggerType: ctx.trigger.triggerType
    }));
  }
});`
	code, _ := wfSvc.SyncWorkflow(context.Background(), "u1", "co-1", "u1", SyncWorkflowRequest{
		Source: compiledWf, Compiled: compiledWf, Publish: true,
	})
	require.Equal(t, 200, code)

	rbCode := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("orders", [
  buildRule("send_receipt_on_pay", {
    on: "order_paid",
    check(ctx) {
      ctx.triggerWorkflow("receipt_wf", { orderId: ctx.step.context.orderId });
    },
  }),
]);`
	rb, err := rulebook.Compile(rbCode, rulebook.DefaultLimits)
	require.NoError(t, err)

	notifSvc := NewNotificationService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, zap.NewNop())
	notifSvc.SetWorkflowTrigger(wfSvc.HandleTrigger)

	th := &domain.Thread{
		ID: "th-rule-1", CompanyID: "co-1", ContractName: "orders", OwnerID: "u1",
		Status: domain.ThreadStatusActive, StartedAt: time.Now().UTC(),
	}
	ledger.threads[th.ID] = th

	bundle := &rulebook.Bundle{
		Root:    rulebook.VersionedRulebook{Version: 1, Rulebook: rb},
		Members: []rulebook.VersionedRulebook{{Version: 1, Rulebook: rb}},
	}
	step := rulebook.Step{Name: "order_paid", Status: "success", Context: map[string]any{"orderId": "ord-777"}}
	res, err := bundle.Evaluate(context.Background(), rulebook.Input{
		Trigger: rulebook.TriggerStep,
		Step:    &step,
		Thread:  rulebook.Thread{ID: th.ID, Contract: "orders", Status: "active", Steps: []rulebook.Step{step}},
	})
	require.NoError(t, err)
	require.Len(t, res.Triggers, 1)

	notifSvc.dispatchRuleTriggers(context.Background(), th, "step-1", string(rulebook.TriggerStep), "step-1", "order_paid", 0, res.Triggers, time.Now().UTC())

	require.Eventually(t, func() bool {
		runs, _ := store.ListRuns(context.Background(), "co-1", domain.WorkflowRunFilter{ThreadID: th.ID})
		return len(runs) == 1 && runs[0].Status == domain.WorkflowRunStatusCompleted
	}, 3*time.Second, 20*time.Millisecond)

	require.Len(t, ledger.steps[th.ID], 1)
	require.Equal(t, "receipt_sent", ledger.steps[th.ID][0].Name)
	require.Equal(t, map[string]any{
		"orderId":         "ord-777",
		"triggeredByRule": "send_receipt_on_pay",
		"triggerType":     "step",
	}, ledger.steps[th.ID][0].Context)
}
