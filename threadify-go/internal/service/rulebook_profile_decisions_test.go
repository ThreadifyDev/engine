package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/database"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/metrics"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/rulebook"
)

type memoryProfileDecisionStore struct {
	records []domain.ProfileDecisionRecord
	err     error
}

func (s *memoryProfileDecisionStore) RecordProfileDecision(_ context.Context, rec domain.ProfileDecisionRecord) error {
	if s.err != nil {
		return s.err
	}
	rec.Seq = int64(len(s.records) + 1)
	s.records = append(s.records, rec)
	return nil
}
func (s *memoryProfileDecisionStore) ListProfileDecisions(_ context.Context, threadID string) ([]domain.ProfileDecisionRecord, error) {
	out := []domain.ProfileDecisionRecord{}
	for _, r := range s.records {
		if r.ThreadID == threadID {
			out = append(out, r)
		}
	}
	return out, nil
}

type stubCanWaitRepo struct {
	domain.WaitRepository
	claimFn   func(context.Context, domain.WaitRequest, string) (*domain.WaitResult, error)
	cancels   []domain.WaitRequest
	decisions ProfileDecisionStore
}

func (w *stubCanWaitRepo) LookupGrant(context.Context, domain.WaitRequest, string, bool) (*domain.WaitResult, error) {
	return nil, nil
}
func (w *stubCanWaitRepo) ClaimProfileGrant(ctx context.Context, req domain.WaitRequest, owner string, rec domain.ProfileDecisionRecord) (*domain.WaitResult, error) {
	grant, err := w.Claim(ctx, req, owner)
	if err == nil && grant.Decision == "allowed" {
		err = w.decisions.RecordProfileDecision(ctx, rec)
	}
	return grant, err
}
func (w *stubCanWaitRepo) Claim(ctx context.Context, req domain.WaitRequest, owner string) (*domain.WaitResult, error) {
	if req.Cancel {
		w.cancels = append(w.cancels, req)
		return &domain.WaitResult{Action: domain.WaitActionCan, ThreadID: req.ThreadID, StepName: req.StepName, InvocationID: req.InvocationID, Decision: "cancelled"}, nil
	}
	return w.claimFn(ctx, req, owner)
}

func TestReplayBeforeDecision_ZeroMissingAndMismatch(t *testing.T) {
	bundle := compilePinnedBundle(t, 1, sampleRefundRulebookJS, 1, "team-a", []string{"customer_id"})
	th := &domain.Thread{ID: "t1", CompanyID: "co-1", RulebookName: "refunds", Status: domain.ThreadStatusActive}
	mkRec := func(in ...domain.ResolvedProfileInput) domain.ProfileDecisionRecord {
		return domain.ProfileDecisionRecord{ThreadID: "t1", StepName: "issue_refund", Actor: "u1", AsOf: time.Now().UTC(), Inputs: in}
	}
	inp := func(ver int, team, metric, win string, allTime bool, val int64) domain.ResolvedProfileInput {
		return domain.ResolvedProfileInput{Profile: "customers", ProfileVersion: ver, ProfileTeamID: team, Metric: metric, Window: win, AllTime: allTime, RefKey: "customer_id", RefValue: "c1", Value: val}
	}
	for _, tc := range []struct {
		hist []rulebook.Step
		val  int64
		want string
	}{{nil, 0, rulebook.DecisionAllow}, {nil, 5, rulebook.DecisionDeny}, {[]rulebook.Step{{Name: "manual_review", Status: "success"}}, 5, rulebook.DecisionAllow}} {
		res, err := ReplayBeforeDecision(context.Background(), bundle, th, tc.hist, mkRec(inp(1, "team-a", "refund_count", "45d", false, tc.val)), ReplayBeforeOptions{})
		require.NoError(t, err)
		require.Equal(t, tc.want, res.Decision)
	}
	for _, tc := range []struct {
		name string
		b    *rulebook.Bundle
		rec  domain.ProfileDecisionRecord
	}{
		{"empty inputs", bundle, mkRec()},
		{"missing metric", bundle, mkRec(inp(1, "team-a", "other", "45d", false, 1))},
		{"version changed", bundle, mkRec(inp(2, "team-a", "refund_count", "45d", false, 1))},
		{"window changed", bundle, mkRec(inp(1, "team-a", "refund_count", "30d", false, 1))},
		{"allTime mismatch", bundle, mkRec(inp(1, "team-a", "refund_count", "", true, 1))},
		{"team changed", bundle, mkRec(inp(1, "team-b", "refund_count", "45d", false, 1))},
		{"unpinned bundle", compilePinnedBundle(t, 1, sampleRefundRulebookJS, 0, "team-a", []string{"customer_id"}), mkRec(inp(1, "team-a", "refund_count", "45d", false, 1))},
	} {
		_, err := ReplayBeforeDecision(context.Background(), tc.b, th, nil, tc.rec, ReplayBeforeOptions{})
		require.ErrorIs(t, err, ErrProfileDecisionUnavailable, tc.name)
	}
}

