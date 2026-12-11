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
	rulebooks map[string]*domain.StoredRulebook
	versions  map[string]map[int]*domain.StoredRulebookVersion
}

func newStubRulebookStore() *stubRulebookStore {
	return &stubRulebookStore{
		rulebooks: map[string]*domain.StoredRulebook{},
		versions:  map[string]map[int]*domain.StoredRulebookVersion{},
	}
}

func (s *stubRulebookStore) CreateRulebookWithVersion(_ context.Context, c *domain.StoredRulebook, v *domain.StoredRulebookVersion) error {
	cp, vp := *c, *v
	s.rulebooks[c.ID] = &cp
	s.versions[c.ID] = map[int]*domain.StoredRulebookVersion{v.Version: &vp}
	return nil
}

func (s *stubRulebookStore) UpdateAndCreateVersion(_ context.Context, p domain.UpdateRulebookParams, v *domain.StoredRulebookVersion, replacePrevLive bool) (*domain.StoredRulebook, error) {
	c := s.rulebooks[p.RulebookID]
	if replacePrevLive && c.LiveVersion != nil && *c.LiveVersion > 0 {
		if prev := s.versions[c.ID][*c.LiveVersion]; prev != nil && (prev.Status == "" || prev.Status == domain.RulebookVersionStatusLive) {
			prev.Status = domain.RulebookVersionStatusReplaced
		}
	}
	c.LatestVersion = p.LatestVersion
	if p.LiveVersion != nil {
		lv := *p.LiveVersion
		c.LiveVersion = &lv
	}
	h := p.ContentHash
	c.ContentHash = &h
	if s.versions[v.RulebookID] == nil {
		s.versions[v.RulebookID] = map[int]*domain.StoredRulebookVersion{}
	}
	vp := *v
	s.versions[v.RulebookID][v.Version] = &vp
	cp := *c
	return &cp, nil
}

func (s *stubRulebookStore) GetByID(_ context.Context, id string) (*domain.StoredRulebook, error) {
	c, ok := s.rulebooks[id]
	if !ok {
		return nil, shderrors.ErrRulebookNotFound
	}
	cp := *c
	return &cp, nil
}

func (s *stubRulebookStore) GetByIDAndCompany(ctx context.Context, id, _ string) (*domain.StoredRulebook, error) {
	return s.GetByID(ctx, id)
}

func (s *stubRulebookStore) GetByNameAndCompany(_ context.Context, name, companyID string) (*domain.StoredRulebook, error) {
	for _, c := range s.rulebooks {
		if c.Name == name && c.CompanyID == companyID {
			cp := *c
			return &cp, nil
		}
	}
	return nil, shderrors.ErrRulebookNotFound
}

func (s *stubRulebookStore) resolveVer(c *domain.StoredRulebook, ver int) (*domain.StoredRulebookVersion, error) {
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
		return nil, shderrors.ErrRulebookNotFound
	}
	vp := *v
	return &vp, nil
}

func (s *stubRulebookStore) GetRulebookAndVersionByID(_ context.Context, id string, ver int) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error) {
	c, ok := s.rulebooks[id]
	if !ok {
		return nil, nil, shderrors.ErrRulebookNotFound
	}
	cp := *c
	v, err := s.resolveVer(c, ver)
	return &cp, v, err
}

func (s *stubRulebookStore) GetRulebookAndVersionByName(ctx context.Context, name, companyID string, ver int) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error) {
	c, err := s.GetByNameAndCompany(ctx, name, companyID)
	if err != nil {
		return nil, nil, err
	}
	v, err := s.resolveVer(c, ver)
	return c, v, err
}

func (s *stubRulebookStore) GetRulebooksAndVersionsBatch(ctx context.Context, companyID string, names []string, versions []int) (map[string]domain.RulebookWithSelectedVersion, map[string]*domain.StoredRulebook, error) {
	items := make(map[string]domain.RulebookWithSelectedVersion, len(names))
	rulebooks := make(map[string]*domain.StoredRulebook, len(names))
	for i, name := range names {
		c, err := s.GetByNameAndCompany(ctx, name, companyID)
		if err != nil {
			continue
		}
		rulebooks[name] = c
		reqVer := 0
		if i < len(versions) {
			reqVer = versions[i]
		}
		if v, err := s.resolveVer(c, reqVer); err == nil && v != nil {
			items[fmt.Sprintf("%s@%d", name, reqVer)] = domain.RulebookWithSelectedVersion{Rulebook: *c, Version: *v}
		}
	}
	return items, rulebooks, nil
}

