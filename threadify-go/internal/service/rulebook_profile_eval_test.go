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
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/database"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/rulebook"
	"threadify-go/shared/teams"
)

type evalProfileStub struct {
	byKey map[string]*RulebookProfileBinding
	delay time.Duration
	calls int
}

func (r *evalProfileStub) ResolveProfileForRulebook(_ context.Context, _, slug string, ver int, _ bool) (*RulebookProfileBinding, error) {
	r.calls++
	if r.delay > 0 {
		time.Sleep(r.delay)
	}
	return r.byKey[fmt.Sprintf("%s@%d", slug, ver)], nil
}

type evalMetricStub struct {
	fn    func(context.Context, []postgres.DecisionMetricQuery, postgres.DecisionEvalOptions) (map[string]int64, error)
	calls int
}

func (m *evalMetricStub) EvaluateDecisionMetricsBatch(ctx context.Context, qs []postgres.DecisionMetricQuery, opts postgres.DecisionEvalOptions) (map[string]int64, error) {
	m.calls++
	return m.fn(ctx, qs, opts)
}

type evalTeamFunc func(ctx context.Context, threadID, teamID string) (bool, error)

func (f evalTeamFunc) ThreadHasTeam(ctx context.Context, tid, team string) (bool, error) {
	return f(ctx, tid, team)
}

type errStepLog struct{ err error }

func (e errStepLog) Append(context.Context, string, rulebook.Step) error   { return e.err }
func (e errStepLog) List(context.Context, string) ([]rulebook.Step, error) { return nil, e.err }

func compilePinnedBundle(t *testing.T, ver int, code string, pinVer int, teamID string, refs []string) *rulebook.Bundle {
	t.Helper()
	rb, err := rulebook.Compile(code, rulebook.DefaultLimits)
	require.NoError(t, err)
	for ri := range rb.Rules {
		for di := range rb.Rules[ri].ProfileReads {
			d := &rb.Rules[ri].ProfileReads[di]
			d.ProfileVersion, d.ProfileTeamID, d.Refs = pinVer, teamID, append([]string(nil), refs...)
		}
	}
	v := rulebook.VersionedRulebook{Version: ver, Rulebook: rb}
	return &rulebook.Bundle{Root: v, Members: []rulebook.VersionedRulebook{v}}
}

func TestEvaluateBeforeProfileDecisions_ThresholdAndZero(t *testing.T) {
	b := compilePinnedBundle(t, 1, sampleRefundRulebookJS, 1, "team-a", []string{"customer_id"})
	prof := compileTestProfileBinding(t, "team-a", 1, true, sampleCustomersProfileJS)
	for _, tc := range []struct {
		name     string
		count    int64
		reviewed bool
		want     string
	}{
		{"valid zero allows", 0, false, rulebook.DecisionAllow},
		{"below threshold allows", 4, false, rulebook.DecisionAllow},
		{"at threshold denies", 5, false, rulebook.DecisionDeny},
		{"manual review overrides deny", 5, true, rulebook.DecisionAllow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := memoryStepLog{}
			if tc.reviewed {
				steps["t1"] = []rulebook.Step{{Name: "manual_review", Status: "success"}}
			}
			svc := NewCodeRulebookService(nil, steps, zap.NewNop())
			svc.now = func() time.Time { return time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC) }
			svc.SetProfileDecisionDeps(
				&evalProfileStub{byKey: map[string]*RulebookProfileBinding{"customers@1": prof}},
				&evalMetricStub{fn: func(_ context.Context, qs []postgres.DecisionMetricQuery, _ postgres.DecisionEvalOptions) (map[string]int64, error) {
					return map[string]int64{qs[0].Key: tc.count}, nil
				}},
				evalTeamFunc(func(context.Context, string, string) (bool, error) { return true, nil }),
			)
			th := &domain.Thread{ID: "t1", CompanyID: "co-1", Status: domain.ThreadStatusActive, Refs: map[string]string{"customer_id": "cust-1"}}
			res, snap, err := svc.EvaluateBeforeWithSnapshot(context.Background(), b, th, "issue_refund", "owner", nil)
			require.NoError(t, err)
			require.Equal(t, tc.want, res.Decision)
			require.Len(t, snap.Inputs, 1)
			require.Equal(t, tc.count, snap.Inputs[0].Value)
			if tc.count == 0 {
				raw, err := json.Marshal(snap)
				require.NoError(t, err)
				require.Contains(t, string(raw), `"value":0`)
			}
		})
	}
}

