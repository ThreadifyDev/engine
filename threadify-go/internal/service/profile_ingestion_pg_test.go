package service

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	sharedrepo "threadify-go/shared/repository"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	enginemocks "github.com/threadify/engine/internal/service/mocks/engine"
	"github.com/threadify/engine/pkg/rulebook"
)

// No archiver or validation worker runs here. A successful receipt must
// already be visible from another connection, even under queue backpressure.
func TestProfileIngestionAtomicPostgres(t *testing.T) {
	dsn := os.Getenv("THREADIFY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set THREADIFY_TEST_DATABASE_URL to test real PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool := openIsolatedProfileDecisionSchema(t, ctx, dsn)
	exec := func(sql string) { t.Helper(); _, err := pool.Exec(ctx, sql); require.NoError(t, err) }
	exec(`INSERT INTO threads(id,company_id,owner_id,status) VALUES ('t1','co-1','owner','active');
		INSERT INTO thread_teams(thread_id,team_id,source) VALUES ('t1','team-a','starter');

		CREATE SEQUENCE attempts;
		CREATE FUNCTION simulate_failure() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.idempotency_key = 'hard' THEN RAISE EXCEPTION 'storage offline'; END IF;
			IF NEW.idempotency_key = 'transient' AND nextval('attempts') = 1 THEN
			  RAISE EXCEPTION 'serialization failure' USING ERRCODE = '40001';
			END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER fail_write BEFORE INSERT ON thread_live_step_states FOR EACH ROW EXECUTE FUNCTION simulate_failure()`)
	plan := enginemocks.NewMockPlanService(gomock.NewController(t))
	plan.EXPECT().CheckCompany(gomock.Any(), "co-1").Return(nil).AnyTimes()
	logger := zap.NewNop()
	newEngine := func() *ThreadService {
		mirror := postgres.NewThreadMirrorStore()
		mirror.SeedCreatedWithAccess(&domain.Thread{ID: "t1", CompanyID: "co-1", OwnerID: "owner", Status: domain.ThreadStatusActive}, "owner", nil)
		live := postgres.NewLiveThreadRepository(pool, nil, nil, mirror, logger)
		return &ThreadService{repo: live, planService: plan, accessService: NewThreadAccessService(nil, nil, nil, logger),
			stepEventService: NewStepEventService(live, live, nil, nil, logger), notificationService: &NotificationService{logger: logger}, logger: logger}
	}
	now := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	send := func(s *ThreadService, key string) *domain.RecordEventResponse {
		at := now.Format(time.RFC3339Nano)
		return s.RecordEventForIngestion(ctx, &domain.RecordEventCmd{ThreadID: "t1", StepName: "issue_refund", ServiceName: "support", Status: "success", StartedAt: at, FinishedAt: at, Context: map[string]string{}, Refs: map[string]string{"customer_id": "cust"}, IdempotencyKey: key}, "owner", "co-1")
	}
	check := func(n int) {
		t.Helper()
		var hashes, steps, retries, archived, refs int
		require.NoError(t, pool.QueryRow(ctx, `SELECT hash_event_count,
			(SELECT count(*) FROM thread_live_step_states WHERE NOT validation_pending),
			(SELECT COALESCE(sum(retry_count),0) FROM thread_live_step_states),
			(SELECT count(*) FROM thread_step_states),
			(SELECT count(*) FROM thread_refs WHERE thread_id='t1' AND ref_key='customer_id' AND ref_value='cust')
			FROM threads WHERE id='t1'`).Scan(&hashes, &steps, &retries, &archived, &refs))
		require.Equal(t, min(n, 1), refs)
		require.Equal(t, []int{n, n, 0, 0}, []int{hashes, steps, retries, archived})
	}
	s := newEngine()
	first := send(s, "hard")
	require.Equal(t, StepStatusError, first.Status)
	require.False(t, first.IsDuplicate)
	check(0)
	require.Equal(t, StepStatusSuccess, send(s, "transient").Status)
	check(1)
	exec("DROP TRIGGER fail_write ON thread_live_step_states")
	retry := send(s, "hard")
	require.Equal(t, StepStatusSuccess, retry.Status, "%#v", retry)
	require.True(t, send(s, "hard").IsDuplicate)
	check(2)

	// Separate mirrors can both miss the same key. Only one ledger entry can commit.
	a, b := newEngine(), newEngine()
	results := make(chan *domain.RecordEventResponse, 2)
	for _, engine := range []*ThreadService{a, b} {
		go func() { results <- send(engine, "overlap") }()
	}
	got1, got2 := <-results, <-results
	require.NotEqual(t, got1.IsDuplicate, got2.IsDuplicate, "%#v %#v", got1, got2)
	require.ElementsMatch(t, []string{StepStatusSuccess, StepStatusError}, []string{got1.Status, got2.Status})
	check(3)

	// On a rulebook thread the pending receipt is durable but cannot count
	// as a committed success. Finalization does not increment retry_count.
	live := postgres.NewLiveThreadRepository(pool, nil, nil, nil, logger)
	_, _, err := live.CommitStepEvent(ctx, domain.StepEvent{ThreadID: "t1", StepID: "step4", StepName: "issue_refund", Status: "success", IdempotencyKey: "guarded", Timestamp: now, ValidationPending: true, NeedsWaitBarrier: true}, "owner", "v1", func(h string) (string, error) { return h + "1", nil })
	require.NoError(t, err)
	metricsRepo := postgres.NewMetricsRepository(pool, logger)
	svc := NewProfileCodeService(pool, metricsRepo, logger)
	scoped := teamCtx("team-a", false)
	source := strings.Replace(sampleCustomersProfileJS, "agg.countDistinct(col.threadId)", "agg.count()", 1)
	status, body := svc.SyncProfile(scoped, "u1", "co-1", SyncProfileRequest{Source: source, Compiled: source, Publish: true})
	require.Equal(t, 201, status, "%#v", body)
	binding, err := svc.ResolveProfileForRulebook(scoped, "co-1", "customers", 1, true)
	require.NoError(t, err)
	// The published metric has the same key, query and bindings when loaded
	// by the profile view and by the live side of a backtest.
	profile, err := sharedrepo.NewEntityProfileTypeRepository(pool).GetProfileTypeByID(scoped, binding.ProfileID)
	require.NoError(t, err)
	require.NotNil(t, profile)
	require.Len(t, profile.Metrics, 4)
	liveQueries, err := svc.store.LoadLiveMetricsForBacktest(scoped, binding.ProfileID)
	require.NoError(t, err)
	require.Len(t, liveQueries, len(profile.Metrics))
	byKey := make(map[string]liveMetricQuery)
	for _, query := range liveQueries {
		byKey[query.Key] = query
	}
	for _, m := range profile.Metrics {
		require.NotEmpty(t, m.SQL)
		require.Equal(t, m.Name, byKey[m.Key].Name)
		require.Equal(t, m.SQL, byKey[m.Key].SQL)
		require.Equal(t, m.Params, byKey[m.Key].Params)
		require.Equal(t, len(m.GroupBy) > 0, byKey[m.Key].HasGroupBy)
	}
	require.True(t, byKey["grouped_refunds"].HasGroupBy)
	require.NotEmpty(t, byKey["refund_count"].Params)
	// Count steps rather than distinct threads so duplicates are visible.
	q, _, _, _, err := compileProfileDecisionMetricQuery(binding, "refund_count", false, "45d", "cust", time.Now(), "refunds")
	require.NoError(t, err)
	count := func(want int64) {
		t.Helper()
		values, err := metricsRepo.EvaluateDecisionMetricsBatch(ctx, []postgres.DecisionMetricQuery{q}, postgres.DecisionEvalOptions{})
		require.NoError(t, err)
		require.Equal(t, want, values["refunds"])
	}
	count(3)
	steps := postgres.NewLiveStepStateRepository(pool, nil, nil, nil, logger)
	commit := func() bool {
		res, err := steps.CommitCodeRulebookStep(ctx, domain.ValidateStepParams{ThreadID: "t1", StepName: "issue_refund", StepID: "step4", IdempotencyKey: "guarded", Status: "success", Actor: "owner", Timestamp: now.Format(time.RFC3339Nano)}, rulebook.Step{Name: "issue_refund", Status: "success"}, domain.WaitResult{StepID: "step4", ThreadID: "t1", Decision: "passed"}, true)
		require.NoError(t, err)
		return res.AlreadyCommitted
	}
	// A rolled-back finalization can be retried without a second step log.
	exec(`CREATE SEQUENCE finalizations;
 CREATE FUNCTION fail_first_finalization() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
  IF nextval('finalizations')=1 THEN RAISE EXCEPTION 'deadlock' USING ERRCODE='40P01'; END IF;
  RETURN NEW;
 END $$;
 CREATE TRIGGER retry_finalize BEFORE INSERT ON thread_live_steps FOR EACH ROW EXECUTE FUNCTION fail_first_finalization()`)
	require.False(t, commit())
	require.True(t, commit())
	check(4)
	count(4)
	var logs int
	require.NoError(t, pool.QueryRow(ctx, "SELECT count(*) FROM thread_live_steps").Scan(&logs))
	require.Equal(t, 1, logs)
}

func TestStepMirrorUsesTheDatabaseKey(t *testing.T) {
	mirror := postgres.NewThreadMirrorStore()
	mirror.SeedCreatedWithAccess(&domain.Thread{ID: "thread"}, "owner", nil)
	mirror.RecordSeenKey("thread", "order:paid", "batch")
	dup, _ := mirror.CheckSeenKey("thread", "order", "paid:batch")
	require.False(t, dup)
	dup, _ = mirror.CheckSeenKey("thread", "order:paid", "batch")
	require.True(t, dup)
}
