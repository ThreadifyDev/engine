package app

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/middleware"
	"go.uber.org/zap"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/rbac"
	"threadify-go/shared/registry"
)

type mcpOAuthRegistry struct {
	sharedauth.BrowserRegistry
	origin string
}

func (*mcpOAuthRegistry) Snapshot() (registry.Snapshot, error) { return registry.Snapshot{}, nil }
func (*mcpOAuthRegistry) CompanyID() string                    { return "company" }
func (*mcpOAuthRegistry) AccountID() string                    { return "account" }
func (*mcpOAuthRegistry) OwnerEmail() string                   { return "owner@example.test" }
func (*mcpOAuthRegistry) InstallationID() string               { return "installation" }
func (*mcpOAuthRegistry) BrowserKey() []byte                   { return []byte(strings.Repeat("k", 32)) }
func (r *mcpOAuthRegistry) BrowserOrigin() string              { return r.origin }
func (*mcpOAuthRegistry) IsLicenseKey(key string) bool         { return key == "test-license" }

type mcpOAuthAuth struct{ domain.AuthService }

func (mcpOAuthAuth) VerifyToken(ctx context.Context, token string) (*sharedauth.TokenClaims, error) {
	return sharedauth.VerifyOAuthAccess(ctx, token)
}

type mcpBearerTransport struct {
	base  http.RoundTripper
	token string
}

func (t mcpBearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	copy := r.Clone(r.Context())
	copy.Header.Set("Authorization", "Bearer "+t.token)
	return t.base.RoundTrip(copy)
}

// mcpOAuthFixture is a live Engine OAuth + MCP server backed by a per-test
// PostgreSQL schema. Its client never follows redirects.
type mcpOAuthFixture struct {
	serverURL string
	pool      *pgxpool.Pool
	client    *http.Client
}

func newMCPOAuthFixture(t *testing.T) *mcpOAuthFixture {
	t.Helper()
	dsn := os.Getenv("THREADIFY_AUTH_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set THREADIFY_AUTH_TEST_DATABASE_URL for PostgreSQL OAuth MCP integration test")
	}
	ctx := t.Context()
	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	schema := "mcp_oauth_" + strings.ToLower(strconv.FormatInt(int64(os.Getpid()), 16)) + "_" + strings.ToLower(strconv.FormatInt(time.Now().UnixNano(), 16))
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize())
	require.NoError(t, err)
	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(func() {
		pool.Close()
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
		admin.Close()
	})
	_, err = pool.Exec(ctx, `CREATE TABLE companies(id varchar(255) PRIMARY KEY,name varchar(255) NOT NULL,thread_retention_days int NOT NULL DEFAULT 0,updated_at timestamp NOT NULL DEFAULT NOW());
INSERT INTO companies(id,name) VALUES('company','Test');
CREATE TABLE teams(id varchar(255) PRIMARY KEY,company_id varchar(255) NOT NULL REFERENCES companies(id) ON DELETE CASCADE,name varchar(255) NOT NULL,slug varchar(255) NOT NULL,description text,is_default bool NOT NULL DEFAULT false,created_by varchar(255),deleted_at timestamp,deleted_by varchar(255),created_at timestamp NOT NULL DEFAULT NOW(),updated_at timestamp NOT NULL DEFAULT NOW());
CREATE UNIQUE INDEX idx_teams_slug_active ON teams(slug) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX idx_teams_one_default ON teams((true)) WHERE is_default;
INSERT INTO teams(id,company_id,name,slug,is_default) VALUES('default-team','company','Default','default',true);
CREATE TABLE users(id varchar(255) PRIMARY KEY,company_id varchar(255),team_id varchar(255) NOT NULL DEFAULT 'default-team' REFERENCES teams(id),email varchar(255) UNIQUE NOT NULL,full_name varchar(255),email_verified bool DEFAULT false,onboarding_completed bool DEFAULT false,first_instrumentation_done bool DEFAULT false,last_login_at timestamp,updated_at timestamp NOT NULL DEFAULT NOW());
CREATE TABLE service_accounts(id varchar(255) PRIMARY KEY,company_id varchar(255),team_id varchar(255) NOT NULL DEFAULT 'default-team' REFERENCES teams(id),name text,is_active bool DEFAULT true,updated_at timestamp NOT NULL DEFAULT NOW());
CREATE TABLE user_roles(principal_id varchar(255),principal_type varchar(50),role_name varchar(100),assigned_by varchar(255),PRIMARY KEY(principal_id,role_name));
CREATE TABLE api_keys(id varchar(255) PRIMARY KEY,company_id varchar(255),user_id varchar(255),service_account_id varchar(255),key_hash varchar(255) UNIQUE,is_active bool DEFAULT true,revoked_at timestamp,expires_at timestamp);`)
	require.NoError(t, err)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	server := httptest.NewUnstartedServer(nil)
	serverURL := "http://" + server.Listener.Addr().String()
	port := server.Listener.Addr().(*net.TCPAddr).Port
	runtime := &mcpOAuthRegistry{origin: serverURL}
	browser, err := sharedauth.NewBrowserService(ctx, pool, runtime)
	require.NoError(t, err)
	sharedauth.SetBrowserService(browser)
	t.Cleanup(func() { sharedauth.SetBrowserService(nil) })
	loader, err := rbac.NewEmbeddedLoader()
	require.NoError(t, err)
	settings := &config.Config{}
	settings.Server.Port = port
	settings.Server.PublicURL = serverURL
	authService := mcpOAuthAuth{}
	router.POST("/graphql", middleware.AuthMiddleware(authService, middleware.AuthJWT), func(c *gin.Context) {
		c.JSON(200, gin.H{"data": gin.H{"threads": gin.H{"threads": []any{}, "totalCount": 0}}})
	})
	mcpGroup := router.Group("/mcp")
	metadataURL := serverURL + "/.well-known/oauth-protected-resource/mcp"
	mcpGroup.Use(func(c *gin.Context) {
		c.Set("oauth_resource_metadata", metadataURL)
		c.Next()
	})
	mcpGroup.Use(middleware.AuthMiddleware(authService, middleware.AuthDual))
	require.NoError(t, mountMCPServer(mcpGroup, settings, zap.NewNop()))
	wrapped, err := browser.OAuthServer(ctx, loader, serverURL, browser.Wrap(router))
	require.NoError(t, err)
	server.Config.Handler = wrapped
	server.Start()
	t.Cleanup(server.Close)
	client := server.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &mcpOAuthFixture{serverURL: serverURL, pool: pool, client: client}
}

