package service

import (
	"context"
	"encoding/json"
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
	"github.com/threadify/engine/pkg/profiledef"
	"github.com/threadify/engine/pkg/rulebook"
	sharedauth "threadify-go/shared/auth"
)

func (m *memoryRulebookStore) SetVersionStatusWithGraph(
	ctx context.Context,
	rulebookID string,
	version int,
	status string,
	publishedBy *string,
	publishedAt *time.Time,
	setLive bool,
	graph json.RawMessage,
) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error) {
	rec, ver, err := m.SetVersionStatus(ctx, rulebookID, version, status, publishedBy, publishedAt, setLive)
	if err != nil {
		return nil, nil, err
	}
	if len(graph) > 0 {
		if stored := m.versions[rulebookID][version]; stored != nil {
			stored.Graph = append(json.RawMessage(nil), graph...)
			vp := *stored
			ver = &vp
		}
	}
	return rec, ver, nil
}

type fakeProfileResolver struct {
	profiles map[string]*RulebookProfileBinding // slug -> binding
}

func (f *fakeProfileResolver) ResolveProfileForRulebook(
	_ context.Context,
	_, slug string,
	version int,
	requireLive bool,
) (*RulebookProfileBinding, error) {
	b, ok := f.profiles[slug]
	if !ok || b == nil {
		return nil, nil
	}
	cp := *b
	if requireLive && (cp.LiveVersion == nil || *cp.LiveVersion <= 0) {
		// Mirror ProfileCodeService: profile exists, no live version.
		cp.Version = 0
		cp.Status = ""
		cp.Metrics = nil
		return &cp, nil
	}
	if version > 0 && version != cp.Version {
		return &RulebookProfileBinding{
			ProfileID:   cp.ProfileID,
			Slug:        cp.Slug,
			TeamID:      cp.TeamID,
			LiveVersion: cp.LiveVersion,
			Refs:        cp.Refs,
		}, nil
	}
	return &cp, nil
}

func compileTestProfileBinding(t *testing.T, teamID string, version int, live bool, js string) *RulebookProfileBinding {
	t.Helper()
	m, err := profiledef.Compile(js, profiledef.DefaultLimits)
	require.NoError(t, err)
	var liveVer *int
	status := ProfileVersionStatusDraft
	if live {
		v := version
		liveVer = &v
		status = ProfileVersionStatusLive
	}
	return &RulebookProfileBinding{
		ProfileID:   "prof-" + m.Slug,
		Slug:        m.Slug,
		TeamID:      teamID,
		Version:     version,
		LiveVersion: liveVer,
		Status:      status,
		Refs:        m.Refs,
		Metrics:     m.Metrics,
	}
}

func teamCtx(teamID string, admin bool) context.Context {
	ctx := context.Background()
	ctx = context.WithValue(ctx, sharedauth.CtxTeamID, teamID)
	ctx = context.WithValue(ctx, sharedauth.CtxSeesAllTeams, admin)
	return ctx
}

const sampleRefundRulebookJS = `
const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("refunds", [
  buildRule("Review frequent refunds", {
    before: "issue_refund",
    check({ profiles, thread, deny }) {
      const customer = profiles.customers;
      if (customer.refund_count.within("45d") >= 5 && !thread.succeeded("manual_review")) {
        deny("Manual review required");
      }
    }
  })
]);
`

const sampleCustomersProfileJS = `
const { profile, query, col, agg } = require("@threadify/profiles");
module.exports = profile("customers", {
  name: "Customers",
  refs: ["customer_id"],
  metrics: {
    refund_count: {
      label: "Refund count",
      query: query
        .steps("issue_refund")
        .where(col.status.eq("success"))
        .select({ count: agg.countDistinct(col.threadId) }),
    },
    grouped_refunds: {
      label: "Grouped refunds",
      query: query
        .steps("issue_refund")
        .select({ day: col.lastUpdatedAt.bucket("day"), count: agg.count() })
        .groupBy("day"),
    },
    refund_amount: {
      label: "Refund amount",
      query: query
        .steps("issue_refund")
        .select({ total: agg.sum(col.contextNumber("amount")) }),
    },
    thread_count: {
      label: "Thread count",
      query: query
        .threads()
        .select({ count: agg.count() }),
    },
  },
});
`

