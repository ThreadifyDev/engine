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
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/archiver"
	"github.com/threadify/engine/internal/broker"
	"github.com/threadify/engine/internal/database"
	"github.com/threadify/engine/internal/domain"
	natsrepo "github.com/threadify/engine/internal/repository/nats"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/profiledef"
	"github.com/threadify/engine/pkg/rulebook"
	"threadify-go/shared/metricbuilder"
)

const testRefundProfileJS = `
const { profile, query, col, agg } = require("@threadify/profiles");
module.exports = profile("customers", {
  name: "Customers",
  refs: ["customer_id"],
  metrics: {
    refund_count: {
      label: "Refund count",
      query: query.steps("issue_refund").where(col.status.eq("success")).select({ count: agg.countDistinct(col.threadId) }),
    },
    refund_step_count: {
      label: "Refund step count",
      query: query.steps("issue_refund").where(col.status.eq("success")).select({ count: agg.count() }),
    },
  },
});
`

func compileTestProfileQuery(t *testing.T, metricKey string, timeMode metricbuilder.DecisionTimeMode, src metricbuilder.DecisionSourceMode) *metricbuilder.CompiledQuery {
	t.Helper()
	manifest, err := profiledef.Compile(testRefundProfileJS, profiledef.DefaultLimits)
	require.NoError(t, err)
	for _, m := range manifest.Metrics {
		if m.Key == metricKey {
			var ast metricbuilder.QueryAST
			require.NoError(t, json.Unmarshal(m.Query, &ast))
			cq, err := metricbuilder.CompileDecisionQueryAST(&ast, metricbuilder.DecisionCompileOptions{TimeMode: timeMode, SourceMode: src})
			require.NoError(t, err)
			return cq
		}
	}
	t.Fatalf("metric %q not found", metricKey)
	return nil
}

