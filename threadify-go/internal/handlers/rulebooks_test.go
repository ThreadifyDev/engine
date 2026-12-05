package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"
	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/rbac"

	"github.com/threadify/engine/internal/domain"
	gqlresolver "github.com/threadify/engine/internal/graphql"
	"github.com/threadify/engine/internal/graphql/generated"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/internal/service"
	"github.com/threadify/engine/pkg/rulebook"
)

type stubRulebookStore struct {
	contracts map[string]*domain.Contract
	versions  map[string]map[int]*domain.ContractVersion
}

func newStubRulebookStore() *stubRulebookStore {
	return &stubRulebookStore{
		contracts: map[string]*domain.Contract{},
		versions:  map[string]map[int]*domain.ContractVersion{},
	}
}

func (s *stubRulebookStore) Create(_ context.Context, c *domain.Contract) error {
	cp := *c
	s.contracts[c.ID] = &cp
	return nil
}

func (s *stubRulebookStore) CreateContractWithVersion(_ context.Context, c *domain.Contract, v *domain.ContractVersion) error {
	cp, vp := *c, *v
	s.contracts[c.ID] = &cp
	s.versions[c.ID] = map[int]*domain.ContractVersion{v.Version: &vp}
	return nil
}

func (s *stubRulebookStore) Update(_ context.Context, p domain.UpdateContractParams) (*domain.Contract, error) {
	c := s.contracts[p.ContractID]
	c.LatestVersion = p.LatestVersion
	if p.LiveVersion != nil {
		lv := *p.LiveVersion
		c.LiveVersion = &lv
	}
	h := p.ContentHash
	c.ContentHash = &h
	cp := *c
	return &cp, nil
}

func (s *stubRulebookStore) GetByID(_ context.Context, id string) (*domain.Contract, error) {
	c, ok := s.contracts[id]
	if !ok {
		return nil, shderrors.ErrContractNotFound
	}
	cp := *c
	return &cp, nil
}

func (s *stubRulebookStore) GetByIDAndCompany(ctx context.Context, id, _ string) (*domain.Contract, error) {
	return s.GetByID(ctx, id)
}

func (s *stubRulebookStore) GetByName(_ context.Context, name string) (*domain.Contract, error) {
	for _, c := range s.contracts {
		if c.Name == name {
			cp := *c
			return &cp, nil
		}
	}
	return nil, shderrors.ErrContractNotFound
}

func (s *stubRulebookStore) GetByNameSummary(ctx context.Context, name string) (*domain.Contract, error) {
	return s.GetByName(ctx, name)
}

func (s *stubRulebookStore) GetByNameAndCompany(_ context.Context, name, companyID string) (*domain.Contract, error) {
	for _, c := range s.contracts {
		if c.Name == name && c.CompanyID == companyID {
			cp := *c
			return &cp, nil
		}
	}
	return nil, shderrors.ErrContractNotFound
}

func (s *stubRulebookStore) GetAllByCompany(_ context.Context, companyID string, _ domain.ContractListOptions) (domain.ContractListResult, error) {
	var out []*domain.Contract
	for _, c := range s.contracts {
		if c.CompanyID == companyID {
			cp := *c
			out = append(out, &cp)
		}
	}
	return domain.ContractListResult{Contracts: out, TotalCount: len(out)}, nil
}