func TestReplayBeforeDecision_ImportedRulebookVersionIsolation(t *testing.T) {
	rootJS := `const { rulebook, buildRule } = require("@threadify/rules"); module.exports = rulebook("root", [buildRule("r1", { before: "issue_refund", check({ profiles, deny }) { if (profiles.customers.refund_count.within("45d") >= 5) deny("root"); }})]);`
	impJS := `const { rulebook, buildRule } = require("@threadify/rules"); module.exports = rulebook("imp", [buildRule("i1", { before: "issue_refund", check({ profiles, deny }) { const n = profiles.customers.refund_count.within("45d"); if (n >= 5) deny("imp saw " + n); }})]);`
	rootB, impB := compilePinnedBundle(t, 1, rootJS, 1, "team-a", []string{"customer_id"}), compilePinnedBundle(t, 2, impJS, 2, "team-a", []string{"customer_id"})
	bundle := &rulebook.Bundle{Root: rootB.Root, Members: []rulebook.VersionedRulebook{rootB.Root, impB.Root}}
	rec := domain.ProfileDecisionRecord{
		ThreadID: "t1", StepName: "issue_refund", AsOf: time.Now().UTC(),
		Inputs: []domain.ResolvedProfileInput{
			{Profile: "customers", ProfileVersion: 1, ProfileTeamID: "team-a", Metric: "refund_count", Window: "45d", Value: 2},
			{Profile: "customers", ProfileVersion: 2, ProfileTeamID: "team-a", Metric: "refund_count", Window: "45d", Value: 7},
		},
	}
	res, err := ReplayBeforeDecision(context.Background(), bundle, &domain.Thread{ID: "t1", CompanyID: "co-1", Status: domain.ThreadStatusActive}, nil, rec, ReplayBeforeOptions{})
	require.NoError(t, err)
	require.Equal(t, []string{rulebook.DecisionDeny, rulebook.OutcomePassed, rulebook.OutcomeDenied, "imp saw 7"}, []string{res.Decision, res.Verdicts[0].Outcome, res.Verdicts[1].Outcome, res.Verdicts[1].Message})
}

func TestBacktestRulebook_ProfileDecisionsAndMissingEvidence(t *testing.T) {
	store, asOf := newMemoryRulebookStore(), time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	bt := &memoryBacktestReader{threads: []postgres.BacktestThreadData{
		{
			Thread: &domain.Thread{ID: "th-rec", CompanyID: "co-1", RulebookName: "refunds", Status: domain.ThreadStatusCompleted, StartedAt: asOf.Add(-time.Hour)},
			Steps:  []rulebook.Step{{Name: "issue_refund", Status: "success", At: asOf.Add(time.Second).Format(time.RFC3339Nano)}},
			ProfileDecisions: []domain.ProfileDecisionRecord{{
				ThreadID: "th-rec", StepName: "issue_refund", Decision: "allowed", RulebookName: "refunds", RulebookVersion: 1, AsOf: asOf,
				Inputs: []domain.ResolvedProfileInput{{Profile: "customers", ProfileVersion: 1, ProfileTeamID: "team-a", Metric: "refund_count", Window: "45d", RefKey: "customer_id", RefValue: "c1", Value: 4}},
			}},
		},
		{
			Thread: &domain.Thread{ID: "th-miss", CompanyID: "co-1", RulebookName: "refunds", Status: domain.ThreadStatusCompleted, StartedAt: asOf.Add(-2 * time.Hour)},
			Steps:  []rulebook.Step{{Name: "issue_refund", Status: "success", At: asOf.Add(-time.Hour).Format(time.RFC3339Nano)}},
		},
	}}
	api := NewRulebookAPIService(store, nil, NewCodeRulebookService(store, memoryStepLog{}, zap.NewNop()), bt, zap.NewNop())
	api.SetProfileResolver(&fakeProfileResolver{profiles: map[string]*RulebookProfileBinding{"customers": compileTestProfileBinding(t, "team-a", 1, true, sampleCustomersProfileJS)}})
	ctxA := teamCtx("team-a", false)
	st, _ := api.SyncRulebook(ctxA, "u1", "co-1", "u1", SyncRulebookRequest{Source: sampleRefundRulebookJS, Compiled: sampleRefundRulebookJS, Publish: true})
	require.Equal(t, 200, st)

	candJS := `const { rulebook, buildRule } = require("@threadify/rules"); module.exports = rulebook("refunds", [buildRule("Review frequent refunds", { before: "issue_refund", check({ profiles, thread, deny }) { if (profiles.customers.refund_count.within("45d") >= 3 && !thread.succeeded("manual_review")) deny("Threshold 3"); } })]);`
	st, respAny := api.BacktestRulebook(ctxA, "co-1", BacktestRulebookRequest{Compiled: candJS})
	require.Equal(t, 200, st, "backtest: %#v", respAny)
	resp, byID := respAny.(BacktestRulebookResponse), map[string]BacktestThreadExample{}
	require.Equal(t, []int{2, 2, 1}, []int{resp.ThreadsEvaluated, resp.WouldFail, resp.NewViolations})
	require.Len(t, resp.Warnings, 1)
	require.Contains(t, resp.Warnings[0], "not substituted")
	for _, ex := range resp.Examples {
		byID[ex.ThreadID] = ex
	}
	require.Equal(t, []string{rulebook.OutcomeDenied, "unavailable"}, []string{byID["th-rec"].Added[0].Outcome, byID["th-miss"].Unchanged[0].Outcome})
	st, _ = api.BacktestRulebook(teamCtx("team-b", false), "co-1", BacktestRulebookRequest{Compiled: candJS})
	require.Equal(t, 403, st)
}