func TestProfileDecisionLiveVisibilityAndArchivalParityPostgres(t *testing.T) {
	dsn := os.Getenv("THREADIFY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set THREADIFY_TEST_DATABASE_URL to test real PostgreSQL")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	defer admin.Close()

	schema := fmt.Sprintf("profile_dec_parity_%d", time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	defer func() { _, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE") }()

	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	defer pool.Close()

	require.NoError(t, (&database.PostgresDB{Pool: pool}).InitSchema(ctx))
	_, err = pool.Exec(ctx, `
		INSERT INTO companies (id, name) VALUES ('co-1', 'Acme');
		INSERT INTO teams (id, company_id, name, slug, is_default) VALUES
			('team-a', 'co-1', 'Support', 'support', true),
			('team-b', 'co-1', 'Other', 'other', false);
		INSERT INTO service_accounts (id, company_id, team_id, name) VALUES
			('sa-a', 'co-1', 'team-a', 'support-bot'),
			('sa-b', 'co-1', 'team-b', 'other-bot');
	`)
	require.NoError(t, err)

	liveRollThreads := compileTestProfileQuery(t, "refund_count", metricbuilder.DecisionTimeRolling, metricbuilder.DecisionSourceLive)
	liveAllThreads := compileTestProfileQuery(t, "refund_count", metricbuilder.DecisionTimeAllTime, metricbuilder.DecisionSourceLive)
	liveRollSteps := compileTestProfileQuery(t, "refund_step_count", metricbuilder.DecisionTimeRolling, metricbuilder.DecisionSourceLive)
	archRollThreads := compileTestProfileQuery(t, "refund_count", metricbuilder.DecisionTimeRolling, metricbuilder.DecisionSourceArchived)
	archAllThreads := compileTestProfileQuery(t, "refund_count", metricbuilder.DecisionTimeAllTime, metricbuilder.DecisionSourceArchived)
	archRollSteps := compileTestProfileQuery(t, "refund_step_count", metricbuilder.DecisionTimeRolling, metricbuilder.DecisionSourceArchived)

	// Start embedded JetStream with archiver paused until after live visibility checks.
	ownedBroker, err := broker.Start(ctx, broker.Options{Mode: "embedded", StoreDir: t.TempDir(), MaxMemoryBytes: 16 << 20, MaxStoreBytes: 64 << 20})
	require.NoError(t, err)
	defer func() { _ = ownedBroker.Close(context.Background()) }()
	nc, err := nats.Connect(nats.DefaultURL, ownedBroker.ClientOptions()...)
	require.NoError(t, err)
	defer nc.Close()
	js, err := jetstream.New(nc)
	require.NoError(t, err)
	_, err = js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name: natsrepo.StreamStepState, Subjects: []string{natsrepo.SubjectStepState},
		Storage: jetstream.FileStorage, Retention: jetstream.WorkQueuePolicy, Discard: jetstream.DiscardNew, MaxBytes: 4 << 20,
	})
	require.NoError(t, err)

	mirror := postgres.NewThreadMirrorStore()
	notifier := postgres.NewLiveNotifier(pool, zap.NewNop())
	defer notifier.Close()
	accessRepo := postgres.NewLiveAccessRepository(pool, nil, mirror, zap.NewNop())
	stepRepo := postgres.NewLiveStepStateRepository(pool, nil, mirror, notifier, zap.NewNop())
	metricsRepo := postgres.NewMetricsRepository(pool, zap.NewNop())

	asOf := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	winStart := asOf.Add(-45 * 24 * time.Hour)

	createThread := func(threadID, actorID, customerID string, startedAt time.Time) {
		raw, _ := json.Marshal(map[string]any{
			"id": threadID, "rulebookName": "refunds", "refs": map[string]string{"customer_id": customerID},
			"ownerId": actorID, "companyId": "co-1", "status": "active", "startedAt": startedAt.UTC().Format(time.RFC3339Nano),
		})
		s := string(raw)
		_, gErr := accessRepo.GrantOrUpdateAccess(ctx, domain.GrantAccessParams{
			ThreadID: threadID, UserID: actorID, Role: "owner", RuntimeRole: "owner", InvitedBy: "self", ThreadData: &s,
		})
		require.NoError(t, gErr)
	}
	publishArchive := func(stepID, threadID, stepName, idempKey, status, actor string, retries int, firstSeen string, updatedAt time.Time) {
		payload, _ := json.Marshal(map[string]any{
			"stepId": stepID, "threadId": threadID, "stepName": stepName, "idempotencyKey": idempKey,
			"status": status, "retryCount": retries, "firstSeenAt": firstSeen,
			"lastUpdatedAt": updatedAt.UTC().Format(time.RFC3339Nano), "actor": actor,
		})
		_, pErr := js.Publish(ctx, natsrepo.SubjectStepState, payload)
		require.NoError(t, pErr)
	}
	commitStep := func(threadID, idempKey, status, actor string, updatedAt time.Time, critical bool) {
		stepID := "step-" + uuid.NewString()
		var viols []domain.Violation
		if critical {
			viols = []domain.Violation{{Type: "rule_violated", Severity: "critical", Message: "blocked"}}
		}
		res, cErr := stepRepo.CommitCodeRulebookStep(ctx, domain.ValidateStepParams{
			ThreadID: threadID, StepID: stepID, StepName: "issue_refund", IdempotencyKey: idempKey,
			Status: status, Actor: actor, Timestamp: updatedAt.UTC().Format(time.RFC3339Nano), ExistingViolations: viols,
		}, rulebook.Step{Name: "issue_refund", Status: status, Actor: actor}, domain.WaitResult{ThreadID: threadID, StepID: stepID, StepName: "issue_refund", Decision: "passed"}, true)
		require.NoError(t, cErr)
		publishArchive(stepID, threadID, "issue_refund", idempKey, res.Status, actor, res.RetryCount, res.FirstSeenAt, updatedAt)
	}

	// 1. Old thread (90d), recent refund (10d) -> counts in 45d & allTime.
	createThread("th-1", "sa-a", "cust-1", asOf.Add(-90*24*time.Hour))
	commitStep("th-1", "k1", "success", "sa-a", asOf.Add(-10*24*time.Hour), false)
	// 2. Two successful steps on one thread -> 1 distinct thread, 2 steps.
	createThread("th-2", "sa-a", "cust-1", asOf.Add(-5*24*time.Hour))
	commitStep("th-2", "k1", "success", "sa-a", asOf.Add(-5*24*time.Hour), false)
	commitStep("th-2", "k2", "success", "sa-a", asOf.Add(-4*24*time.Hour), false)
	// 3. Retry failed -> success -> counts.
	createThread("th-3", "sa-a", "cust-1", asOf.Add(-3*24*time.Hour))
	commitStep("th-3", "k1", "failed", "sa-a", asOf.Add(-3*24*time.Hour), false)
	commitStep("th-3", "k1", "success", "sa-a", asOf.Add(-2*24*time.Hour), false)
	// 4. Retry success -> critical violation -> excluded.
	createThread("th-4", "sa-a", "cust-1", asOf.Add(-2*24*time.Hour))
	commitStep("th-4", "k1", "success", "sa-a", asOf.Add(-2*24*time.Hour), false)
	commitStep("th-4", "k1", "success", "sa-a", asOf.Add(-1*24*time.Hour), true)
	// 5–6. Exact rolling boundaries (asOf-45d and asOf) -> both count.
	createThread("th-5", "sa-a", "cust-1", asOf.Add(-50*24*time.Hour))
	commitStep("th-5", "k1", "success", "sa-a", winStart, false)
	createThread("th-6", "sa-a", "cust-1", asOf.Add(-1*time.Hour))
	commitStep("th-6", "k1", "success", "sa-a", asOf, false)
	// 7. Recent thread (5d), old step (60d) -> excluded from 45d, included in allTime.
	createThread("th-7", "sa-a", "cust-1", asOf.Add(-5*24*time.Hour))
	commitStep("th-7", "k1", "success", "sa-a", asOf.Add(-60*24*time.Hour), false)
	// 8–10. Future step (>asOf), other team, and other customer -> all excluded.
	createThread("th-8", "sa-a", "cust-1", asOf)
	commitStep("th-8", "k1", "success", "sa-a", asOf.Add(time.Second), false)
	createThread("th-9", "sa-b", "cust-1", asOf.Add(-24*time.Hour))
	commitStep("th-9", "k1", "success", "sa-b", asOf.Add(-24*time.Hour), false)
	createThread("th-10", "sa-a", "cust-2", asOf.Add(-24*time.Hour))
	commitStep("th-10", "k1", "success", "sa-a", asOf.Add(-24*time.Hour), false)

	// Archiver is paused: thread_step_states is empty while live sees all 5 threads / 6 steps / 6 allTime immediately.
	var archivedRows int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM thread_step_states`).Scan(&archivedRows))
	require.Equal(t, 0, archivedRows)

	mkBatch := func(rollT, rollS, allT *metricbuilder.CompiledQuery) []postgres.DecisionMetricQuery {
		return []postgres.DecisionMetricQuery{
			{Key: "threads_45d", SQL: rollT.SQL, RefValue: "cust-1", RefKeys: []string{"customer_id"}, TeamIDs: []string{"team-a"}, StartTime: &winStart, EndTime: asOf, Params: rollT.Params},
			{Key: "steps_45d", SQL: rollS.SQL, RefValue: "cust-1", RefKeys: []string{"customer_id"}, TeamIDs: []string{"team-a"}, StartTime: &winStart, EndTime: asOf, Params: rollS.Params},
			{Key: "threads_all", SQL: allT.SQL, RefValue: "cust-1", RefKeys: []string{"customer_id"}, TeamIDs: []string{"team-a"}, EndTime: asOf, Params: allT.Params},
			{Key: "valid_zero", SQL: rollT.SQL, RefValue: "cust-none", RefKeys: []string{"customer_id"}, TeamIDs: []string{"team-a"}, StartTime: &winStart, EndTime: asOf, Params: rollT.Params},
		}
	}

	liveRes, err := metricsRepo.EvaluateDecisionMetricsBatch(ctx, mkBatch(liveRollThreads, liveRollSteps, liveAllThreads), postgres.DecisionEvalOptions{Timeout: 250 * time.Millisecond})
	require.NoError(t, err)
	require.Equal(t, map[string]int64{"threads_45d": 5, "steps_45d": 6, "threads_all": 6, "valid_zero": 0}, liveRes)

	// Unpause StepStateConsumer and verify exact parity once archival catches up.
	consumer, err := archiver.NewStepStateConsumer(js, pool, 50, 25*time.Millisecond, "parity-test", zap.NewNop())
	require.NoError(t, err)
	require.NoError(t, consumer.Start(ctx))
	defer consumer.Stop()

	require.Eventually(t, func() bool {
		stream, sErr := js.Stream(ctx, natsrepo.StreamStepState)
		if sErr != nil {
			return false
		}
		info, iErr := stream.Info(ctx)
		return iErr == nil && info.State.Msgs == 0
	}, 5*time.Second, 20*time.Millisecond)

	archRes, err := metricsRepo.EvaluateDecisionMetricsBatch(ctx, mkBatch(archRollThreads, archRollSteps, archAllThreads), postgres.DecisionEvalOptions{Timeout: 250 * time.Millisecond})
	require.NoError(t, err)
	require.Equal(t, liveRes, archRes)

	// No-rulebook thread (via the atomic ingestion path) + live failure override before archival catches up.
	createThread("th-no-rb", "sa-a", "cust-1", asOf.Add(-24*time.Hour))
	live := postgres.NewLiveThreadRepository(pool, nil, notifier, mirror, zap.NewNop())
	_, _, err = live.CommitStepEvent(ctx, domain.StepEvent{
		ThreadID: "th-no-rb", StepName: "issue_refund", IdempotencyKey: "k1", StepID: "step-no-rb", Status: "success", Timestamp: asOf.Add(-24 * time.Hour),
	}, "sa-a", "v1", func(string) (string, error) { return "hash1", nil })
	require.NoError(t, err)
	_, err = stepRepo.CommitCodeRulebookStep(ctx, domain.ValidateStepParams{
		ThreadID: "th-1", StepID: "step-ov-" + uuid.NewString(), StepName: "issue_refund", IdempotencyKey: "k1",
		Status: "failed", Actor: "sa-a", Timestamp: asOf.Add(-time.Minute).UTC().Format(time.RFC3339Nano),
	}, rulebook.Step{Name: "issue_refund", Status: "failed", Actor: "sa-a"}, domain.WaitResult{ThreadID: "th-1", StepID: "step-ov", StepName: "issue_refund", Decision: "passed"}, true)
	require.NoError(t, err)

	afterRes, err := metricsRepo.EvaluateDecisionMetricsBatch(ctx, []postgres.DecisionMetricQuery{
		{Key: "live", SQL: liveRollThreads.SQL, RefValue: "cust-1", RefKeys: []string{"customer_id"}, TeamIDs: []string{"team-a"}, StartTime: &winStart, EndTime: asOf, Params: liveRollThreads.Params},
	}, postgres.DecisionEvalOptions{Timeout: 250 * time.Millisecond})
	require.NoError(t, err)
	require.Equal(t, int64(5), afterRes["live"]) // 5 + 1 (no-rulebook) - 1 (live override to failed)

	// Tight decision deadline fails closed on slow query.
	_, timeoutErr := metricsRepo.EvaluateDecisionMetricsBatch(ctx, []postgres.DecisionMetricQuery{{
		Key: "slow", SQL: "SELECT CASE WHEN pg_sleep(0.2) IS NULL THEN COUNT(*) ELSE COUNT(*) END FROM thread_live_step_states s WHERE EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = s.thread_id AND _tt.team_id = ANY(@team_ids))",
		RefValue: "cust-1", RefKeys: []string{"customer_id"}, TeamIDs: []string{"team-a"}, StartTime: &winStart, EndTime: asOf,
	}}, postgres.DecisionEvalOptions{Timeout: 25 * time.Millisecond})
	require.Error(t, timeoutErr)
}
