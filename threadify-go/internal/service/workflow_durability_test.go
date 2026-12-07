package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/workflow"
)

const twoStepHTTPWorkflow = `const { workflow } = require("@threadify/workflows");
module.exports = workflow("hold_payouts", {
  async run(ctx) {
    await ctx.step("payout_held", async () => {
      const r = await ctx.http(ctx.input.url + "/hold", { method: "POST" });
      if (!r.ok) throw new Error("hold failed: " + r.status);
      return r.data;
    });
    await ctx.step("finance_notified", async () => {
      const r = await ctx.http(ctx.input.url + "/notify", { method: "POST" });
      if (!r.ok) throw new Error("notify failed: " + r.status);
      return r.data;
    });
  }
});`

func syncLive(t *testing.T, svc *WorkflowService, code string) {
	t.Helper()
	status, resp := svc.SyncWorkflow(context.Background(), "u1", "co-1", "u1", SyncWorkflowRequest{Source: code, Compiled: code, Publish: true})
	require.Equal(t, 200, status, "%v", resp)
}

func seedActiveThread(ledger *memWorkflowLedger, id string) {
	ledger.threads[id] = &domain.Thread{
		ID: id, CompanyID: "co-1", ContractName: "payouts", OwnerID: "sa-1",
		Status: domain.ThreadStatusActive, StartedAt: time.Now().UTC(),
	}
}

func runsFor(store *memWorkflowStore, threadID string) []domain.WorkflowRun {
	runs, _ := store.ListRuns(context.Background(), "co-1", domain.WorkflowRunFilter{ThreadID: threadID})
	return runs
}