func TestEvaluateBeforeProfileDecisions_ZeroQueriesOnNoMatchOrPrecheckDeny(t *testing.T) {
	scopedJS := `const { rulebook, buildRule, threadify } = require("@threadify/rules");
module.exports = rulebook("refunds", [
  buildRule("Gate", { before: "*", check({ profiles, deny }) { if (profiles.customers.refund_count.within("45d") >= 5) deny("no"); } }),
], { steps: { allow: ["issue_refund"], onUnknown: threadify.DENY } });`
	nonMatch := compilePinnedBundle(t, 1, sampleRefundRulebookJS, 1, "team-a", []string{"customer_id"})
	scoped := compilePinnedBundle(t, 1, scopedJS, 1, "team-a", []string{"customer_id"})
	th := &domain.Thread{ID: "t1", CompanyID: "co-1", Status: domain.ThreadStatusActive}

	for _, tc := range []struct {
		name      string
		bundle    *rulebook.Bundle
		step      string
		strictNxt bool
		want      string
	}{
		{"no matching before rule", nonMatch, "other_step", false, rulebook.DecisionAllow},
		{"step scope denies first", scoped, "blocked_step", false, rulebook.DecisionDeny},
		{"strict next denies first", nonMatch, "issue_refund", true, rulebook.DecisionDeny},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resv, teamCalls := &evalProfileStub{}, 0
			metrics := &evalMetricStub{fn: func(context.Context, []postgres.DecisionMetricQuery, postgres.DecisionEvalOptions) (map[string]int64, error) {
				return nil, errors.New("must not run")
			}}
			svc := NewCodeRulebookService(nil, memoryStepLog{}, zap.NewNop())
			svc.SetProfileDecisionDeps(resv, metrics, evalTeamFunc(func(context.Context, string, string) (bool, error) { teamCalls++; return true, nil }))
			if tc.strictNxt {
				gs := newMemoryGuardrailStore()
				require.NoError(t, gs.SetNextSteps(context.Background(), "t1", []rulebook.NextStepExpectation{{Steps: []string{"manual_review"}, Mode: rulebook.NextStepModeStrict}}))
				svc.SetGuardrailStore(gs)
			}
			res, snap, err := svc.EvaluateBeforeWithSnapshot(context.Background(), tc.bundle, th, tc.step, "owner", nil)
			require.NoError(t, err)
			require.Equal(t, tc.want, res.Decision)
			require.Nil(t, snap)
			require.Zero(t, resv.calls+metrics.calls+teamCalls)
		})
	}
}

func TestEvaluateBeforeProfileDecisions_DedupAndImportVersionIsolation(t *testing.T) {
	rootJS := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("root", [
  buildRule("r1", { before: "issue_refund", check({ profiles, deny }) {
    const c = profiles.customers.refund_count;
    if (c.within("24h") >= 5 || c.within("45d") >= 5 || c.allTime() >= 20) deny("root");
  }}),
  buildRule("r2", { before: "issue_refund", check({ profiles, deny }) {
    if (profiles.customers.refund_count.within("45d") >= 5) deny("root-dup");
  }}),
]);`
	impJS := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("imp", [
  buildRule("i1", { before: "issue_refund", check({ profiles, deny }) {
    const n = profiles.customers.refund_count.within("45d");
    if (n >= 5) deny("imp saw " + n);
  }}),
]);`
	rootB := compilePinnedBundle(t, 1, rootJS, 1, "team-a", []string{"customer_id"})
	impB := compilePinnedBundle(t, 2, impJS, 2, "team-a", []string{"customer_id"})
	bundle := &rulebook.Bundle{Root: rootB.Root, Members: []rulebook.VersionedRulebook{rootB.Root, impB.Root}}

	resv := &evalProfileStub{byKey: map[string]*RulebookProfileBinding{
		"customers@1": compileTestProfileBinding(t, "team-a", 1, true, sampleCustomersProfileJS),
		"customers@2": compileTestProfileBinding(t, "team-a", 2, true, sampleCustomersProfileJS),
	}}
	teamCalls := 0
	metrics := &evalMetricStub{fn: func(_ context.Context, qs []postgres.DecisionMetricQuery, _ postgres.DecisionEvalOptions) (map[string]int64, error) {
		require.Len(t, qs, 4) // 24h@v1, 45d@v1 (deduped), allTime@v1, 45d@v2
		return map[string]int64{qs[0].Key: 1, qs[1].Key: 2, qs[2].Key: 10, qs[3].Key: 7}, nil
	}}
	svc := NewCodeRulebookService(nil, memoryStepLog{}, zap.NewNop())
	svc.SetProfileDecisionDeps(resv, metrics, evalTeamFunc(func(context.Context, string, string) (bool, error) { teamCalls++; return true, nil }))
	th := &domain.Thread{ID: "t1", CompanyID: "co-1", Status: domain.ThreadStatusActive, Refs: map[string]string{"customer_id": "cust-1"}}

	res, snap, err := svc.EvaluateBeforeWithSnapshot(context.Background(), bundle, th, "issue_refund", "owner", nil)
	require.NoError(t, err)
	require.Equal(t, rulebook.DecisionDeny, res.Decision)
	require.Equal(t, []int{1, 2, 1}, []int{metrics.calls, resv.calls, teamCalls})
	require.Len(t, snap.Inputs, 4)
	require.Equal(t, int64(2), snap.MemberProfiles["root@1"]["customers"]["refund_count"]["45d"])
	require.Equal(t, int64(7), snap.MemberProfiles["imp@2"]["customers"]["refund_count"]["45d"])
	require.Equal(t, "imp saw 7", res.Verdicts[2].Message)
}