func TestRulebookProfileBinding_DraftPublishPinningAndHydration(t *testing.T) {
	store := newMemoryRulebookStore()
	codeSvc := NewCodeRulebookService(store, nil, zap.NewNop())
	api := NewRulebookAPIService(store, nil, codeSvc, nil, zap.NewNop())

	resolver := &fakeProfileResolver{
		profiles: map[string]*RulebookProfileBinding{
			// Start with draft-only profile v1 (not live yet).
			"customers": compileTestProfileBinding(t, "team-a", 1, false, sampleCustomersProfileJS),
		},
	}
	api.SetProfileResolver(resolver)

	ctx := teamCtx("team-a", false)

	// 1. Publishing rulebook while profile has no live version MUST fail.
	status, body := api.SyncRulebook(ctx, "owner-1", "co-1", "actor-1", SyncRulebookRequest{
		Source:   sampleRefundRulebookJS,
		Compiled: sampleRefundRulebookJS,
		Publish:  true,
	})
	require.Equal(t, 400, status, "expected 400 when profile has no live version, got %#v", body)

	// 2. Syncing as draft succeeds (validates against draft profile, leaves ProfileVersion unpinned).
	status, body = api.SyncRulebook(ctx, "owner-1", "co-1", "actor-1", SyncRulebookRequest{
		Source:   sampleRefundRulebookJS,
		Compiled: sampleRefundRulebookJS,
		Publish:  false,
	})
	require.Equal(t, 200, status, "draft sync failed: %#v", body)
	_, verRow, err := store.GetRulebookAndVersionByName(ctx, "refunds", "co-1", 1)
	require.NoError(t, err)
	var draftGraph codeRulebookGraph
	require.NoError(t, json.Unmarshal(verRow.Graph, &draftGraph))
	require.Len(t, draftGraph.Rules, 1)
	require.Len(t, draftGraph.Rules[0].ProfileReads, 1)
	require.Equal(t, 0, draftGraph.Rules[0].ProfileReads[0].ProfileVersion, "draft profile should not pin a live version")

	// 3. TransitionStatus -> live while profile is still draft MUST fail.
	status, body = api.TransitionStatus(ctx, "co-1", "actor-1", "refunds", 1, domain.RulebookVersionStatusLive)
	require.Equal(t, 400, status, "expected 400 on TransitionStatus while profile is draft, got %#v", body)

	// 4. Publish profile v1 -> now TransitionStatus -> live succeeds and pins ProfileVersion=1, Refs, ProfileTeamID!
	resolver.profiles["customers"] = compileTestProfileBinding(t, "team-a", 1, true, sampleCustomersProfileJS)
	status, body = api.TransitionStatus(ctx, "co-1", "actor-1", "refunds", 1, domain.RulebookVersionStatusLive)
	require.Equal(t, 200, status, "TransitionStatus failed: %#v", body)

	_, verRow, err = store.GetRulebookAndVersionByName(ctx, "refunds", "co-1", 1)
	require.NoError(t, err)
	var pinnedGraph codeRulebookGraph
	require.NoError(t, json.Unmarshal(verRow.Graph, &pinnedGraph))
	require.Equal(t, []rulebook.ProfileRead{{
		Profile:        "customers",
		ProfileVersion: 1,
		Metric:         "refund_count",
		Window:         "45d",
		WindowMs:       45 * 24 * 60 * 60 * 1000,
		Refs:           []string{"customer_id"},
		ProfileTeamID:  "team-a",
	}}, pinnedGraph.Rules[0].ProfileReads)

	// 5. Even after profile v2 becomes live, CodeRulebookService.Resolve hydrates pinned v1!
	resolver.profiles["customers"] = compileTestProfileBinding(t, "team-a", 2, true, sampleCustomersProfileJS)
	resolvedVer, rb, err := codeSvc.Resolve(ctx, "refunds", 0, "co-1")
	require.NoError(t, err)
	require.Equal(t, 1, resolvedVer)
	require.Equal(t, 1, rb.Rules[0].ProfileReads[0].ProfileVersion)
	require.Equal(t, []string{"customer_id"}, rb.Rules[0].ProfileReads[0].Refs)
	require.Equal(t, "team-a", rb.Rules[0].ProfileReads[0].ProfileTeamID)
}

