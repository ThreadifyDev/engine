package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/teams"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/fusedpb"
)

type memFusedStore struct {
	mu          sync.Mutex
	teamsByID   map[string]domain.FusedTeamInfo
	conns       map[string]domain.FusedConnection
	oauth       map[string]domain.FusedOAuthSession
	mappings    map[string][]domain.FusedEventMapping
	deliveries  map[string]domain.FusedWebhookDelivery
	threadTeams map[string]string
	refThreads  map[string]string // key: companyID:teamID:rulebookName:refKey:refValue -> threadID
}

func newMemFusedStore() *memFusedStore {
	defTeam := domain.FusedTeamInfo{
		CompanyID: "comp-1",
		ID:        "team-default",
		Name:      "Default",
		Slug:      "default",
		IsDefault: true,
	}
	payTeam := domain.FusedTeamInfo{
		CompanyID: "comp-1",
		ID:        "team-payments",
		Name:      "Payments",
		Slug:      "payments",
		IsDefault: false,
	}
	return &memFusedStore{
		teamsByID: map[string]domain.FusedTeamInfo{
			defTeam.ID: defTeam,
			payTeam.ID: payTeam,
		},
		conns:       map[string]domain.FusedConnection{},
		oauth:       map[string]domain.FusedOAuthSession{},
		mappings:    map[string][]domain.FusedEventMapping{},
		deliveries:  map[string]domain.FusedWebhookDelivery{},
		threadTeams: map[string]string{},
		refThreads:  map[string]string{},
	}
}

func (s *memFusedStore) ResolveTeam(_ context.Context, companyID, teamRef string) (*domain.FusedTeamInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.teamsByID {
		if t.CompanyID != companyID {
			continue
		}
		if teamRef == "" && t.IsDefault {
			cp := t
			return &cp, nil
		}
		if t.ID == teamRef || strings.EqualFold(t.Slug, teamRef) {
			cp := t
			return &cp, nil
		}
	}
	return nil, teams.ErrNotFound
}

func (s *memFusedStore) ResolveTeamBySlugPublic(_ context.Context, slug string) (*domain.FusedTeamInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.teamsByID {
		if slug == "" && t.IsDefault {
			cp := t
			return &cp, nil
		}
		if strings.EqualFold(t.Slug, slug) || t.ID == slug {
			cp := t
			return &cp, nil
		}
	}
	return nil, teams.ErrNotFound
}

func (s *memFusedStore) ResolveDefaultTeamPublic(_ context.Context) (*domain.FusedTeamInfo, error) {
	return s.ResolveTeamBySlugPublic(context.Background(), "")
}

func (s *memFusedStore) GetConnection(_ context.Context, companyID, teamID string) (*domain.FusedConnection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.conns[companyID+":"+teamID]
	if !ok {
		return nil, domain.ErrFusedConnectionNotFound
	}
	cp := c
	return &cp, nil
}