func TestEvaluateBeforeProfileDecisions_FailClosedAndAliasRefs(t *testing.T) {
	aliasJS := `const { profile, query, col, agg } = require("@threadify/profiles");
module.exports = profile("customers", { name: "Customers", refs: ["customer_id", "email"], metrics: {
  refund_count: { label: "Refunds", query: query.steps("issue_refund").where(col.status.eq("success")).select({ count: agg.countDistinct(col.threadId) }) },
}});`
	baseProf := compileTestProfileBinding(t, "team-a", 1, true, sampleCustomersProfileJS)
	aliasProf := compileTestProfileBinding(t, "team-a", 1, true, aliasJS)
	draftProf := compileTestProfileBinding(t, "team-a", 1, false, sampleCustomersProfileJS)
	teamBProf := compileTestProfileBinding(t, "team-b", 1, true, sampleCustomersProfileJS)
	pin := func(v int, team string, refs ...string) *rulebook.Bundle {
		return compilePinnedBundle(t, 1, sampleRefundRulebookJS, v, team, refs)
	}

	for _, tc := range []struct {
		name     string
		bundle   *rulebook.Bundle
		prof     *RulebookProfileBinding
		refs     map[string]string
		teamsOn  bool
		teamList []teams.TeamRef
		teamOK   bool
		delay    time.Duration
		timeout  time.Duration
		batchErr error
		wantOK   bool
		wantMsg  string
	}{
		{"missing ref", pin(1, "team-a", "customer_id"), baseProf, map[string]string{}, false, nil, true, 0, 0, nil, false, "entity ref is missing"},
		{"conflicting refs", pin(1, "team-a", "customer_id", "email"), aliasProf, map[string]string{"customer_id": "c1", "email": "c2"}, false, nil, true, 0, 0, nil, false, "conflicting entity refs"},
		{"identical alias refs succeed", pin(1, "team-a", "customer_id", "email"), aliasProf, map[string]string{"customer_id": "c1", "email": " c1 "}, false, nil, true, 0, 0, nil, true, ""},
		{"unpinned draft rulebook", pin(0, "team-a", "customer_id"), baseProf, map[string]string{"customer_id": "c1"}, false, nil, true, 0, 0, nil, false, "not pinned"},
		{"draft profile version", pin(1, "team-a", "customer_id"), draftProf, map[string]string{"customer_id": "c1"}, false, nil, true, 0, 0, nil, false, "unavailable"},
		{"missing profile version", pin(1, "team-a", "customer_id"), nil, map[string]string{"customer_id": "c1"}, false, nil, true, 0, 0, nil, false, "unavailable"},
		{"cross-team shared import denied", pin(1, "team-b", "customer_id"), teamBProf, map[string]string{"customer_id": "c1"}, true, []teams.TeamRef{{ID: "team-a"}}, false, 0, 0, nil, false, "another team"},
		{"cross-team checker denied", pin(1, "team-b", "customer_id"), teamBProf, map[string]string{"customer_id": "c1"}, false, nil, false, 0, 0, nil, false, "another team"},
		{"batch DB error caller-safe", pin(1, "team-a", "customer_id"), baseProf, map[string]string{"customer_id": "c1"}, false, nil, true, 0, 0, errors.New("pq: internal secret"), false, "Profile decision metrics unavailable"},
		{"tight timeout exceeded", pin(1, "team-a", "customer_id"), baseProf, map[string]string{"customer_id": "c1"}, false, nil, true, 25 * time.Millisecond, 10 * time.Millisecond, nil, false, "timed out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resv := &evalProfileStub{byKey: map[string]*RulebookProfileBinding{}, delay: tc.delay}
			if tc.prof != nil {
				resv.byKey["customers@1"] = tc.prof
			}
			metrics := &evalMetricStub{fn: func(_ context.Context, qs []postgres.DecisionMetricQuery, _ postgres.DecisionEvalOptions) (map[string]int64, error) {
				if tc.batchErr != nil {
					return nil, tc.batchErr
				}
				return map[string]int64{qs[0].Key: 1}, nil
			}}
			svc := NewCodeRulebookService(nil, memoryStepLog{}, zap.NewNop())
			svc.SetProfileDecisionMode("enforce")
			svc.SetProfileDecisionDeps(resv, metrics, evalTeamFunc(func(context.Context, string, string) (bool, error) { return tc.teamOK, nil }))
			if tc.timeout > 0 {
				svc.SetDecisionMetricTimeout(tc.timeout)
			}
			th := &domain.Thread{ID: "t1", CompanyID: "co-1", Status: domain.ThreadStatusActive, Refs: tc.refs, TeamsLoaded: tc.teamsOn, Teams: tc.teamList}
			res, snap, err := svc.EvaluateBeforeWithSnapshot(context.Background(), tc.bundle, th, "issue_refund", "owner", nil)
			if tc.wantOK {
				require.NoError(t, err)
				require.Equal(t, rulebook.DecisionAllow, res.Decision)
				require.Equal(t, "customer_id", snap.Inputs[0].RefKey)
				require.Equal(t, "c1", snap.Inputs[0].RefValue)
				return
			}
			require.ErrorIs(t, err, ErrProfileDecisionUnavailable)
			var profErr *ProfileDecisionError
			require.ErrorAs(t, err, &profErr)
			require.Contains(t, profErr.Message, tc.wantMsg)
			require.NotContains(t, profErr.Message, "internal secret")
			if tc.timeout > 0 {
				require.Zero(t, metrics.calls)
			}
		})
	}
}