func TestHandleCodeCan_RecordsDecisionsPendingAndRollback(t *testing.T) {
	rbStore := newMemoryRulebookStore()
	codeSvc := NewCodeRulebookService(rbStore, memoryStepLog{}, zap.NewNop())
	codeSvc.SetProfileDecisionMode("enforce")
	codeSvc.now = func() time.Time { return time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC) }
	aliasJS := `const { profile, query, col, agg } = require("@threadify/profiles"); module.exports = profile("customers", { name: "Customers", refs: ["customer_id", "email"], metrics: { refund_count: { label: "Refunds", query: query.steps("issue_refund").where(col.status.eq("success")).select({ count: agg.countDistinct(col.threadId) }) } }});`
	prof := compileTestProfileBinding(t, "team-a", 1, true, aliasJS)
	api := NewRulebookAPIService(rbStore, nil, codeSvc, nil, zap.NewNop())
	api.SetProfileResolver(&fakeProfileResolver{profiles: map[string]*RulebookProfileBinding{"customers": prof}})
	st, _ := api.SyncRulebook(teamCtx("team-a", false), "u1", "co-1", "u1", SyncRulebookRequest{Source: sampleRefundRulebookJS, Compiled: sampleRefundRulebookJS, Publish: true})
	require.Equal(t, 200, st)

	runCan := func(count int64, refs map[string]string, teamOK bool, delay time.Duration, claimDec string, recErr error) (*domain.WaitResult, []domain.ProfileDecisionRecord, *stubCanWaitRepo) {
		ds := &memoryProfileDecisionStore{err: recErr}
		codeSvc.SetProfileDecisionStore(ds)
		codeSvc.SetDecisionMetricTimeout(0)
		if delay > 0 {
			codeSvc.SetDecisionMetricTimeout(10 * time.Millisecond)
		}
		codeSvc.SetProfileDecisionDeps(
			&evalProfileStub{byKey: map[string]*RulebookProfileBinding{"customers@1": prof}, delay: delay},
			&evalMetricStub{fn: func(_ context.Context, qs []postgres.DecisionMetricQuery, _ postgres.DecisionEvalOptions) (map[string]int64, error) {
				return map[string]int64{qs[0].Key: count}, nil
			}},
			evalTeamFunc(func(context.Context, string, string) (bool, error) { return teamOK, nil }),
		)
		wait := &stubCanWaitRepo{decisions: ds, claimFn: func(_ context.Context, req domain.WaitRequest, _ string) (*domain.WaitResult, error) {
			return &domain.WaitResult{Action: domain.WaitActionCan, ThreadID: req.ThreadID, StepName: req.StepName, InvocationID: req.InvocationID, Decision: claimDec, Message: claimDec}, nil
		}}
		v1 := 1
		th := &domain.Thread{ID: "t1", CompanyID: "co-1", RulebookName: "refunds", RulebookVersion: &v1, Status: domain.ThreadStatusActive, Refs: refs}
		req := domain.WaitRequest{Action: domain.WaitActionCan, ThreadID: "t1", StepName: "issue_refund", InvocationID: "inv-1"}
		reply := &domain.WaitResult{Action: domain.WaitActionCan, Status: "success", ThreadID: "t1", StepName: "issue_refund", Decision: "denied"}
		return (&ThreadService{codeRulebooks: codeSvc, waitRepo: wait, logger: zap.NewNop()}).handleCodeCan(context.Background(), req, "owner", th, reply), ds.records, wait
	}

	res, recs, _ := runCan(0, map[string]string{"customer_id": "c1"}, true, 0, "allowed", nil)
	require.Equal(t, "allowed", res.Decision)
	require.Len(t, recs, 1)
	raw, _ := json.Marshal(recs[0])
	require.Contains(t, string(raw), `"value":0`)
	res, recs, _ = runCan(5, map[string]string{"customer_id": "c1"}, true, 0, "allowed", nil)
	require.Equal(t, "denied", res.Decision)
	require.Equal(t, int64(5), recs[0].Inputs[0].Value)
	for _, tc := range []struct {
		name   string
		refs   map[string]string
		teamOK bool
		delay  time.Duration
	}{
		{"missing ref", map[string]string{}, true, 0},
		{"conflicting ref", map[string]string{"customer_id": "c1", "email": "c2"}, true, 0},
		{"cross-team", map[string]string{"customer_id": "c1"}, false, 0},
		{"timeout", map[string]string{"customer_id": "c1"}, true, 25 * time.Millisecond},
	} {
		r, rs, _ := runCan(9, tc.refs, tc.teamOK, tc.delay, "allowed", nil)
		require.Equal(t, []string{"unavailable", "unavailable"}, []string{r.Decision, rs[0].Decision}, tc.name)
		require.Empty(t, rs[0].Inputs, tc.name)
	}
	res, recs, _ = runCan(0, map[string]string{"customer_id": "c1"}, true, 0, "pending", nil)
	require.Equal(t, "pending", res.Decision)
	require.Empty(t, recs)
	res, recs, wait := runCan(0, map[string]string{"customer_id": "c1"}, true, 0, "allowed", errors.New("disk full"))
	require.Equal(t, []string{"unavailable", "Decision storage unavailable"}, []string{res.Decision, res.Message})
	require.Empty(t, recs)
	require.Empty(t, wait.cancels, "atomic failure needs no compensating cancel")
}