func TestMCPConnectWithOAuthAuthorizationCode(t *testing.T) {
	ctx := t.Context()
	f := newMCPOAuthFixture(t)
	serverURL, pool, client := f.serverURL, f.pool, f.client

	request := func(method, path, body, contentType string, cookies []*http.Cookie, csrf string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, serverURL+path, strings.NewReader(body))
		require.NoError(t, err)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if cookies != nil {
			for _, cookie := range cookies {
				req.AddCookie(cookie)
			}
		}
		if csrf != "" {
			req.Header.Set(sharedauth.BrowserCSRFHeader, csrf)
		}
		if method == http.MethodPost {
			req.Header.Set("Origin", serverURL)
		}
		resp, err := client.Do(req)
		require.NoError(t, err)
		return resp
	}
	login := request("POST", "/auth/api-key/exchange", `{"api_key":"test-license"}`, "application/json", nil, "")
	require.Equal(t, 200, login.StatusCode)
	cookies := login.Cookies()
	login.Body.Close()
	var csrf string
	for _, cookie := range cookies {
		if strings.Contains(cookie.Name, "csrf") {
			csrf = cookie.Value
		}
	}
	require.NotEmpty(t, csrf)
	registration := `{"name":"Threadify MCP test","client_type":"confidential","redirect_uris":["https://client.example/callback"],"allowed_scopes":["query.execution.read"]}`
	resp := request("POST", "/v1/oauth/clients", registration, "application/json", cookies, csrf)
	require.Equal(t, 201, resp.StatusCode)
	var created struct {
		Client struct {
			ID string `json:"ClientID"`
		} `json:"client"`
		Secret string `json:"client_secret"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&created))
	resp.Body.Close()
	require.NotEmpty(t, created.Client.ID)
	verifier := strings.Repeat("v", 43)
	digest := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(digest[:])
	values := url.Values{"client_id": {created.Client.ID}, "redirect_uri": {"https://client.example/callback"}, "response_type": {"code"}, "scope": {"query.execution.read"}, "state": {"mcp-state"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}}
	resp = request("GET", "/oauth/authorize?"+values.Encode(), "", "", cookies, "")
	require.Equal(t, 200, resp.StatusCode)
	resp.Body.Close()
	values.Set("decision", "allow")
	resp = request("POST", "/oauth/authorize/consent", values.Encode(), "application/x-www-form-urlencoded", cookies, csrf)
	require.Equal(t, 302, resp.StatusCode)
	redirect, err := url.Parse(resp.Header.Get("Location"))
	require.NoError(t, err)
	code := redirect.Query().Get("code")
	require.NotEmpty(t, code)
	resp.Body.Close()
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {"https://client.example/callback"}, "code_verifier": {verifier}}
	tokenReq, err := http.NewRequest("POST", serverURL+"/oauth/token", strings.NewReader(form.Encode()))
	require.NoError(t, err)
	tokenReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokenReq.SetBasicAuth(created.Client.ID, created.Secret)
	resp, err = client.Do(tokenReq)
	require.NoError(t, err)
	require.Equal(t, 200, resp.StatusCode)
	var tokens struct {
		Access string `json:"access_token"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&tokens))
	resp.Body.Close()
	require.NotEmpty(t, tokens.Access)

	resp = request("GET", "/.well-known/oauth-protected-resource/mcp", "", "", nil, "")
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, 200, resp.StatusCode)
	require.Contains(t, string(body), serverURL+"/mcp")
	require.Contains(t, string(body), "query.execution.read")
	resp = request("POST", "/mcp", `{ "jsonrpc":"2.0", "id":1, "method":"initialize", "params":{} }`, "application/json", nil, "")
	require.Equal(t, 401, resp.StatusCode)
	require.Contains(t, resp.Header.Get("WWW-Authenticate"), "/.well-known/oauth-protected-resource/mcp")
	resp.Body.Close()
	resp = request("POST", "/mcp", `{ "jsonrpc":"2.0", "id":2, "method":"server/discover", "params":{} }`, "application/json", nil, "")
	require.Equal(t, 401, resp.StatusCode)
	require.Contains(t, resp.Header.Get("WWW-Authenticate"), "/.well-known/oauth-protected-resource/mcp")
	resp.Body.Close()

	mcpClient := mcp.NewClient(&mcp.Implementation{Name: "oauth-test", Version: "1.0.0"}, nil)
	transport := &mcp.StreamableClientTransport{Endpoint: serverURL + "/mcp", HTTPClient: &http.Client{Transport: mcpBearerTransport{base: http.DefaultTransport, token: tokens.Access}}, DisableStandaloneSSE: true}
	session, err := mcpClient.Connect(ctx, transport, nil)
	require.NoError(t, err)
	defer session.Close()
	listed, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	var found bool
	for _, tool := range listed.Tools {
		if tool.Name == "search_threads" {
			found = true
		}
	}
	require.True(t, found)
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "search_threads", Arguments: map[string]any{"limit": 1}})
	require.NoError(t, err)
	require.False(t, result.IsError)
	require.Contains(t, result.Content[0].(*mcp.TextContent).Text, "totalCount")

	mutationReq, err := http.NewRequest("POST", serverURL+"/graphql", strings.NewReader(`{"query":"mutation { deleteAllRulebooks }"}`))
	require.NoError(t, err)
	mutationReq.Header.Set("Authorization", "Bearer "+tokens.Access)
	resp, err = client.Do(mutationReq)
	require.NoError(t, err)
	require.Equal(t, 401, resp.StatusCode)
	resp.Body.Close()
	_, err = pool.Exec(ctx, `DELETE FROM user_roles WHERE role_name='admin'`)
	require.NoError(t, err)
	// Under MCP 2026-07-28 (SEP-2549), ClientSession caches tools/list for the
	// server's private TTL (5m), so verify live revocation against both an
	// uncached tool call and a fresh HTTP tools/list request to the server.
	_, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "search_threads", Arguments: map[string]any{"limit": 1}})
	require.Error(t, err)
	revokedListReq, err := http.NewRequest("POST", serverURL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"tools/list","params":{}}`))
	require.NoError(t, err)
	revokedListReq.Header.Set("Authorization", "Bearer "+tokens.Access)
	revokedListReq.Header.Set("Content-Type", "application/json")
	revokedListReq.Header.Set("Accept", "application/json, text/event-stream")
	resp, err = client.Do(revokedListReq)
	require.NoError(t, err)
	require.Equal(t, 401, resp.StatusCode)
	resp.Body.Close()
}

func TestMCPConnectWithDynamicClientRegistration(t *testing.T) {
	ctx := t.Context()
	f := newMCPOAuthFixture(t)
	serverURL, httpClient := f.serverURL, f.client

	// 1. Discover protected resource metadata -> authorization server metadata -> registration_endpoint.
	metaResp, err := httpClient.Get(serverURL + "/.well-known/oauth-authorization-server")
	require.NoError(t, err)
	var asMeta struct {
		RegistrationEndpoint string `json:"registration_endpoint"`
	}
	require.NoError(t, json.NewDecoder(metaResp.Body).Decode(&asMeta))
	metaResp.Body.Close()
	require.Equal(t, serverURL+"/oauth/register", asMeta.RegistrationEndpoint)

	// 2. Dynamically register a public PKCE MCP client with no admin credentials.
	dcrResp, err := httpClient.Post(asMeta.RegistrationEndpoint, "application/json", strings.NewReader(`{"client_name":"Claude Code","redirect_uris":["http://127.0.0.1:54321/callback"],"grant_types":["authorization_code","refresh_token"],"response_types":["code"],"token_endpoint_auth_method":"none"}`))
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, dcrResp.StatusCode)
	var dcr struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		Scope        string `json:"scope"`
	}
	require.NoError(t, json.NewDecoder(dcrResp.Body).Decode(&dcr))
	dcrResp.Body.Close()
	require.NotEmpty(t, dcr.ClientID)
	require.Empty(t, dcr.ClientSecret)
	require.Equal(t, "query.execution.read", dcr.Scope)

	// 3. Sign in as a human browser user and approve the dynamically registered client.
	loginReq, err := http.NewRequest(http.MethodPost, serverURL+"/auth/api-key/exchange", strings.NewReader(`{"api_key":"test-license"}`))
	require.NoError(t, err)
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("Origin", serverURL)
	loginResp, err := httpClient.Do(loginReq)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, loginResp.StatusCode)
	cookies := loginResp.Cookies()
	loginResp.Body.Close()

	verifier := strings.Repeat("d", 43)
	digest := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(digest[:])
	values := url.Values{"client_id": {dcr.ClientID}, "redirect_uri": {"http://127.0.0.1:54321/callback"}, "response_type": {"code"}, "scope": {dcr.Scope}, "state": {"dcr-mcp"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}}
	consentValues := url.Values{}
	for k, v := range values {
		consentValues[k] = v
	}
	consentValues.Set("decision", "allow")
	consentReq, err := http.NewRequest(http.MethodPost, serverURL+"/oauth/authorize/consent", strings.NewReader(consentValues.Encode()))
	require.NoError(t, err)
	consentReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	consentReq.Header.Set("Origin", serverURL)
	for _, c := range cookies {
		consentReq.AddCookie(c)
	}
	consentResp, err := httpClient.Do(consentReq)
	require.NoError(t, err)
	require.Equal(t, http.StatusFound, consentResp.StatusCode)
	redirect, err := url.Parse(consentResp.Header.Get("Location"))
	require.NoError(t, err)
	consentResp.Body.Close()

	// 4. Exchange code with PKCE only (no client_secret) and connect MCP client.
	form := url.Values{"grant_type": {"authorization_code"}, "code": {redirect.Query().Get("code")}, "redirect_uri": {"http://127.0.0.1:54321/callback"}, "code_verifier": {verifier}, "client_id": {dcr.ClientID}}
	tokenResp, err := httpClient.Post(serverURL+"/oauth/token", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, tokenResp.StatusCode)
	var tokens struct {
		Access string `json:"access_token"`
	}
	require.NoError(t, json.NewDecoder(tokenResp.Body).Decode(&tokens))
	tokenResp.Body.Close()
	require.NotEmpty(t, tokens.Access)

	mcpClient := mcp.NewClient(&mcp.Implementation{Name: "dcr-oauth-test", Version: "1.0.0"}, nil)
	transport := &mcp.StreamableClientTransport{Endpoint: serverURL + "/mcp", HTTPClient: &http.Client{Transport: mcpBearerTransport{base: http.DefaultTransport, token: tokens.Access}}, DisableStandaloneSSE: true}
	session, err := mcpClient.Connect(ctx, transport, nil)
	require.NoError(t, err)
	defer session.Close()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "search_threads", Arguments: map[string]any{"limit": 1}})
	require.NoError(t, err)
	require.False(t, result.IsError)
	require.Contains(t, result.Content[0].(*mcp.TextContent).Text, "totalCount")
}