func (s *stubRulebookStore) ListForFlowGraph(context.Context, string, string, bool, int) ([]domain.RulebookWithSelectedVersion, error) {
	return nil, nil
}

func (s *stubRulebookStore) GetAllByCompany(_ context.Context, companyID string, _ domain.RulebookListOptions) (domain.RulebookListResult, error) {
	var out []*domain.StoredRulebook
	for _, c := range s.rulebooks {
		if c.CompanyID == companyID {
			cp := *c
			out = append(out, &cp)
		}
	}
	return domain.RulebookListResult{Rulebooks: out, TotalCount: len(out)}, nil
}

func (s *stubRulebookStore) GetVersionsPage(_ context.Context, id string, limit, offset int) ([]*domain.StoredRulebookVersion, int, error) {
	c := s.rulebooks[id]
	var all []*domain.StoredRulebookVersion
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

func (s *stubRulebookStore) GetRulebookReachByName(ctx context.Context, companyID, targetName string) (*domain.StoredRulebook, *domain.RulebookReach, error) {
	c, err := s.GetByNameAndCompany(ctx, targetName, companyID)
	if err != nil {
		return nil, nil, err
	}
	reach, err := s.GetImporters(ctx, companyID, targetName)
	return c, reach, err
}

func (s *stubRulebookStore) GetRulebookWithAllVersions(ctx context.Context, companyID string, id, name *string, includeReach bool) (*domain.StoredRulebook, []*domain.StoredRulebookVersion, *domain.RulebookReach, error) {
	var (
		c   *domain.StoredRulebook
		err error
	)
	if id != nil && strings.TrimSpace(*id) != "" {
		c, err = s.GetByID(ctx, strings.TrimSpace(*id))
	} else if name != nil && strings.TrimSpace(*name) != "" {
		c, err = s.GetByNameAndCompany(ctx, strings.TrimSpace(*name), companyID)
	} else {
		return nil, nil, nil, shderrors.ErrRulebookNotFound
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

func (s *stubRulebookStore) SetVersionStatus(_ context.Context, id string, ver int, status string, pubBy *string, pubAt *time.Time, setLive bool) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error) {
	c := s.rulebooks[id]
	v := s.versions[id][ver]
	if setLive && c.LiveVersion != nil && *c.LiveVersion > 0 && *c.LiveVersion != ver {
		if prev := s.versions[id][*c.LiveVersion]; prev != nil && (prev.Status == "" || prev.Status == domain.RulebookVersionStatusLive) {
			prev.Status = domain.RulebookVersionStatusReplaced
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

func (s *stubRulebookStore) ActiveImporters(_ context.Context, _, _ string, _ domain.ActiveImportersFilter) ([]domain.RulebookImporter, error) {
	return []domain.RulebookImporter{}, nil
}

func (s *stubRulebookStore) UpdateRulebookSharing(_ context.Context, companyID, rulebookID, sharing string, teamIDs []string, _ string) (*domain.StoredRulebook, []domain.RulebookImporter, error) {
	c, ok := s.rulebooks[rulebookID]
	if !ok || c.CompanyID != companyID || c.IsDeleted {
		return nil, nil, shderrors.ErrRulebookNotFound
	}
	c.Sharing = sharing
	if sharing == domain.RulebookSharingTeams {
		c.SharedTeamIDs = append([]string(nil), teamIDs...)
	} else {
		c.SharedTeamIDs = nil
	}
	cp := *c
	cp.SharedTeamIDs = append([]string(nil), c.SharedTeamIDs...)
	return &cp, []domain.RulebookImporter{}, nil
}

func (s *stubRulebookStore) SetRulebookDeprecation(_ context.Context, companyID, rulebookID, message string, date *string, actorID string) (*domain.StoredRulebook, error) {
	c, ok := s.rulebooks[rulebookID]
	if !ok || c.CompanyID != companyID || c.IsDeleted {
		return nil, shderrors.ErrRulebookNotFound
	}
	now := time.Now().UTC()
	c.DeprecatedAt = &now
	c.DeprecatedBy = &actorID
	c.DeprecationMessage = &message
	c.DeprecationDate = date
	cp := *c
	return &cp, nil
}

func (s *stubRulebookStore) ClearRulebookDeprecation(_ context.Context, companyID, rulebookID string) (*domain.StoredRulebook, error) {
	c, ok := s.rulebooks[rulebookID]
	if !ok || c.CompanyID != companyID || c.IsDeleted {
		return nil, shderrors.ErrRulebookNotFound
	}
	c.DeprecatedAt = nil
	c.DeprecatedBy = nil
	c.DeprecationMessage = nil
	c.DeprecationDate = nil
	cp := *c
	return &cp, nil
}

func (s *stubRulebookStore) GetImportStatusesBatch(_ context.Context, companyID string, rulebookIDs []string) (map[string]domain.RulebookImportStatuses, error) {
	out := make(map[string]domain.RulebookImportStatuses, len(rulebookIDs))
	for _, id := range rulebookIDs {
		ic, ok := s.rulebooks[id]
		if !ok || ic.CompanyID != companyID || ic.IsDeleted {
			continue
		}
		verNum := ic.LatestVersion
		if ic.LiveVersion != nil && *ic.LiveVersion > 0 {
			verNum = *ic.LiveVersion
		}
		v := s.versions[ic.ID][verNum]
		if v == nil {
			continue
		}
		var st domain.RulebookImportStatuses
		for _, imp := range v.Imports {
			var tc *domain.StoredRulebook
			for _, cand := range s.rulebooks {
				if cand.CompanyID == companyID && cand.Name == imp.TargetName && !cand.IsDeleted {
					tc = cand
					break
				}
			}
			if tc == nil {
				continue
			}
			if dep := tc.Deprecation(); dep != nil {
				st.Deprecated = append(st.Deprecated, domain.DeprecatedImportWarning{
					Name:        tc.Name,
					Version:     imp.PinnedVersion,
					Deprecation: *dep,
				})
			}
			if !tc.AllowsTeamImport(ic.TeamID) {
				st.Unshared = append(st.Unshared, domain.UnsharedImportWarning{
					Name:    tc.Name,
					Version: imp.PinnedVersion,
				})
			}
		}
		if len(st.Deprecated) > 0 || len(st.Unshared) > 0 {
			out[id] = st
		}
	}
	return out, nil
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
				Thread: &domain.Thread{ID: "t-1", RulebookName: "refunds", Status: domain.ThreadStatusCompleted},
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

func TestRulebookSharingEndpointAndGraphQLReads(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := newStubRulebookStore()
	reader := &stubBacktestReader{}
	svc := service.NewRulebookAPIService(store, nil, nil, reader, zap.NewNop())
	h := NewRulebookHandler(svc, zap.NewNop())

	loader, err := rbac.NewEmbeddedLoader()
	require.NoError(t, err)
	resolver := &gqlresolver.Resolver{}
	resolver.SetRulebooks(svc, loader)
	gqlSrv := handler.NewDefaultServer(generated.NewExecutableSchema(generated.Config{Resolvers: resolver}))

	newRouter := func(userID, teamID string, admin bool) *gin.Engine {
		r := gin.New()
		r.Use(func(c *gin.Context) {
			roles := []string{"member"}
			if admin {
				roles = []string{"admin"}
			}
			c.Set(sharedauth.CtxUserID, userID)
			c.Set(sharedauth.CtxCompanyID, "co-1")
			c.Set(sharedauth.CtxRoles, roles)
			c.Set(sharedauth.CtxTeamID, teamID)
			c.Set(sharedauth.CtxSeesAllTeams, admin)
			ctx := c.Request.Context()
			ctx = context.WithValue(ctx, sharedauth.CtxUserID, userID)
			ctx = context.WithValue(ctx, sharedauth.CtxCompanyID, "co-1")
			ctx = context.WithValue(ctx, sharedauth.CtxRoles, roles)
			ctx = context.WithValue(ctx, sharedauth.CtxTeamID, teamID)
			ctx = context.WithValue(ctx, sharedauth.CtxSeesAllTeams, admin)
			c.Request = c.Request.WithContext(ctx)
			c.Next()
		})
		r.POST("/v1/rulebooks/sync", h.SyncRulebook)
		r.PUT("/v1/rulebooks/:name/sharing", h.UpdateSharing)
		r.PUT("/v1/rulebooks/:name/deprecation", h.SetDeprecation)
		r.DELETE("/v1/rulebooks/:name/deprecation", h.ClearDeprecation)
		r.POST("/graphql", func(c *gin.Context) { gqlSrv.ServeHTTP(c.Writer, c.Request) })
		return r
	}

	doReq := func(r *gin.Engine, method, path string, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	teamARouter := newRouter("u-a", "team-a", false)
	teamBRouter := newRouter("u-b", "team-b", false)
	adminRouter := newRouter("u-admin", "team-a", true)

	compiled := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("shared_rb", [buildRule("ok", { on: "pay", check() {} })]);`

	w := doReq(teamARouter, "POST", "/v1/rulebooks/sync", map[string]any{"compiled": compiled, "publish": true})
	require.Equal(t, 200, w.Code, w.Body.String())

	// Team B cannot read private shared_rb via GraphQL.
	w = doReq(teamBRouter, "POST", "/graphql", map[string]any{"query": `{ rulebook(name: "shared_rb") { rulebook { name } } }`})
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), "belongs to another team")

	// Non-admin Team A cannot set engine sharing (403).
	w = doReq(teamARouter, "PUT", "/v1/rulebooks/shared_rb/sharing", map[string]any{"sharing": "engine"})
	require.Equal(t, 403, w.Code, w.Body.String())

	// Invalid sharing value returns 400.
	w = doReq(teamARouter, "PUT", "/v1/rulebooks/shared_rb/sharing", map[string]any{"sharing": "public"})
	require.Equal(t, 400, w.Code, w.Body.String())

	// Team A shares with team-b (200).
	w = doReq(teamARouter, "PUT", "/v1/rulebooks/shared_rb/sharing", map[string]any{"sharing": "teams", "teams": []string{"team-b"}})
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"sharing":"teams"`)
	require.Contains(t, w.Body.String(), `"team-b"`)

	// Team B can now read shared_rb and its versions via GraphQL!
	w = doReq(teamBRouter, "POST", "/graphql", map[string]any{"query": `{ rulebook(name: "shared_rb") { rulebook { name } version { version status } } }`})
	require.Equal(t, 200, w.Code)
	require.NotContains(t, w.Body.String(), `"errors"`)
	require.Contains(t, w.Body.String(), `"name":"shared_rb"`)

	w = doReq(teamBRouter, "POST", "/graphql", map[string]any{"query": `{ rulebookVersions(name: "shared_rb") { versions { version } } }`})
	require.Equal(t, 200, w.Code)
	require.NotContains(t, w.Body.String(), `"errors"`)

	// Team B cannot change sharing (403).
	w = doReq(teamBRouter, "PUT", "/v1/rulebooks/shared_rb/sharing", map[string]any{"sharing": "private"})
	require.Equal(t, 403, w.Code)

	// Admin CAN set engine sharing (200).
	w = doReq(adminRouter, "PUT", "/v1/rulebooks/shared_rb/sharing", map[string]any{"sharing": "engine"})
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"sharing":"engine"`)

	// Owner sees sharing in GraphQL; non-owner shared reader gets null sharing & empty sharedWith.
	w = doReq(teamARouter, "POST", "/graphql", map[string]any{"query": `{ rulebook(name: "shared_rb") { rulebook { sharing sharedWith { id } } } }`})
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `"sharing":"engine"`)

	w = doReq(teamBRouter, "POST", "/graphql", map[string]any{"query": `{ rulebook(name: "shared_rb") { rulebook { sharing sharedWith { id } } } }`})
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `"sharing":null`)
	require.Contains(t, w.Body.String(), `"sharedWith":[]`)

	// Owner deprecates shared_rb; Team B syncs an importer and sees deprecation + deprecatedImports in GraphQL.
	w = doReq(teamARouter, "PUT", "/v1/rulebooks/shared_rb/deprecation", map[string]any{
		"message": "Use shared_rb_v2",
		"date":    "2027-06-01",
	})
	require.Equal(t, 200, w.Code, w.Body.String())

	impCompiled := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("imp_b", [buildRule("ok", { on: "pay", check() {} })], { imports: ["shared_rb"] });`
	w = doReq(teamBRouter, "POST", "/v1/rulebooks/sync", map[string]any{"compiled": impCompiled, "publish": true})
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"Use shared_rb_v2"`)

	// Shared reader sees deprecation on shared_rb AND deprecatedImports on imp_b.
	w = doReq(teamBRouter, "POST", "/graphql", map[string]any{"query": `{ rulebook(name: "shared_rb") { rulebook { deprecation { message date deprecatedAt } } } }`})
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `"message":"Use shared_rb_v2"`)
	require.Contains(t, w.Body.String(), `"date":"2027-06-01"`)

	w = doReq(teamBRouter, "POST", "/graphql", map[string]any{"query": `{ rulebook(name: "imp_b") { rulebook { deprecatedImports { name deprecation { message date } } unsharedImports { name } } } }`})
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `"name":"shared_rb"`)
	require.Contains(t, w.Body.String(), `"unsharedImports":[]`)

	// Owner clears deprecation.
	w = doReq(teamARouter, "DELETE", "/v1/rulebooks/shared_rb/deprecation", nil)
	require.Equal(t, 200, w.Code, w.Body.String())
	w = doReq(teamBRouter, "POST", "/graphql", map[string]any{"query": `{ rulebook(name: "imp_b") { rulebook { deprecatedImports { name } } } }`})
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `"deprecatedImports":[]`)
}
