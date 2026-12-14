package graphql

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/99designs/gqlgen/client"
	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/rbac"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/graphql/generated"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/internal/service"
	"github.com/threadify/engine/pkg/profiledef"
)

const testCustomersProfileJS = `const { profile, query, col, agg } = require("@threadify/profiles");
module.exports = profile("customers", {
  name: "Customers",
  refs: ["customer_id"],
  metrics: {
    refund_count: {
      label: "Refund count",
      query: query.steps("issue_refund").where(col.status.eq("success")).select({ count: agg.countDistinct(col.threadId) }),
    },
  },
});`

type stubProfileValuesResolver struct {
	bindings map[string]*service.RulebookProfileBinding
}

func (s *stubProfileValuesResolver) ResolveProfileForRulebook(_ context.Context, _, slug string, _ int, _ bool) (*service.RulebookProfileBinding, error) {
	return s.bindings[slug], nil
}

type stubDecisionMetricEval struct {
	fn func(context.Context, []postgres.DecisionMetricQuery, postgres.DecisionEvalOptions) (map[string]int64, error)
}

func (s *stubDecisionMetricEval) EvaluateDecisionMetricsBatch(ctx context.Context, qs []postgres.DecisionMetricQuery, opts postgres.DecisionEvalOptions) (map[string]int64, error) {
	return s.fn(ctx, qs, opts)
}

type stubProfileDecisionStore struct {
	byThread map[string][]domain.ProfileDecisionRecord
}

func (s *stubProfileDecisionStore) RecordProfileDecision(context.Context, domain.ProfileDecisionRecord) error {
	return nil
}

func (s *stubProfileDecisionStore) ListProfileDecisions(_ context.Context, threadID string) ([]domain.ProfileDecisionRecord, error) {
	return s.byThread[threadID], nil
}

func compileGraphProfileBinding(t *testing.T, id, slug, teamID string, ver int) *service.RulebookProfileBinding {
	t.Helper()
	m, err := profiledef.Compile(testCustomersProfileJS, profiledef.DefaultLimits)
	require.NoError(t, err)
	v := ver
	return &service.RulebookProfileBinding{
		ProfileID: id, Slug: slug, TeamID: teamID, Version: ver, LiveVersion: &v,
		Status: service.ProfileVersionStatusLive, Refs: m.Refs, Metrics: m.Metrics,
	}
}

func newProfileGraphClient(r *Resolver, decorate func(context.Context) context.Context) *client.Client {
	srv := handler.NewDefaultServer(generated.NewExecutableSchema(generated.Config{Resolvers: r}))
	return client.New(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ctx := req.Context()
		if decorate != nil {
			ctx = decorate(ctx)
		}
		srv.ServeHTTP(w, req.WithContext(ctx))
	}))
}

func userCtx(roles []string, teamID string, oauth bool) func(context.Context) context.Context {
	return func(ctx context.Context) context.Context {
		ctx = context.WithValue(ctx, sharedauth.CtxUserID, "user-1")
		ctx = context.WithValue(ctx, sharedauth.CtxCompanyID, "co-1")
		ctx = context.WithValue(ctx, sharedauth.CtxRoles, roles)
		ctx = context.WithValue(ctx, sharedauth.CtxTeamID, teamID)
		ctx = context.WithValue(ctx, sharedauth.CtxSeesAllTeams, false)
		if oauth {
			ctx = context.WithValue(ctx, sharedauth.CtxOAuthAccess, true)
			ctx = context.WithValue(ctx, sharedauth.CtxClaims, &sharedauth.TokenClaims{
				UserID: "user-1", CompanyID: "co-1", Roles: roles, OAuthAccess: true, OAuthScopes: []string{"threads:read"},
			})
		}
		return ctx
	}
}

