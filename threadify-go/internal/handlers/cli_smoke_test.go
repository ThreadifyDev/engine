package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/service"
	sharedauth "threadify-go/shared/auth"
)

type fullMemWhStore struct {
	mu       sync.Mutex
	team     domain.FusedTeamInfo
	handlers map[string]domain.WebhookHandler
	versions map[string][]domain.WebhookHandlerVersion
}

func newFullMemWhStore(team domain.FusedTeamInfo) *fullMemWhStore {
	return &fullMemWhStore{
		team:     team,
		handlers: map[string]domain.WebhookHandler{},
		versions: map[string][]domain.WebhookHandlerVersion{},
	}
}

func (s *fullMemWhStore) ResolveTeam(_ context.Context, _, _ string) (*domain.FusedTeamInfo, error) {
	t := s.team
	return &t, nil
}
func (s *fullMemWhStore) ListByTeam(_ context.Context, _, _ string) ([]domain.WebhookHandler, error) {
	return s.ListByCompany(context.Background(), "")
}
func (s *fullMemWhStore) ListByCompany(_ context.Context, _ string) ([]domain.WebhookHandler, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.WebhookHandler, 0, len(s.handlers))
	for _, h := range s.handlers {
		out = append(out, h)
	}
	return out, nil
}
func (s *fullMemWhStore) GetByName(_ context.Context, _, name string) (*domain.WebhookHandler, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.handlers[name]
	if !ok {
		return nil, domain.ErrWebhookHandlerNotFound
	}
	return &h, nil
}
func (s *fullMemWhStore) SaveVersion(_ context.Context, p domain.SaveWebhookVersionParams) (*domain.WebhookHandler, *domain.WebhookHandlerVersion, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, exists := s.handlers[p.Name]
	if !exists {
		h = domain.WebhookHandler{
			ID:        "wh-" + p.Name,
			CompanyID: p.CompanyID,
			TeamID:    p.TeamID,
			TeamName:  s.team.Name,
			TeamSlug:  s.team.Slug,
			Name:      p.Name,
			Enabled:   true,
			CreatedBy: p.ActorID,
			CreatedAt: time.Now().UTC(),
		}
	}
	vs := s.versions[h.ID]
	if len(vs) > 0 && vs[len(vs)-1].ContentHash == p.ContentHash {
		last := vs[len(vs)-1]
		if p.Publish && last.Status != domain.WebhookVersionStatusLive {
			last.Status = domain.WebhookVersionStatusLive
			vs[len(vs)-1] = last
			v := last.Version
			h.LiveVersion = &v
			s.handlers[p.Name] = h
			s.versions[h.ID] = vs
		}
		return &h, &last, false, nil
	}
	nextVer := h.LatestVersion + 1
	status := domain.WebhookVersionStatusDraft
	if p.Publish {
		status = domain.WebhookVersionStatusLive
		for i := range vs {
			if vs[i].Status == domain.WebhookVersionStatusLive {
				vs[i].Status = domain.WebhookVersionStatusReplaced
			}
		}
		v := nextVer
		h.LiveVersion = &v
	}
	h.LatestVersion = nextVer
	h.Description = p.Description
	h.Events = append([]string(nil), p.Events...)
	h.DeclaredSteps = append([]string(nil), p.DeclaredSteps...)
	h.UpdatedAt = time.Now().UTC()
	v := domain.WebhookHandlerVersion{
		ID:            fmt.Sprintf("%s-v%d", h.ID, nextVer),
		HandlerID:     h.ID,
		HandlerName:   h.Name,
		Version:       nextVer,
		Status:        status,
		Events:        append([]string(nil), p.Events...),
		DeclaredSteps: append([]string(nil), p.DeclaredSteps...),
		SourceTS:      p.SourceTS,
		CompiledJS:    p.CompiledJS,
		ContentHash:   p.ContentHash,
		Origin:        p.Origin,
		CreatedBy:     p.ActorID,
		CreatedAt:     time.Now().UTC(),
	}
	s.handlers[p.Name] = h
	s.versions[h.ID] = append(vs, v)
	return &h, &v, true, nil
}
func (s *fullMemWhStore) GetVersion(_ context.Context, _, name string, version int, wantLive bool) (*domain.WebhookHandler, *domain.WebhookHandlerVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.handlers[name]
	if !ok {
		return nil, nil, domain.ErrWebhookHandlerNotFound
	}
	vs := s.versions[h.ID]
	if len(vs) == 0 {
		return nil, nil, domain.ErrWebhookVersionNotFound
	}
	if version > 0 {
		for _, v := range vs {
			if v.Version == version {
				return &h, &v, nil
			}
		}
		return nil, nil, domain.ErrWebhookVersionNotFound
	}
	if wantLive && h.LiveVersion != nil {
		for _, v := range vs {
			if v.Version == *h.LiveVersion {
				return &h, &v, nil
			}
		}
	}
	last := vs[len(vs)-1]
	return &h, &last, nil
}
func (s *fullMemWhStore) ListVersions(_ context.Context, _, name string) (*domain.WebhookHandler, []domain.WebhookHandlerVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.handlers[name]
	if !ok {
		return nil, nil, domain.ErrWebhookHandlerNotFound
	}
	return &h, append([]domain.WebhookHandlerVersion(nil), s.versions[h.ID]...), nil
}
func (s *fullMemWhStore) TransitionVersionStatus(_ context.Context, _, name string, version int, status, _ string) (*domain.WebhookHandler, *domain.WebhookHandlerVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.handlers[name]
	if !ok {
		return nil, nil, domain.ErrWebhookHandlerNotFound
	}
	vs := s.versions[h.ID]
	for i := range vs {
		if vs[i].Version == version {
			if status == domain.WebhookVersionStatusLive {
				for j := range vs {
					if vs[j].Status == domain.WebhookVersionStatusLive {
						vs[j].Status = domain.WebhookVersionStatusReplaced
					}
				}
				v := version
				h.LiveVersion = &v
			}
			vs[i].Status = status
			s.handlers[name] = h
			s.versions[h.ID] = vs
			return &h, &vs[i], nil
		}
	}
	return nil, nil, domain.ErrWebhookVersionNotFound
}
func (s *fullMemWhStore) SetEnabled(_ context.Context, _, _, name string, enabled bool, _ string) (*domain.WebhookHandler, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.handlers[name]
	if !ok {
		return nil, domain.ErrWebhookHandlerNotFound
	}
	h.Enabled = enabled
	s.handlers[name] = h
	return &h, nil
}
func (s *fullMemWhStore) ListActiveLiveByTeam(_ context.Context, _, _ string) ([]domain.LiveWebhookRecord, error) {
	return nil, nil
}
func (s *fullMemWhStore) ListAllActiveLive(_ context.Context) ([]domain.LiveWebhookRecord, error) {
	return nil, nil
}