func TestEvaluateCodeCanBefore_MapsProfileDecisionError(t *testing.T) {
	b := compilePinnedBundle(t, 1, sampleRefundRulebookJS, 1, "team-a", []string{"customer_id"})
	codeSvc := NewCodeRulebookService(nil, memoryStepLog{}, zap.NewNop())
	codeSvc.SetProfileDecisionMode("enforce")
	codeSvc.SetProfileDecisionDeps(
		&evalProfileStub{byKey: map[string]*RulebookProfileBinding{"customers@1": compileTestProfileBinding(t, "team-a", 1, true, sampleCustomersProfileJS)}},
		&evalMetricStub{fn: func(context.Context, []postgres.DecisionMetricQuery, postgres.DecisionEvalOptions) (map[string]int64, error) {
			return nil, nil
		}},
		evalTeamFunc(func(context.Context, string, string) (bool, error) { return true, nil }),
	)
	th := &domain.Thread{ID: "t1", CompanyID: "co-1", Status: domain.ThreadStatusActive, Refs: map[string]string{}}
	reply, stop := (&ThreadService{codeRulebooks: codeSvc, logger: zap.NewNop()}).evaluateCodeCanBefore(context.Background(), b, domain.WaitRequest{StepName: "issue_refund"}, "owner", th, &domain.WaitResult{})
	require.True(t, stop)
	require.Equal(t, "unavailable", reply.Decision)
	require.Contains(t, reply.Message, "entity ref is missing")

	reply, stop = (&ThreadService{codeRulebooks: NewCodeRulebookService(nil, errStepLog{errors.New("boom")}, zap.NewNop()), logger: zap.NewNop()}).evaluateCodeCanBefore(context.Background(), b, domain.WaitRequest{StepName: "issue_refund"}, "owner", th, &domain.WaitResult{})
	require.True(t, stop)
	require.Equal(t, "unavailable", reply.Decision)
	require.Equal(t, "Rules couldn't be checked", reply.Message)
}