func (s *memFusedStore) ListConnectionsByCompany(_ context.Context, companyID string) ([]*domain.FusedConnection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*domain.FusedConnection
	for _, c := range s.conns {
		if c.CompanyID == companyID {
			cp := c
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (s *memFusedStore) ListActiveGRPCWebhookConnections(_ context.Context) ([]*domain.FusedConnection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*domain.FusedConnection
	for _, c := range s.conns {
		if c.WebhooksEnabled && c.GRPCURL != "" && c.ActiveVersionID != "" && c.ExecutionTokenCiphertext != "" {
			cp := c
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (s *memFusedStore) UpsertConnection(ctx context.Context, conn *domain.FusedConnection) (*domain.FusedConnection, error) {
	return s.upsertConnection(ctx, conn, false)
}

func (s *memFusedStore) UpsertOAuthConnection(ctx context.Context, conn *domain.FusedConnection) (*domain.FusedConnection, error) {
	return s.upsertConnection(ctx, conn, true)
}

func (s *memFusedStore) upsertConnection(_ context.Context, conn *domain.FusedConnection, preserveSecret bool) (*domain.FusedConnection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *conn
	if existing := s.conns[cp.CompanyID+":"+cp.TeamID]; preserveSecret && existing.WebhookSecretCiphertext != "" {
		cp.WebhookSecretCiphertext = existing.WebhookSecretCiphertext
	}
	if t, ok := s.teamsByID[cp.TeamID]; ok {
		cp.TeamName = t.Name
		cp.TeamSlug = t.Slug
	}
	cp.UpdatedAt = time.Now().UTC()
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = cp.UpdatedAt
	}
	s.conns[cp.CompanyID+":"+cp.TeamID] = cp
	return &cp, nil
}

func (s *memFusedStore) UpdateHealthStatus(_ context.Context, companyID, teamID, status, errMsg string, checkedAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := companyID + ":" + teamID
	if c, ok := s.conns[key]; ok {
		c.LastHealthStatus = status
		c.LastHealthError = errMsg
		t := checkedAt
		c.LastHealthCheckedAt = &t
		s.conns[key] = c
	}
	return nil
}

func (s *memFusedStore) DeleteConnection(_ context.Context, companyID, teamID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := companyID + ":" + teamID
	if _, ok := s.conns[key]; !ok {
		return domain.ErrFusedConnectionNotFound
	}
	delete(s.conns, key)
	return nil
}

func (s *memFusedStore) CreateOAuthSession(_ context.Context, sess *domain.FusedOAuthSession) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.oauth[sess.State] = *sess
	return nil
}

func (s *memFusedStore) ConsumeOAuthSession(_ context.Context, state string, now time.Time) (*domain.FusedOAuthSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.oauth[state]
	if !ok || !sess.ExpiresAt.After(now) {
		return nil, domain.ErrFusedOAuthSessionNotFound
	}
	delete(s.oauth, state)
	return &sess, nil
}

func (s *memFusedStore) ListEventMappings(_ context.Context, companyID, teamID string) ([]domain.FusedEventMapping, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]domain.FusedEventMapping{}, s.mappings[companyID+":"+teamID]...), nil
}

func (s *memFusedStore) ListAllEventMappingsByCompany(_ context.Context, companyID string) ([]domain.FusedEventMapping, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.FusedEventMapping
	for k, list := range s.mappings {
		if strings.HasPrefix(k, companyID+":") {
			out = append(out, list...)
		}
	}
	return out, nil
}

func (s *memFusedStore) MatchEventMappings(_ context.Context, companyID, teamID, serviceSlug, eventName string) ([]domain.FusedEventMapping, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.FusedEventMapping
	for _, m := range s.mappings[companyID+":"+teamID] {
		if !m.Enabled {
			continue
		}
		if (m.ServiceSlug == "*" || strings.EqualFold(m.ServiceSlug, serviceSlug)) &&
			(m.EventName == "*" || strings.EqualFold(m.EventName, eventName)) {
			out = append(out, m)
		}
	}
	return out, nil
}

func (s *memFusedStore) SyncEventMappings(_ context.Context, companyID, teamID, actorID string, items []domain.FusedEventMapping, replaceAll bool) ([]domain.FusedEventMapping, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := companyID + ":" + teamID
	now := time.Now().UTC()
	out := make([]domain.FusedEventMapping, 0, len(items))
	for _, m := range items {
		if m.ID == "" {
			m.ID = "map-" + m.Name
		}
		m.CompanyID = companyID
		m.TeamID = teamID
		m.UpdatedBy = actorID
		m.UpdatedAt = now
		out = append(out, m)
	}
	if replaceAll {
		s.mappings[key] = out
	} else {
		existing := s.mappings[key]
		byID := map[string]domain.FusedEventMapping{}
		var order []string
		for _, e := range existing {
			byID[e.ID] = e
			order = append(order, e.ID)
		}
		for _, m := range out {
			matchedID := ""
			if _, ok := byID[m.ID]; ok {
				matchedID = m.ID
			} else {
				for _, eid := range order {
					if byID[eid].Name == m.Name {
						matchedID = eid
						m.ID = eid
						break
					}
				}
			}
			if matchedID == "" {
				order = append(order, m.ID)
			}
			byID[m.ID] = m
		}
		merged := make([]domain.FusedEventMapping, 0, len(order))
		for _, id := range order {
			merged = append(merged, byID[id])
		}
		s.mappings[key] = merged
	}
	return append([]domain.FusedEventMapping{}, s.mappings[key]...), nil
}

func (s *memFusedStore) DeleteEventMapping(_ context.Context, companyID, teamID, mappingID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := companyID + ":" + teamID
	list := s.mappings[key]
	filtered := make([]domain.FusedEventMapping, 0, len(list))
	found := false
	for _, m := range list {
		if m.ID == mappingID || m.Name == mappingID {
			found = true
			continue
		}
		filtered = append(filtered, m)
	}
	if !found {
		return domain.ErrFusedMappingNotFound
	}
	s.mappings[key] = filtered
	return nil
}

func (s *memFusedStore) ClaimWebhookDelivery(_ context.Context, d *domain.FusedWebhookDelivery) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := d.CompanyID + ":" + d.TeamID + ":" + d.DeliveryID
	if _, exists := s.deliveries[key]; exists {
		return false, nil
	}
	s.deliveries[key] = *d
	return true, nil
}

func (s *memFusedStore) FinalizeWebhookDelivery(_ context.Context, companyID, teamID, deliveryID string, matched int, threadIDs []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := companyID + ":" + teamID + ":" + deliveryID
	if d, ok := s.deliveries[key]; ok {
		d.MatchedMappings = matched
		d.ThreadIDs = threadIDs
		s.deliveries[key] = d
	}
	return nil
}

func (s *memFusedStore) ReleaseWebhookDelivery(_ context.Context, companyID, teamID, deliveryID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.deliveries, companyID+":"+teamID+":"+deliveryID)
	return nil
}

