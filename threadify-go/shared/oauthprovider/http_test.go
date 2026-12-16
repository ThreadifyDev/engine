package oauthprovider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Usefused/fused-open-core/oauthserver"
	"github.com/google/uuid"
	"threadify-go/shared/rbac"
)

func TestPostgresOAuthHTTP(t *testing.T) {
	store, _, policy, service := postgresFixture(t)
	handler := &HTTPServer{Service: service, Store: store, Policy: policy, PublicURL: "http://example.test",
		Browser: func(r *http.Request) (BrowserActor, error) {
			switch r.Header.Get("X-Test-Session") {
			case "admin":
				return BrowserActor{UserID: "user-1", CredentialHash: "admin-session", Admin: true}, nil
			case "user":
				return BrowserActor{UserID: "user-1", CredentialHash: "user-session"}, nil
			default:
				return BrowserActor{}, oauthserver.ErrAuthenticationRequired
			}
		},
		SameOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "http://example.test" },
		ValidCSRF:  func(r *http.Request) bool { return r.Header.Get("X-Test-CSRF") == "valid" },
	}
	server := httptest.NewServer(handler.Wrap(http.NotFoundHandler()))
	defer server.Close()
	client := server.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	request := func(method, path, body, session, origin string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if session != "" {
			req.Header.Set("X-Test-Session", session)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	registration, _ := json.Marshal(map[string]any{"name": "Rulebook app", "client_type": "confidential", "redirect_uris": []string{"https://client.example/callback"}, "allowed_scopes": PilotScopes()})
	req, err := http.NewRequest(http.MethodPost, server.URL+"/v1/oauth/clients", bytes.NewReader(registration))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Test-Session", "admin")
	req.Header.Set("X-Test-CSRF", "valid")
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 201 {
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("register status %d: %s", resp.StatusCode, data)
	}
	var created struct {
		Client oauthserver.OAuthClient `json:"client"`
		Secret string                  `json:"client_secret"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	verifier := strings.Repeat("v", 43)
	digest := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(digest[:])
	query := url.Values{"client_id": {created.Client.ClientID}, "redirect_uri": {"https://client.example/callback"}, "response_type": {"code"}, "scope": {ScopeRulebookReadAll}, "state": {"state-1"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}}
	resp = request(http.MethodGet, "/oauth/authorize?"+query.Encode(), "", "user", "")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Contains(body, []byte("Rulebook app")) || !bytes.Contains(body, []byte("rulebook.read.*")) {
		t.Fatalf("consent page status=%d", resp.StatusCode)
	}
	form := url.Values{"client_id": {created.Client.ClientID}, "redirect_uri": {"https://client.example/callback"}, "scope": {ScopeRulebookReadAll}, "state": {"state-1"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}, "decision": {"allow"}}
	resp = request(http.MethodPost, "/oauth/authorize/consent", form.Encode(), "user", "http://evil.example")
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("cross-origin consent=%d", resp.StatusCode)
	}
	deniedForm := url.Values{}
	for key, values := range form {
		deniedForm[key] = append([]string(nil), values...)
	}
	deniedForm.Set("decision", "deny")
	resp = request(http.MethodPost, "/oauth/authorize/consent", deniedForm.Encode(), "user", "http://example.test")
	deniedLocation := resp.Header.Get("Location")
	resp.Body.Close()
	deniedURL, err := url.Parse(deniedLocation)
	if err != nil || resp.StatusCode != 302 || deniedURL.Query().Get("error") != "access_denied" || deniedURL.Query().Get("code") != "" {
		t.Fatalf("denied consent response: %d %q", resp.StatusCode, deniedLocation)
	}
	resp = request(http.MethodPost, "/oauth/authorize/consent", form.Encode(), "user", "http://example.test")
	location := resp.Header.Get("Location")
	resp.Body.Close()
	if resp.StatusCode != 302 {
		t.Fatalf("consent=%d", resp.StatusCode)
	}
	redirect, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	code := redirect.Query().Get("code")
	if code == "" || redirect.Query().Get("state") != "state-1" {
		t.Fatal("missing code or state")
	}
	tokenForm := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {"https://client.example/callback"}, "code_verifier": {verifier}}
	postToken := func(form url.Values) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, server.URL+"/oauth/token", strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetBasicAuth(created.Client.ClientID, created.Secret)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	resp = postToken(tokenForm)
	if resp.StatusCode != 200 {
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("token=%d: %s", resp.StatusCode, data)
	}
	var issued struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Scope   string `json:"scope"`
		Type    string `json:"token_type"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&issued); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if issued.Type != "Bearer" || issued.Scope != ScopeRulebookReadAll || issued.Access == "" || issued.Refresh == "" {
		t.Fatal("bad token response")
	}
	if _, _, err := store.AccessGrant(t.Context(), issued.Access); err != nil {
		t.Fatal(err)
	}
	resp = postToken(tokenForm)
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("code replay=%d", resp.StatusCode)
	}
	revokeForm := url.Values{"token": {issued.Refresh}}
	req, err = http.NewRequest(http.MethodPost, server.URL+"/oauth/revoke", strings.NewReader(revokeForm.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(created.Client.ClientID, created.Secret)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("revoke=%d", resp.StatusCode)
	}
	if _, _, err := store.AccessGrant(t.Context(), issued.Access); err == nil {
		t.Fatal("revoked HTTP token still active")
	}
	req, err = http.NewRequest(http.MethodDelete, server.URL+"/v1/oauth/clients/"+created.Client.ID.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Test-Session", "admin")
	req.Header.Set("X-Test-CSRF", "valid")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("admin revoke=%d", resp.StatusCode)
	}
	resp = request(http.MethodGet, "/oauth/authorize?"+query.Encode(), "", "user", "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("revoked client authorize=%d", resp.StatusCode)
	}
	resp = request(http.MethodGet, "/.well-known/oauth-authorization-server", "", "", "")
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("metadata=%d", resp.StatusCode)
	}
}