func TestProfileValuesQuery(t *testing.T) {
	loader, err := rbac.NewEmbeddedLoader()
	require.NoError(t, err)

	evalErr := error(nil)
	var seenQueries []postgres.DecisionMetricQuery
	svc := service.NewProfileCodeService(nil, nil, zap.NewNop())
	svc.SetDecisionProfileResolver(&stubProfileValuesResolver{
		bindings: map[string]*service.RulebookProfileBinding{
			"customers": compileGraphProfileBinding(t, "prof-1", "customers", "team-1", 1),
			"billing":   compileGraphProfileBinding(t, "prof-2", "billing", "team-2", 1),
		},
	})
	svc.SetDecisionMetricEvaluator(&stubDecisionMetricEval{
		fn: func(_ context.Context, qs []postgres.DecisionMetricQuery, _ postgres.DecisionEvalOptions) (map[string]int64, error) {
			seenQueries = qs
			if evalErr != nil {
				return nil, evalErr
			}
			return map[string]int64{qs[0].Key: 0, qs[1].Key: 3}, nil
		},
	})

	r := &Resolver{logger: zap.NewNop()}
	r.SetProfileCode(svc, loader)

	const q = `query($in: ProfileValuesInput!) {
		profileValues(input: $in) {
			profileId slug version teamId refKeys refValue asOf
			values { metric window allTime startTime value }
		}
	}`
	baseIn := map[string]any{
		"slug": "customers", "refValue": "cust-1", "version": 1, "asOf": "2026-12-14T12:00:00.123456Z",
		"metrics": []map[string]any{
			{"metric": "refund_count", "window": "24h"},
			{"metric": "refund_count", "allTime": true},
		},
	}

	// Auth required, RBAC, OAuth scope, team boundary, invalid asOf.
	var anyResp map[string]any
	err = newProfileGraphClient(r, nil).Post(q, &anyResp, client.Var("in", baseIn))
	require.ErrorContains(t, err, "authentication required")

	err = newProfileGraphClient(r, userCtx([]string{"not-a-role"}, "team-1", false)).Post(q, &anyResp, client.Var("in", baseIn))
	require.ErrorContains(t, err, "Insufficient permissions")

	err = newProfileGraphClient(r, userCtx([]string{"admin"}, "team-1", true)).Post(q, &anyResp, client.Var("in", baseIn))
	require.ErrorContains(t, err, "OAuth scope does not permit reading entity profiles")

	viewerClient := newProfileGraphClient(r, userCtx([]string{"viewer"}, "team-1", false))
	err = viewerClient.Post(q, &anyResp, client.Var("in", map[string]any{
		"slug": "billing", "refValue": "cust-1", "metrics": []map[string]any{{"metric": "refund_count", "window": "24h"}},
	}))
	require.ErrorContains(t, err, "profile belongs to another team")

	err = viewerClient.Post(q, &anyResp, client.Var("in", map[string]any{
		"slug": "customers", "refValue": "cust-1", "asOf": "not-a-time",
		"metrics": []map[string]any{{"metric": "refund_count", "window": "24h"}},
	}))
	require.ErrorContains(t, err, "asOf must be an RFC 3339 timestamp")

	// Valid snapshot returns exact asOf, version, startTime, and explicit valid 0.
	var resp struct {
		ProfileValues struct {
			ProfileID string
			Slug      string
			Version   int
			TeamID    string
			RefKeys   []string
			RefValue  string
			AsOf      string
			Values    []struct {
				Metric    string
				Window    *string
				AllTime   bool
				StartTime *string
				Value     int
			}
		}
	}
	viewerClient.MustPost(q, &resp, client.Var("in", baseIn))
	got := resp.ProfileValues
	require.Equal(t, "prof-1", got.ProfileID)
	require.Equal(t, "customers", got.Slug)
	require.Equal(t, 1, got.Version)
	require.Equal(t, "team-1", got.TeamID)
	require.Equal(t, []string{"customer_id"}, got.RefKeys)
	require.Equal(t, "cust-1", got.RefValue)
	require.Equal(t, "2026-12-14T12:00:00.123456Z", got.AsOf)
	require.Len(t, got.Values, 2)
	require.Len(t, seenQueries, 2)
	require.Equal(t, "refund_count", got.Values[0].Metric)
	require.NotNil(t, got.Values[0].Window)
	require.Equal(t, "24h", *got.Values[0].Window)
	require.False(t, got.Values[0].AllTime)
	require.NotNil(t, got.Values[0].StartTime)
	require.Equal(t, "2026-12-13T12:00:00.123456Z", *got.Values[0].StartTime)
	require.Equal(t, 0, got.Values[0].Value)
	require.Nil(t, got.Values[1].Window)
	require.True(t, got.Values[1].AllTime)
	require.Nil(t, got.Values[1].StartTime)
	require.Equal(t, 3, got.Values[1].Value)

	// Evaluator failure fails closed without leaking internal errors.
	evalErr = errors.New("pq: internal connection string")
	err = viewerClient.Post(q, &anyResp, client.Var("in", baseIn))
	require.ErrorContains(t, err, "profile decision metrics unavailable")
	require.NotContains(t, err.Error(), "internal connection string")
}