func openIsolatedProfileDecisionSchema(t testing.TB, ctx context.Context, dsn string) *pgxpool.Pool {
	t.Helper()
	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	schema := fmt.Sprintf("rb_prof_dec_%d", time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(func() {
		pool.Close()
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		admin.Close()
	})
	require.NoError(t, (&database.PostgresDB{Pool: pool}).InitSchema(ctx))
	_, err = pool.Exec(ctx, `INSERT INTO companies (id, name) VALUES ('co-1','Acme'); INSERT INTO teams (id, company_id, name, slug, is_default) VALUES ('team-a','co-1','Support','support',true);`)
	require.NoError(t, err)
	return pool
}

const refundGuardJS = `const { rulebook, buildRule } = require("@threadify/rules"); module.exports = rulebook("refund_guard", [buildRule("Guard refunds", { before: "issue_refund", check({ profiles, thread, deny }) { const r = profiles.customers.refund_count.within("45d"), _all = profiles.customers.refund_count.allTime(); if (r >= 1 && !thread.succeeded("manual_review")) deny("Manual review required"); } })]);`

func profileDecisionFixture(t *testing.T) (context.Context, *pgxpool.Pool, *ThreadService, *RulebookAPIService, *postgres.BacktestRepository) {
	t.Helper()
	dsn := os.Getenv("THREADIFY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set THREADIFY_TEST_DATABASE_URL to test real PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	pool, mirror := openIsolatedProfileDecisionSchema(t, ctx, dsn), postgres.NewThreadMirrorStore()
	liveSteps, liveWait, metricsRepo := postgres.NewLiveRuleStepRepository(pool, mirror), postgres.NewLiveWaitRepository(pool, nil), postgres.NewMetricsRepository(pool, zap.NewNop())
	profileSvc, rbRepo, btRepo := NewProfileCodeService(pool, metricsRepo, zap.NewNop()), postgres.NewRulebookRepository(pool), postgres.NewBacktestRepository(pool)
	codeSvc := NewCodeRulebookService(rbRepo, liveSteps, zap.NewNop())
	codeSvc.SetProfileDecisionMode("enforce")
	codeSvc.SetProfileDecisionDeps(profileSvc, metricsRepo, postgres.NewLiveThreadRepository(pool, postgres.NewThreadRepository(pool), nil, mirror, zap.NewNop()))
	rbAPI := NewRulebookAPIService(rbRepo, nil, codeSvc, btRepo, zap.NewNop())
	rbAPI.SetProfileResolver(profileSvc)
	ts, ctxA := &ThreadService{codeRulebooks: codeSvc, waitRepo: liveWait, logger: zap.NewNop()}, teamCtx("team-a", false)
	st, body := profileSvc.SyncProfile(ctxA, "u1", "co-1", SyncProfileRequest{Source: sampleCustomersProfileJS, Compiled: sampleCustomersProfileJS, Publish: true})
	require.Equal(t, 201, st, "sync profile: %#v", body)
	st, body = rbAPI.SyncRulebook(ctxA, "u1", "co-1", "u1", SyncRulebookRequest{Source: refundGuardJS, Compiled: refundGuardJS, Publish: true})
	require.Equal(t, 200, st, "sync rulebook: %#v", body)

	return ctx, pool, ts, rbAPI, btRepo
}

func TestEnforcedProfileGrantCancelledDuringEvidenceWritePostgres(t *testing.T) {
	ctx, pool, ts, _, _ := profileDecisionFixture(t)
	_, err := pool.Exec(ctx, `
  INSERT INTO threads(id,company_id,rulebook_name,rulebook_version,status) VALUES('t','co-1','refund_guard',1,'active');
  INSERT INTO thread_teams(thread_id,team_id,source) VALUES('t','team-a','starter');
  INSERT INTO thread_refs(thread_id,ref_key,ref_value) VALUES('t','customer_id','c');
  CREATE SEQUENCE evidence_attempts;
  CREATE FUNCTION pause_first_evidence() RETURNS trigger LANGUAGE plpgsql AS $$
  BEGIN
   IF nextval('evidence_attempts')=1 THEN PERFORM pg_sleep(20); END IF;
   RETURN NEW;
  END $$;
  CREATE TRIGGER pause_evidence BEFORE INSERT ON thread_profile_decisions
    FOR EACH ROW EXECUTE FUNCTION pause_first_evidence()`)
	require.NoError(t, err)
	version := 1
	th := &domain.Thread{ID: "t", CompanyID: "co-1", RulebookName: "refund_guard", RulebookVersion: &version, Status: domain.ThreadStatusActive, Refs: map[string]string{"customer_id": "c"}}
	req := domain.WaitRequest{Action: domain.WaitActionCan, ThreadID: "t", StepName: "issue_refund", InvocationID: "same-invocation"}
	can := func(ctx context.Context) *domain.WaitResult {
		return ts.handleCodeCan(ctx, req, "owner", th, &domain.WaitResult{Decision: "denied"})
	}
	request, interrupt := context.WithCancel(ctx)
	defer interrupt()
	first := make(chan *domain.WaitResult, 1)
	go func() { first <- can(request) }()
	// Sequences are visible outside the transaction. Interrupt precisely while
	// the evidence insert is in progress, without guessing how long can takes.
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var called bool
		require.NoError(c, pool.QueryRow(ctx, "SELECT is_called FROM evidence_attempts").Scan(&called))
		require.True(c, called)
	}, 5*time.Second, 10*time.Millisecond)
	interrupt()
	require.Equal(t, "unavailable", (<-first).Decision)
	check := func(want int) {
		t.Helper()
		var grants, evidence int
		require.NoError(t, pool.QueryRow(ctx, `SELECT
   (SELECT count(*) FROM thread_step_grants WHERE thread_id='t'),
   (SELECT count(*) FROM thread_profile_decisions WHERE thread_id='t')`).Scan(&grants, &evidence))
		require.Equal(t, []int{want, want}, []int{grants, evidence})
	}
	check(0)
	require.Equal(t, "allowed", can(ctx).Decision)
	require.Equal(t, "allowed", can(ctx).Decision)
	check(1)
}

