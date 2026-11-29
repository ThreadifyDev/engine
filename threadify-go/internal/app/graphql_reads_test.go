package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/threadify/engine/internal/graphql"
)

func TestGraphQLOnlyReadsLeavesNoRESTReads(t *testing.T) {
	served := 0
	h := graphQLOnlyReads(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served++
		w.WriteHeader(http.StatusOK)
	}))

	for _, path := range []string{
		"/v1/engine/settings",
		"/v1/engine/settings/ai/",
		"/v1/engine/ingestion-rules",
		"/v1/engine/browser-action-mappings/observed",
		"/v1/roles/app_level",
		"/v1/entity-profile-views/order",
		"/v1/user/profile",
		"/v1/users",
		"/v1/service-accounts",
		"/v1/api-keys",
		"/v1/agent/status",
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(method, path+"?minimal=true", nil))
			// The same answer as a path the Engine has never served.
			if rec.Code != http.StatusNotFound || rec.Body.String() != "404 page not found" {
				t.Fatalf("%s %s: HTTP %d %q, want a plain 404", method, path, rec.Code, rec.Body.String())
			}
		}
	}
	if served != 0 {
		t.Fatalf("old GETs reached the handler %d times", served)
	}

	// Writes, untouched reads and auth stay as they were.
	for _, r := range []*http.Request{
		httptest.NewRequest(http.MethodPut, "/v1/engine/settings", nil),
		httptest.NewRequest(http.MethodDelete, "/v1/engine/settings/ai", nil),
		httptest.NewRequest(http.MethodPost, "/v1/rulebooks/sync", nil),
		httptest.NewRequest(http.MethodGet, "/v1/agent/identity", nil),
		httptest.NewRequest(http.MethodGet, "/auth/cli/whoami", nil),
		httptest.NewRequest(http.MethodGet, "/health", nil),
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s: HTTP %d, want it passed through", r.Method, r.URL.Path, rec.Code)
		}
	}
	if served != 6 {
		t.Fatalf("passed through %d requests, want 6", served)
	}
}

func TestInternalReadsRunTheHandlerWithTheCallersCredentials(t *testing.T) {
	var seen *http.Request
	gate := graphQLOnlyReads(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"forbidden"}`))
	}))
	reads := &internalReads{handler: gate}

	orig := httptest.NewRequest(http.MethodPost, "/graphql", nil)
	orig.Header.Set("Authorization", "Bearer token")
	orig.Header.Set("Cookie", "session=abc")
	orig.Header.Set("Content-Type", "application/json")
	orig.Host = "engine.example"
	ctx := graphql.WithHTTPRequest(context.Background(), orig)

	status, body, err := reads.Read(ctx, "/v1/user/profile", url.Values{"minimal": {"true"}})
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusForbidden || string(body) != `{"error":"forbidden"}` {
		t.Fatalf("got %d %s", status, body)
	}
	if seen == nil || seen.Method != http.MethodGet || seen.URL.Path != "/v1/user/profile" || seen.URL.RawQuery != "minimal=true" {
		t.Fatalf("handler saw %+v", seen)
	}
	if seen.Header.Get("Authorization") != "Bearer token" || seen.Header.Get("Cookie") != "session=abc" || seen.Host != "engine.example" {
		t.Fatalf("credentials not carried: %v host %q", seen.Header, seen.Host)
	}
	if seen.Header.Get("Content-Type") != "" {
		t.Fatalf("the GraphQL body's Content-Type leaked into the read")
	}

	// A dashboard session is sent once, as its cookie, not also as a bearer token.
	session := httptest.NewRequest(http.MethodPost, "/graphql", nil)
	session.Header.Set("Cookie", "threadify_session=abc; threadify_csrf=def")
	session.Header.Set("Authorization", "Bearer abc")
	if _, _, err := reads.Read(graphql.WithHTTPRequest(context.Background(), session), "/v1/engine/settings", nil); err != nil {
		t.Fatal(err)
	}
	if seen.Header.Get("Authorization") != "" || seen.Header.Get("Cookie") != "threadify_session=abc; threadify_csrf=def" {
		t.Fatalf("session credentials sent as %v", seen.Header)
	}

	if _, _, err := reads.Read(context.Background(), "/v1/user/profile", nil); err == nil {
		t.Fatal("a read with no GraphQL request should fail")
	}
}
