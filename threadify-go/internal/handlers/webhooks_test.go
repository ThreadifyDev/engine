package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/service"
	sharedauth "threadify-go/shared/auth"
)

type testWhStore struct {
	domain.WebhookHandlerStore
	team domain.FusedTeamInfo
}

func (s *testWhStore) ResolveTeam(_ context.Context, _, _ string) (*domain.FusedTeamInfo, error) {
	t := s.team
	return &t, nil
}

type testThreadLookup struct {
	threads map[string][3]string
}

func (l *testThreadLookup) FindActiveThreadSummaryByRef(_ context.Context, _, _, refKey, refVal string) (string, string, string, error) {
	if hit, ok := l.threads[refKey+"="+refVal]; ok {
		return hit[0], hit[1], hit[2], nil
	}
	return "", "", "", nil
}

type testFusedStore struct {
	domain.FusedStore
	team domain.FusedTeamInfo
	conn *domain.FusedConnection
}

func (s *testFusedStore) ResolveTeam(_ context.Context, _, _ string) (*domain.FusedTeamInfo, error) {
	t := s.team
	return &t, nil
}
func (s *testFusedStore) GetConnection(_ context.Context, _, _ string) (*domain.FusedConnection, error) {
	return s.conn, nil
}

func TestWebhookHandlerEndToEnd(t *testing.T) {
	gin.SetMode(gin.TestMode)
	team := domain.FusedTeamInfo{ID: "team-1", CompanyID: "comp-1", Name: "Default", Slug: "default", IsDefault: true}
	whSvc := service.NewWebhookService(&testWhStore{team: team}, nil)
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
	v1.GET("/types", wbh.GetWebhookTypes)
	v1.POST("/test", wbh.TestWebhook)

	// 1. GET /webhooks/sdk serves distributed union type definitions
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/webhooks/sdk", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "DistributedWebhookEvent")

	// 2. GET /v1/webhooks/types returns typed OpenAPI 3.1 event.body schema
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/webhooks/types", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	var ftResp struct {
		Sources []string `json:"sources"`
		Events  []string `json:"events"`
		Types   string   `json:"types"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &ftResp))
	require.Equal(t, []string{"fused: billing-app (v2.0.0)"}, ftResp.Sources)
	require.Equal(t, []string{"stripe.charge.disputed"}, ftResp.Events)
	require.Contains(t, ftResp.Types, "interface WebhookEvents {")
	require.Contains(t, ftResp.Types, "amount: number;")
	require.Contains(t, ftResp.Types, "order_id?: string;")

	compiled := `
const { webhook } = require("@threadify/webhooks");
module.exports.default = webhook("stripe-charges", {
  on: ["stripe.charge.disputed"],
  handle(event) {
    return {
      thread: { ref: "order_id", value: String(event.body.metadata.order_id) },
      step: "charge_disputed",
      status: "failed",
      context: { amount: event.body.amount },
    };
  },
});`

	// 3. POST /v1/webhooks/test -> join_existing when active thread matches
	bodyJoin, _ := json.Marshal(map[string]any{
		"compiled": compiled,
		"event":    "stripe.charge.disputed",
		"payload":  map[string]any{"id": "ch_1", "amount": 4200, "metadata": map[string]any{"order_id": "ord_live_42"}},
	})
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/test", bytes.NewReader(bodyJoin))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	var testJoin struct {
		ThreadResolution struct {
			Action   string `json:"action"`
			ThreadID string `json:"threadId"`
			Contract string `json:"contract"`
			Label    string `json:"label"`
		} `json:"threadResolution"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &testJoin))
	require.Equal(t, "join_existing", testJoin.ThreadResolution.Action)
	require.Equal(t, "th_live_42", testJoin.ThreadResolution.ThreadID)
	require.Equal(t, "order_flow", testJoin.ThreadResolution.Contract)
	require.Equal(t, "Order #42", testJoin.ThreadResolution.Label)

	// 4. POST /v1/webhooks/test -> start_new when no active thread matches
	bodyNew, _ := json.Marshal(map[string]any{
		"compiled": compiled,
		"event":    "stripe.charge.disputed",
		"payload":  map[string]any{"id": "ch_2", "amount": 1500, "metadata": map[string]any{"order_id": "ord_unmatched"}},
	})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/webhooks/test", bytes.NewReader(bodyNew))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	var testNew struct {
		ThreadResolution struct {
			Action  string `json:"action"`
			General bool   `json:"general"`
		} `json:"threadResolution"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &testNew))
	require.Equal(t, "start_new", testNew.ThreadResolution.Action)
	require.True(t, testNew.ThreadResolution.General)
}
