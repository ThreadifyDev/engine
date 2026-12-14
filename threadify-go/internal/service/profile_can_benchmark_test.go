package service

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
)

// BenchmarkProfileCanPostgres measures fresh grants, including snapshot and
// evidence writes. A new thread per call avoids timing invocation retries.
func BenchmarkProfileCanPostgres(b *testing.B) {
	dsn := os.Getenv("THREADIFY_TEST_DATABASE_URL")
	if dsn == "" {
		b.Skip("set THREADIFY_TEST_DATABASE_URL to benchmark PostgreSQL")
	}
	ctx := context.Background()
	pool := openIsolatedProfileDecisionSchema(b, ctx, dsn)
	logger := zap.NewNop()
	mirror := postgres.NewThreadMirrorStore()
	metricsRepo := postgres.NewMetricsRepository(pool, logger)
	profiles := NewProfileCodeService(pool, metricsRepo, logger)
	repo := postgres.NewRulebookRepository(pool)
	code := NewCodeRulebookService(repo, postgres.NewLiveRuleStepRepository(pool, mirror), logger)
	code.SetProfileDecisionDeps(profiles, metricsRepo, postgres.NewLiveThreadRepository(pool, nil, nil, mirror, logger))
	api := NewRulebookAPIService(repo, nil, code, nil, logger)
	api.SetProfileResolver(profiles)
	svc := &ThreadService{codeRulebooks: code, waitRepo: postgres.NewLiveWaitRepository(pool, nil), logger: logger}
	scoped := teamCtx("team-a", false)
	status, body := profiles.SyncProfile(scoped, "u1", "co-1", SyncProfileRequest{Source: sampleCustomersProfileJS, Compiled: sampleCustomersProfileJS, Publish: true})
	require.Equal(b, 201, status, "%#v", body)
	for name, expr := range map[string]string{"plain": "false", "guard": `profiles.customers.refund_count.within("45d") > 10000`} {
		source := fmt.Sprintf(`const {rulebook,buildRule}=require("@threadify/rules");
			module.exports=rulebook("%s",[buildRule("Review",{before:"issue_refund",
			check({profiles,thread,deny}) {if ((%s) && !thread.succeeded("manual_review")) deny("Review");}})]);`, name, expr)
		status, body = api.SyncRulebook(scoped, "u1", "co-1", "u1", SyncRulebookRequest{Source: source, Compiled: source, Publish: true})
		require.Equal(b, 200, status, "%#v", body)
	}
	_, err := pool.Exec(ctx, `
		INSERT INTO threads(id,company_id,status) SELECT 'h'||i,'co-1','completed' FROM generate_series(1,20000) i;
		INSERT INTO thread_teams(thread_id,team_id,source) SELECT id,'team-a','starter' FROM threads;
		INSERT INTO thread_refs(thread_id,ref_key,ref_value)
			SELECT 'h'||i,'customer_id',CASE WHEN i<=10000 THEN 'large' WHEN i<=10010 THEN 'small' ELSE 'other'||i END
			FROM generate_series(1,20000) i;
		INSERT INTO thread_live_step_states(thread_id,step_name,idempotency_key,latest_step_id,status,first_seen_at,last_updated_at)
			SELECT id,'issue_refund','k1','s'||id,'success',NOW()-interval '1 day',NOW()-interval '1 day' FROM threads;
		ANALYZE threads; ANALYZE thread_teams; ANALYZE thread_refs; ANALYZE thread_live_step_states;`)
	require.NoError(b, err)
	for _, tc := range []struct {
		name, rule, customer string
		want                 int64
	}{
		{"plain", "plain", "small", 0}, {"10-refunds", "guard", "small", 10}, {"10000-refunds", "guard", "large", 10000},
	} {
		b.Run(tc.name, func(b *testing.B) {
			prefix := fmt.Sprintf("%s-%d-", tc.name, b.N)
			_, err := pool.Exec(ctx, `WITH t AS (
				INSERT INTO threads(id,company_id,rulebook_name,rulebook_version,status)
				SELECT $1::text||i,'co-1',$2,1,'active' FROM generate_series(0,$3::int) i RETURNING id
			), refs AS (INSERT INTO thread_refs(thread_id,ref_key,ref_value) SELECT id,'customer_id',$4 FROM t)
			INSERT INTO thread_teams(thread_id,team_id,source) SELECT id,'team-a','starter' FROM t`, prefix, tc.rule, b.N, tc.customer)
			require.NoError(b, err)
			v := 1
			th := &domain.Thread{CompanyID: "co-1", RulebookName: tc.rule, RulebookVersion: &v, Status: domain.ThreadStatusActive, Refs: map[string]string{"customer_id": tc.customer}}
			timings := make([]time.Duration, b.N)
			for i := 0; i <= b.N; i++ {
				th.ID = fmt.Sprintf("%s%d", prefix, i)
				req := domain.WaitRequest{Action: domain.WaitActionCan, ThreadID: th.ID, StepName: "issue_refund", InvocationID: th.ID}
				if i == 1 {
					b.ResetTimer()
				}
				start := time.Now()
				result := svc.handleCodeCan(ctx, req, "owner", th, &domain.WaitResult{Decision: "denied"})
				elapsed := time.Since(start)
				if result.Decision != "allowed" {
					b.Fatalf("can: %+v", result)
				}
				if i > 0 {
					timings[i-1] = elapsed
				}
			}
			b.StopTimer()
			if tc.rule == "guard" {
				var count int
				require.NoError(b, pool.QueryRow(ctx, `SELECT count(*) FROM thread_profile_decisions
					WHERE starts_with(thread_id,$1) AND decision='allowed' AND (inputs->0->>'value')::bigint=$2`, prefix, tc.want).Scan(&count))
				require.Equal(b, b.N+1, count)
			}
			slices.Sort(timings)
			b.ReportMetric(float64(timings[(95*b.N-1)/100].Microseconds())/1000, "ms/p95")
		})
	}
}
