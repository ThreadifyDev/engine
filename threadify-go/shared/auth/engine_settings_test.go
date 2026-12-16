package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEnginePublicURLPersistenceAndScope(t *testing.T) {
	s, f := browserFixture(t)
	ctx := context.Background()
	owner, _ := userTestOwner(t, s)
	configured := "https://config.example.test"
	setting, err := s.engineSettings(ctx, owner, configured)
	require.NoError(t, err)
	require.Equal(t, "config", setting.Source)
	require.Equal(t, configured, setting.PublicURL)
	require.Zero(t, setting.ThreadRetentionDays)
	require.Equal(t, configured, setting.Endpoints["grpc"])
	require.NotContains(t, setting.Endpoints, "websocket")
	require.NoError(t, s.changeEngineURL(ctx, owner, "https://public.example.test/threadify/", false))
	require.NoError(t, s.changeThreadRetention(ctx, owner, 30))
	// Recreate the service against the same DB, as a restart or another replica would.
	restarted, err := NewBrowserService(ctx, s.pool, f)
	require.NoError(t, err)
	setting, err = restarted.engineSettings(ctx, owner, "https://changed-config.example.test")
	require.NoError(t, err)
	require.Equal(t, "ui", setting.Source)
	require.Equal(t, 30, setting.ThreadRetentionDays)
	require.NotContains(t, setting.Endpoints, "otel")
	require.NotContains(t, setting.Endpoints, "websocket")
	require.Equal(t, "https://public.example.test/threadify", setting.Endpoints["grpc"])
	require.Equal(t, "https://public.example.test/threadify/mcp", setting.Endpoints["mcp"])
	other := *owner
	other.CompanyID = "other"
	_, err = s.engineSettings(ctx, &other, configured)
	require.ErrorIs(t, err, ErrUserDenied)
	require.ErrorIs(t, s.changeEngineURL(ctx, &other, "https://evil.test", false), ErrUserDenied)
	require.ErrorIs(t, s.changeThreadRetention(ctx, &other, 5), ErrUserDenied)
	require.ErrorIs(t, s.changeThreadRetention(ctx, owner, -1), ErrInvalidUser)
	require.ErrorIs(t, s.changeThreadRetention(ctx, owner, 36501), ErrInvalidUser)
	// Claims alone cannot grant mutation authority; roles are rechecked in PostgreSQL.
	member := *owner
	member.UserID = "unknown-member"
	require.ErrorIs(t, s.changeEngineURL(ctx, &member, "https://evil.test", false), ErrUserDenied)
	require.ErrorIs(t, s.changeThreadRetention(ctx, &member, 5), ErrUserDenied)
	require.NoError(t, s.changeThreadRetention(ctx, owner, 0))
	setting, err = s.engineSettings(ctx, owner, configured)
	require.NoError(t, err)
	require.Zero(t, setting.ThreadRetentionDays)
	require.ErrorIs(t, s.changeEngineURL(ctx, owner, "https://user:password@host.test", false), ErrInvalidUser)
	require.NoError(t, restarted.changeEngineURL(ctx, owner, "", true))
	setting, err = s.engineSettings(ctx, owner, configured)
	require.NoError(t, err)
	require.Equal(t, "config", setting.Source)
	require.Equal(t, configured, setting.PublicURL)
	setting, err = s.engineSettings(ctx, owner, "")
	require.NoError(t, err)
	require.Equal(t, "unset", setting.Source)
	require.Empty(t, setting.Endpoints)
}

func TestEnginePublicURLHTTPRequiresAdminAndCSRF(t *testing.T) {
	s, _ := browserFixture(t)
	_, token := userTestOwner(t, s)
	handler := s.Wrap(s.EngineSettingsHandler("https://config.example.test", http.NotFoundHandler()))
	call := func(method, body string, withSession, withCSRF bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1:8083/v1/engine/settings", strings.NewReader(body))
		r.Header.Set("Origin", s.origin)
		r.Header.Set("Content-Type", "application/json")
		if withSession {
			r.AddCookie(&http.Cookie{Name: s.cookieName(r, "session"), Value: token})
		}
		if withCSRF {
			csrf := s.signed("csrf", token)
			r.AddCookie(&http.Cookie{Name: s.cookieName(r, "csrf"), Value: csrf})
			r.Header.Set(BrowserCSRFHeader, csrf)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	// Reads are the engineSettings GraphQL query; the route serves writes only.
	read := func(a *TokenClaims) (any, error) {
		return s.EngineSettingsFor(context.Background(), a, "https://config.example.test")
	}
	code, _ := readAs(t, s, "", "", read)
	require.Equal(t, 401, code)
	require.Equal(t, 404, call("GET", "", false, false).Code)
	require.Equal(t, 404, call("GET", "", true, false).Code)
	require.Equal(t, 403, call("PUT", `{"public_url":"https://public.example.test"}`, true, false).Code)
	w := call("PUT", `{"public_url":"https://public.example.test"}`, true, true)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"source":"ui"`)
	require.Equal(t, 400, call("PUT", `{"public_url":"https://host.test?token=key"}`, true, true).Code)
	require.Equal(t, 200, call("DELETE", "", true, true).Code)
	code, body := readAs(t, s, token, "", read)
	require.Equal(t, 200, code)
	require.Contains(t, string(body), `"source":"config"`)
	retentionCall := func(body string, withCSRF bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPut, "http://127.0.0.1:8083/v1/engine/settings/retention", strings.NewReader(body))
		r.Header.Set("Origin", s.origin)
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: s.cookieName(r, "session"), Value: token})
		if withCSRF {
			csrf := s.signed("csrf", token)
			r.AddCookie(&http.Cookie{Name: s.cookieName(r, "csrf"), Value: csrf})
			r.Header.Set(BrowserCSRFHeader, csrf)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	require.Equal(t, 403, retentionCall(`{"thread_retention_days":30}`, false).Code)
	w = retentionCall(`{"thread_retention_days":30}`, true)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"thread_retention_days":30`)
	require.Equal(t, 400, retentionCall(`{"thread_retention_days":-1}`, true).Code)
	require.Equal(t, 400, retentionCall(`{"thread_retention_days":36501}`, true).Code)
	require.Equal(t, 400, retentionCall(`{}`, true).Code)
	_, body = readAs(t, s, token, "", read)
	require.Contains(t, string(body), `"thread_retention_days":30`)
}