func TestCompiledCLIEndToEnd(t *testing.T) {
	cliBin := os.Getenv("THREADIFY_CLI_BIN")
	if cliBin == "" {
		t.Skip("set THREADIFY_CLI_BIN to run live compiled CLI smoke test")
	}

	gin.SetMode(gin.TestMode)
	team := domain.FusedTeamInfo{ID: "team-1", CompanyID: "comp-1", Name: "Default", Slug: "default", IsDefault: true}
	whStore := newFullMemWhStore(team)
	whSvc := service.NewWebhookService(whStore, nil)
	whSvc.SetThreadLookup(&testThreadLookup{
		threads: map[string][3]string{
			"order_id=ord_live_42": {"th_live_42", "order_flow", "Order #42"},
		},
	})

	openapi := json.RawMessage(`{
		"openapi": "3.1.0",
		"components": {
			"schemas": {
				"ChargeDisputed": {
					"type": "object",
					"required": ["id", "amount"],
					"properties": {
						"id": {"type": "string"},
						"amount": {"type": "integer"},
						"metadata": {"type": "object", "properties": {"order_id": {"type": "string"}}}
					}
				}
			}
		},
		"webhooks": {
			"stripe.charge.disputed": {
				"post": {
					"summary": "Charge disputed",
					"x-fused-service": "stripe",
					"x-fused-event": "charge.disputed",
					"requestBody": {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/ChargeDisputed"}}}}
				}
			},
			"stripe.charge.succeeded": {
				"post": {
					"summary": "Charge succeeded",
					"x-fused-service": "stripe",
					"x-fused-event": "charge.succeeded",
					"requestBody": {"content": {"application/json": {"schema": {"type": "object", "properties": {"id": {"type": "string"}, "currency": {"type": "string"}}}}}}
				}
			}
		}
	}`)
	fusedSvc := service.NewFusedService(&testFusedStore{
		team: team,
		conn: &domain.FusedConnection{
			ID: "fc-1", CompanyID: "comp-1", TeamID: "team-1",
			EngineURL: "https://eng.usefused.com", AppName: "billing-app",
			ActiveVersionID:    "00000000-0000-0000-0000-000000000001",
			ActiveVersionLabel: "2.0.0",
			CachedOpenAPIJSON:  openapi,
			CachedWebhooksJSON: json.RawMessage(`{"services":[{"service":"stripe","selectAll":true}],"webhooks":[]}`),
		},
	}, service.NewFusedCipher([]byte("test-32-byte-master-key-material")), nil, "http://127.0.0.1:8080", nil)

	whSvc.RegisterEventProvider(fusedSvc)
	wbh := NewWebhookHandler(whSvc, nil)
	r := gin.New()
	r.GET("/webhooks/sdk", wbh.WebhooksSDK)
	auth := func(c *gin.Context) {
		c.Set(sharedauth.CtxCompanyID, "comp-1")
		c.Set(sharedauth.CtxUserID, "user-1")
		c.Next()
	}
	v1 := r.Group("/v1/webhooks", auth)
	v1.GET("", wbh.ListWebhooks)
	v1.GET("/types", wbh.GetWebhookTypes)
	v1.POST("/sync", wbh.SyncWebhook)
	v1.POST("/test", wbh.TestWebhook)
	v1.GET("/:name", wbh.GetWebhook)
	v1.GET("/:name/versions", wbh.ListVersions)
	v1.POST("/:name/versions/:version/status", wbh.TransitionStatus)
	v1.PATCH("/:name", wbh.SetEnabled)

	srv := httptest.NewServer(r)
	defer srv.Close()

	workDir := t.TempDir()
	runCLI := func(expectFail bool, args ...string) string {
		t.Helper()
		fullArgs := append(args, "--api-url", srv.URL, "--key", "tlk_e2e")
		cmd := exec.Command(cliBin, fullArgs...)
		cmd.Dir = workDir
		cmd.Env = append(os.Environ(), "THREADIFY_CLI_CONFIG="+filepath.Join(workDir, "cli.yaml"))
		out, err := cmd.CombinedOutput()
		if expectFail {
			require.Error(t, err, "expected failure for %v, got output:\n%s", args, string(out))
		} else {
			require.NoError(t, err, "CLI %v failed:\n%s", args, string(out))
		}
		t.Logf("$ threadify %s\n%s", strings.Join(args, " "), strings.TrimSpace(string(out)))
		return string(out)
	}

	// 1. init
	initOut := runCLI(false, "webhook", "init", "stripe-charges")
	require.Contains(t, initOut, "stripe-charges.webhook.ts")
	dts, err := os.ReadFile(filepath.Join(workDir, ".threadify", "types", "webhook-events.d.ts"))
	require.NoError(t, err)
	require.Contains(t, string(dts), "interface WebhookEvents {")
	require.Contains(t, string(dts), "amount: number;")
	require.Contains(t, string(dts), "currency?: string;")

	whFile := filepath.Join("threadify", "webhooks", "stripe-charges.webhook.ts")

	// 2. test (unmatched -> start_new)
	testNew := runCLI(false, "webhook", "test", whFile,
		"--event", "stripe.charge.disputed",
		"--payload", `{"data":{"object":{"id":"ch_1","amount":1200,"metadata":{"order_id":"ord_unknown"}}}}`,
	)
	require.Contains(t, testNew, `step "charge_disputed" [failed]`)
	require.Contains(t, testNew, `would start a new general thread`)

	// 3. test (matched active thread -> join_existing)
	testJoin := runCLI(false, "webhook", "test", whFile,
		"--event", "stripe.charge.disputed",
		"--payload", `{"data":{"object":{"id":"ch_2","amount":4200,"metadata":{"order_id":"ord_live_42"}}}}`,
	)
	require.Contains(t, testJoin, `would join existing thread th_live_42 (rulebook: order_flow, label: Order #42)`)

	// 4. test (unsubscribed event -> rejected)
	testBad := runCLI(true, "webhook", "test", whFile,
		"--event", "stripe.customer.deleted",
		"--payload", `{}`,
	)
	require.Contains(t, testBad, `unsubscribed_event`)

	// 5. sync (draft v1) -> publish v1 -> list
	syncDraft := runCLI(false, "webhook", "sync", whFile)
	require.Contains(t, syncDraft, `Synced webhook "stripe-charges" v1 [draft]`)

	pubOut := runCLI(false, "webhook", "publish", "stripe-charges", "--version", "1")
	require.Contains(t, pubOut, `Published webhook "stripe-charges" v1 live.`)

	listOut := runCLI(false, "webhook", "list")
	require.Contains(t, listOut, "stripe-charges")
	require.Contains(t, listOut, "live")
	require.Contains(t, listOut, "stripe.charge.disputed, stripe.charge.succeeded")

	// 6. diff (clean match) -> edit locally -> diff (shows delta) -> sync --publish (v2)
	diffClean := runCLI(false, "webhook", "diff", whFile)
	require.Contains(t, diffClean, "matches remote v1")

	orig, err := os.ReadFile(filepath.Join(workDir, whFile))
	require.NoError(t, err)
	edited := strings.Replace(string(orig), "charge_disputed", "charge_dispute_opened", 1)
	require.NoError(t, os.WriteFile(filepath.Join(workDir, whFile), []byte(edited), 0644))

	diffDirty := runCLI(false, "webhook", "diff", whFile)
	require.Contains(t, diffDirty, "charge_dispute_opened")

	syncV2 := runCLI(false, "webhook", "sync", whFile, "--publish")
	require.Contains(t, syncV2, `Synced webhook "stripe-charges" v2 [live]`)

	// 7. pull into clean dir
	pullDir := filepath.Join(workDir, "pulled")
	pullOut := runCLI(false, "webhook", "pull", "stripe-charges", "--dir", pullDir)
	require.Contains(t, pullOut, "stripe-charges")
	pulledBytes, err := os.ReadFile(filepath.Join(pullDir, "stripe-charges.webhook.ts"))
	require.NoError(t, err)
	require.Contains(t, string(pulledBytes), "charge_dispute_opened")
}