// A failed attempt is re-queued with backoff, and the retry resumes after the
// last completed step instead of repeating it.
func TestWorkflowRetryResumesAfterCompletedSteps(t *testing.T) {
	var holds, notifies atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/hold":
			holds.Add(1)
			_, _ = w.Write([]byte(`{"held":true}`))
		case "/notify":
			if notifies.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{}`))
				return
			}
			_, _ = w.Write([]byte(`{"notified":true}`))
		}
	}))
	defer srv.Close()

	store, ledger := newMemWorkflowStore(), newMemWorkflowLedger()
	svc := NewWorkflowService(store, ledger, nil, nil, nil, nil, loopbackWorkflowsConfig(), zap.NewNop())
	syncLive(t, svc, twoStepHTTPWorkflow)
	seedActiveThread(ledger, "th-retry")

	svc.HandleTrigger(context.Background(), domain.WorkflowTriggerEvent{
		CompanyID: "co-1", ThreadID: "th-retry", ContractName: "payouts", WorkflowName: "hold_payouts",
		TriggerType: "step", EventID: "ev-retry", Rule: "refund_before_settlement",
		Input: map[string]any{"url": srv.URL},
	})

	require.Eventually(t, func() bool {
		runs := runsFor(store, "th-retry")
		return len(runs) == 1 && runs[0].Status == domain.WorkflowRunStatusQueued && runs[0].NextAttemptAt != nil
	}, 3*time.Second, 20*time.Millisecond, "first attempt should be re-queued with a backoff")
	run := runsFor(store, "th-retry")[0]
	require.Equal(t, 1, run.AttemptCount)
	require.Contains(t, run.Error, "notify failed")
	require.Greater(t, time.Until(*run.NextAttemptAt), 3*time.Second, "retry waits for its backoff")

	// The sweeper doesn't pick it up before its backoff...
	require.Equal(t, 0, svc.SweepOnce(context.Background()))
	// ...but does once it's due.
	past := time.Now().Add(-time.Second)
	store.mu.Lock()
	store.runs[run.ID].NextAttemptAt = &past
	store.mu.Unlock()
	require.Equal(t, 1, svc.SweepOnce(context.Background()))

	run = runsFor(store, "th-retry")[0]
	require.Equal(t, domain.WorkflowRunStatusCompleted, run.Status)
	require.Equal(t, 2, run.AttemptCount)
	require.Equal(t, int32(1), holds.Load(), "payout_held is on the ledger and must not be repeated")
	require.Equal(t, int32(2), notifies.Load())
	require.Len(t, ledger.steps["th-retry"], 2)
}

// A worker that dies mid-run leaves an expired lease; the sweeper reclaims it.
func TestWorkflowSweeperReclaimsOrphanedRun(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	store, ledger := newMemWorkflowStore(), newMemWorkflowLedger()
	svc := NewWorkflowService(store, ledger, nil, nil, nil, nil, loopbackWorkflowsConfig(), zap.NewNop())
	syncLive(t, svc, twoStepHTTPWorkflow)
	seedActiveThread(ledger, "th-orphan")

	// Simulate an Engine that recorded and claimed the run, then crashed.
	runs := svc.PrepareRuns(context.Background(), []domain.WorkflowTriggerEvent{{
		CompanyID: "co-1", ThreadID: "th-orphan", ContractName: "payouts", WorkflowName: "hold_payouts",
		TriggerType: "step", EventID: "ev-orphan", Input: map[string]any{"url": srv.URL},
	}})
	require.Len(t, runs, 1)
	createdSet, err := store.CreateRunsIfAbsentBatch(context.Background(), runs)
	require.NoError(t, err)
	require.True(t, createdSet[runs[0].ID])
	claimed, err := store.ClaimRun(context.Background(), runs[0].ID, -time.Second) // lease already expired
	require.NoError(t, err)
	require.NotNil(t, claimed)

	// Re-delivering the same trigger is idempotent: no second run.
	svc.HandleTrigger(context.Background(), domain.WorkflowTriggerEvent{
		CompanyID: "co-1", ThreadID: "th-orphan", ContractName: "payouts", WorkflowName: "hold_payouts",
		TriggerType: "step", EventID: "ev-orphan", Input: map[string]any{"url": srv.URL},
	})
	require.Len(t, runsFor(store, "th-orphan"), 1)

	require.Equal(t, 1, svc.SweepOnce(context.Background()))
	run := runsFor(store, "th-orphan")[0]
	require.Equal(t, domain.WorkflowRunStatusCompleted, run.Status)
	require.Equal(t, int32(2), hits.Load())
}

// Triggers that can't dispatch are recorded as skipped runs, and failed runs
// fire the outcome handler once and can be retried by hand.
func TestWorkflowSkippedFailedOutcomeAndManualRetry(t *testing.T) {
	var failing atomic.Bool
	failing.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if failing.Load() {
			w.WriteHeader(http.StatusBadGateway)
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	store, ledger := newMemWorkflowStore(), newMemWorkflowLedger()
	svc := NewWorkflowService(store, ledger, nil, nil, nil, nil, loopbackWorkflowsConfig(), zap.NewNop())
	syncLive(t, svc, twoStepHTTPWorkflow)
	seedActiveThread(ledger, "th-out")

	var mu sync.Mutex
	var outcomes []domain.WorkflowRun
	svc.SetOutcomeHandler(func(_ context.Context, run domain.WorkflowRun) {
		mu.Lock()
		outcomes = append(outcomes, run)
		mu.Unlock()
	})

	// Unknown workflow -> skipped run with a reason.
	svc.HandleTrigger(context.Background(), domain.WorkflowTriggerEvent{
		CompanyID: "co-1", ThreadID: "th-out", WorkflowName: "no_such_workflow", EventID: "ev-missing", Rule: "r1",
	})
	runs := runsFor(store, "th-out")
	require.Len(t, runs, 1)
	require.Equal(t, domain.WorkflowRunStatusSkipped, runs[0].Status)
	require.Contains(t, runs[0].Error, `"no_such_workflow" does not exist`)
	require.Equal(t, "team-1", runs[0].TeamID, "a skipped run belongs to the triggering thread's team")

	svc.HandleTrigger(context.Background(), domain.WorkflowTriggerEvent{
		CompanyID: "co-1", ThreadID: "th-out", WorkflowName: "hold_payouts", EventID: "ev-fail",
		Input: map[string]any{"url": srv.URL},
	})
	var runID string
	require.Eventually(t, func() bool {
		for _, r := range runsFor(store, "th-out") {
			if r.TriggerEventID == "ev-fail" && r.Status == domain.WorkflowRunStatusQueued && r.NextAttemptAt != nil {
				runID = r.ID
				return true
			}
		}
		return false
	}, 3*time.Second, 20*time.Millisecond)

	// Exhaust automatic retries.
	for i := 1; i < domain.MaxWorkflowRunAttempts; i++ {
		past := time.Now().Add(-time.Second)
		store.mu.Lock()
		store.runs[runID].NextAttemptAt = &past
		store.mu.Unlock()
		require.Equal(t, 1, svc.SweepOnce(context.Background()))
	}
	run, err := store.GetRun(context.Background(), runID)
	require.NoError(t, err)
	require.Equal(t, domain.WorkflowRunStatusFailed, run.Status)
	require.Equal(t, domain.MaxWorkflowRunAttempts, run.AttemptCount)
	mu.Lock()
	require.Len(t, outcomes, 1)
	require.Equal(t, domain.WorkflowRunStatusFailed, outcomes[0].Status)
	mu.Unlock()

	// Retrying a skipped run isn't allowed; retrying the failed one is.
	code, _ := svc.RetryRun(context.Background(), "co-1", runs[0].ID)
	require.Equal(t, 409, code)
	code, _ = svc.RetryRun(context.Background(), "co-2", runID)
	require.Equal(t, 404, code)

	failing.Store(false)
	code, _ = svc.RetryRun(context.Background(), "co-1", runID)
	require.Equal(t, 200, code)
	require.Eventually(t, func() bool {
		r, _ := store.GetRun(context.Background(), runID)
		return r.Status == domain.WorkflowRunStatusCompleted
	}, 3*time.Second, 20*time.Millisecond)
	mu.Lock()
	require.Len(t, outcomes, 2)
	require.Equal(t, domain.WorkflowRunStatusCompleted, outcomes[1].Status)
	mu.Unlock()

	// Thread events now carry the causation depth of the runs that wrote to the thread.
	require.Equal(t, 1, svc.ThreadCausationDepth(context.Background(), "th-out"))
	require.Equal(t, 0, svc.ThreadCausationDepth(context.Background(), "th-none"))
}

func TestWorkflowSecretsAreTeamScoped(t *testing.T) {
	t.Setenv("THREADIFY_WF_SECRET_SHARED_TOKEN", "from-env")
	cfg := config.WorkflowsConfig{
		Secrets:     map[string]string{"GLOBAL_KEY": "global"},
		TeamSecrets: map[string]map[string]string{"payments": {"STRIPE_KEY": "sk_team"}},
	}
	svc := NewWorkflowService(newMemWorkflowStore(), newMemWorkflowLedger(), nil, nil, nil, nil, cfg, zap.NewNop())
	ctx := context.Background()

	payments := svc.secretResolver(svc.teamFor(ctx, "team-payments", "payments"))
	v, ok := payments("STRIPE_KEY")
	require.True(t, ok)
	require.Equal(t, "sk_team", v)
	_, ok = payments("GLOBAL_KEY")
	require.False(t, ok, "non-default teams must not read installation-wide secrets")
	_, ok = payments("SHARED_TOKEN")
	require.False(t, ok)

	def := svc.secretResolver(svc.teamFor(ctx, "team-default", "default"))
	v, ok = def("GLOBAL_KEY")
	require.True(t, ok)
	require.Equal(t, "global", v)
	v, ok = def("SHARED_TOKEN")
	require.True(t, ok)
	require.Equal(t, "from-env", v)
	_, ok = def("STRIPE_KEY")
	require.False(t, ok, "teams can't read each other's secrets")

	cfg.ShareGlobalSecrets = true
	shared := NewWorkflowService(newMemWorkflowStore(), newMemWorkflowLedger(), nil, nil, nil, nil, cfg, zap.NewNop())
	v, ok = shared.secretResolver(shared.teamFor(ctx, "team-payments", "payments"))("GLOBAL_KEY")
	require.True(t, ok)
	require.Equal(t, "global", v)
}

// The Engine applies an egress policy to hosted runs: loopback is blocked
// unless allowlisted.
func TestWorkflowEgressBlocksLoopbackByDefault(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	store, ledger := newMemWorkflowStore(), newMemWorkflowLedger()
	svc := NewWorkflowService(store, ledger, nil, nil, nil, nil, config.WorkflowsConfig{}, zap.NewNop())
	syncLive(t, svc, twoStepHTTPWorkflow)
	seedActiveThread(ledger, "th-egress")

	svc.HandleTrigger(context.Background(), domain.WorkflowTriggerEvent{
		CompanyID: "co-1", ThreadID: "th-egress", WorkflowName: "hold_payouts", EventID: "ev-egress",
		Input: map[string]any{"url": srv.URL},
	})
	require.Eventually(t, func() bool {
		runs := runsFor(store, "th-egress")
		return len(runs) == 1 && runs[0].Error != ""
	}, 3*time.Second, 20*time.Millisecond)
	require.Contains(t, runsFor(store, "th-egress")[0].Error, "private address")
	require.Equal(t, int32(0), hits.Load())

	cfg := svc.httpConfig(svc.teamFor(context.Background(), "team-default", "default"))
	require.NotNil(t, cfg.Egress)
	require.Empty(t, cfg.Egress.AllowedHosts)
	_ = workflow.HTTPConfig{}
}