func (s *memFusedStore) FindActiveThreadByRef(_ context.Context, companyID, teamID, rulebookName, refKey, refValue string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id := s.refThreads[fmt.Sprintf("%s:%s:%s:%s:%s", companyID, teamID, rulebookName, refKey, refValue)]; id != "" {
		return id, nil
	}
	return s.refThreads[fmt.Sprintf("%s:%s::%s:%s", companyID, teamID, refKey, refValue)], nil
}

func (s *memFusedStore) EnsureThreadTeam(_ context.Context, threadID, teamID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.threadTeams[threadID] = teamID
	return nil
}

type memThreadWriter struct {
	mu      sync.Mutex
	threads map[string]*domain.Thread
	events  []domain.RecordEventCmd
}

func newMemThreadWriter() *memThreadWriter {
	return &memThreadWriter{threads: map[string]*domain.Thread{}}
}

func (w *memThreadWriter) LookupThreadForIngestion(_ context.Context, threadID, _, _ string) (*domain.Thread, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	th, ok := w.threads[threadID]
	if !ok {
		return nil, shderrors.ErrThreadNotFound
	}
	return th, nil
}

func (w *memThreadWriter) StartThreadForIngestion(_ context.Context, req *domain.StartThreadCmd, ownerID, companyID string) *domain.StartThreadResponse {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.threads[req.ThreadID] = &domain.Thread{
		ID:           req.ThreadID,
		Label:        req.Label,
		RulebookName: req.RulebookName,
		OwnerID:      ownerID,
		CompanyID:    companyID,
		Refs:         req.Refs,
		Status:       "active",
	}
	return &domain.StartThreadResponse{Status: StepStatusSuccess, ThreadID: req.ThreadID}
}

func (w *memThreadWriter) RecordEventForIngestion(_ context.Context, req *domain.RecordEventCmd, _, _ string) *domain.RecordEventResponse {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.events = append(w.events, *req)
	return &domain.RecordEventResponse{Status: StepStatusSuccess, StepID: "step-" + req.StepName}
}

func TestFusedOAuthSecretProvisioning(t *testing.T) {
	ctx := t.Context()
	store := newMemFusedStore()
	cipher := NewFusedCipher([]byte("test master key"))
	svc := NewFusedService(store, cipher, nil, "", nil)
	conn := domain.FusedConnection{CompanyID: "comp-1", TeamID: "team-default"}
	_, err := store.UpsertConnection(ctx, &conn)
	require.NoError(t, err)

	// Both exchanges read the same connection before either could save a secret.
	stale := conn
	first, secret, err := svc.saveOAuthConnection(ctx, &conn)
	require.NoError(t, err)
	require.NotEmpty(t, secret)
	second, duplicate, err := svc.saveOAuthConnection(ctx, &stale)
	require.NoError(t, err)
	require.Empty(t, duplicate)
	require.Equal(t, first.WebhookSecretCiphertext, second.WebhookSecretCiphertext)
	plain, err := cipher.Decrypt(second.WebhookSecretCiphertext)
	require.NoError(t, err)
	require.Equal(t, secret, plain)

	// A failed encryption must not save a connection or expose the candidate.
	svc.cipher = &FusedCipher{}
	broken := domain.FusedConnection{CompanyID: "comp-1", TeamID: "other"}
	_, candidate, err := svc.saveOAuthConnection(ctx, &broken)
	require.Error(t, err)
	require.Empty(t, candidate)
	_, err = store.GetConnection(ctx, "comp-1", "other")
	require.ErrorIs(t, err, domain.ErrFusedConnectionNotFound)
}