func TestRulebookProfileBinding_UnchangedDraftPublishPinsGraph(t *testing.T) {
	store := newMemoryRulebookStore()
	codeSvc := NewCodeRulebookService(store, nil, zap.NewNop())
	api := NewRulebookAPIService(store, nil, codeSvc, nil, zap.NewNop())
	resolver := &fakeProfileResolver{
		profiles: map[string]*RulebookProfileBinding{
			"customers": compileTestProfileBinding(t, "team-a", 1, false, sampleCustomersProfileJS),
		},
	}
	api.SetProfileResolver(resolver)
	ctx := teamCtx("team-a", false)

	// Sync draft first.
	st, _ := api.SyncRulebook(ctx, "owner-1", "co-1", "actor-1", SyncRulebookRequest{
		Source:   sampleRefundRulebookJS,
		Compiled: sampleRefundRulebookJS,
		Publish:  false,
	})
	require.Equal(t, 200, st)

	// Publish profile v3, then sync exact same rulebook with Publish=true (hits syncHandleUnchanged).
	resolver.profiles["customers"] = compileTestProfileBinding(t, "team-a", 3, true, sampleCustomersProfileJS)
	st, body := api.SyncRulebook(ctx, "owner-1", "co-1", "actor-1", SyncRulebookRequest{
		Source:   sampleRefundRulebookJS,
		Compiled: sampleRefundRulebookJS,
		Publish:  true,
	})
	require.Equal(t, 200, st, "unchanged draft publish failed: %#v", body)

	_, verRow, err := store.GetRulebookAndVersionByName(ctx, "refunds", "co-1", 1)
	require.NoError(t, err)
	var g codeRulebookGraph
	require.NoError(t, json.Unmarshal(verRow.Graph, &g))
	require.Equal(t, 3, g.Rules[0].ProfileReads[0].ProfileVersion)
}