func TestThreadProfileDecisionsQuery(t *testing.T) {
	asOf1 := time.Date(2026, 12, 14, 11, 0, 0, 123000000, time.UTC)
	asOf2 := time.Date(2026, 12, 14, 12, 0, 0, 456000000, time.UTC)
	start45d := asOf2.Add(-45 * 24 * time.Hour)

	codeSvc := service.NewCodeRulebookService(nil, nil, zap.NewNop())
	codeSvc.SetProfileDecisionStore(&stubProfileDecisionStore{
		byThread: map[string][]domain.ProfileDecisionRecord{
			"th-1": {
				{
					Seq: 1, ThreadID: "th-1", InvocationID: "inv-1", StepName: "issue_refund", Actor: "svc-refunds",
					Decision: "allowed", RulebookName: "refund_guard", RulebookVersion: 1, AsOf: asOf1, StepCount: 1,
					Inputs: []domain.ResolvedProfileInput{{
						ProfileID: "prof-1", Profile: "customers", ProfileVersion: 1, ProfileTeamID: "team-1",
						Metric: "refund_count", AllTime: true, RefKey: "customer_id", RefValue: "cust-zero", Value: 0,
					}},
				},
				{
					Seq: 2, ThreadID: "th-1", StepName: "issue_refund", Actor: "svc-refunds",
					Decision: "observed_denied", RulebookName: "refund_guard", RulebookVersion: 1, AsOf: asOf2, StepCount: 2,
					Message: "Manual review required",
					Inputs: []domain.ResolvedProfileInput{{
						ProfileID: "prof-1", Profile: "customers", ProfileVersion: 1, ProfileTeamID: "team-1",
						Metric: "refund_count", Window: "45d", StartTime: &start45d, RefKey: "customer_id", RefValue: "cust-1", Value: 5,
					}},
				},
			},
		},
	})

	r := &Resolver{
		logger:        zap.NewNop(),
		codeRulebooks: codeSvc,
		threadRepo: &stubComparisonThreadRepo{
			thread: &domain.Thread{ID: "th-1", CompanyID: "co-1", OwnerID: "user-1", Status: domain.ThreadStatusActive},
		},
	}

	var resp struct {
		Thread struct {
			ID               string
			ProfileDecisions []struct {
				Seq             int
				InvocationID    *string
				StepName        string
				Actor           *string
				Decision        string
				RulebookName    string
				RulebookVersion int
				AsOf            string
				StepCount       int
				Message         *string
				Inputs          []struct {
					ProfileID      string
					Profile        string
					ProfileVersion int
					ProfileTeamID  string
					Metric         string
					Window         *string
					AllTime        bool
					StartTime      *string
					RefKey         string
					RefValue       string
					Value          int
				}
			}
		}
	}
	c := newProfileGraphClient(r, userCtx([]string{"viewer"}, "team-1", false))
	c.MustPost(`query {
		thread(id: "th-1") {
			id
			profileDecisions {
				seq invocationId stepName actor decision rulebookName rulebookVersion asOf stepCount message
				inputs { profileId profile profileVersion profileTeamId metric window allTime startTime refKey refValue value }
			}
		}
	}`, &resp)

	decs := resp.Thread.ProfileDecisions
	require.Len(t, decs, 2)
	require.Equal(t, 1, decs[0].Seq)
	require.NotNil(t, decs[0].InvocationID)
	require.Equal(t, "inv-1", *decs[0].InvocationID)
	require.Equal(t, "allowed", decs[0].Decision)
	require.Equal(t, asOf1.Format(time.RFC3339Nano), decs[0].AsOf)
	require.Nil(t, decs[0].Message)
	require.Len(t, decs[0].Inputs, 1)
	require.True(t, decs[0].Inputs[0].AllTime)
	require.Nil(t, decs[0].Inputs[0].StartTime)
	require.Equal(t, 0, decs[0].Inputs[0].Value)

	require.Equal(t, 2, decs[1].Seq)
	require.Nil(t, decs[1].InvocationID)
	require.Equal(t, "observed_denied", decs[1].Decision)
	require.Equal(t, asOf2.Format(time.RFC3339Nano), decs[1].AsOf)
	require.NotNil(t, decs[1].Message)
	require.Equal(t, "Manual review required", *decs[1].Message)
	require.Len(t, decs[1].Inputs, 1)
	require.NotNil(t, decs[1].Inputs[0].Window)
	require.Equal(t, "45d", *decs[1].Inputs[0].Window)
	require.NotNil(t, decs[1].Inputs[0].StartTime)
	require.Equal(t, start45d.Format(time.RFC3339Nano), *decs[1].Inputs[0].StartTime)
	require.Equal(t, 5, decs[1].Inputs[0].Value)

	// Nil codeRulebooks returns empty slice without error.
	empty, err := (&threadResolver{&Resolver{logger: zap.NewNop()}}).ProfileDecisions(context.Background(), &domain.Thread{ID: "th-1"})
	require.NoError(t, err)
	require.Empty(t, empty)
}

