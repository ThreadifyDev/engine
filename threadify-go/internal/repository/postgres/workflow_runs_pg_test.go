package postgres_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/threadify/engine/internal/database"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/rulebook"
)

// TestWorkflowRunsOutboxAndLeasesPostgres checks the durable workflow run SQL
// against real PostgreSQL: runs commit with the step ruling (and only when the
// step commits), claims are exclusive, retries and orphaned leases are picked
// up, and failed runs can be re-queued.
func TestWorkflowRunsOutboxAndLeasesPostgres(t *testing.T) {
	dsn := os.Getenv("THREADIFY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set THREADIFY_TEST_DATABASE_URL to test real PostgreSQL")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	defer admin.Close()

	schema := fmt.Sprintf("workflow_runs_test_%d", time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	defer func() { _, _ = admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE") }()

	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	defer pool.Close()

	_, err = pool.Exec(ctx, `INSERT INTO companies (id, name) VALUES ('co-1', 'Acme')`)
	if err != nil {
		// companies is created by InitSchema; create the schema first.
		require.NoError(t, (&database.PostgresDB{Pool: pool}).InitSchema(ctx))
		_, err = pool.Exec(ctx, `INSERT INTO companies (id, name) VALUES ('co-1', 'Acme')`)
	}
	require.NoError(t, err)
	// Re-run to create the default team now that a company exists (idempotent).
	require.NoError(t, (&database.PostgresDB{Pool: pool}).InitSchema(ctx))

	repo := postgres.NewWorkflowRepository(pool)
	teamID, err := repo.DefaultTeamID(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, teamID)

	live := 1
	wf := &domain.Workflow{ID: uuid.NewString(), CompanyID: "co-1", TeamID: teamID, Name: "hold_payouts", LatestVersion: 1, LiveVersion: &live, CreatedBy: "u1"}
	ver := &domain.WorkflowVersion{ID: uuid.NewString(), WorkflowID: wf.ID, Version: 1, Status: domain.WorkflowVersionStatusLive, SourceTS: "x", CompiledJS: "x", ContentHash: "h", DeclaredStepsJSON: json.RawMessage(`[]`), CreatedBy: "u1"}
	require.NoError(t, repo.CreateWithVersion(ctx, wf, ver))

	for _, id := range []string{"th-1", "th-done"} {
		status := "active"
		if id == "th-done" {
			status = "completed"
		}
		_, err = pool.Exec(ctx, `INSERT INTO threads (id, company_id, contract_name, owner_id, status) VALUES ($1, 'co-1', 'payouts', 'sa-1', $2)`, id, status)
		require.NoError(t, err)
	}

	newRun := func(threadID, eventID string) domain.WorkflowRun {
		return domain.WorkflowRun{
			ID: uuid.NewString(), CompanyID: "co-1", TeamID: teamID, WorkflowID: wf.ID, WorkflowName: wf.Name,
			WorkflowVersion: 1, TriggerThreadID: threadID, TriggerType: "step", TriggerEventID: eventID,
			TriggerPayloadJSON: json.RawMessage(`{"seller":"sel_1"}`),
			TriggerContextJSON: json.RawMessage(`{"rule":"refund_before_settlement"}`),
			CausationDepth:     2, Status: domain.WorkflowRunStatusQueued, CreatedAt: time.Now().UTC(),
		}
	}
	steps := postgres.NewLiveStepStateRepository(pool, nil, nil, nil, nil)
	commit := func(threadID, stepID string, runs []domain.WorkflowRun) *domain.StepStateResult {
		raw, err := postgres.WorkflowRunInsertRows(runs)
		require.NoError(t, err)
		res, err := steps.CommitCodeRulebookStep(ctx, domain.ValidateStepParams{
			ThreadID: threadID, StepID: stepID, StepName: "issue_refund", IdempotencyKey: stepID,
			Status: "success", Actor: "sa-1", Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
			WorkflowRunsJSON: raw,
		}, rulebook.Step{Name: "issue_refund", Status: "success"}, domain.WaitResult{ThreadID: threadID, StepID: stepID}, true)
		require.NoError(t, err)
		return res
	}

	// 1. The run commits with the step...
	run := newRun("th-1", "ev-1")
	res := commit("th-1", "step-1", []domain.WorkflowRun{run})
	require.Empty(t, res.Violations)
	got, err := repo.GetRun(ctx, run.ID)
	require.NoError(t, err)
	require.Equal(t, domain.WorkflowRunStatusQueued, got.Status)
	require.JSONEq(t, `{"rule":"refund_before_settlement"}`, string(got.TriggerContextJSON))
	// ...re-committing the same trigger doesn't duplicate it...
	dup := newRun("th-1", "ev-1")
	commit("th-1", "step-1", []domain.WorkflowRun{dup})
	_, err = repo.GetRun(ctx, dup.ID)
	require.ErrorIs(t, err, domain.ErrWorkflowRunNotFound)
	// ...a step with no triggers still commits...
	commit("th-1", "step-2", nil)
	// ...and a step rejected because the thread already ended records no run.
	late := newRun("th-done", "ev-late")
	res = commit("th-done", "step-3", []domain.WorkflowRun{late})
	require.NotEmpty(t, res.Violations)
	_, err = repo.GetRun(ctx, late.ID)
	require.ErrorIs(t, err, domain.ErrWorkflowRunNotFound)

	// 2. Claims are exclusive.
	claimed, err := repo.ClaimRun(ctx, run.ID, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, claimed)
	require.Equal(t, domain.WorkflowRunStatusRunning, claimed.Status)
	require.Equal(t, 1, claimed.AttemptCount)
	again, err := repo.ClaimRun(ctx, run.ID, time.Minute)
	require.NoError(t, err)
	require.Nil(t, again)
	due, err := repo.ClaimDueRuns(ctx, 10, time.Minute)
	require.NoError(t, err)
	require.Empty(t, due, "a live lease isn't reclaimed")

	// 3. A retry waits for its backoff, then is claimable.
	require.NoError(t, repo.ScheduleRunRetry(ctx, run.ID, "billing 503", time.Now().Add(time.Hour)))
	due, err = repo.ClaimDueRuns(ctx, 10, time.Minute)
	require.NoError(t, err)
	require.Empty(t, due)
	require.NoError(t, repo.ScheduleRunRetry(ctx, run.ID, "billing 503", time.Now().Add(-time.Second)))
	due, err = repo.ClaimDueRuns(ctx, 10, time.Minute)
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.Equal(t, 2, due[0].AttemptCount)
	require.Equal(t, wf.ID, due[0].WorkflowID)

	// 4. An expired lease (dead worker) is reclaimed.
	_, err = pool.Exec(ctx, `UPDATE workflow_runs SET lease_until = NOW() - interval '1 second' WHERE id = $1`, run.ID)
	require.NoError(t, err)
	due, err = repo.ClaimDueRuns(ctx, 10, time.Minute)
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.Equal(t, 3, due[0].AttemptCount)

	// 5. Failed runs can be re-queued with a fresh budget; others can't.
	require.NoError(t, repo.MarkRunCompleted(ctx, run.ID, domain.WorkflowRunStatusFailed, "gave up"))
	requeued, _, err := repo.RequeueFailedRunScoped(ctx, "co-1", run.ID)
	require.NoError(t, err)
	require.Equal(t, domain.WorkflowRunStatusQueued, requeued.Status)
	require.Equal(t, 0, requeued.AttemptCount)
	_, _, err = repo.RequeueFailedRunScoped(ctx, "co-1", run.ID)
	require.ErrorIs(t, err, domain.ErrWorkflowRunNotFailed)
	_, _, err = repo.RequeueFailedRunScoped(ctx, "co-2", run.ID)
	require.ErrorIs(t, err, domain.ErrWorkflowRunNotFound)

	// 6. Skipped runs for unknown workflows are recorded without a workflow_id.
	skipped := newRun("th-1", "ev-missing")
	skipped.WorkflowID, skipped.WorkflowName, skipped.WorkflowVersion = "", "no_such_workflow", 0
	skipped.Status, skipped.Error = domain.WorkflowRunStatusSkipped, `workflow "no_such_workflow" does not exist`
	createdSet, err := repo.CreateRunsIfAbsentBatch(ctx, []domain.WorkflowRun{skipped})
	require.NoError(t, err)
	require.True(t, createdSet[skipped.ID])
	createdSet, err = repo.CreateRunsIfAbsentBatch(ctx, []domain.WorkflowRun{skipped})
	require.NoError(t, err)
	require.False(t, createdSet[skipped.ID])
	runs, err := repo.ListRuns(ctx, "co-1", domain.WorkflowRunFilter{Status: domain.WorkflowRunStatusSkipped})
	require.NoError(t, err)
	require.Len(t, runs, 1)
	require.Equal(t, "", runs[0].WorkflowID)
	require.NotNil(t, runs[0].CompletedAt)
	_, _, err = repo.RequeueFailedRunScoped(ctx, "co-1", skipped.ID)
	require.ErrorIs(t, err, domain.ErrWorkflowRunNotFailed)

	// 7. Causation depth of runs that wrote to a thread.
	_, found, err := repo.MaxCausationDepthForThread(ctx, "th-1")
	require.NoError(t, err)
	require.False(t, found)
	require.NoError(t, repo.SetRunTargetThread(ctx, run.ID, "th-1"))
	depth, found, err := repo.MaxCausationDepthForThread(ctx, "th-1")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, 2, depth)
}