func TestRulebookProfileBinding_ValidationRejections(t *testing.T) {
	makeRule := func(slug, metric string) string {
		return fmt.Sprintf(`
			const { rulebook, buildRule } = require("@threadify/rules");
			module.exports = rulebook("refunds", [
				buildRule("Gate", {
					before: "issue_refund",
					check({ profiles, deny }) {
						if (profiles[%q][%q].within("45d") >= 5) deny("blocked");
					}
				})
			]);
		`, slug, metric)
	}

	baseProfile := compileTestProfileBinding(t, "team-a", 1, true, sampleCustomersProfileJS)
	noQueryProfile := &RulebookProfileBinding{
		ProfileID:   "prof-noquery",
		Slug:        "no_query_profile",
		TeamID:      "team-a",
		Version:     1,
		LiveVersion: &[]int{1}[0],
		Status:      ProfileVersionStatusLive,
		Refs:        []string{"customer_id"},
		Metrics:     []profiledef.MetricSpec{{Key: "empty_query", Label: "Empty Query"}},
	}
	noRefsProfile := &RulebookProfileBinding{
		ProfileID:   "prof-norefs",
		Slug:        "no_refs",
		TeamID:      "team-a",
		Version:     1,
		LiveVersion: &[]int{1}[0],
		Status:      ProfileVersionStatusLive,
		Refs:        nil,
		Metrics:     baseProfile.Metrics,
	}
	teamBProfile := compileTestProfileBinding(t, "team-b", 1, true, sampleCustomersProfileJS)

	cases := []struct {
		name        string
		ctx         context.Context
		profiles    map[string]*RulebookProfileBinding
		code        string
		privateKeys []string
		wantStatus  int
		wantSubstr  string
	}{
		{
			name:       "unknown profile",
			ctx:        teamCtx("team-a", false),
			profiles:   map[string]*RulebookProfileBinding{"customers": baseProfile},
			code:       makeRule("missing_profile", "refund_count"),
			wantStatus: 400,
			wantSubstr: `profile "missing_profile" not found`,
		},
		{
			name:       "unknown metric on profile",
			ctx:        teamCtx("team-a", false),
			profiles:   map[string]*RulebookProfileBinding{"customers": baseProfile},
			code:       makeRule("customers", "does_not_exist"),
			wantStatus: 400,
			wantSubstr: `does not define metric "does_not_exist"`,
		},
		{
			name:       "grouped non-scalar metric rejected",
			ctx:        teamCtx("team-a", false),
			profiles:   map[string]*RulebookProfileBinding{"customers": baseProfile},
			code:       makeRule("customers", "grouped_refunds"),
			wantStatus: 400,
			wantSubstr: "cannot use groupBy",
		},
		{
			name:       "sum/context metric rejected",
			ctx:        teamCtx("team-a", false),
			profiles:   map[string]*RulebookProfileBinding{"customers": baseProfile},
			code:       makeRule("customers", "refund_amount"),
			wantStatus: 400,
			wantSubstr: "only count and countDistinct",
		},
		{
			name:       "threads-root metric rejected in v1",
			ctx:        teamCtx("team-a", false),
			profiles:   map[string]*RulebookProfileBinding{"customers": baseProfile},
			code:       makeRule("customers", "thread_count"),
			wantStatus: 400,
			wantSubstr: "only support query.steps",
		},
		{
			name:       "metric without query AST rejected",
			ctx:        teamCtx("team-a", false),
			profiles:   map[string]*RulebookProfileBinding{"no_query_profile": noQueryProfile},
			code:       makeRule("no_query_profile", "empty_query"),
			wantStatus: 400,
			wantSubstr: "has no compiled query AST",
		},
		{
			name:       "profile with no refs rejected",
			ctx:        teamCtx("team-a", false),
			profiles:   map[string]*RulebookProfileBinding{"no_refs": noRefsProfile},
			code:       makeRule("no_refs", "refund_count"),
			wantStatus: 400,
			wantSubstr: "declares no entity ref keys",
		},
		{
			name:        "private ref key rejected",
			ctx:         teamCtx("team-a", false),
			profiles:    map[string]*RulebookProfileBinding{"customers": baseProfile},
			code:        makeRule("customers", "refund_count"),
			privateKeys: []string{"customer_id"},
			wantStatus:  400,
			wantSubstr:  `ref key "customer_id" is marked private`,
		},
		{
			name:       "cross-team profile rejected for member (403)",
			ctx:        teamCtx("team-a", false),
			profiles:   map[string]*RulebookProfileBinding{"customers": teamBProfile},
			code:       makeRule("customers", "refund_count"),
			wantStatus: 403,
			wantSubstr: "belongs to another team",
		},
		{
			name:       "cross-team profile rejected even for admin publishing into team-a (403)",
			ctx:        teamCtx("team-a", true),
			profiles:   map[string]*RulebookProfileBinding{"customers": teamBProfile},
			code:       makeRule("customers", "refund_count"),
			wantStatus: 403,
			wantSubstr: "belongs to another team",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newMemoryRulebookStore()
			codeSvc := NewCodeRulebookService(store, nil, zap.NewNop())
			api := NewRulebookAPIService(store, nil, codeSvc, nil, zap.NewNop())
			api.SetProfileResolver(&fakeProfileResolver{profiles: tc.profiles})

			status, body := api.SyncRulebook(tc.ctx, "owner-1", "co-1", "actor-1", SyncRulebookRequest{
				Source:      tc.code,
				Compiled:    tc.code,
				Publish:     true,
				PrivateKeys: tc.privateKeys,
			})
			require.Equal(t, tc.wantStatus, status, "body=%#v", body)
			require.Contains(t, fmt.Sprint(body), tc.wantSubstr)
		})
	}
}