func (s *stubRulebookStore) CountByCompany(_ context.Context, _ string) (int, error) { return len(s.contracts), nil }
func (s *stubRulebookStore) SoftDelete(_ context.Context, _ string) error            { return nil }
func (s *stubRulebookStore) CreateVersion(_ context.Context, v *domain.ContractVersion) error {
	vp := *v
	if s.versions[v.ContractID] == nil {
		s.versions[v.ContractID] = map[int]*domain.ContractVersion{}
	}
	s.versions[v.ContractID][v.Version] = &vp
	return nil
}
func (s *stubRulebookStore) GetVersion(_ context.Context, id string, ver int) (*domain.ContractVersion, error) {
	v, ok := s.versions[id][ver]
	if !ok {
		return nil, shderrors.ErrContractNotFound
	}
	vp := *v
	return &vp, nil
}
func (s *stubRulebookStore) GetLatestVersion(ctx context.Context, id string) (*domain.ContractVersion, error) {
	c := s.contracts[id]
	return s.GetVersion(ctx, id, c.LatestVersion)
}
func (s *stubRulebookStore) GetAllVersions(_ context.Context, id string) ([]*domain.ContractVersion, error) {
	c := s.contracts[id]
	var out []*domain.ContractVersion
	for v := c.LatestVersion; v >= 1; v-- {
		if row, ok := s.versions[id][v]; ok {
			cp := *row
			out = append(out, &cp)
		}
	}
	return out, nil
}
func (s *stubRulebookStore) SoftDeleteVersion(_ context.Context, _ string, _ int) error { return nil }
func (s *stubRulebookStore) SetVersionStatus(_ context.Context, id string, ver int, status string, pubBy *string, pubAt *time.Time, setLive bool) (*domain.Contract, *domain.ContractVersion, error) {
	c := s.contracts[id]
	v := s.versions[id][ver]
	v.Status = status
	v.PublishedBy = pubBy
	v.PublishedAt = pubAt
	if setLive {
		lv := ver
		c.LiveVersion = &lv
	}
	cp, vp := *c, *v
	return &cp, &vp, nil
}
func (s *stubRulebookStore) GetImporters(_ context.Context, _, _ string) (*domain.RulebookReach, error) {
	return &domain.RulebookReach{FollowingLatest: []domain.RulebookImporter{}, Pinned: []domain.RulebookImporter{}}, nil
}

type stubBacktestReader struct {
	threads []postgres.BacktestThreadData
}

func (r *stubBacktestReader) QueryThreads(_ context.Context, _ string, _ postgres.BacktestThreadSelector) ([]postgres.BacktestThreadData, error) {
	return r.threads, nil
}