func TestProfileMetricsRejectMismatchedCompany(t *testing.T) {
	r := &entityProfileResolver{&Resolver{logger: zap.NewNop()}}
	obj := &generated.EntityProfile{CompanyID: "one", ProfileType: &generated.EntityProfileType{CompanyID: "two"}}
	_, ok := r.resolveProfileTypeForMetrics(t.Context(), obj, "metrics", false)
	require.False(t, ok)
}

func TestThreadProfileDecisionVisibility(t *testing.T) {
	loader, err := rbac.NewEmbeddedLoader()
	require.NoError(t, err)
	code := service.NewCodeRulebookService(nil, nil, zap.NewNop())
	own := domain.ResolvedProfileInput{ProfileTeamID: "team-1", Metric: "refund_count", RefValue: "customer", Value: 4}
	other := domain.ResolvedProfileInput{ProfileTeamID: "team-2", Metric: "limit", Value: 5}
	code.SetProfileDecisionStore(&stubProfileDecisionStore{byThread: map[string][]domain.ProfileDecisionRecord{
		"shared": {
			{Seq: 1, ThreadID: "shared", Inputs: []domain.ResolvedProfileInput{own}},
			{Seq: 2, ThreadID: "shared", Inputs: []domain.ResolvedProfileInput{other}},
			{Seq: 3, ThreadID: "shared", Inputs: []domain.ResolvedProfileInput{own, other}, Message: "Private decision"},
			{Seq: 4, ThreadID: "shared", Message: "Unknown scope"},
			{Seq: 5, ThreadID: "shared", ProfileTeamIDs: []string{"team-3"}, Decision: "observed_unavailable", Message: "Unavailable"},
		},
	}})
	thread := &domain.Thread{ID: "shared", CompanyID: "co-1", OwnerID: "user-1", Status: domain.ThreadStatusActive}
	r := &Resolver{
		logger: zap.NewNop(), codeRulebooks: code,
		threadRepo: &stubComparisonThreadRepo{thread: thread},
	}
	r.SetProfileCode(service.NewProfileCodeService(nil, nil, zap.NewNop()), loader)
	for _, tc := range []struct {
		name, team, role string
		oauth            bool
		want             int
	}{
		{"other team", "team-2", "viewer", false, 2},
		{"own team", "team-1", "viewer", false, 1},
		{"unavailable with pinned scope", "team-3", "viewer", false, 5},
		{"thread access only", "team-1", "thread_operator", false, 0},
		{"threads OAuth scope only", "team-1", "viewer", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newProfileGraphClient(r, userCtx([]string{tc.role}, tc.team, tc.oauth))
			var resp struct {
				Thread struct {
					ProfileDecisions []struct {
						Seq     int
						Message *string
					}
				}
			}
			// Even a query that omits inputs must not expose another team's outcome.
			err := c.Post(`query { thread(id: "shared") { profileDecisions { seq message } } }`, &resp)
			got := resp.Thread.ProfileDecisions
			if tc.want == 0 {
				if tc.oauth {
					require.ErrorContains(t, err, "OAuth scope does not permit reading entity profiles")
				} else {
					require.ErrorContains(t, err, profileReadPermission)
				}
				require.Empty(t, got)
				return
			}
			require.NoError(t, err)
			require.Len(t, got, 1, "omit whole decisions, including messages and mixed-team inputs")
			require.Equal(t, tc.want, got[0].Seq)
		})
	}
}
