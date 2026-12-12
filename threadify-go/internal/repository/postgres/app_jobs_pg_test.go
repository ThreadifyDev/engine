package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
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
)

func newAppJobsPGRepository(t *testing.T) (context.Context, *pgxpool.Pool, *postgres.JobRepository, string) {
	t.Helper()
	dsn := os.Getenv("THREADIFY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set THREADIFY_TEST_DATABASE_URL to test real PostgreSQL")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(admin.Close)

	schema := fmt.Sprintf("app_jobs_test_%d", time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE") })

	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	require.NoError(t, (&database.PostgresDB{Pool: pool}).InitSchema(ctx))
	_, err = pool.Exec(ctx, `INSERT INTO companies (id, name) VALUES ('co-1', 'Acme')`)
	require.NoError(t, err)
	require.NoError(t, (&database.PostgresDB{Pool: pool}).InitSchema(ctx))

	repo := postgres.NewJobRepository(pool)
	teamID, err := repo.DefaultTeamID(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, teamID)

	return ctx, pool, repo, teamID
}

func TestAppJobsPostgresLifecycleAndFencing(t *testing.T) {
	ctx, _, repo, teamID := newAppJobsPGRepository(t)

	// 1. Register app job and verify upsert + list.
	reg, err := repo.UpsertAppJobRegistration(ctx, &domain.AppJobRegistration{
		CompanyID:       "co-1",
		TeamID:          teamID,
		Name:            "fulfill_paid_order",
		Description:     "Reserve stock and ship",
		ServiceName:     "order-service",
		Version:         "1",
		InputSchemaJSON: json.RawMessage(`{"type":"object","properties":{"orderId":{"type":"string"}}}`),
		SchemaHash:      "abc123",
		TimeoutMs:       300000,
		RetryAttempts:   2,
		RetryBackoffMs:  1000,
	})
	require.NoError(t, err)
	require.Equal(t, "fulfill_paid_order", reg.Name)

	regs, err := repo.ListAppJobRegistrationsByName(ctx, "co-1", "fulfill_paid_order")
	require.NoError(t, err)
	require.Len(t, regs, 1)
	require.Equal(t, "order-service", regs[0].ServiceName)

	// 2. Insert an app job run and verify hosted ClaimDueRuns does NOT claim it.
	deadline := time.Now().UTC().Add(5 * time.Minute)
	runID := uuid.NewString()
	created, err := repo.CreateRunsIfAbsentBatch(ctx, []domain.JobRun{{
		ID:                 runID,
		CompanyID:          "co-1",
		TeamID:             teamID,
		Kind:               domain.JobKindApp,
		JobName:            "fulfill_paid_order",
		TriggerThreadID:    "th-1",
		TriggerType:        "step",
		TriggerEventID:     "ev-app-1",
		TriggerPayloadJSON: json.RawMessage(`{"orderId":"ORD-1"}`),
		Status:             domain.JobRunStatusQueued,
		MaxAttempts:        2,
		RetryBackoffMs:     1000,
		DeadlineAt:         &deadline,
	}})
	require.NoError(t, err)
	require.True(t, created[runID])

	hostedDue, err := repo.ClaimDueRuns(ctx, 10, time.Minute)
	require.NoError(t, err)
	require.Empty(t, hostedDue, "hosted sweeper must never claim kind='app' runs")

	// 3. Claim app run on worker v1, extend lease, then release without burning an attempt.
	c1, err := repo.ClaimAppJobRun(ctx, runID, "order-service", "sess-1", "1", time.Minute)
	require.NoError(t, err)
	require.NotNil(t, c1)
	require.NotEmpty(t, c1.LeaseToken)
	require.Equal(t, 1, c1.AttemptCount)
	require.False(t, c1.VersionMismatch)

	ok, err := repo.ExtendRunLease(ctx, runID, c1.LeaseToken, time.Minute)
	require.NoError(t, err)
	require.True(t, ok)

	_, err = repo.VerifyRunLease(ctx, runID, c1.LeaseToken)
	require.NoError(t, err)

	released, err := repo.ReleaseRunWithoutAttempt(ctx, runID, c1.LeaseToken, "graceful shutdown")
	require.NoError(t, err)
	require.True(t, released)

	// 4. Claim again on worker v2 (deploy mid-run!) -> attempt_count stays 1, version_mismatch=true.
	dueApp, err := repo.ClaimDueAppJobRuns(ctx, "co-1", teamID, "fulfill_paid_order", "order-service", "sess-2", "2", 5, time.Minute)
	require.NoError(t, err)
	require.Len(t, dueApp, 1)
	c2 := dueApp[0]
	require.Equal(t, 1, c2.AttemptCount, "graceful release must not burn an attempt")
	require.True(t, c2.VersionMismatch, "changing worker version from 1 to 2 must set version_mismatch")
	require.NotEqual(t, c1.LeaseToken, c2.LeaseToken)

	// Stale token from worker 1 is fenced out on heartbeat, verify, and complete.
	ok, err = repo.ExtendRunLease(ctx, runID, c1.LeaseToken, time.Minute)
	require.NoError(t, err)
	require.False(t, ok)

	_, err = repo.VerifyRunLease(ctx, runID, c1.LeaseToken)
	require.ErrorIs(t, err, domain.ErrJobLeaseMismatch)

	updated, err := repo.MarkRunCompletedWithOutput(ctx, runID, c1.LeaseToken, domain.JobRunStatusCompleted, "", json.RawMessage(`{"stale":true}`))
	require.NoError(t, err)
	require.False(t, updated)

	// Valid token from worker 2 completes the run and stores output_json.
	updated, err = repo.MarkRunCompletedWithOutput(ctx, runID, c2.LeaseToken, domain.JobRunStatusCompleted, "", json.RawMessage(`{"trackingNumber":"TRK-7"}`))
	require.NoError(t, err)
	require.True(t, updated)

	finalRun, err := repo.GetRun(ctx, runID)
	require.NoError(t, err)
	require.Equal(t, domain.JobRunStatusCompleted, finalRun.Status)
	require.JSONEq(t, `{"trackingNumber":"TRK-7"}`, string(finalRun.OutputJSON))

	// 5. Disconnect on final attempt fails the run immediately instead of re-queueing a phantom attempt.
	run2ID := uuid.NewString()
	_, err = repo.CreateRunsIfAbsentBatch(ctx, []domain.JobRun{{
		ID:                 run2ID,
		CompanyID:          "co-1",
		TeamID:             teamID,
		Kind:               domain.JobKindApp,
		JobName:            "fulfill_paid_order",
		TriggerThreadID:    "th-1",
		TriggerType:        "step",
		TriggerEventID:     "ev-app-2",
		TriggerPayloadJSON: json.RawMessage(`{}`),
		Status:             domain.JobRunStatusQueued,
		MaxAttempts:        1,
		DeadlineAt:         &deadline,
	}})
	require.NoError(t, err)
	c3, err := repo.ClaimAppJobRun(ctx, run2ID, "order-service", "sess-crash", "2", time.Minute)
	require.NoError(t, err)
	require.NotNil(t, c3)

	relRuns, err := repo.ReleaseSessionRuns(ctx, "sess-crash")
	require.NoError(t, err)
	require.Len(t, relRuns, 1)
	require.Equal(t, domain.JobRunStatusFailed, relRuns[0].Status)

	// Failed app job (with NULL job_id) can still be manually retried via RequeueFailedRunScoped.
	requeued, prior, err := repo.RequeueFailedRunScoped(postgres.WithTeamScope(ctx, postgres.TeamScope{All: true}), "co-1", run2ID)
	require.NoError(t, err)
	require.Equal(t, domain.JobRunStatusFailed, prior)
	require.Equal(t, domain.JobRunStatusQueued, requeued.Status)
	require.Equal(t, domain.JobKindApp, requeued.Kind)

	// 6. ExpireTimedOutRuns fails queued runs past deadline_at.
	past := time.Now().UTC().Add(-1 * time.Second)
	run3ID := uuid.NewString()
	_, err = repo.CreateRunsIfAbsentBatch(ctx, []domain.JobRun{{
		ID:                 run3ID,
		CompanyID:          "co-1",
		TeamID:             teamID,
		Kind:               domain.JobKindApp,
		JobName:            "fulfill_paid_order",
		TriggerThreadID:    "th-1",
		TriggerType:        "step",
		TriggerEventID:     "ev-app-3",
		TriggerPayloadJSON: json.RawMessage(`{}`),
		Status:             domain.JobRunStatusQueued,
		MaxAttempts:        5,
		DeadlineAt:         &past,
	}})
	require.NoError(t, err)
	expired, err := repo.ExpireTimedOutRuns(ctx, 10)
	require.NoError(t, err)
	require.Len(t, expired, 1)
	require.Equal(t, run3ID, expired[0].ID)
	require.Equal(t, domain.JobRunStatusFailed, expired[0].Status)
}

func TestJobCheckpointFencingPostgres(t *testing.T) {
	ctx, pool, repo, teamID := newAppJobsPGRepository(t)
	newRun := func(t *testing.T) *domain.JobRun {
		t.Helper()
		id := uuid.NewString()
		deadline := time.Now().Add(time.Minute)
		_, err := repo.CreateRunsIfAbsentBatch(ctx, []domain.JobRun{{
			ID: id, CompanyID: "co-1", TeamID: teamID, Kind: domain.JobKindApp,
			JobName: "checkpoint_test", TriggerThreadID: "th-1", TriggerEventID: id,
			Status: domain.JobRunStatusQueued, DeadlineAt: &deadline, MaxAttempts: 5,
		}})
		require.NoError(t, err)
		run, err := repo.ClaimAppJobRun(ctx, id, "test-app", "worker-1", "1", time.Minute)
		require.NoError(t, err)
		require.NotNil(t, run)
		return run
	}
	checkpoint := func(run *domain.JobRun) domain.JobRunStep {
		return domain.JobRunStep{
			RunID: run.ID, Seq: 1, StepName: "reserve", IdempotencyKey: run.ID + "/1",
			Status: domain.JobStepStatusCompleted, OutputJSON: json.RawMessage(`{"worker":1}`),
			CreatedAt: time.Now(),
		}
	}

	t.Run("takeover after access check cannot write ledger or checkpoint", func(t *testing.T) {
		run := newRun(t)
		_, err := repo.VerifyRunLease(ctx, run.ID, run.LeaseToken)
		require.NoError(t, err)
		ok, err := repo.ReleaseRunWithoutAttempt(ctx, run.ID, run.LeaseToken, "takeover")
		require.NoError(t, err)
		require.True(t, ok)
		next, err := repo.ClaimAppJobRun(ctx, run.ID, "test-app", "worker-2", "2", time.Minute)
		require.NoError(t, err)
		require.NotNil(t, next)
		step := checkpoint(next)
		step.OutputJSON = json.RawMessage(`{"worker":2}`)
		require.NoError(t, repo.SaveRunStepFenced(ctx, next.LeaseToken, step, func(context.Context) error { return nil }))

		called := false
		err = repo.SaveRunStepFenced(ctx, run.LeaseToken, checkpoint(run), func(context.Context) error { called = true; return nil })
		require.ErrorIs(t, err, domain.ErrJobLeaseMismatch)
		require.False(t, called, "a stale attempt must not reach the thread ledger")
		stored, err := repo.GetRunStep(ctx, run.ID, 1)
		require.NoError(t, err)
		require.JSONEq(t, `{"worker":2}`, string(stored.OutputJSON))
	})

	t.Run("ownership cannot change during ledger and checkpoint writes", func(t *testing.T) {
		run := newRun(t)
		entered, proceed := make(chan struct{}), make(chan struct{})
		defer func() {
			select {
			case <-proceed:
			default:
				close(proceed)
			}
		}()
		saved := make(chan error, 1)
		go func() {
			saved <- repo.SaveRunStepFenced(ctx, run.LeaseToken, checkpoint(run), func(context.Context) error {
				close(entered)
				<-proceed
				return nil
			})
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("checkpoint did not enter ledger")
		}

		released := make(chan error, 1)
		go func() {
			ok, err := repo.ReleaseRunWithoutAttempt(ctx, run.ID, run.LeaseToken, "takeover")
			if err == nil && !ok {
				err = errors.New("release did not update run")
			}
			released <- err
		}()
		require.Eventually(t, func() bool {
			var waiting bool
			err := pool.QueryRow(ctx, `SELECT EXISTS (
				SELECT 1 FROM pg_stat_activity
				WHERE wait_event_type = 'Lock' AND query LIKE '%UPDATE job_runs%'
				AND pid <> pg_backend_pid())`).Scan(&waiting)
			return err == nil && waiting
		}, 5*time.Second, 10*time.Millisecond, "release must wait for the checkpoint ownership lock")
		close(proceed)
		require.NoError(t, <-saved)
		require.NoError(t, <-released)
		stored, err := repo.GetRunStep(ctx, run.ID, 1)
		require.NoError(t, err)
		require.NotNil(t, stored, "checkpoint must commit before ownership is released")
	})

	for _, invalid := range []string{"empty token", "missing lease", "expired lease", "expired deadline", "completed run"} {
		t.Run(invalid, func(t *testing.T) {
			run := newRun(t)
			token := run.LeaseToken
			switch invalid {
			case "empty token":
				token = ""
			case "missing lease":
				_, err := pool.Exec(ctx, `UPDATE job_runs SET lease_until = NULL WHERE id = $1`, run.ID)
				require.NoError(t, err)
			case "expired lease":
				_, err := pool.Exec(ctx, `UPDATE job_runs SET lease_until = NOW() - interval '1 second' WHERE id = $1`, run.ID)
				require.NoError(t, err)
			case "expired deadline":
				_, err := pool.Exec(ctx, `UPDATE job_runs SET deadline_at = NOW() - interval '1 second' WHERE id = $1`, run.ID)
				require.NoError(t, err)
			case "completed run":
				_, err := repo.MarkRunCompletedWithOutput(ctx, run.ID, token, domain.JobRunStatusCompleted, "", nil)
				require.NoError(t, err)
			}
			err := repo.SaveRunStepFenced(ctx, token, checkpoint(run), func(context.Context) error { t.Error("invalid owner reached ledger"); return nil })
			require.ErrorIs(t, err, domain.ErrJobLeaseMismatch)
			step, err := repo.GetRunStep(ctx, run.ID, 1)
			require.NoError(t, err)
			require.Nil(t, step)
		})
	}

	t.Run("lease is checked after waiting for the ownership lock", func(t *testing.T) {
		run := newRun(t)
		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		defer tx.Rollback(ctx)
		_, err = tx.Exec(ctx, `UPDATE job_runs SET lease_until = clock_timestamp() + interval '100 milliseconds' WHERE id = $1`, run.ID)
		require.NoError(t, err)
		saved := make(chan error, 1)
		go func() {
			saved <- repo.SaveRunStepFenced(ctx, run.LeaseToken, checkpoint(run), func(context.Context) error {
				t.Error("lease expired while waiting, but save reached ledger")
				return nil
			})
		}()
		require.Eventually(t, func() bool {
			var expired bool
			err := tx.QueryRow(ctx, `SELECT lease_until < clock_timestamp() FROM job_runs WHERE id = $1`, run.ID).Scan(&expired)
			return err == nil && expired
		}, 5*time.Second, 10*time.Millisecond)
		require.NoError(t, tx.Commit(ctx))
		require.ErrorIs(t, <-saved, domain.ErrJobLeaseMismatch)
	})

	t.Run("ledger error rolls back and releases ownership lock", func(t *testing.T) {
		run := newRun(t)
		failed := errors.New("ledger unavailable")
		require.ErrorIs(t, repo.SaveRunStepFenced(ctx, run.LeaseToken, checkpoint(run), func(context.Context) error { return failed }), failed)
		step, err := repo.GetRunStep(ctx, run.ID, 1)
		require.NoError(t, err)
		require.Nil(t, step)
		ok, err := repo.ReleaseRunWithoutAttempt(ctx, run.ID, run.LeaseToken, "retry")
		require.NoError(t, err)
		require.True(t, ok)
	})
}
