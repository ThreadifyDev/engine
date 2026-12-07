package app

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"github.com/threadify/engine/internal/repository/postgres"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/rbac"
)

func TestNormalizeDeleteFilter(t *testing.T) {
	t.Run("nil filter returns nil", func(t *testing.T) {
		got, err := normalizeDeleteFilter(nil)
		require.NoError(t, err)
		require.Nil(t, got)
	})

	t.Run("normalizes valid fields and dates", func(t *testing.T) {
		actor := "  svc-a "
		contract := " order-flow "
		version := 2
		status := " completed "
		refKey := " order_id "
		refValue := " 123 "
		startedAfter := "2026-01-10"
		completedBefore := "2026-02-01T12:00:00-05:00"

		got, err := normalizeDeleteFilter(&deleteThreadsFilterRequest{
			Actor:           &actor,
			ContractName:    &contract,
			ContractVersion: &version,
			Status:          &status,
			Tags:            []string{" beta ", "", "beta", "alpha"},
			Refs:            map[string]string{" customer_id ": "c-1", "": "ignored"},
			RefKey:          &refKey,
			RefValue:        &refValue,
			StartedAfter:    &startedAfter,
			CompletedBefore: &completedBefore,
		})
		require.NoError(t, err)
		require.Equal(t, "svc-a", *got.Actor)
		require.Equal(t, "order-flow", *got.ContractName)
		require.Equal(t, 2, *got.ContractVersion)
		require.Equal(t, "completed", *got.Status)
		require.Equal(t, []string{"beta", "alpha"}, got.Tags)
		require.Equal(t, map[string]string{"customer_id": "c-1"}, got.Refs)
		require.Equal(t, "order_id", *got.RefKey)
		require.Equal(t, "123", *got.RefValue)
		require.Equal(t, "2026-01-10T00:00:00Z", *got.StartedAfter)
		require.Equal(t, "2026-02-01T17:00:00Z", *got.CompletedBefore)
	})

	t.Run("rejects contractVersion without contractName", func(t *testing.T) {
		version := 1
		_, err := normalizeDeleteFilter(&deleteThreadsFilterRequest{ContractVersion: &version})
		require.ErrorContains(t, err, "contractVersion requires contractName")
	})

	t.Run("rejects invalid status", func(t *testing.T) {
		bad := "pending"
		_, err := normalizeDeleteFilter(&deleteThreadsFilterRequest{Status: &bad})
		require.ErrorContains(t, err, "invalid status")
	})

	t.Run("rejects invalid timestamp", func(t *testing.T) {
		bad := "not-a-date"
		_, err := normalizeDeleteFilter(&deleteThreadsFilterRequest{StartedBefore: &bad})
		require.ErrorContains(t, err, "startedBefore")
	})
}

func TestThreadManagementHandlerValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	loader := rbac.DefaultEmbeddedLoader()

	newRouter := func(roles []string) *gin.Engine {
		r := gin.New()
		v1 := r.Group("/v1")
		v1.Use(func(c *gin.Context) {
			c.Set(sharedauth.CtxCompanyID, "comp-1")
			c.Set(sharedauth.CtxUserID, "user-1")
			c.Set(sharedauth.CtxEmail, "tester@acme.test")
			c.Set(sharedauth.CtxRoles, roles)
			c.Next()
		})
		mountThreadManagementRoutes(v1, nil, nil, nil, loader, zap.NewNop())
		return r
	}

	doReq := func(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	t.Run("delete requires ids or filter", func(t *testing.T) {
		r := newRouter([]string{"thread_cleaner"})
		w := doReq(r, "POST", "/v1/threads/delete", `{}`)
		require.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("delete rejects both ids and filter", func(t *testing.T) {
		r := newRouter([]string{"thread_cleaner"})
		w := doReq(r, "POST", "/v1/threads/delete", `{"ids":["t-1"],"filter":{}}`)
		require.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("delete rejects includeRunning without thread.delete.running", func(t *testing.T) {
		r := newRouter([]string{"thread_cleaner"})
		w := doReq(r, "POST", "/v1/threads/delete", `{"ids":["t-1"],"includeRunning":true,"dryRun":true}`)
		require.Equal(t, http.StatusForbidden, w.Code)
		require.Contains(t, w.Body.String(), "thread.delete.running")
	})

	t.Run("delete permission denies standard_service", func(t *testing.T) {
		r := newRouter([]string{"standard_service"})
		w := doReq(r, "POST", "/v1/threads/delete", `{"ids":["t-1"],"dryRun":true}`)
		require.Equal(t, http.StatusForbidden, w.Code)
		require.Contains(t, w.Body.String(), "thread.delete")
	})

	t.Run("end rejects invalid json body", func(t *testing.T) {
		r := newRouter([]string{"thread_operator"})
		w := doReq(r, "POST", "/v1/threads/t-1/end", `{not-json`)
		require.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("end permission denies thread_cleaner alone", func(t *testing.T) {
		r := newRouter([]string{"thread_cleaner"})
		w := doReq(r, "POST", "/v1/threads/t-1/end", `{}`)
		require.Equal(t, http.StatusForbidden, w.Code)
		require.Contains(t, w.Body.String(), "thread.end")
	})

	t.Run("end returns 400 invalid status even for non-admin out-of-scope check", func(t *testing.T) {
		r := gin.New()
		v1 := r.Group("/v1")
		v1.Use(func(c *gin.Context) {
			c.Set(sharedauth.CtxCompanyID, "comp-1")
			c.Set(sharedauth.CtxUserID, "user-1")
			c.Set(sharedauth.CtxEmail, "tester@acme.test")
			c.Set(sharedauth.CtxRoles, []string{"thread_operator"})
			c.Set(sharedauth.CtxTeamID, "team-a")
			c.Set(sharedauth.CtxSeesAllTeams, false)
			c.Next()
		})
		mountThreadManagementRoutes(v1, nil, nil, nil, loader, zap.NewNop())
		w := doReq(r, "POST", "/v1/threads/t-1/end", `{"status":"bogus"}`)
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Contains(t, w.Body.String(), "invalid status")
	})

	t.Run("end returns 404 when thread is not visible to non-admin caller team", func(t *testing.T) {
		r := gin.New()
		v1 := r.Group("/v1")
		v1.Use(func(c *gin.Context) {
			c.Set(sharedauth.CtxCompanyID, "comp-1")
			c.Set(sharedauth.CtxUserID, "user-1")
			c.Set(sharedauth.CtxEmail, "tester@acme.test")
			c.Set(sharedauth.CtxRoles, []string{"thread_operator"})
			c.Set(sharedauth.CtxTeamID, "team-a")
			c.Set(sharedauth.CtxSeesAllTeams, false)
			c.Next()
		})
		mountThreadManagementRoutes(v1, nil, nil, nil, loader, zap.NewNop())
		w := doReq(r, "POST", "/v1/threads/t-1/end", `{}`)
		require.Equal(t, http.StatusNotFound, w.Code)
		require.Contains(t, w.Body.String(), "thread not found")
	})
}

func TestApplyDeleteTeamFilter(t *testing.T) {
	teamB := "team-b"
	adminCtx := context.WithValue(context.Background(), sharedauth.CtxSeesAllTeams, true)
	scopedAdmin, err := postgres.ApplyThreadTeamFilter(adminCtx, nil, "comp-1", &teamB)
	require.NoError(t, err)
	require.Equal(t, postgres.TeamScope{All: false, TeamIDs: []string{"team-b"}}, postgres.TeamScopeFromContext(scopedAdmin))

	nonAdminCtx := context.WithValue(context.Background(), sharedauth.CtxSeesAllTeams, false)
	nonAdminCtx = context.WithValue(nonAdminCtx, sharedauth.CtxTeamID, "team-a")
	scopedCrossTeam, err := postgres.ApplyThreadTeamFilter(nonAdminCtx, nil, "comp-1", &teamB)
	require.NoError(t, err)
	require.Equal(t, postgres.TeamScope{
		All:             false,
		TeamIDs:         []string{"team-a"},
		RequiredTeamIDs: []string{"team-b"},
	}, postgres.TeamScopeFromContext(scopedCrossTeam))

	teamA := "team-a"
	scopedSameTeam, err := postgres.ApplyThreadTeamFilter(nonAdminCtx, nil, "comp-1", &teamA)
	require.NoError(t, err)
	require.Equal(t, postgres.TeamScope{All: false, TeamIDs: []string{"team-a"}}, postgres.TeamScopeFromContext(scopedSameTeam))
}
