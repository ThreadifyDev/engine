package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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
)

func TestProfileValuesValidationAndSecurity(t *testing.T) {
	store := newMemProfileCodeStore()
	svc := newProfileCodeServiceWithStore(store, zap.NewNop())
	fixedNow := time.Date(2026, 12, 14, 12, 0, 0, 123456789, time.UTC)
	svc.now = func() time.Time { return fixedNow }

	ctxT1 := teamCtx("team-1", false)
	ctxT2 := teamCtx("team-2", false)

	// Sync customers v1 (published) and draft_only v1 (draft) on team-1.
	st, body := svc.SyncProfile(ctxT1, "u1", "co-1", SyncProfileRequest{Source: sampleCustomersProfileJS, Compiled: sampleCustomersProfileJS, Publish: true})
	require.Equal(t, 201, st, "%#v", body)
	// Append customers v2 as draft.
	v2JS := `const { profile, query, col, agg } = require("@threadify/profiles");
module.exports = profile("customers", { name: "Customers", refs: ["customer_id"], metrics: {
  refund_count: { label: "Refunds", query: query.steps("issue_refund").where(col.status.eq("failed")).select({ count: agg.countDistinct(col.threadId) }) },
}});`
	st, body = svc.SyncProfile(ctxT1, "u1", "co-1", SyncProfileRequest{Source: v2JS, Compiled: v2JS, Publish: false})
	require.Equal(t, 200, st, "%#v", body)

	draftOnlyJS := `const { profile, query, col, agg } = require("@threadify/profiles");
module.exports = profile("draft_only", { name: "Draft", refs: ["customer_id"], metrics: {
  refund_count: { label: "Refunds", query: query.steps("issue_refund").select({ count: agg.count() }) },
}});`
	st, body = svc.SyncProfile(ctxT1, "u1", "co-1", SyncProfileRequest{Source: draftOnlyJS, Compiled: draftOnlyJS, Publish: false})
	require.Equal(t, 201, st, "%#v", body)

	intPtr := func(v int) *int { return &v }
	validMetric := []ProfileMetricValueReq{{Metric: "refund_count", Window: "45d"}}

	t.Run("input validation", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			company string
			req     ProfileValuesRequest
		}{
			{"empty company", "", ProfileValuesRequest{Slug: "customers", RefValue: "c1", Metrics: validMetric}},
			{"empty slug", "co-1", ProfileValuesRequest{Slug: "  ", RefValue: "c1", Metrics: validMetric}},
			{"empty ref", "co-1", ProfileValuesRequest{Slug: "customers", RefValue: "", Metrics: validMetric}},
			{"no metrics", "co-1", ProfileValuesRequest{Slug: "customers", RefValue: "c1"}},
			{"too many metrics", "co-1", ProfileValuesRequest{Slug: "customers", RefValue: "c1", Metrics: make([]ProfileMetricValueReq, 33)}},
			{"non-positive version", "co-1", ProfileValuesRequest{Slug: "customers", RefValue: "c1", Version: intPtr(0), Metrics: validMetric}},
			{"invalid window", "co-1", ProfileValuesRequest{Slug: "customers", RefValue: "c1", Metrics: []ProfileMetricValueReq{{Metric: "refund_count", Window: "7w"}}}},
			{"allTime with window", "co-1", ProfileValuesRequest{Slug: "customers", RefValue: "c1", Metrics: []ProfileMetricValueReq{{Metric: "refund_count", Window: "24h", AllTime: true}}}},
			{"unknown metric", "co-1", ProfileValuesRequest{Slug: "customers", RefValue: "c1", Metrics: []ProfileMetricValueReq{{Metric: "nope", Window: "24h"}}}},
			{"unsupported grouped metric", "co-1", ProfileValuesRequest{Slug: "customers", RefValue: "c1", Metrics: []ProfileMetricValueReq{{Metric: "grouped_refunds", Window: "24h"}}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				code, _ := svc.EvaluateProfileValues(ctxT1, tc.company, tc.req)
				require.Equal(t, http.StatusBadRequest, code)
			})
		}
	})

	t.Run("version status and team boundaries", func(t *testing.T) {
		code, _ := svc.EvaluateProfileValues(ctxT1, "co-1", ProfileValuesRequest{Slug: "missing", RefValue: "c1", Metrics: validMetric})
		require.Equal(t, http.StatusNotFound, code)

		code, _ = svc.EvaluateProfileValues(ctxT2, "co-1", ProfileValuesRequest{Slug: "customers", RefValue: "c1", Metrics: validMetric})
		require.Equal(t, http.StatusForbidden, code)

		code, _ = svc.EvaluateProfileValues(ctxT1, "co-1", ProfileValuesRequest{Slug: "draft_only", RefValue: "c1", Metrics: validMetric})
		require.Equal(t, http.StatusNotFound, code)

		code, _ = svc.EvaluateProfileValues(ctxT1, "co-1", ProfileValuesRequest{Slug: "customers", RefValue: "c1", Version: intPtr(2), Metrics: validMetric})
		require.Equal(t, http.StatusBadRequest, code)

		code, _ = svc.EvaluateProfileValues(ctxT1, "co-1", ProfileValuesRequest{Slug: "customers", RefValue: "c1", Version: intPtr(99), Metrics: validMetric})
		require.Equal(t, http.StatusNotFound, code)
	})

	t.Run("nil evaluator and batch failure fail closed 503", func(t *testing.T) {
		code, _ := svc.EvaluateProfileValues(ctxT1, "co-1", ProfileValuesRequest{Slug: "customers", RefValue: "c1", Metrics: validMetric})
		require.Equal(t, http.StatusServiceUnavailable, code)

		svc.SetDecisionMetricEvaluator(&evalMetricStub{fn: func(context.Context, []postgres.DecisionMetricQuery, postgres.DecisionEvalOptions) (map[string]int64, error) {
			return nil, errors.New("pq: internal secret")
		}})
		code, errBody := svc.EvaluateProfileValues(ctxT1, "co-1", ProfileValuesRequest{Slug: "customers", RefValue: "c1", Metrics: validMetric})
		require.Equal(t, http.StatusServiceUnavailable, code)
		require.NotContains(t, fmt.Sprint(errBody), "internal secret")
	})

	t.Run("dedup preserves order and explicit valid zero", func(t *testing.T) {
		var batchQueries []postgres.DecisionMetricQuery
		svc.SetDecisionMetricEvaluator(&evalMetricStub{fn: func(_ context.Context, qs []postgres.DecisionMetricQuery, opts postgres.DecisionEvalOptions) (map[string]int64, error) {
			batchQueries = qs
			require.Equal(t, postgres.DefaultDecisionMetricTimeout, opts.Timeout)
			return map[string]int64{qs[0].Key: 0, qs[1].Key: 4}, nil
		}})
		code, res := svc.EvaluateProfileValues(ctxT1, "co-1", ProfileValuesRequest{
			Slug: "customers", RefValue: "cust-zero",
			Metrics: []ProfileMetricValueReq{
				{Metric: "refund_count", Window: "24h"},
				{Metric: "refund_count", AllTime: true},
				{Metric: "refund_count", Window: " 24h "},
			},
		})
		require.Equal(t, http.StatusOK, code, "%#v", res)
		require.Len(t, batchQueries, 2, "duplicate (metric, allTime, window) must deduplicate")
		snap := res.(ProfileValuesSnapshotDTO)
		require.Equal(t, fixedNow.Truncate(time.Microsecond), snap.AsOf)
		require.Equal(t, 1, snap.Version)
		require.Len(t, snap.Values, 3)
		require.Equal(t, int64(0), snap.Values[0].Value)
		require.Equal(t, int64(4), snap.Values[1].Value)
		require.True(t, snap.Values[1].AllTime)
		require.Nil(t, snap.Values[1].StartTime)
		require.Equal(t, int64(0), snap.Values[2].Value)

		raw, err := json.Marshal(snap)
		require.NoError(t, err)
		require.Contains(t, string(raw), `"value":0`)
	})
}