func TestProfileDecisionsRecordReplayRetriesAndExpiryPostgres(t *testing.T) {
	ctx, pool, ts, rbAPI, btRepo := profileDecisionFixture(t)
	codeSvc, liveWait, ctxA := ts.codeRulebooks, ts.waitRepo, teamCtx("team-a", false)
	asOf, now, v1 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC), time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC), 1
	codeSvc.now = func() time.Time { return now }
	mustExec := func(sql string, args ...any) { _, err := pool.Exec(ctx, sql, args...); require.NoError(t, err) }
	listDecs := func(id string) []domain.ProfileDecisionRecord {
		rows, err := codeSvc.ListProfileDecisions(ctx, id)
		require.NoError(t, err)
		return rows
	}
	seed := func(id, cust string, createdAt, stepAt time.Time, withStep bool) *domain.Thread {
		mustExec(`INSERT INTO threads (id, company_id, rulebook_name, rulebook_version, status, created_at, updated_at) VALUES ($1,'co-1','refund_guard',1,'active',$2,$2)`, id, createdAt)
		mustExec(`INSERT INTO thread_teams (thread_id, team_id, source) VALUES ($1,'team-a','starter')`, id)
		mustExec(`INSERT INTO thread_refs (thread_id, ref_key, ref_value) VALUES ($1,'customer_id',$2)`, id, cust)
		if withStep {
			mustExec(`INSERT INTO thread_live_step_states (thread_id, step_name, idempotency_key, latest_step_id, status, first_seen_at, last_updated_at) VALUES ($1,'issue_refund','k1',$2,'success',$3,$3)`, id, "s-"+id, stepAt)
		}
		return &domain.Thread{ID: id, CompanyID: "co-1", RulebookName: "refund_guard", RulebookVersion: &v1, Status: domain.ThreadStatusActive, Refs: map[string]string{"customer_id": cust}}
	}
	can := func(th *domain.Thread, inv string, cancelReq bool) *domain.WaitResult {
		reply := &domain.WaitResult{Action: domain.WaitActionCan, Status: "success", ThreadID: th.ID, StepName: "issue_refund", Decision: "denied"}
		return ts.handleCodeCan(ctx, domain.WaitRequest{Action: domain.WaitActionCan, ThreadID: th.ID, StepName: "issue_refund", InvocationID: inv, Cancel: cancelReq}, "owner", th, reply)
	}

	t.Run("retry requires matching decision evidence", func(t *testing.T) {
		th := seed("th-no-evidence", "cust-no-evidence", asOf, asOf, false)
		req := domain.WaitRequest{Action: domain.WaitActionCan, ThreadID: th.ID, StepName: "issue_refund", InvocationID: "inv-no-evidence"}
		// Simulate a reservation made without a profile decision.
		grant, err := liveWait.Claim(ctx, req, "owner")
		require.NoError(t, err)
		require.Equal(t, "allowed", grant.Decision)
		require.Equal(t, "unavailable", can(th, req.InvocationID, false).Decision)
		require.Empty(t, listDecs(th.ID))
	})

	// 1. Valid 0 refunds -> allowed + persisted with explicit "value":0.
	th1 := seed("th-1", "cust-1", asOf, asOf, false)
	require.Equal(t, "allowed", can(th1, "inv-1", false).Decision)
	rawInputs, _ := json.Marshal(listDecs("th-1")[0].Inputs)
	require.Contains(t, string(rawInputs), `"value":0`)

	// 2. Lost-reply retry AFTER 5 refunds inserted preserves original grant, as_of, and inputs.
	for i := 0; i < 5; i++ {
		seed(fmt.Sprintf("th-ref-%d", i), "cust-1", asOf.Add(-2*time.Hour), asOf.Add(-time.Hour), true)
	}
	now = asOf.Add(time.Minute)
	require.Equal(t, "allowed", can(th1, "inv-1", false).Decision)
	decsAfter := listDecs("th-1")
	require.Len(t, decsAfter, 1)
	require.True(t, decsAfter[0].AsOf.Equal(asOf))
	require.Equal(t, int64(0), decsAfter[0].Inputs[0].Value)

	// 3. Consumed / cancelled / closed-thread retries return denied without mutating decisions.
	require.NoError(t, liveWait.Begin(ctx, &domain.RecordEventCmd{ThreadID: "th-1", StepName: "issue_refund", InvocationID: "inv-1", Status: "success"}, "step-1", "owner"))
	require.NoError(t, liveWait.Complete(ctx, domain.WaitResult{ThreadID: "th-1", StepID: "step-1", StepName: "issue_refund", InvocationID: "inv-1", Decision: "passed"}, true))
	require.Equal(t, "denied", can(th1, "inv-1", false).Decision)
	thCancel := seed("th-cancel", "cust-2", asOf, asOf, false)
	require.Equal(t, []string{"allowed", "cancelled", "denied"}, []string{can(thCancel, "inv-c", false).Decision, can(thCancel, "inv-c", true).Decision, can(thCancel, "inv-c", false).Decision})
	thClosed := seed("th-closed", "cust-2", asOf, asOf, false)
	require.Equal(t, "allowed", can(thClosed, "inv-cl", false).Decision)
	mustExec(`UPDATE threads SET status = 'completed' WHERE id = 'th-closed'`)
	require.Equal(t, "denied", can(thClosed, "inv-cl", false).Decision)
	for _, tid := range []string{"th-1", "th-cancel", "th-closed"} {
		require.Len(t, listDecs(tid), 1)
	}

	// 4. Transient timeout records unavailable with empty Inputs; retry with same invocation succeeds.
	thTo := seed("th-to", "cust-2", asOf, asOf, false)
	codeSvc.SetDecisionMetricTimeout(time.Nanosecond)
	require.Equal(t, "unavailable", can(thTo, "inv-to", false).Decision)
	codeSvc.SetDecisionMetricTimeout(0)
	require.Equal(t, "allowed", can(thTo, "inv-to", false).Decision)
	decsTo := listDecs("th-to")
	require.Equal(t, []string{"unavailable", "allowed"}, []string{decsTo[0].Decision, decsTo[1].Decision})
	require.Empty(t, decsTo[0].Inputs)

	// 5. Rolling window expiry: asOf-45d counts (denied); +1ms expires to 0 (allowed while allTime=1); earlier replay still denies.
	now = asOf
	seed("th-exp-seed", "cust-exp", asOf.Add(-50*24*time.Hour), asOf.Add(-45*24*time.Hour), true)
	thExp := seed("th-exp", "cust-exp", asOf, asOf, false)
	require.Equal(t, "denied", can(thExp, "inv-exp-1", false).Decision)
	now = asOf.Add(time.Millisecond)
	require.Equal(t, "allowed", can(thExp, "inv-exp-2", false).Decision)
	decsExp, byWin := listDecs("th-exp"), map[string]int64{}
	for _, x := range decsExp[1].Inputs {
		k := x.Window
		if x.AllTime {
			k = rulebook.ProfileAllTimeKey
		}
		byWin[k] = x.Value
	}
	require.Equal(t, []int64{0, 1}, []int64{byWin["45d"], byWin[rulebook.ProfileAllTimeKey]})
	mustExec(`DELETE FROM thread_live_step_states WHERE thread_id = 'th-exp-seed'`)
	bundle, err := codeSvc.ForThread(ctx, thExp)
	require.NoError(t, err)
	repRes, err := ReplayBeforeDecision(ctx, bundle, thExp, nil, decsExp[0], ReplayBeforeOptions{})
	require.NoError(t, err)
	require.Equal(t, rulebook.DecisionDeny, repRes.Decision)

	// 6. BacktestRepository.QueryThreads loads ProfileDecisions; BacktestRulebook replays recorded 0 despite 5 live refunds.
	mustExec(`INSERT INTO thread_activities (thread_id, activity_type, actor, actor_service, payload, recorded_at) VALUES ('th-1','step_recorded','owner','svc','{"step_name":"issue_refund","status":"success"}'::jsonb,$1)`, asOf.Add(time.Second))
	sel := postgres.BacktestThreadSelector{Rulebook: "refund_guard", Step: "issue_refund", Refs: []postgres.BacktestRefFilter{{Key: "customer_id", Value: "cust-1"}}}
	loaded, err := btRepo.QueryThreads(ctxA, "co-1", sel)
	require.NoError(t, err)
	require.Equal(t, []int{1, 1}, []int{len(loaded), len(loaded[0].ProfileDecisions)})
	require.Equal(t, int64(0), loaded[0].ProfileDecisions[0].Inputs[0].Value)
	st, btRespAny := rbAPI.BacktestRulebook(ctxA, "co-1", BacktestRulebookRequest{Compiled: refundGuardJS, Selectors: sel})
	require.Equal(t, 200, st, "backtest pg: %#v", btRespAny)
	btResp := btRespAny.(BacktestRulebookResponse)
	require.Equal(t, []int{1, 1}, []int{btResp.ThreadsEvaluated, btResp.WouldPass})
	require.Empty(t, btResp.Warnings)

	// 7. Observe mode: profile denial/unavailability allows grant, records observed_*, deduplicates retries & replays cleanly.
	codeSvc.SetProfileDecisionMode("observe")
	thObs := seed("th-obs", "cust-1", asOf, asOf, false)
	require.Equal(t, "allowed", can(thObs, "inv-obs-1", false).Decision)
	require.Equal(t, "allowed", can(thObs, "inv-obs-1", false).Decision)
	decsObs := listDecs("th-obs")
	require.Len(t, decsObs, 1)
	require.Equal(t, "observed_denied", decsObs[0].Decision)
	require.Equal(t, int64(5), decsObs[0].Inputs[0].Value)
	require.NoError(t, codeSvc.RecordProfileDecision(ctx, decsObs[0]))
	require.Len(t, listDecs("th-obs"), 1)
	mustExec(`INSERT INTO thread_activities (thread_id, activity_type, actor, actor_service, payload, recorded_at) VALUES ('th-obs','step_recorded','owner','svc','{"step_name":"issue_refund","status":"success"}'::jsonb,$1)`, asOf.Add(time.Second))
	st, obsBTAny := rbAPI.BacktestRulebook(ctxA, "co-1", BacktestRulebookRequest{Compiled: refundGuardJS, Selectors: postgres.BacktestThreadSelector{Rulebook: "refund_guard", Step: "issue_refund"}})
	require.Equal(t, 200, st, "backtest obs pg: %#v", obsBTAny)
	obsBT := obsBTAny.(BacktestRulebookResponse)
	require.Equal(t, []int{2, 1, 1}, []int{obsBT.ThreadsEvaluated, obsBT.WouldPass, obsBT.WouldFail})
	require.Empty(t, obsBT.Warnings)

	mustExec(`INSERT INTO threads (id, company_id, rulebook_name, rulebook_version, status, created_at, updated_at) VALUES ('th-obs-miss','co-1','refund_guard',1,'active',$1,$1)`, asOf)
	mustExec(`INSERT INTO thread_teams (thread_id, team_id, source) VALUES ('th-obs-miss','team-a','starter')`)
	thObsMiss := &domain.Thread{ID: "th-obs-miss", CompanyID: "co-1", RulebookName: "refund_guard", RulebookVersion: &v1, Status: domain.ThreadStatusActive}
	require.Equal(t, "allowed", can(thObsMiss, "inv-obs-miss", false).Decision)
	require.Equal(t, "allowed", can(thObsMiss, "inv-obs-miss", false).Decision)
	decsMiss := listDecs("th-obs-miss")
	require.Len(t, decsMiss, 1)
	require.Equal(t, "observed_unavailable", decsMiss[0].Decision)
	require.Empty(t, decsMiss[0].Inputs)
	require.Equal(t, []string{"team-a"}, decsMiss[0].ProfileTeamIDs)
}