func TestCodeCanProfileDecisionPostgres(t *testing.T) {
	dsn := os.Getenv("THREADIFY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set THREADIFY_TEST_DATABASE_URL to test real PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	defer admin.Close()
	schema := fmt.Sprintf("rb_prof_eval_%d", time.Now().UnixNano())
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
	_, err = pool.Exec(ctx, `INSERT INTO companies (id, name) VALUES ('co-1', 'Acme');
		INSERT INTO teams (id, company_id, name, slug, is_default) VALUES ('team-a','co-1','Support','support',true), ('team-b','co-1','Billing','billing',false);`)
	require.NoError(t, err)

	metricsRepo := postgres.NewMetricsRepository(pool, zap.NewNop())
	profileSvc := NewProfileCodeService(pool, metricsRepo, zap.NewNop())
	rbRepo, steps := postgres.NewRulebookRepository(pool), memoryStepLog{}
	codeSvc := NewCodeRulebookService(rbRepo, steps, zap.NewNop())
	codeSvc.SetProfileDecisionDeps(profileSvc, metricsRepo, postgres.NewLiveThreadRepository(pool, postgres.NewThreadRepository(pool), nil, postgres.NewThreadMirrorStore(), zap.NewNop()))
	rbAPI := NewRulebookAPIService(rbRepo, nil, codeSvc, nil, zap.NewNop())
	rbAPI.SetProfileResolver(profileSvc)

	ctxA := teamCtx("team-a", false)
	st, body := profileSvc.SyncProfile(ctxA, "u1", "co-1", SyncProfileRequest{Source: sampleCustomersProfileJS, Compiled: sampleCustomersProfileJS, Publish: true})
	require.Equal(t, 201, st, "profile sync: %#v", body)

	guardJS := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("refund_guard", [buildRule("Guard refunds", {
  before: "issue_refund",
  check({ profiles, thread, deny }) {
    const r = profiles.customers.refund_count.within("45d"), all = profiles.customers.refund_count.allTime();
    if (r >= 2 && all >= 3 && !thread.succeeded("manual_review")) deny("Manual review required");
  }
})]);`
	st, body = rbAPI.SyncRulebook(ctxA, "u1", "co-1", "u1", SyncRulebookRequest{Source: guardJS, Compiled: guardJS, Publish: true})
	require.Equal(t, 200, st, "rulebook sync: %#v", body)

	asOf := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	codeSvc.now = func() time.Time { return asOf }
	seed := func(id, teamID string, createdAt, stepAt time.Time, withStep bool) {
		_, err := pool.Exec(ctx, `INSERT INTO threads (id, company_id, rulebook_name, status, created_at, updated_at) VALUES ($1,'co-1','refund_guard','active',$2,$2)`, id, createdAt)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `INSERT INTO thread_teams (thread_id, team_id, source) VALUES ($1,$2,'starter')`, id, teamID)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `INSERT INTO thread_refs (thread_id, ref_key, ref_value) VALUES ($1,'customer_id','cust-1')`, id)
		require.NoError(t, err)
		if withStep {
			_, err = pool.Exec(ctx, `INSERT INTO thread_step_states (id, thread_id, step_name, idempotency_key, status, first_seen_at, last_updated_at) VALUES ($2,$1,'issue_refund','k1','success',$3,$3)`, id, "s-"+id, stepAt)
			require.NoError(t, err)
		}
	}
	seed("th-old-1", "team-a", asOf.Add(-120*24*time.Hour), asOf.Add(-10*24*time.Hour), true)
	seed("th-old-2", "team-a", asOf.Add(-120*24*time.Hour), asOf.Add(-10*24*time.Hour), true)
	seed("th-90d", "team-a", asOf.Add(-100*24*time.Hour), asOf.Add(-90*24*time.Hour), true)
	seed("th-team-b", "team-b", asOf.Add(-5*24*time.Hour), asOf.Add(-5*24*time.Hour), true)
	seed("th-new", "team-a", asOf, asOf, false)

	var stepCount int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM thread_step_states WHERE NOT validation_pending`).Scan(&stepCount))
	require.Equal(t, 4, stepCount)

	v1 := 1
	target := &domain.Thread{ID: "th-new", CompanyID: "co-1", RulebookName: "refund_guard", RulebookVersion: &v1, Status: domain.ThreadStatusActive, Refs: map[string]string{"customer_id": "cust-1"}}
	bundle, err := codeSvc.ForThread(ctx, target)
	require.NoError(t, err)

	res, snap, err := codeSvc.EvaluateBeforeWithSnapshot(ctx, bundle, target, "issue_refund", "owner", nil)
	require.NoError(t, err)
	require.Equal(t, rulebook.DecisionDeny, res.Decision)
	require.Equal(t, int64(2), snap.MemberProfiles["refund_guard@1"]["customers"]["refund_count"]["45d"])
	require.Equal(t, int64(3), snap.MemberProfiles["refund_guard@1"]["customers"]["refund_count"][rulebook.ProfileAllTimeKey])

	steps["th-new"] = []rulebook.Step{{Name: "manual_review", Status: "success"}}
	res, _, err = codeSvc.EvaluateBeforeWithSnapshot(ctx, bundle, target, "issue_refund", "owner", nil)
	require.NoError(t, err)
	require.Equal(t, rulebook.DecisionAllow, res.Decision)
}
