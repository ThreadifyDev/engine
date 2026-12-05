package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/management/domain"
	"threadify-go/shared/management/ports"
	"threadify-go/shared/teams"

	"github.com/gin-gonic/gin"
)

type stubServiceAccountService struct {
	ports.ServiceAccountService
	gotCtxTeamID string
	gotCreateCmd *domain.CreateServiceAccountCmd
	gotUpdateCmd *domain.UpdateServiceAccountCmd
	err          error
}

func (s *stubServiceAccountService) CreateServiceAccount(ctx context.Context, companyID, _ string, req *domain.CreateServiceAccountCmd) (*domain.ServiceAccount, error) {
	s.gotCtxTeamID, _ = ctx.Value(sharedauth.CtxTeamID).(string)
	s.gotCreateCmd = req
	if s.err != nil {
		return nil, s.err
	}
	return &domain.ServiceAccount{ID: "sa-1", CompanyID: companyID, TeamID: req.TeamID, Name: req.Name, IsActive: true}, nil
}

func (s *stubServiceAccountService) UpdateServiceAccount(ctx context.Context, id, companyID string, req *domain.UpdateServiceAccountCmd) (*domain.ServiceAccount, error) {
	s.gotCtxTeamID, _ = ctx.Value(sharedauth.CtxTeamID).(string)
	s.gotUpdateCmd = req
	if s.err != nil {
		return nil, s.err
	}
	return &domain.ServiceAccount{ID: id, CompanyID: companyID, TeamID: req.TeamID, Name: req.Name, IsActive: req.IsActive}, nil
}

type stubAPIKeyService struct {
	ports.APIKeyService
	gotCtxTeamID string
	gotCmd       *domain.CreateAPIKeyCmd
	err          error
}

func (s *stubAPIKeyService) CreateAPIKey(ctx context.Context, _, companyID string, req *domain.CreateAPIKeyCmd) (*domain.APIKeyCredentials, error) {
	s.gotCtxTeamID, _ = ctx.Value(sharedauth.CtxTeamID).(string)
	s.gotCmd = req
	if s.err != nil {
		return nil, s.err
	}
	return &domain.APIKeyCredentials{
		Key:       "sk_test",
		KeyPrefix: "sk_t",
		APIKey:    &domain.APIKey{ID: "k-1", CompanyID: companyID, Name: req.Name},
	}, nil
}

type stubEntityProfileTypeService struct {
	ports.EntityProfileTypeService
	gotCtxTeamID string
	gotCmd       *domain.ApplyEntityProfileTypeCmd
	err          error
}

func (s *stubEntityProfileTypeService) ApplyEntityProfileType(ctx context.Context, companyID, profileSlug string, req *domain.ApplyEntityProfileTypeCmd, dryRun bool) (*domain.ApplyEntityProfileTypeResult, error) {
	s.gotCtxTeamID, _ = ctx.Value(sharedauth.CtxTeamID).(string)
	s.gotCmd = req
	if s.err != nil {
		return nil, s.err
	}
	return &domain.ApplyEntityProfileTypeResult{
		Status: "created",
		DryRun: dryRun,
		Profile: &domain.EntityProfileType{
			ID:        "pt-1",
			CompanyID: companyID,
			TeamID:    req.TeamID,
			Name:      req.Name,
			Slug:      profileSlug,
			Type:      req.Type,
		},
	}, nil
}

func TestServiceAccountHandlerTeamContextAndErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)

	svc := &stubServiceAccountService{}
	h := NewServiceAccountHandler(svc, nil)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(sharedauth.CtxCompanyID, "co-1")
		c.Set(sharedauth.CtxUserID, "u-1")
		c.Set(sharedauth.CtxTeamID, "team-from-gin")
	})
	r.POST("/service-accounts", h.CreateServiceAccount)
	r.PUT("/service-accounts/:id", h.UpdateServiceAccount)

	// Create propagates Gin teamID into request ctx and passes body team_id.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/service-accounts", strings.NewReader(`{"name":"bot","role":"reader","team_id":"team-body"}`))
	r.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	if svc.gotCtxTeamID != "team-from-gin" || svc.gotCreateCmd.TeamID != "team-body" {
		t.Fatalf("unexpected create propagation: ctx=%q cmd=%+v", svc.gotCtxTeamID, svc.gotCreateCmd)
	}
	if !strings.Contains(w.Body.String(), `"team_id":"team-body"`) {
		t.Fatalf("expected team_id in response, got %s", w.Body.String())
	}

	// Update remains valid when team_id is omitted.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/service-accounts/sa-1", strings.NewReader(`{"name":"bot2","description":"d","is_active":true}`))
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 without team_id, got %d: %s", w.Code, w.Body.String())
	}
	if svc.gotUpdateCmd.TeamID != "" {
		t.Fatalf("expected empty team_id on update, got %q", svc.gotUpdateCmd.TeamID)
	}

	// Map teams.ErrTeamDeleted -> 400 and teams.ErrNotFound -> 404.
	for _, tc := range []struct {
		err  error
		code int
	}{
		{teams.ErrTeamDeleted, http.StatusBadRequest},
		{teams.ErrNotFound, http.StatusNotFound},
	} {
		svc.err = tc.err
		w = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/service-accounts", strings.NewReader(`{"name":"bot","role":"reader","team_id":"bad"}`))
		r.ServeHTTP(w, req)
		if w.Code != tc.code {
			t.Fatalf("err=%v: expected %d, got %d (%s)", tc.err, tc.code, w.Code, w.Body.String())
		}
	}
}

func TestAPIKeyAndProfileTypeHandlersTeamContextAndErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)

	apiSvc := &stubAPIKeyService{}
	apiH := NewAPIKeyHandler(apiSvc)
	ptSvc := &stubEntityProfileTypeService{}
	ptH := NewEntityProfileTypeHandler(ptSvc)

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(sharedauth.CtxCompanyID, "co-1")
		c.Set(sharedauth.CtxUserID, "u-1")
		c.Set(sharedauth.CtxTeamID, "team-from-gin")
	})
	r.POST("/api-keys", apiH.CreateAPIKey)
	r.PUT("/profile-types/:slug", ptH.ApplyEntityProfileType)

	// CreateAPIKey propagates Gin teamID and request team_id.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api-keys", strings.NewReader(`{"name":"k1","team_id":"team-k"}`)))
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	if apiSvc.gotCtxTeamID != "team-from-gin" || apiSvc.gotCmd.TeamID != "team-k" {
		t.Fatalf("unexpected api key propagation: ctx=%q cmd=%+v", apiSvc.gotCtxTeamID, apiSvc.gotCmd)
	}

	// APIKey maps teams.ErrTeamDeleted -> 400 and teams.ErrNotFound -> 404.
	apiSvc.err = teams.ErrTeamDeleted
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api-keys", strings.NewReader(`{"name":"k1","team_id":"deleted"}`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for deleted team, got %d", w.Code)
	}
	apiSvc.err = teams.ErrNotFound
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api-keys", strings.NewReader(`{"name":"k1","team_id":"missing"}`)))
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing team, got %d", w.Code)
	}

	// ApplyEntityProfileType propagates Gin teamID and request team_id.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/profile-types/customer", strings.NewReader(`{"name":"Customer","type":["customer_id"],"description":"d","metrics":[],"team_id":"team-pt"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if ptSvc.gotCtxTeamID != "team-from-gin" || ptSvc.gotCmd.TeamID != "team-pt" {
		t.Fatalf("unexpected profile type propagation: ctx=%q cmd=%+v", ptSvc.gotCtxTeamID, ptSvc.gotCmd)
	}
	if !strings.Contains(w.Body.String(), `"team_id":"team-pt"`) {
		t.Fatalf("expected team_id in profile type response, got %s", w.Body.String())
	}

	ptSvc.err = teams.ErrTeamDeleted
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/profile-types/customer", strings.NewReader(`{"name":"Customer","type":["customer_id"],"description":"d","metrics":[],"team_id":"deleted"}`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for deleted team on profile type, got %d", w.Code)
	}
}