func TestPostgresOAuthDynamicClientRegistration(t *testing.T) {
	store, _, policy, service := postgresFixture(t)
	if err := service.ConfigureDynamicRegistration(DynamicRegistrationConfig()); err != nil {
		t.Fatal(err)
	}
	handler := &HTTPServer{Service: service, Store: store, Policy: policy, PublicURL: "http://example.test",
		Browser: func(r *http.Request) (BrowserActor, error) {
			if r.Header.Get("X-Test-Session") == "user" {
				return BrowserActor{UserID: "user-1", CredentialHash: "user-session"}, nil
			}
			return BrowserActor{}, oauthserver.ErrAuthenticationRequired
		},
		SameOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "http://example.test" },
		ValidCSRF:  func(r *http.Request) bool { return r.Header.Get("X-Test-CSRF") == "valid" },
	}
	server := httptest.NewServer(handler.Wrap(http.NotFoundHandler()))
	defer server.Close()
	client := server.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	metaResp, err := client.Get(server.URL + "/.well-known/oauth-authorization-server")
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	if err := json.NewDecoder(metaResp.Body).Decode(&meta); err != nil {
		t.Fatal(err)
	}
	metaResp.Body.Close()
	if meta["registration_endpoint"] != "http://example.test/oauth/register" {
		t.Fatalf("registration_endpoint = %v", meta["registration_endpoint"])
	}

	// Reject untrusted redirect URI with RFC 7591 invalid_redirect_uri.
	badResp, err := client.Post(server.URL+"/oauth/register", "application/json", strings.NewReader(`{"client_name":"Bad","redirect_uris":["http://evil.example/cb"],"token_endpoint_auth_method":"none"}`))
	if err != nil {
		t.Fatal(err)
	}
	var badBody map[string]string
	_ = json.NewDecoder(badResp.Body).Decode(&badBody)
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest || badBody["error"] != "invalid_redirect_uri" {
		t.Fatalf("bad redirect response: %d %v", badResp.StatusCode, badBody)
	}

	// Reject disallowed scope with RFC 7591 invalid_client_metadata.
	badScopeResp, err := client.Post(server.URL+"/oauth/register", "application/json", strings.NewReader(`{"client_name":"Bad","redirect_uris":["http://127.0.0.1:54321/cb"],"token_endpoint_auth_method":"none","scope":"admin.write"}`))
	if err != nil {
		t.Fatal(err)
	}
	var badScopeBody map[string]string
	_ = json.NewDecoder(badScopeResp.Body).Decode(&badScopeBody)
	badScopeResp.Body.Close()
	if badScopeResp.StatusCode != http.StatusBadRequest || badScopeBody["error"] != "invalid_client_metadata" {
		t.Fatalf("bad scope response: %d %v", badScopeResp.StatusCode, badScopeBody)
	}

	// Register a public PKCE MCP client with unknown RFC 7591 metadata and a custom native URI scheme.
	regBody := `{"client_name":"Cursor","redirect_uris":["cursor://anysphere.cursor-mcp/oauth/callback","http://127.0.0.1:54321/cb"],"grant_types":["authorization_code","refresh_token"],"response_types":["code"],"token_endpoint_auth_method":"none","software_id":"cursor-1.0"}`
	regResp, err := client.Post(server.URL+"/oauth/register", "application/json", strings.NewReader(regBody))
	if err != nil {
		t.Fatal(err)
	}
	var registered oauthserver.DynamicClientRegistrationResponse
	if err := json.NewDecoder(regResp.Body).Decode(&registered); err != nil {
		t.Fatal(err)
	}
	regResp.Body.Close()
	if regResp.StatusCode != http.StatusCreated || registered.ClientID == "" || registered.ClientSecret != "" || registered.Scope != ScopeMCPRead {
		t.Fatalf("unexpected DCR response: %d %+v", regResp.StatusCode, registered)
	}

	// Complete authorization_code + PKCE without any client_secret.
	verifier := strings.Repeat("p", 43)
	digest := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(digest[:])
	redirectURI := "cursor://anysphere.cursor-mcp/oauth/callback"
	query := url.Values{"client_id": {registered.ClientID}, "redirect_uri": {redirectURI}, "response_type": {"code"}, "state": {"dcr-state"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}}
	authReq, _ := http.NewRequest(http.MethodGet, server.URL+"/oauth/authorize?"+query.Encode(), nil)
	authReq.Header.Set("X-Test-Session", "user")
	authResp, err := client.Do(authReq)
	if err != nil {
		t.Fatal(err)
	}
	pageBytes, _ := io.ReadAll(authResp.Body)
	authResp.Body.Close()
	if authResp.StatusCode != 200 || !bytes.Contains(pageBytes, []byte("Inspect threads and profiles via MCP")) || !bytes.Contains(pageBytes, []byte("cursor://anysphere.cursor-mcp")) {
		t.Fatalf("unexpected consent page: %d %s", authResp.StatusCode, pageBytes)
	}

	consentForm := url.Values{"client_id": {registered.ClientID}, "redirect_uri": {redirectURI}, "scope": {ScopeMCPRead}, "state": {"dcr-state"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}, "decision": {"allow"}}
	consentReq, _ := http.NewRequest(http.MethodPost, server.URL+"/oauth/authorize/consent", strings.NewReader(consentForm.Encode()))
	consentReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	consentReq.Header.Set("X-Test-Session", "user")
	consentReq.Header.Set("Origin", "http://example.test")
	consentResp, err := client.Do(consentReq)
	if err != nil {
		t.Fatal(err)
	}
	location := consentResp.Header.Get("Location")
	consentResp.Body.Close()
	if consentResp.StatusCode != http.StatusFound {
		t.Fatalf("consent status = %d", consentResp.StatusCode)
	}
	parsedRedirect, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	code := parsedRedirect.Query().Get("code")
	if code == "" || parsedRedirect.Query().Get("state") != "dcr-state" {
		t.Fatalf("bad redirect location: %q", location)
	}

	tokenForm := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirectURI}, "code_verifier": {verifier}, "client_id": {registered.ClientID}}
	tokenResp, err := client.Post(server.URL+"/oauth/token", "application/x-www-form-urlencoded", strings.NewReader(tokenForm.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	var tokens struct {
		Access string `json:"access_token"`
		Scope  string `json:"scope"`
	}
	if err := json.NewDecoder(tokenResp.Body).Decode(&tokens); err != nil {
		t.Fatal(err)
	}
	tokenResp.Body.Close()
	if tokenResp.StatusCode != 200 || tokens.Access == "" || tokens.Scope != ScopeMCPRead {
		t.Fatalf("token response: %d %+v", tokenResp.StatusCode, tokens)
	}
	if userID, grants, err := store.AccessGrant(t.Context(), tokens.Access); err != nil || userID != "user-1" || len(grants) != 1 || grants[0] != ScopeMCPRead {
		t.Fatalf("access grant = (%q, %v, %v)", userID, grants, err)
	}
}

type memoryDCRStore struct {
	oauthserver.Store[string]
	created oauthserver.OAuthClientRegistration[string]
}

func (m *memoryDCRStore) CreateOAuthClient(_ context.Context, input oauthserver.OAuthClientRegistration[string]) (oauthserver.OAuthClientMutationResult, error) {
	m.created = input
	return oauthserver.OAuthClientMutationResult{
		Client: oauthserver.OAuthClient{
			ID:            uuid.New(),
			ClientID:      input.ClientID,
			Name:          input.Name,
			ClientType:    input.ClientType,
			RedirectURIs:  input.RedirectURIs,
			AllowedScopes: input.AllowedScopes,
			HasSecret:     input.ClientSecretHash != "",
		},
		AuthorizationRevision: 1,
	}, nil
}

func TestOAuthHTTPDynamicRegistrationUnit(t *testing.T) {
	loader, err := rbac.NewEmbeddedLoader()
	if err != nil {
		t.Fatal(err)
	}
	policy, err := NewPolicy(loader, func(context.Context, string) ([]string, error) { return []string{"viewer"}, nil }, PilotScopes())
	if err != nil {
		t.Fatal(err)
	}
	store := &memoryDCRStore{}
	service, err := NewService(store, testRevisions{}, policy)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDynamicRegistration(DynamicRegistrationConfig()); err != nil {
		t.Fatal(err)
	}
	handler := &HTTPServer{
		Service:   service,
		Policy:    policy,
		PublicURL: "https://engine.example.test",
		Browser: func(*http.Request) (BrowserActor, error) {
			return BrowserActor{}, oauthserver.ErrAuthenticationRequired
		},
		SameOrigin: func(*http.Request) bool { return false },
		ValidCSRF:  func(*http.Request) bool { return false },
	}
	srv := httptest.NewServer(handler.Wrap(http.NotFoundHandler()))
	defer srv.Close()

	metaResp, err := srv.Client().Get(srv.URL + "/.well-known/oauth-authorization-server")
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	if err := json.NewDecoder(metaResp.Body).Decode(&meta); err != nil {
		t.Fatal(err)
	}
	metaResp.Body.Close()
	if meta["registration_endpoint"] != "https://engine.example.test/oauth/register" {
		t.Fatalf("registration_endpoint = %v", meta["registration_endpoint"])
	}

	regResp, err := srv.Client().Post(srv.URL+"/oauth/register", "application/json", strings.NewReader(`{"client_name":"Claude Code","redirect_uris":["http://127.0.0.1:41234/callback"],"token_endpoint_auth_method":"none","software_id":"claude-code"}`))
	if err != nil {
		t.Fatal(err)
	}
	var reg oauthserver.DynamicClientRegistrationResponse
	if err := json.NewDecoder(regResp.Body).Decode(&reg); err != nil {
		t.Fatal(err)
	}
	regResp.Body.Close()
	if regResp.StatusCode != http.StatusCreated || !strings.HasPrefix(reg.ClientID, "toc_") || reg.ClientSecret != "" || reg.Scope != ScopeMCPRead {
		t.Fatalf("unexpected DCR response: %d %+v", regResp.StatusCode, reg)
	}
	if store.created.Actor.SubjectID != "dynamic_client_registration" {
		t.Fatalf("actor = %q", store.created.Actor.SubjectID)
	}
}
