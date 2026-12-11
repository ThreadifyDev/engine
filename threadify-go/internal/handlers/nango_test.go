package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/service"
	sharedauth "threadify-go/shared/auth"
)

type nangoHandlerStore struct {
	domain.NangoStore
	conn *domain.NangoConnection
}

func (s *nangoHandlerStore) ResolveTeam(context.Context, string, string) (*domain.FusedTeamInfo, error) {
	return &domain.FusedTeamInfo{CompanyID: "company", ID: "team", Slug: "default"}, nil
}
func (s *nangoHandlerStore) GetConnection(context.Context, string, string) (*domain.NangoConnection, error) {
	if s.conn == nil {
		return nil, domain.ErrNangoConnectionNotFound
	}
	c := *s.conn
	return &c, nil
}
func (s *nangoHandlerStore) UpsertConnection(_ context.Context, c *domain.NangoConnection, _ string) error {
	s.conn = c
	return nil
}
func (s *nangoHandlerStore) DeleteConnection(context.Context, string, string) error {
	s.conn = nil
	return nil
}

func TestNangoManagementHTTP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := &nangoHandlerStore{}
	svc := service.NewNangoService(store, service.NewFusedCipher([]byte("test")), nil, "https://engine.test")
	h := NewNangoHandler(svc, nil, nil)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(sharedauth.CtxCompanyID, "company")
		c.Set(sharedauth.CtxUserID, "admin")
	})
	r.POST("/connectors/nango", h.Save)
	r.DELETE("/connectors/nango", h.Disconnect)
	r.POST("/webhooks/nango/:teamSlug", h.Webhook)
	request := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	w := request("POST", "/connectors/nango", `{"secretKey":"api-secret","webhookSigningKey":"signing-secret","webhooksEnabled":true}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), "api-secret")
	require.NotContains(t, w.Body.String(), "signing-secret")
	var status service.NangoStatus
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &status))
	require.True(t, status.Connected)
	require.Equal(t, http.StatusBadRequest, request("POST", "/connectors/nango", `{`).Code)
	w = request("POST", "/webhooks/nango/default", string(bytes.Repeat([]byte("x"), (4<<20)+1)))
	require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	require.Equal(t, http.StatusOK, request("DELETE", "/connectors/nango?team=default", "").Code)
	require.Nil(t, store.conn)
}

func (s *nangoHandlerStore) UpdateConnection(_ context.Context, company, team, actor string, update func(*domain.NangoConnection) error) error {
	c := domain.NangoConnection{CompanyID: company, TeamID: team}
	if s.conn != nil {
		c = *s.conn
	}
	if err := update(&c); err != nil {
		return err
	}
	s.conn = &c
	return nil
}
