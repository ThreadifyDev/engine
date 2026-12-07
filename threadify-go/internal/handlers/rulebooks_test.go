package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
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

func (s *stubRulebookStore) CreateContractWithVersion(_ context.Context, c *domain.Contract, v *domain.ContractVersion) error {
	cp, vp := *c, *v
	s.contracts[c.ID] = &cp
	s.versions[c.ID] = map[int]*domain.ContractVersion{v.Version: &vp}
	return nil
}

func (s *stubRulebookStore) UpdateAndCreateVersion(_ context.Context, p domain.UpdateContractParams, v *domain.ContractVersion, replacePrevLive bool) (*domain.Contract, error) {
	c := s.contracts[p.ContractID]
	if replacePrevLive && c.LiveVersion != nil && *c.LiveVersion > 0 {
		if prev := s.versions[c.ID][*c.LiveVersion]; prev != nil && (prev.Status == "" || prev.Status == domain.ContractVersionStatusLive) {
			prev.Status = domain.ContractVersionStatusReplaced
		}
	}
	c.LatestVersion = p.LatestVersion
	if p.LiveVersion != nil {
		lv := *p.LiveVersion
		c.LiveVersion = &lv
	}
	h := p.ContentHash
	c.ContentHash = &h
	if s.versions[v.ContractID] == nil {
		s.versions[v.ContractID] = map[int]*domain.ContractVersion{}
	}
	vp := *v
	s.versions[v.ContractID][v.Version] = &vp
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

func (s *stubRulebookStore) GetByNameAndCompany(_ context.Context, name, companyID string) (*domain.Contract, error) {
	for _, c := range s.contracts {
		if c.Name == name && c.CompanyID == companyID {
			cp := *c
			return &cp, nil
		}
	}
	return nil, shderrors.ErrContractNotFound
}

func (s *stubRulebookStore) resolveVer(c *domain.Contract, ver int) (*domain.ContractVersion, error) {
	vNum := ver
	if vNum == -1 {
		vNum = c.LatestVersion
	} else if vNum == 0 {
		if c.LiveVersion != nil && *c.LiveVersion > 0 {
			vNum = *c.LiveVersion
		} else {
			vNum = c.LatestVersion
		}
	}
	v, ok := s.versions[c.ID][vNum]
	if !ok {
		return nil, shderrors.ErrContractNotFound
	}
	vp := *v
	return &vp, nil
}

func (s *stubRulebookStore) GetContractAndVersionByID(_ context.Context, id string, ver int) (*domain.Contract, *domain.ContractVersion, error) {
	c, ok := s.contracts[id]
	if !ok {
		return nil, nil, shderrors.ErrContractNotFound
	}
	cp := *c
	v, err := s.resolveVer(c, ver)
	return &cp, v, err
}

func (s *stubRulebookStore) GetContractAndVersionByName(ctx context.Context, name, companyID string, ver int) (*domain.Contract, *domain.ContractVersion, error) {
	c, err := s.GetByNameAndCompany(ctx, name, companyID)
	if err != nil {
		return nil, nil, err
	}
	v, err := s.resolveVer(c, ver)
	return c, v, err
}

func (s *stubRulebookStore) GetContractsAndVersionsBatch(ctx context.Context, companyID string, names []string, versions []int) (map[string]domain.ContractWithSelectedVersion, map[string]*domain.Contract, error) {
	items := make(map[string]domain.ContractWithSelectedVersion, len(names))
	contracts := make(map[string]*domain.Contract, len(names))
	for i, name := range names {
		c, err := s.GetByNameAndCompany(ctx, name, companyID)
		if err != nil {
			continue
		}
		contracts[name] = c
		reqVer := 0
		if i < len(versions) {
			reqVer = versions[i]
		}
		if v, err := s.resolveVer(c, reqVer); err == nil && v != nil {
			items[fmt.Sprintf("%s@%d", name, reqVer)] = domain.ContractWithSelectedVersion{Contract: *c, Version: *v}
		}
	}
	return items, contracts, nil
}

func (s *stubRulebookStore) ListForFlowGraph(context.Context, string, string, bool, int) ([]domain.ContractWithSelectedVersion, error) {
	return nil, nil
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

func (s *stubRulebookStore) GetVersionsPage(_ context.Context, id string, limit, offset int) ([]*domain.ContractVersion, int, error) {
	c := s.contracts[id]
	var all []*domain.ContractVersion
	for v := c.LatestVersion; v >= 1; v-- {
		if row, ok := s.versions[id][v]; ok {
			cp := *row
			all = append(all, &cp)
		}
	}
	total := len(all)
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		offset = total
	}
	end := total
	if limit > 0 && offset+limit < end {
		end = offset + limit
	}
	return all[offset:end], total, nil
}

func (s *stubRulebookStore) SoftDeleteScoped(context.Context, string, string) (int, error) {
	return 200, nil
}

func (s *stubRulebookStore) SoftDeleteVersionScoped(context.Context, string, int, string) (int, string, error) {
	return 200, "", nil
}

func (s *stubRulebookStore) GetRulebookReachByName(ctx context.Context, companyID, targetName string) (*domain.Contract, *domain.RulebookReach, error) {
	c, err := s.GetByNameAndCompany(ctx, targetName, companyID)
	if err != nil {
		return nil, nil, err
	}
	reach, err := s.GetImporters(ctx, companyID, targetName)
	return c, reach, err
}

func (s *stubRulebookStore) GetContractWithAllVersions(ctx context.Context, companyID string, id, name *string, includeReach bool) (*domain.Contract, []*domain.ContractVersion, *domain.RulebookReach, error) {
	var (
		c   *domain.Contract
		err error
	)
	if id != nil && strings.TrimSpace(*id) != "" {
		c, err = s.GetByID(ctx, strings.TrimSpace(*id))
	} else if name != nil && strings.TrimSpace(*name) != "" {
		c, err = s.GetByNameAndCompany(ctx, strings.TrimSpace(*name), companyID)
	} else {
		return nil, nil, nil, shderrors.ErrContractNotFound
	}
	if err != nil {
		return nil, nil, nil, err
	}
	vers, _, err := s.GetVersionsPage(ctx, c.ID, 0, 0)
	if err != nil {
		return nil, nil, nil, err
	}
	var reach *domain.RulebookReach
	if includeReach {
		reach, _ = s.GetImporters(ctx, companyID, c.Name)
	}
	return c, vers, reach, nil
}

func (s *stubRulebookStore) SetVersionStatus(_ context.Context, id string, ver int, status string, pubBy *string, pubAt *time.Time, setLive bool) (*domain.Contract, *domain.ContractVersion, error) {
	c := s.contracts[id]
	v := s.versions[id][ver]
	if setLive && c.LiveVersion != nil && *c.LiveVersion > 0 && *c.LiveVersion != ver {
		if prev := s.versions[id][*c.LiveVersion]; prev != nil && (prev.Status == "" || prev.Status == domain.ContractVersionStatusLive) {
			prev.Status = domain.ContractVersionStatusReplaced
		}
	}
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