func TestFusedOAuthConnectSelectSwitchAndNoPlaintextLeak(t *testing.T) {
	var mintedCount atomic.Int32
	v1ID := "11111111-1111-1111-1111-111111111111"
	v2ID := "22222222-2222-2222-2222-222222222222"
	famID := "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"

	mockFused := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/oauth/register":
			var regReq struct {
				Name        string   `json:"name"`
				RedirectURI string   `json:"redirect_uri"`
				Scopes      []string `json:"scopes"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&regReq))
			require.Equal(t, "Threadify", regReq.Name)
			require.Equal(t, "http://127.0.0.1:8080/u/connectors/providers/fused", regReq.RedirectURI)
			require.Contains(t, regReq.Scopes, "app.sdk.read")
			require.Contains(t, regReq.Scopes, "app.sdk.tokens.manage")
			require.Contains(t, regReq.Scopes, "app.api.read")
			require.Contains(t, regReq.Scopes, "app.unified_app.read")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"client_id":            "foc_dynamic_client_1",
				"client_secret":        "fos_dynamic_secret_1",
				"client_id_expires_at": time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
			})
		case r.Method == http.MethodPost && r.URL.Path == "/oauth/token":
			_ = r.ParseForm()
			require.NotEmpty(t, r.FormValue("code_verifier"))
			user, pass, ok := r.BasicAuth()
			require.True(t, ok)
			require.Equal(t, "foc_dynamic_client_1", user)
			require.Equal(t, "fos_dynamic_secret_1", pass)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "foa_mgmt_secret_token",
				"refresh_token": "for_mgmt_refresh_token",
				"token_type":    "Bearer",
				"expires_in":    3600,
				"scope":         "app.sdk.read app.sdk.tokens.manage",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/engine/graphql":
			require.Equal(t, "Bearer foa_mgmt_secret_token", r.Header.Get("Authorization"))
			var gqlReq struct {
				Query string `json:"query"`
			}
			_ = json.NewDecoder(r.Body).Decode(&gqlReq)
			if strings.Contains(gqlReq.Query, "appFamilies") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"appFamilies": map[string]any{
							"items": []map[string]any{{
								"app_family_id":     famID,
								"name":              "billing-sdk",
								"kind":              "sdk",
								"version_count":     2,
								"latest_version":    "1.2.0",
								"latest_version_id": v2ID,
								"latest_status":     "active",
							}},
							"total": 1,
						},
					},
				})
			} else if strings.Contains(gqlReq.Query, "InspectFusedAppWebhooks") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"app": map[string]any{
							"selections": []map[string]any{{
								"service_id":         "svc-uuid-stripe",
								"webhook_names":      []string{"charge.refunded", "charge.disputed"},
								"webhook_select_all": false,
							}},
						},
						"appServices": []map[string]any{{
							"service_id":    "svc-uuid-stripe",
							"service_slug":  "stripe",
							"service_name":  "Stripe",
							"webhook_count": 2,
						}},
					},
				})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"appVersions": []map[string]any{
							{"app_family_id": famID, "app_id": v2ID, "name": "billing-sdk", "version": "1.2.0", "kind": "sdk", "status": "active", "created_at": "2026-12-06T00:00:00Z"},
							{"app_family_id": famID, "app_id": v1ID, "name": "billing-sdk", "version": "1.1.0", "kind": "sdk", "status": "active", "created_at": "2026-12-05T00:00:00Z"},
						},
					},
				})
			}
		case r.Method == http.MethodPost && r.URL.Path == "/workspace/app-tokens":
			mintedCount.Add(1)
			require.Equal(t, famID, r.URL.Query().Get("app_family_id"))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":            "tok-1",
				"app_family_id": famID,
				"name":          "threadify-default",
				"token":         "fsk_super_secret_runtime_token_9999",
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/openapi"):
			ver := "1.1.0"
			ops := map[string]any{"stripe_refund": "#/components/schemas/StripeRefundRequest"}
			if strings.Contains(r.URL.Path, v2ID) {
				ver = "1.2.0"
				ops["slack_notify"] = "#/components/schemas/SlackNotifyRequest"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"openapi":             "3.1.0",
				"x-fused-app-name":    "billing-sdk",
				"x-fused-app-version": ver,
				"paths": map[string]any{
					"/v1/apps/{app_id}/executions": map[string]any{
						"post": map[string]any{
							"requestBody": map[string]any{
								"content": map[string]any{
									"application/json": map[string]any{
										"schema": map[string]any{
											"discriminator": map[string]any{"mapping": ops},
										},
									},
								},
							},
						},
					},
				},
				"components": map[string]any{
					"schemas": map[string]any{
						"StripeRefundRequest": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"input": map[string]any{
									"type":     "object",
									"required": []any{"amount"},
									"properties": map[string]any{
										"_headers": map[string]any{"type": "object"},
										"amount":   map[string]any{"type": "integer"},
										"reason":   map[string]any{"type": "string"},
									},
								},
							},
						},
						"StripeRefundResponse": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"results": map[string]any{
									"type": "array",
									"items": map[string]any{
										"type":       "object",
										"required":   []any{"refundId"},
										"properties": map[string]any{"refundId": map[string]any{"type": "string"}},
									},
								},
							},
						},
						"SlackNotifyRequest": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"input": map[string]any{
									"type":       "object",
									"properties": map[string]any{"channel": map[string]any{"type": "string"}},
								},
							},
						},
					},
				},
			})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/apps/"):
			require.Equal(t, "Bearer fsk_super_secret_runtime_token_9999", r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{"code": "operation_not_found", "message": "not found"},
			})
		}
	}))
	defer mockFused.Close()

	store := newMemFusedStore()
	cipher := NewFusedCipher([]byte("test-32-byte-master-key-material"))
	svc := NewFusedService(store, cipher, NewFusedClient(mockFused.Client()), "http://127.0.0.1:8080", nil)
	ctx := context.Background()

	// 1. Start OAuth with NO ClientID -> automatically registers a dynamic OAuth client via POST /oauth/register
	code, startAny := svc.StartOAuth(ctx, "comp-1", "user-1", FusedStartOAuthRequest{
		EngineURL: mockFused.URL,
	}, "http://127.0.0.1:8080")
	require.Equal(t, http.StatusOK, code)
	startResp := startAny.(FusedStartOAuthResponse)
	require.Contains(t, startResp.AuthorizeURL, "/oauth/authorize?")
	require.Contains(t, startResp.AuthorizeURL, "client_id=foc_dynamic_client_1")
	require.Contains(t, startResp.AuthorizeURL, "code_challenge_method=S256")

	// 2. Exchange OAuth code
	code, exAny := svc.ExchangeOAuth(ctx, "comp-1", "user-1", FusedExchangeOAuthRequest{
		Code:  "auth_code_123",
		State: startResp.State,
	}, "http://127.0.0.1:8080")
	require.Equal(t, http.StatusOK, code)
	exResp := exAny.(FusedExchangeOAuthResponse)
	require.Len(t, exResp.Apps, 1)
	require.Equal(t, "billing-sdk", exResp.Apps[0].Name)
	require.True(t, exResp.Status.HasWebhookSecret)
	require.NotEmpty(t, exResp.Status.GeneratedWebhookSecret)

	// 3. Select v1.1.0 -> auto-mints token ONCE
	code, selAny := svc.SelectOAuthApp(ctx, "comp-1", "user-1", FusedSelectAppRequest{
		AppFamilyID:        famID,
		AppName:            "billing-sdk",
		ActiveVersionID:    v1ID,
		ActiveVersionLabel: "1.1.0",
	}, "http://127.0.0.1:8080")
	require.Equal(t, http.StatusOK, code)
	selStatus := selAny.(FusedConnectionStatusDTO)
	require.Equal(t, int32(1), mintedCount.Load())
	require.True(t, selStatus.HasExecutionToken)
	require.Equal(t, 1, selStatus.OperationCount)
	require.Equal(t, []string{"amount", "reason"}, selStatus.Operations[0].InputFields, "_headers must be stripped from operation input fields")
	require.Equal(t, 2, selStatus.WebhookCount)
	require.Equal(t, "stripe", selStatus.Webhooks[0].ServiceSlug)
	require.Equal(t, "charge.disputed", selStatus.Webhooks[0].Event)

	// Verify serialized status NEVER contains any plaintext secret!
	rawStatusJSON, _ := json.Marshal(selStatus)
	require.NotContains(t, string(rawStatusJSON), "fsk_super_secret_runtime_token_9999")
	require.NotContains(t, string(rawStatusJSON), "foa_mgmt_secret_token")
	require.NotContains(t, string(rawStatusJSON), "for_mgmt_refresh_token")

	// Verify DB row stores encrypted ciphertext, not plaintext!
	storedRow, err := store.GetConnection(ctx, "comp-1", "team-default")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(storedRow.WebhookSecretCiphertext, "enc:v1:"))
	decrypted, err := cipher.Decrypt(storedRow.WebhookSecretCiphertext)
	require.NoError(t, err)
	require.Equal(t, exResp.Status.GeneratedWebhookSecret, decrypted)
	require.NotContains(t, string(rawStatusJSON), decrypted)
	require.True(t, strings.HasPrefix(storedRow.ExecutionTokenCiphertext, "enc:v1:"))
	require.NotContains(t, storedRow.ExecutionTokenCiphertext, "fsk_super_secret_runtime_token_9999")

	// 4. Switch active version 1.1.0 -> 1.2.0 WITHOUT rotating execution token!
	code, swAny := svc.SwitchActiveVersion(ctx, "comp-1", "user-1", FusedSwitchVersionRequest{
		ActiveVersionID:    v2ID,
		ActiveVersionLabel: "1.2.0",
	}, "http://127.0.0.1:8080")
	require.Equal(t, http.StatusOK, code)
	swStatus := swAny.(FusedConnectionStatusDTO)
	require.Equal(t, int32(1), mintedCount.Load(), "switching versions within same app family must NOT mint a new token")
	require.Equal(t, v2ID, swStatus.ActiveVersionID)
	require.Equal(t, "1.2.0", swStatus.ActiveVersionLabel)
	require.Equal(t, 2, swStatus.OperationCount)

	// 5. Verify generated .d.ts types include both operations!
	code, oaAny := svc.GetOpenAPIAndTypes(ctx, "comp-1", "")
	require.Equal(t, http.StatusOK, code)
	oaResp := oaAny.(FusedOpenAPIResponse)
	require.Contains(t, oaResp.Types, `"stripe_refund": {`)
	require.Contains(t, oaResp.Types, `"amount": number`)
	require.Contains(t, oaResp.Types, `"refundId": string`)
	require.Contains(t, oaResp.Types, `"slack_notify": {`)

	// 6. TestConnection verifies runtime token against v2ID!
	code, testAny := svc.TestConnection(ctx, "comp-1", "", true, "http://127.0.0.1:8080")
	require.Equal(t, http.StatusOK, code)
	testMap := testAny.(map[string]any)
	require.Equal(t, true, testMap["ok"])
}

type mockFusedGRPCWebhookServer struct {
	fusedpb.UnimplementedEngineServiceServer
	eventsCh chan *fusedpb.WebhookEvent
	ackedCh  chan string
	seenMeta chan metadata.MD
}

func (s *mockFusedGRPCWebhookServer) SubscribeWebhooks(stream grpc.BidiStreamingServer[fusedpb.WebhookClientMessage, fusedpb.WebhookServerMessage]) error {
	if md, ok := metadata.FromIncomingContext(stream.Context()); ok {
		select {
		case s.seenMeta <- md:
		default:
		}
	}
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	sub := first.GetSubscribe()
	if err := stream.Send(&fusedpb.WebhookServerMessage{
		Payload: &fusedpb.WebhookServerMessage_Subscribed{
			Subscribed: &fusedpb.WebhookSubscribeAck{ReceiverName: sub.GetReceiverName()},
		},
	}); err != nil {
		return err
	}

	errCh := make(chan error, 1)
	go func() {
		for {
			msg, rErr := stream.Recv()
			if rErr != nil {
				errCh <- rErr
				return
			}
			if ack := msg.GetAck(); ack != nil {
				s.ackedCh <- ack.GetEventId()
			}
		}
	}()

	for {
		select {
		case <-stream.Context().Done():
			return nil
		case rErr := <-errCh:
			return rErr
		case ev := <-s.eventsCh:
			if sErr := stream.Send(&fusedpb.WebhookServerMessage{
				Payload: &fusedpb.WebhookServerMessage_Event{Event: ev},
			}); sErr != nil {
				return sErr
			}
		}
	}
}

func TestFusedHTTPAndGRPCWebhookIngestionWithDeduplication(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	grpcSrv := grpc.NewServer()
	mockStreamSrv := &mockFusedGRPCWebhookServer{
		eventsCh: make(chan *fusedpb.WebhookEvent, 4),
		ackedCh:  make(chan string, 4),
		seenMeta: make(chan metadata.MD, 1),
	}
	fusedpb.RegisterEngineServiceServer(grpcSrv, mockStreamSrv)
	go func() { _ = grpcSrv.Serve(lis) }()
	defer grpcSrv.Stop()

	store := newMemFusedStore()
	writer := newMemThreadWriter()
	svc := NewFusedService(store, NewFusedCipher([]byte("webhook-key")), nil, "http://127.0.0.1:8080", nil)
	ctx := context.Background()

	grpcURL := "grpc://" + lis.Addr().String()
	webhooksOn := true
	code, saveAny := svc.SaveDirectConnection(ctx, "comp-1", "admin-1", FusedDirectConnectRequest{
		EngineURL:       "http://127.0.0.1:19999",
		GRPCURL:         &grpcURL,
		AppName:         "orders-sdk",
		ActiveVersionID: "33333333-3333-3333-3333-333333333333",
		ExecutionToken:  "fsk_live_tok_1234",
		WebhooksEnabled: &webhooksOn,
		WebhookSecret:   "whsec_shared_test_secret",
	}, "http://127.0.0.1:8080")
	require.Equal(t, http.StatusOK, code)
	require.True(t, saveAny.(FusedConnectionStatusDTO).HasExecutionToken)

	// Sync declarative inbound event mapping
	code, _ = svc.SyncEventMappings(ctx, "comp-1", "admin-1", SyncFusedMappingsRequest{
		ReplaceAll: true,
		Mappings: []FusedEventMappingInput{{
			Name:          "stripe-charge-disputed",
			ServiceSlug:   "stripe",
			EventName:     "charge.disputed",
			RulebookName:  "dispute_flow",
			StepName:      "dispute_opened",
			ThreadKeyPath: "data.object.charge",
			RefMappings:   map[string]string{"customer_id": "data.object.customer"},
			ContextMappings: map[string]string{
				"amount": "data.object.amount",
				"reason": "data.object.reason",
			},
		}},
	})
	require.Equal(t, http.StatusOK, code)

	// 1. HTTP Webhook with HMAC-SHA256 signature + duplicate replay guard
	bodyBytes, _ := json.Marshal(map[string]any{
		"id":      "evt_http_1",
		"service": "stripe",
		"event":   "charge.disputed",
		"data": map[string]any{
			"object": map[string]any{
				"charge":   "ch_abc",
				"customer": "cus_777",
				"amount":   2500,
				"reason":   "fraudulent",
			},
		},
	})
	mac := hmac.New(sha256.New, []byte("whsec_shared_test_secret"))
	mac.Write(bodyBytes)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	hdr := http.Header{}
	hdr.Set("X-Fused-Signature", sig)

	code, resAny := svc.HandleHTTPWebhook(ctx, writer, "default", hdr, bodyBytes)
	require.Equal(t, http.StatusOK, code)
	res1 := resAny.(*FusedWebhookIngestResult)
	require.False(t, res1.Duplicate)
	require.Equal(t, 1, res1.MatchedMappings)

	// Duplicate delivery ID must NOT record a second step!
	code, dupAny := svc.HandleHTTPWebhook(ctx, writer, "default", hdr, bodyBytes)
	require.Equal(t, http.StatusOK, code)
	require.True(t, dupAny.(*FusedWebhookIngestResult).Duplicate)
	require.Len(t, writer.events, 1)
	require.Equal(t, "2500", writer.events[0].Context["amount"])
	require.Equal(t, "cus_777", writer.events[0].Refs["customer_id"])

	// 2. gRPC SubscribeWebhooks live delivery + ACK
	subMgr := NewFusedWebhookSubscriberManager(svc, writer, nil)
	subMgr.Start()
	defer func() { _ = subMgr.Stop(context.Background()) }()

	select {
	case md := <-mockStreamSrv.seenMeta:
		require.Equal(t, []string{"33333333-3333-3333-3333-333333333333"}, md.Get("x-app-id"))
		require.Equal(t, []string{"fsk_live_tok_1234"}, md.Get("x-api-key"))
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for gRPC SubscribeWebhooks connection")
	}

	grpcPayload, _ := json.Marshal(map[string]any{
		"body": map[string]any{
			"data": map[string]any{
				"object": map[string]any{
					"charge":   "ch_grpc_2",
					"customer": "cus_888",
					"amount":   9900,
					"reason":   "product_not_received",
				},
			},
		},
	})
	mockStreamSrv.eventsCh <- &fusedpb.WebhookEvent{
		Id:      "evt_grpc_2",
		Event:   "stripe.charge.disputed",
		Payload: grpcPayload,
	}

	select {
	case ackID := <-mockStreamSrv.ackedCh:
		require.Equal(t, "evt_grpc_2", ackID)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for WebhookAck over gRPC")
	}

	writer.mu.Lock()
	require.Len(t, writer.events, 2)
	require.Equal(t, "9900", writer.events[1].Context["amount"])
	require.Equal(t, "cus_888", writer.events[1].Refs["customer_id"])
	writer.mu.Unlock()
}

func TestFusedWebhookJoinsExistingThreadByRefAndDeletesMapping(t *testing.T) {
	store := newMemFusedStore()
	cipher := NewFusedCipher([]byte("test-32-byte-master-key-material"))
	svc := NewFusedService(store, cipher, nil, "http://127.0.0.1:8080", nil)
	writer := newMemThreadWriter()
	ctx := context.Background()

	team, err := store.ResolveTeam(ctx, "comp-1", "")
	require.NoError(t, err)

	// Pre-existing SDK thread started by the customer's backend with `threadify.thread_key = "checkout-session-1"`
	// and business ref `order_id = "ord_777"`.
	existingThreadID := "sdk-thread-ord-777"
	writer.StartThreadForIngestion(ctx, &domain.StartThreadCmd{
		ThreadID:     existingThreadID,
		Label:        "Order Checkout",
		RulebookName: "order_flow",
		Refs: map[string]string{
			"threadify.thread_key": "checkout-session-1",
			"order_id":             "ord_777",
		},
	}, "svc_checkout", "comp-1")
	store.refThreads[fmt.Sprintf("comp-1:%s:order_flow:order_id:ord_777", team.ID)] = existingThreadID

	code, syncAny := svc.SyncEventMappings(ctx, "comp-1", "user-1", SyncFusedMappingsRequest{
		Mappings: []FusedEventMappingInput{{
			ServiceSlug:   "stripe",
			EventName:     "charge.disputed",
			RulebookName:  "order_flow",
			StepName:      "dispute_opened",
			ThreadRefKey:  "order_id",
			ThreadKeyPath: "data.object.metadata.order_id",
		}},
	})
	require.Equal(t, http.StatusOK, code)
	syncMap := syncAny.(map[string]any)
	items := syncMap["items"].([]domain.FusedEventMapping)
	require.Len(t, items, 1)
	require.Equal(t, "order_id", items[0].ThreadRefKey)
	require.Equal(t, "dispute_opened", items[0].StepName)

	res, err := svc.IngestWebhookEvent(ctx, writer, team, "deliv-ref-1", "stripe", "charge.disputed", "grpc", map[string]any{
		"data": map[string]any{
			"object": map[string]any{
				"id":       "dp_123",
				"metadata": map[string]any{"order_id": "ord_777"},
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, 1, res.MatchedMappings)
	require.Equal(t, []string{existingThreadID}, res.ThreadIDs)

	writer.mu.Lock()
	require.Len(t, writer.events, 1)
	require.Equal(t, existingThreadID, writer.events[0].ThreadID)
	require.Equal(t, "dispute_opened", writer.events[0].StepName)
	require.Equal(t, "ord_777", writer.events[0].Refs["order_id"])
	// Must NOT overwrite reserved `threadify.thread_key` on an existing SDK thread!
	_, hasReservedKey := writer.events[0].Refs["threadify.thread_key"]
	require.False(t, hasReservedKey)
	writer.mu.Unlock()

	// Edit existing mapping in-place by ID (changing step name) and ensure ID is preserved without duplicating.
	code, editAny := svc.SyncEventMappings(ctx, "comp-1", "user-1", SyncFusedMappingsRequest{
		Mappings: []FusedEventMappingInput{{
			ID:            items[0].ID,
			ServiceSlug:   "stripe",
			EventName:     "charge.disputed",
			RulebookName:  "order_flow",
			StepName:      "chargeback_logged",
			ThreadRefKey:  "order_id",
			ThreadKeyPath: "data.object.metadata.order_id",
		}},
	})
	require.Equal(t, http.StatusOK, code)
	edited := editAny.(map[string]any)["items"].([]domain.FusedEventMapping)
	require.Len(t, edited, 1)
	require.Equal(t, items[0].ID, edited[0].ID)
	require.Equal(t, "chargeback_logged", edited[0].StepName)

	code, _ = svc.DeleteEventMapping(ctx, "comp-1", "", items[0].ID)
	require.Equal(t, http.StatusOK, code)
	remaining, _ := store.ListEventMappings(ctx, "comp-1", team.ID)
	require.Empty(t, remaining)
}
