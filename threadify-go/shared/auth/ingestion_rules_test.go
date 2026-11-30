package auth

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/stretchr/testify/require"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"threadify-go/shared/ingestion"
)

type testIngestionStore struct {
	settings ingestion.Settings
	err      error
	saves    int
}

func (s *testIngestionStore) Load(context.Context, string) (ingestion.Settings, error) {
	return s.settings, s.err
}
func (s *testIngestionStore) Record(context.Context, string, int, int) error { return nil }
func (s *testIngestionStore) Save(_ context.Context, _ string, revision string, filters, exclusions []string) (ingestion.Settings, error) {
	if s.err != nil {
		return ingestion.Settings{}, s.err
	}
	if revision != s.settings.Revision {
		return ingestion.Settings{}, ingestion.ErrConflict
	}
	if exclusions == nil {
		exclusions = s.settings.Exclude
	}
	s.saves++
	s.settings = ingestion.Settings{Filters: filters, Exclude: exclusions, Mode: ingestion.ModeInclude, Revision: "next"}
	return s.settings, nil
}
func TestIngestionRulesHTTPAuthorizationAndPreview(t *testing.T) {
	s, _ := browserFixture(t)
	owner, token := userTestOwner(t, s)
	store := &testIngestionStore{settings: ingestion.Settings{Filters: []string{"*"}, Mode: ingestion.ModeInclude}}
	handler := s.Wrap(s.IngestionRulesHandler(store, http.NotFoundHandler()))
	call := func(method, path, body string, session, csrf bool, key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1:8083"+path, strings.NewReader(body))
		req.Header.Set("Origin", s.origin)
		req.Header.Set("Content-Type", "application/json")
		if session {
			req.AddCookie(&http.Cookie{Name: s.cookieName(req, "session"), Value: token})
		}
		if csrf {
			v := s.signed("csrf", token)
			req.AddCookie(&http.Cookie{Name: s.cookieName(req, "csrf"), Value: v})
			req.Header.Set(BrowserCSRFHeader, v)
		}
		if key != "" {
			req.Header.Set("X-API-Key", key)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	path := "/v1/engine/ingestion-rules"
	// Reads are the ingestionRules GraphQL query; the route serves writes only.
	read := func(a *TokenClaims) (any, error) { return s.IngestionRulesFor(context.Background(), a, store) }
	code, _ := readAs(t, s, "", "", read)
	require.Equal(t, 401, code)
	require.Equal(t, 403, call("PUT", path, `{"filters":[],"revision":""}`, true, false, "").Code)
	code, _ = readAs(t, s, token, "", read)
	require.Equal(t, 200, code)
	require.Equal(t, 404, call("GET", path, "", false, false, "").Code)
	require.Equal(t, 404, call("GET", path, "", true, false, "").Code)
	for _, body := range []string{`{}`, `{"filters":null,"revision":""}`, `{"filters":["a*b"],"revision":""}`, `{"filters":[],"revision":"","unexpected":true}`, `{"filters":["*"],"revision":"","exclude":["bad*pattern"]}`, `{"filters":["regex:["],"revision":""}`, `{"filters":["*"],"revision":"","exclude":["regex:(?=x)"]}`} {
		require.Equal(t, 400, call("PUT", path, body, true, true, "").Code)
	}
	preview := call("POST", path+"/preview", `{"filters":["internal.*"],"span_names":["internal.cache","refund"]}`, true, true, "")
	require.Equal(t, 200, preview.Code)
	require.Contains(t, preview.Body.String(), `"kept":1`)
	require.Zero(t, store.saves)
	rulesPreview := call("POST", path+"/preview", `{"filters":["*"],"exclude":["internal.*"],"span_names":["internal.request","checkout"]}`, true, true, "")
	require.Equal(t, 200, rulesPreview.Code, rulesPreview.Body.String())
	require.Contains(t, rulesPreview.Body.String(), `"drop_pattern":"internal.*"`)
	require.Contains(t, rulesPreview.Body.String(), `"kept":1`)
	require.Zero(t, store.saves)
	regexPreview := call("POST", path+"/preview", `{"filters":["regex:(?i)^POST /"],"exclude":["regex:(?i)graphql"],"span_names":["post /GraphQL","POST /orders"]}`, true, true, "")
	require.Equal(t, 200, regexPreview.Code, regexPreview.Body.String())
	require.Contains(t, regexPreview.Body.String(), `"drop_pattern":"regex:(?i)graphql"`)
	require.Contains(t, regexPreview.Body.String(), `"kept":1`)
	require.Equal(t, 400, call("POST", path+"/preview", `{"filters":["*"],"exclude":["regex:["],"span_names":["health"]}`, true, true, "").Code)
	require.Equal(t, 400, call("POST", path+"/preview", `{"filters":["regex:["],"span_names":["health"]}`, true, true, "").Code)
	require.Zero(t, store.saves)
	saved := call("PUT", path, `{"filters":["internal.*"],"revision":"","exclude":["regex:(?i)internal.health"]}`, true, true, "")
	require.Equal(t, 200, saved.Code, saved.Body.String())
	require.Equal(t, 1, store.saves)
	require.Equal(t, 409, call("PUT", path, `{"filters":[],"revision":""}`, true, true, "").Code)
	// CLI uses the same administration endpoint with an API key, without browser cookies.
	_, err := s.pool.Exec(context.Background(), `INSERT INTO api_keys(id,company_id,user_id,key_hash) VALUES('filter-admin',$1,$2,$3)`, owner.CompanyID, owner.UserID, browserHash("filter-admin-key"))
	require.NoError(t, err)
	code, _ = readAs(t, s, "", "filter-admin-key", read)
	require.Equal(t, 200, code)
	cleared := call("PUT", path, `{"filters":[],"revision":"next"}`, false, false, "filter-admin-key")
	require.Equal(t, 200, cleared.Code, cleared.Body.String())
	require.Empty(t, store.settings.Filters)
	require.Len(t, store.settings.Exclude, 1, "older clients preserve exclusions")
	cleared = call("PUT", path, `{"filters":["*"],"revision":"next","exclude":[]}`, false, false, "filter-admin-key")
	require.Equal(t, 200, cleared.Code)
	require.Empty(t, store.settings.Exclude)
	// A role change must take effect even though the credential is still present.
	// Members can read ingestion rules but cannot modify them.
	_, err = s.pool.Exec(context.Background(), `UPDATE user_roles SET role_name='member' WHERE principal_id=$1`, owner.UserID)
	require.NoError(t, err)
	code, body := readAs(t, s, "", "filter-admin-key", read)
	require.Equal(t, 200, code)
	var response struct {
		CanManage bool `json:"can_manage"`
	}
	require.NoError(t, json.Unmarshal(body, &response))
	require.False(t, response.CanManage)
	require.Equal(t, 403, call("PUT", path, `{"filters":[],"revision":"next"}`, false, false, "filter-admin-key").Code)
	store.err = errors.New("offline")
	code, _ = readAs(t, s, "", "filter-admin-key", read)
	require.Equal(t, 503, code)
	// Viewers lack ingestion_rules.read and are refused both reads and writes.
	store.err = nil
	_, err = s.pool.Exec(context.Background(), `UPDATE user_roles SET role_name='viewer' WHERE principal_id=$1`, owner.UserID)
	require.NoError(t, err)
	code, _ = readAs(t, s, "", "filter-admin-key", read)
	require.Equal(t, 403, code)
	require.Equal(t, 405, call("DELETE", path, "", false, false, "filter-admin-key").Code)
	require.Equal(t, 404, call("GET", "/different", "", false, false, "filter-admin-key").Code)
}