func TestProfileValuesMatchesRuleSnapshotParityPostgres(t *testing.T) {
	dsn := os.Getenv("THREADIFY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set THREADIFY_TEST_DATABASE_URL to test real PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	defer admin.Close()
	schema := fmt.Sprintf("prof_vals_parity_%d", time.Now().UnixNano())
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
	rbRepo := postgres.NewRulebookRepository(pool)
	codeSvc := NewCodeRulebookService(rbRepo, memoryStepLog{}, zap.NewNop())
	codeSvc.SetProfileDecisionDeps(profileSvc, metricsRepo, postgres.NewLiveThreadRepository(pool, postgres.NewThreadRepository(pool), nil, postgres.NewThreadMirrorStore(), zap.NewNop()))
	rbAPI := NewRulebookAPIService(rbRepo, nil, codeSvc, nil, zap.NewNop())
	rbAPI.SetProfileResolver(profileSvc)

	ctxA := teamCtx("team-a", false)
	st, body := profileSvc.SyncProfile(ctxA, "u1", "co-1", SyncProfileRequest{Source: sampleCustomersProfileJS, Compiled: sampleCustomersProfileJS, Publish: true})
	require.Equal(t, 201, st, "%#v", body)

	guardJS := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("refund_guard", [buildRule("Guard refunds", {
  before: "issue_refund",
  check({ profiles, deny }) {
    const c = profiles.customers.refund_count;
    if (c.within("24h") >= 1 && c.within("45d") >= 2 && c.allTime() >= 3) deny("Limit reached");
  }
})]);`
	st, body = rbAPI.SyncRulebook(ctxA, "u1", "co-1", "u1", SyncRulebookRequest{Source: guardJS, Compiled: guardJS, Publish: true})
	require.Equal(t, 200, st, "%#v", body)

	asOf := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	codeSvc.now = func() time.Time { return asOf }
	seed := func(id, teamID, refVal string, createdAt, stepAt time.Time, withStep bool) {
		_, err := pool.Exec(ctx, `INSERT INTO threads (id, company_id, rulebook_name, status, created_at, updated_at) VALUES ($1,'co-1','refund_guard','active',$2,$2)`, id, createdAt)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `INSERT INTO thread_teams (thread_id, team_id, source) VALUES ($1,$2,'starter')`, id, teamID)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `INSERT INTO thread_refs (thread_id, ref_key, ref_value) VALUES ($1,'customer_id',$2)`, id, refVal)
		require.NoError(t, err)
		if withStep {
			_, err = pool.Exec(ctx, `INSERT INTO thread_live_step_states (thread_id, step_name, idempotency_key, latest_step_id, status, first_seen_at, last_updated_at) VALUES ($1,'issue_refund','k1',$2,'success',$3,$3)`, id, "s-"+id, stepAt)
			require.NoError(t, err)
		}
	}
	seed("th-12h", "team-a", "cust-1", asOf.Add(-12*time.Hour), asOf.Add(-12*time.Hour), true)
	seed("th-10d", "team-a", "cust-1", asOf.Add(-120*24*time.Hour), asOf.Add(-10*24*time.Hour), true)
	seed("th-90d", "team-a", "cust-1", asOf.Add(-100*24*time.Hour), asOf.Add(-90*24*time.Hour), true)
	seed("th-team-b", "team-b", "cust-1", asOf.Add(-6*time.Hour), asOf.Add(-6*time.Hour), true)
	seed("th-target", "team-a", "cust-1", asOf, asOf, false)
	seed("th-zero", "team-a", "cust-zero", asOf, asOf, false)

	var archived int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM thread_step_states`).Scan(&archived))
	require.Zero(t, archived, "archival paused: thread_step_states must be empty")

	v1 := 1
	reqMetrics := []ProfileMetricValueReq{
		{Metric: "refund_count", Window: "24h"},
		{Metric: "refund_count", Window: "45d"},
		{Metric: "refund_count", AllTime: true},
	}
	checkParity := func(threadID, refVal string, want []int64, wantDecision string) {
		th := &domain.Thread{ID: threadID, CompanyID: "co-1", RulebookName: "refund_guard", RulebookVersion: &v1, Status: domain.ThreadStatusActive, Refs: map[string]string{"customer_id": refVal}}
		bundle, err := codeSvc.ForThread(ctx, th)
		require.NoError(t, err)
		res, rbSnap, err := codeSvc.EvaluateBeforeWithSnapshot(ctx, bundle, th, "issue_refund", "owner", nil)
		require.NoError(t, err)
		require.Equal(t, wantDecision, res.Decision)

		code, body := profileSvc.EvaluateProfileValues(ctxA, "co-1", ProfileValuesRequest{
			Slug: "customers", RefValue: refVal, Version: &v1, AsOf: &asOf, Metrics: reqMetrics,
		})
		require.Equal(t, http.StatusOK, code, "%#v", body)
		valSnap := body.(ProfileValuesSnapshotDTO)
		require.Equal(t, rbSnap.AsOf, valSnap.AsOf)
		require.Equal(t, 1, valSnap.Version)

		rbVals := rbSnap.MemberProfiles["refund_guard@1"]["customers"]["refund_count"]
		gotRB := []int64{rbVals["24h"], rbVals["45d"], rbVals[rulebook.ProfileAllTimeKey]}
		gotAPI := []int64{valSnap.Values[0].Value, valSnap.Values[1].Value, valSnap.Values[2].Value}
		require.Equal(t, want, gotRB)
		require.Equal(t, gotRB, gotAPI, "GraphQL/service profileValues must match rule snapshot 100%%")
	}

	checkParity("th-target", "cust-1", []int64{1, 2, 3}, rulebook.DecisionDeny)
	checkParity("th-zero", "cust-zero", []int64{0, 0, 0}, rulebook.DecisionAllow)

	// Publish customers v2 with a different metric filter; requesting version 1 must still match v1 rulebook.
	v2JS := `const { profile, query, col, agg } = require("@threadify/profiles");
module.exports = profile("customers", { name: "Customers", refs: ["customer_id"], metrics: {
  refund_count: { label: "Refunds", query: query.steps("issue_refund").where(col.status.eq("failed")).select({ count: agg.countDistinct(col.threadId) }) },
}});`
	st, body = profileSvc.SyncProfile(ctxA, "u1", "co-1", SyncProfileRequest{Source: v2JS, Compiled: v2JS, Publish: true})
	require.Equal(t, 200, st, "%#v", body)

	// Default live read now uses v2 (0 failed refunds), while explicit v1 stays pinned to v1 (1, 2, 3).
	code, liveBody := profileSvc.EvaluateProfileValues(ctxA, "co-1", ProfileValuesRequest{Slug: "customers", RefValue: "cust-1", AsOf: &asOf, Metrics: reqMetrics})
	require.Equal(t, http.StatusOK, code, "%#v", liveBody)
	liveSnap := liveBody.(ProfileValuesSnapshotDTO)
	require.Equal(t, 2, liveSnap.Version)
	require.Equal(t, []int64{0, 0, 0}, []int64{liveSnap.Values[0].Value, liveSnap.Values[1].Value, liveSnap.Values[2].Value})

	checkParity("th-target", "cust-1", []int64{1, 2, 3}, rulebook.DecisionDeny)
}