func TestCodeCanProfileDecision_ObserveMode(t *testing.T) {
	rbStore, asOf := newMemoryRulebookStore(), time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	codeSvc := NewCodeRulebookService(rbStore, memoryStepLog{}, zap.NewNop())
	codeSvc.now = func() time.Time { return asOf }
	require.True(t, codeSvc.ObserveProfileDecisions(), "observation is the default")

	prof := compileTestProfileBinding(t, "team-a", 1, true, sampleCustomersProfileJS)
	mixedJS := `const { rulebook, buildRule, DENY } = require("@threadify/rules"); module.exports = rulebook("refunds_obs", [buildRule("Require positive amount", { before: "issue_refund", check({ step, deny }) { if (!(Number(step.context.amount) > 0)) deny("Amount must be positive"); } }), buildRule("Limit frequent refunds", { before: "issue_refund", check({ profiles, deny }) { if (profiles.customers.refund_count.within("45d") >= 5) deny("Too many refunds"); } })], { steps: { allow: ["issue_refund", "manual_review"], onUnknown: DENY } });`
	api := NewRulebookAPIService(rbStore, nil, codeSvc, nil, zap.NewNop())
	api.SetProfileResolver(&fakeProfileResolver{profiles: map[string]*RulebookProfileBinding{"customers": prof}})
	st, _ := api.SyncRulebook(teamCtx("team-a", false), "u1", "co-1", "u1", SyncRulebookRequest{Source: mixedJS, Compiled: mixedJS, Publish: true})
	require.Equal(t, 200, st)

	runCan := func(step string, stepCtx map[string]any, count int64, refs map[string]string, delay time.Duration, recErr error, next []rulebook.NextStepExpectation) (*domain.WaitResult, []domain.ProfileDecisionRecord, []rulebook.StepDenial, *stubCanWaitRepo) {
		ds, gs := &memoryProfileDecisionStore{err: recErr}, newMemoryGuardrailStore()
		if len(next) > 0 {
			require.NoError(t, gs.SetNextSteps(context.Background(), "t1", next))
		}
		codeSvc.SetProfileDecisionStore(ds)
		codeSvc.SetGuardrailStore(gs)
		codeSvc.SetDecisionMetricTimeout(0)
		if delay > 0 {
			codeSvc.SetDecisionMetricTimeout(10 * time.Millisecond)
		}
		codeSvc.SetProfileDecisionDeps(
			&evalProfileStub{byKey: map[string]*RulebookProfileBinding{"customers@1": prof}, delay: delay},
			&evalMetricStub{fn: func(_ context.Context, qs []postgres.DecisionMetricQuery, _ postgres.DecisionEvalOptions) (map[string]int64, error) {
				return map[string]int64{qs[0].Key: count}, nil
			}},
			evalTeamFunc(func(context.Context, string, string) (bool, error) { return true, nil }),
		)
		wait := &stubCanWaitRepo{claimFn: func(_ context.Context, req domain.WaitRequest, _ string) (*domain.WaitResult, error) {
			return &domain.WaitResult{Action: domain.WaitActionCan, ThreadID: req.ThreadID, StepName: req.StepName, InvocationID: req.InvocationID, Decision: "allowed", Message: "allowed"}, nil
		}}
		v1 := 1
		th := &domain.Thread{ID: "t1", CompanyID: "co-1", RulebookName: "refunds_obs", RulebookVersion: &v1, Status: domain.ThreadStatusActive, Refs: refs}
		req := domain.WaitRequest{Action: domain.WaitActionCan, ThreadID: "t1", StepName: step, InvocationID: "inv-1", Context: stepCtx}
		reply := &domain.WaitResult{Action: domain.WaitActionCan, Status: "success", ThreadID: "t1", StepName: step, Decision: "denied"}
		res := (&ThreadService{codeRulebooks: codeSvc, waitRepo: wait, logger: zap.NewNop()}).handleCodeCan(context.Background(), req, "owner", th, reply)
		denials, _ := gs.ListDenials(context.Background(), "t1")
		return res, ds.records, denials, wait
	}

	samples := func(outcome string) uint64 {
		t.Helper()
		var m dto.Metric
		require.NoError(t, metrics.ProfileDecisionDuration.WithLabelValues("observe", outcome).(prometheus.Metric).Write(&m))
		return m.GetHistogram().GetSampleCount()
	}
	deniedBefore, unavailableBefore := samples("denied"), samples("unavailable")
	// 1. Profile rule would deny -> allowed, observed_denied recorded with snapshot, 0 thread_denials, clean backtest replay.
	res, recs, denials, _ := runCan("issue_refund", map[string]any{"amount": 10}, 5, map[string]string{"customer_id": "c1"}, 0, nil, nil)
	require.Equal(t, "allowed", res.Decision)
	require.Empty(t, denials)
	require.Len(t, recs, 1)
	require.Equal(t, deniedBefore+1, samples("denied"))
	require.Equal(t, []string{"observed_denied", "Too many refunds"}, []string{recs[0].Decision, recs[0].Message})
	require.Equal(t, int64(5), recs[0].Inputs[0].Value)
	btAPI := NewRulebookAPIService(rbStore, nil, codeSvc, &memoryBacktestReader{threads: []postgres.BacktestThreadData{{
		Thread:           &domain.Thread{ID: "t1", CompanyID: "co-1", RulebookName: "refunds_obs", Status: domain.ThreadStatusCompleted, StartedAt: asOf.Add(-time.Hour)},
		Steps:            []rulebook.Step{{Name: "issue_refund", Status: "success", Context: map[string]any{"amount": 10}, At: asOf.Add(time.Second).Format(time.RFC3339Nano)}},
		ProfileDecisions: recs,
	}}}, zap.NewNop())
	btAPI.SetProfileResolver(&fakeProfileResolver{profiles: map[string]*RulebookProfileBinding{"customers": prof}})
	st, btAny := btAPI.BacktestRulebook(teamCtx("team-a", false), "co-1", BacktestRulebookRequest{Compiled: mixedJS})
	require.Equal(t, 200, st, "backtest observe: %#v", btAny)
	btResp := btAny.(BacktestRulebookResponse)
	require.Equal(t, []int{1, 1}, []int{btResp.ThreadsEvaluated, btResp.WouldFail})
	require.Empty(t, btResp.Warnings)

	// 2. Missing ref and timeout -> allowed with observed_unavailable and empty inputs; persist error never cancels grant.
	for _, tc := range []struct {
		name  string
		refs  map[string]string
		delay time.Duration
	}{{"missing ref", map[string]string{}, 0}, {"timeout", map[string]string{"customer_id": "c1"}, 25 * time.Millisecond}} {
		r, rs, dn, _ := runCan("issue_refund", map[string]any{"amount": 10}, 5, tc.refs, tc.delay, nil, nil)
		require.Equal(t, []string{"allowed", "observed_unavailable"}, []string{r.Decision, rs[0].Decision}, tc.name)
		require.Empty(t, rs[0].Inputs, tc.name)
		require.Empty(t, dn, tc.name)
	}
	require.Equal(t, unavailableBefore+2, samples("unavailable"))
	r, rs, _, wait := runCan("issue_refund", map[string]any{"amount": 10}, 5, map[string]string{"customer_id": "c1"}, 0, errors.New("disk full"), nil)
	require.Equal(t, "allowed", r.Decision)
	require.Empty(t, rs)
	require.Empty(t, wait.cancels)

	// 3. Regular before rule STILL denies (even when profile rule denies or fails resolution) without leaking profile violations.
	for _, tc := range []struct {
		name string
		refs map[string]string
	}{{"profile also denies", map[string]string{"customer_id": "c1"}}, {"profile missing ref", map[string]string{}}} {
		r, rs, dn, _ := runCan("issue_refund", map[string]any{"amount": 0}, 5, tc.refs, 0, nil, nil)
		require.Equal(t, []string{"denied", "Amount must be positive"}, []string{r.Decision, r.Message}, tc.name)
		require.Len(t, r.Violations, 1, tc.name)
		require.Equal(t, "Require positive amount", r.Violations[0].Details["rule"], tc.name)
		require.Len(t, dn, 1, tc.name)
		require.Equal(t, "Require positive amount", dn[0].Rule, tc.name)
		require.Equal(t, "denied", rs[0].Decision, tc.name)
	}

	// 4. Step scope and strict next STILL deny in observe mode.
	r, _, _, _ = runCan("unlisted_step", map[string]any{"amount": 10}, 5, map[string]string{"customer_id": "c1"}, 0, nil, nil)
	require.Equal(t, "denied", r.Decision)
	r, _, _, _ = runCan("issue_refund", map[string]any{"amount": 10}, 5, map[string]string{"customer_id": "c1"}, 0, nil, []rulebook.NextStepExpectation{{Steps: []string{"manual_review"}, Mode: rulebook.NextStepModeStrict, Rule: "r", Rulebook: "refunds_obs"}})
	require.Equal(t, "denied", r.Decision)
	require.Len(t, r.NextSteps, 1)
}