func TestRulebookProfileBindingPostgres(t *testing.T) {
	dsn := os.Getenv("THREADIFY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set THREADIFY_TEST_DATABASE_URL to test real PostgreSQL")
	}

	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	defer admin.Close()

	schema := fmt.Sprintf("rb_prof_bind_%d", time.Now().UnixNano())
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
	_, err = pool.Exec(ctx, `INSERT INTO companies (id, name) VALUES ('co-1', 'Acme')`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO teams (id, company_id, name, slug, is_default) VALUES
			('team-a', 'co-1', 'Support', 'support', true),
			('team-b', 'co-1', 'Billing', 'billing', false)`)
	require.NoError(t, err)

	metricsRepo := postgres.NewMetricsRepository(pool, zap.NewNop())
	profileSvc := NewProfileCodeService(pool, metricsRepo, zap.NewNop())

	rbRepo := postgres.NewRulebookRepository(pool)
	codeSvc := NewCodeRulebookService(rbRepo, nil, zap.NewNop())
	rbAPI := NewRulebookAPIService(rbRepo, nil, codeSvc, nil, zap.NewNop())
	rbAPI.SetProfileResolver(profileSvc)

	ctxA := teamCtx("team-a", false)

	// 1. Sync & publish customers profile v1 in team-a.
	pStatus, pBody := profileSvc.SyncProfile(ctxA, "user-1", "co-1", SyncProfileRequest{
		Source:   sampleCustomersProfileJS,
		Compiled: sampleCustomersProfileJS,
		Publish:  true,
	})
	require.Equal(t, 201, pStatus, "profile sync failed: %#v", pBody)

	// 2. Sync rulebook as draft, then promote via TransitionStatus -> live (tests SetVersionStatusWithGraph in real Postgres).
	rStatus, rBody := rbAPI.SyncRulebook(ctxA, "user-1", "co-1", "user-1", SyncRulebookRequest{
		Source:   sampleRefundRulebookJS,
		Compiled: sampleRefundRulebookJS,
		Publish:  false,
	})
	require.Equal(t, 200, rStatus, "rulebook draft sync failed: %#v", rBody)

	tStatus, tBody := rbAPI.TransitionStatus(ctxA, "co-1", "user-1", "refunds", 1, domain.RulebookVersionStatusLive)
	require.Equal(t, 200, tStatus, "rulebook publish transition failed: %#v", tBody)

	// 3. Publish profile v2 (modified description) and verify rulebook v1 stays pinned to profile v1!
	v2ProfileJS := `
const { profile, query, col, agg } = require("@threadify/profiles");
module.exports = profile("customers", {
  name: "Customers v2",
  refs: ["customer_id"],
  metrics: {
    refund_count: {
      label: "Refund count v2",
      query: query
        .steps("issue_refund")
        .where(col.status.eq("success"))
        .select({ count: agg.countDistinct(col.threadId) }),
    },
  },
});
`
	pStatus, pBody = profileSvc.SyncProfile(ctxA, "user-1", "co-1", SyncProfileRequest{
		Source:   v2ProfileJS,
		Compiled: v2ProfileJS,
		Publish:  true,
	})
	require.Equal(t, 200, pStatus, "profile v2 sync failed: %#v", pBody)

	resolvedVer, compiledRB, err := codeSvc.Resolve(ctxA, "refunds", 0, "co-1")
	require.NoError(t, err)
	require.Equal(t, 1, resolvedVer)
	require.Len(t, compiledRB.Rules[0].ProfileReads, 1)
	require.Equal(t, 1, compiledRB.Rules[0].ProfileReads[0].ProfileVersion)
	require.Equal(t, []string{"customer_id"}, compiledRB.Rules[0].ProfileReads[0].Refs)
	require.Equal(t, "team-a", compiledRB.Rules[0].ProfileReads[0].ProfileTeamID)
}