// The CLI and the dashboard share these paths: writes over REST, reads over
// GraphQL. This walks one rulebook through both.
func TestRulebookWritesAndGraphQLReads(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := newStubRulebookStore()
	reader := &stubBacktestReader{
		threads: []postgres.BacktestThreadData{
			{
				Thread: &domain.Thread{ID: "t-1", ContractName: "refunds", Status: domain.ThreadStatusCompleted},
				Steps:  []rulebook.Step{{Name: "issue_refund", Status: "success", Context: map[string]any{"amount": 200}}},
			},
		},
	}
	svc := service.NewRulebookAPIService(store, nil, nil, reader, zap.NewNop())
	h := NewRulebookHandler(svc, zap.NewNop())
	loader, err := rbac.NewEmbeddedLoader()
	require.NoError(t, err)
	resolver := &gqlresolver.Resolver{}
	resolver.SetRulebooks(svc, loader)
	gql := handler.NewDefaultServer(generated.NewExecutableSchema(generated.Config{Resolvers: resolver}))

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(sharedauth.CtxUserID, "user-1")
		c.Set(sharedauth.CtxCompanyID, "co-1")
		c.Set(sharedauth.CtxRoles, []string{"member"})
		c.Set(sharedauth.CtxTeamID, "team-1")
		ctx := context.WithValue(c.Request.Context(), sharedauth.CtxTeamID, "team-1")
		ctx = context.WithValue(ctx, sharedauth.CtxRoles, []string{"member"})
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	})
	r.POST("/v1/rulebooks/sync", h.SyncRulebook)
	r.POST("/v1/rulebooks/:name/versions/:version/status", h.TransitionStatus)
	r.POST("/graphql", func(c *gin.Context) {
		ctx := context.WithValue(c.Request.Context(), sharedauth.CtxUserID, "user-1")
		ctx = context.WithValue(ctx, sharedauth.CtxCompanyID, "co-1")
		ctx = context.WithValue(ctx, sharedauth.CtxRoles, []string{"member"})
		ctx = context.WithValue(ctx, sharedauth.CtxTeamID, "team-1")
		gql.ServeHTTP(c.Writer, c.Request.WithContext(ctx))
	})

	compiled := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("refunds", [
  buildRule("cap", { on: "issue_refund", check({ step, violate }) { if (step.context.amount > 100) violate("too high"); } }),
]);`

	do := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			require.NoError(t, json.NewEncoder(&buf).Encode(body))
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	type gqlResult struct {
		Data   map[string]json.RawMessage `json:"data"`
		Errors []struct{ Message string } `json:"errors"`
	}
	query := func(q string, vars map[string]any) gqlResult {
		w := do("POST", "/graphql", map[string]any{"query": q, "variables": vars})
		require.Equal(t, 200, w.Code, w.Body.String())
		var res gqlResult
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
		return res
	}

	// The rules SDK types.
	res := query(`{ rulesSdk { etag types } }`, nil)
	require.Empty(t, res.Errors)
	require.Contains(t, string(res.Data["rulesSdk"]), "RulebookOptions")

	// Sync a draft (REST), then read it back (GraphQL).
	w := do("POST", "/v1/rulebooks/sync", map[string]any{"source": "// ts\n" + compiled, "compiled": compiled})
	require.Equal(t, 200, w.Code, w.Body.String())
	res = query(`query($n: String) { rulebook(name: $n) { rulebook { id name latestVersion liveVersion isOwner } version { version status source compiled rules { name severity on } } } }`, map[string]any{"n": "refunds"})
	require.Empty(t, res.Errors)
	var one struct {
		Rulebook struct {
			ID            string
			LatestVersion int
			LiveVersion   *int
			IsOwner       bool
		}
		Version struct {
			Version int
			Status  string
			Source  string
			Rules   []struct{ Name, Severity string }
		}
	}
	require.NoError(t, json.Unmarshal(res.Data["rulebook"], &one))
	require.Equal(t, 1, one.Version.Version)
	require.Equal(t, "draft", one.Version.Status)
	require.True(t, one.Rulebook.IsOwner)
	require.Nil(t, one.Rulebook.LiveVersion)
	require.Equal(t, "cap", one.Version.Rules[0].Name)

	res = query(`{ rulebook(name: "refunds", status: "live") { version { version } } }`, nil)
	require.Len(t, res.Errors, 1)
	require.Contains(t, res.Errors[0].Message, "has no live published version")

	// Publish v1 (REST); the live read and the id read now find it.
	w = do("POST", "/v1/rulebooks/refunds/versions/1/status", map[string]any{"status": "live"})
	require.Equal(t, 200, w.Code, w.Body.String())
	res = query(`query($id: ID) { rulebook(id: $id, status: "live") { version { version status } } }`, map[string]any{"id": one.Rulebook.ID})
	require.Empty(t, res.Errors)
	require.Contains(t, string(res.Data["rulebook"]), `"status":"live"`)

	// List, versions and reach.
	res = query(`{ rulebooks { totalCount items { name latestVersion liveVersion } } }`, nil)
	require.Empty(t, res.Errors)
	require.Contains(t, string(res.Data["rulebooks"]), `"totalCount":1`)
	res = query(`{ rulebookVersions(name: "refunds") { versions { version status } reach { followingLatest { name } pinned { name } } } }`, nil)
	require.Empty(t, res.Errors)
	require.Contains(t, string(res.Data["rulebookVersions"]), `"followingLatest":[]`)
	res = query(`{ rulebookReach(name: "refunds") { followingLatest { name } } }`, nil)
	require.Empty(t, res.Errors)
	res = query(`{ rulebook(name: "nope") { version { version } } }`, nil)
	require.Contains(t, res.Errors[0].Message, `Rulebook "nope" not found`)

	// Backtest unsynced code.
	res = query(`query($in: RulebookTestInput!) { rulebookTest(input: $in) { threadsEvaluated wouldFail overridesUsed examples { threadId added { rule message } } } }`,
		map[string]any{"in": map[string]any{"compiled": compiled, "selectors": map[string]any{"limit": 10}}})
	require.Empty(t, res.Errors)
	var bt struct {
		ThreadsEvaluated, WouldFail int
		OverridesUsed               []string
	}
	require.NoError(t, json.Unmarshal(res.Data["rulebookTest"], &bt))
	require.Equal(t, 1, bt.ThreadsEvaluated)
	require.Equal(t, 1, bt.WouldFail)
	require.NotNil(t, bt.OverridesUsed)
}
