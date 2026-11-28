package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"
	shderrors "threadify-go/shared/errors"

	"github.com/threadify/engine/internal/domain"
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

func TestRulebookHandlerEndpoints(t *testing.T) {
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

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(sharedauth.CtxUserID, "user-1")
		c.Set(sharedauth.CtxCompanyID, "co-1")
		c.Next()
	})
	r.GET("/v1/rules/sdk", RulesSDKTypes)
	r.GET("/v1/rulebooks", h.ListRulebooks)
	r.GET("/v1/rulebooks/:name", h.GetRulebook)
	r.GET("/v1/rulebooks/:name/versions", h.ListVersions)
	r.GET("/v1/rulebooks/:name/reach", h.GetReach)
	r.POST("/v1/rulebooks/sync", h.SyncRulebook)
	r.POST("/v1/rulebooks/:name/versions/:version/status", h.TransitionStatus)
	r.POST("/v1/rulebooks/test", h.BacktestRulebook)
	r.POST("/v1/rulebooks/generate/paths", h.GeneratePaths)
	r.POST("/v1/rulebooks/generate/draft", h.GenerateDraft)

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

	// SDK types
	w := do("GET", "/v1/rules/sdk", nil)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), "RulebookOptions")

	// Sync draft
	w = do("POST", "/v1/rulebooks/sync", map[string]any{"source": "// ts\n" + compiled, "compiled": compiled})
	require.Equal(t, 200, w.Code, w.Body.String())

	// Get rulebook latest (draft) & verify ?status=live is 404 before publish
	w = do("GET", "/v1/rulebooks/refunds", nil)
	require.Equal(t, 200, w.Code)
	w = do("GET", "/v1/rulebooks/refunds?status=live", nil)
	require.Equal(t, 404, w.Code)

	// Publish v1 -> live
	w = do("POST", "/v1/rulebooks/refunds/versions/1/status", map[string]any{"status": "live"})
	require.Equal(t, 200, w.Code, w.Body.String())

	w = do("GET", "/v1/rulebooks/refunds?status=live", nil)
	require.Equal(t, 200, w.Code)

	// List & versions & reach
	require.Equal(t, 200, do("GET", "/v1/rulebooks", nil).Code)
	require.Equal(t, 200, do("GET", "/v1/rulebooks/refunds/versions", nil).Code)
	require.Equal(t, 200, do("GET", "/v1/rulebooks/refunds/reach", nil).Code)

	// Generating from threads needs enough finished threads to judge paths.
	w = do("POST", "/v1/rulebooks/generate/paths", map[string]any{"selectors": map[string]any{"contract": "refunds"}})
	require.Equal(t, 422, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "are needed to judge paths")
	w = do("POST", "/v1/rulebooks/generate/draft", map[string]any{"name": "Not A Name"})
	require.Equal(t, 400, w.Code, w.Body.String())

	// Backtest
	w = do("POST", "/v1/rulebooks/test", map[string]any{"compiled": compiled, "selectors": map[string]any{"limit": 10}})
	require.Equal(t, 200, w.Code, w.Body.String())
	var bt service.BacktestRulebookResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &bt))
	require.Equal(t, 1, bt.ThreadsEvaluated)
	require.Equal(t, 1, bt.WouldFail)
}
