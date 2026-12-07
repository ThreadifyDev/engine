package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	defaultFusedClientTimeout = 15 * time.Second
	maxFusedOpenAPIBytes      = 16 << 20 // 16 MiB matching Fused CLI cap
)

var defaultFusedHTTPTransport = &http.Transport{
	DialContext: (&net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext,
	ForceAttemptHTTP2:     true,
	MaxIdleConns:          128,
	MaxIdleConnsPerHost:   32,
	IdleConnTimeout:       90 * time.Second,
	TLSHandshakeTimeout:   10 * time.Second,
	ExpectContinueTimeout: 1 * time.Second,
}

// DefaultFusedOAuthScopes lists the explicit Fused permissions needed to discover
// SDK, REST API (`generate: false`), and Unified App families, export OpenAPI contracts,
// and mint permanent app-family execution tokens.
var DefaultFusedOAuthScopes = []string{
	"app.sdk.read",
	"app.sdk.tokens.manage",
	"app.api.read",
	"app.api.tokens.manage",
	"app.unified_app.read",
	"app.unified_app.tokens.manage",
}

// FusedClient communicates with a customer's Fused Engine over HTTPS/HTTP.
type FusedClient struct {
	httpClient *http.Client
}

func NewFusedClient(httpClient *http.Client) *FusedClient {
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout:   defaultFusedClientTimeout,
			Transport: defaultFusedHTTPTransport,
		}
	}
	return &FusedClient{httpClient: httpClient}
}

// NormalizeFusedEngineURL validates and normalizes a Fused Engine HTTP origin.
func NormalizeFusedEngineURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("engineUrl is required")
	}
	u, err := url.Parse(trimmed)
	if err != nil || !u.IsAbs() || u.Hostname() == "" {
		return "", errors.New("engineUrl must be an absolute http:// or https:// URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("engineUrl scheme must be http or https")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("engineUrl must not contain credentials, query parameters, or fragments")
	}
	cleanPath := strings.TrimRight(u.Path, "/")
	u.Path = cleanPath
	u.RawPath = ""
	return strings.TrimRight(u.String(), "/"), nil
}

// NormalizeFusedGRPCURL validates an optional Fused Engine gRPC endpoint.
func NormalizeFusedGRPCURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if !strings.Contains(trimmed, "://") {
		// Support bare host:port by normalizing loopback to grpc:// and remote hosts to grpcs://.
		host, _, splitErr := net.SplitHostPort(trimmed)
		if splitErr != nil {
			host = trimmed
		}
		if host == "localhost" || strings.HasPrefix(host, "127.") || host == "::1" || host == "[::1]" {
			trimmed = "grpc://" + trimmed
		} else {
			trimmed = "grpcs://" + trimmed
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Hostname() == "" {
		return "", errors.New("grpcUrl must be a valid host:port or grpc(s):// origin")
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "grpc", "grpcs", "http", "https":
	default:
		return "", errors.New("grpcUrl scheme must be grpc, grpcs, http, or https")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("grpcUrl must not contain credentials, query parameters, or fragments")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

type FusedPKCEAuthorizeArtifact struct {
	AuthorizeURL string
	State        string
	CodeVerifier string
}

type FusedDynamicClientRegistration struct {
	ClientID          string `json:"client_id"`
	ClientSecret      string `json:"client_secret"`
	ClientIDExpiresAt string `json:"client_id_expires_at,omitempty"`
}

// RegisterDynamicOAuthClient calls Fused Engine's unauthenticated `POST {engineUrl}/oauth/register`
// endpoint to mint a short-lived confidential OAuth client pair bound to `redirectURI` before redirecting
// the user to Fused's browser consent screen.
func (c *FusedClient) RegisterDynamicOAuthClient(ctx context.Context, engineOrigin, redirectURI, clientName string, scopes []string) (*FusedDynamicClientRegistration, error) {
	origin, err := NormalizeFusedEngineURL(engineOrigin)
	if err != nil {
		return nil, err
	}
	redirectURI = strings.TrimSpace(redirectURI)
	if redirectURI == "" {
		return nil, errors.New("redirectUri is required for dynamic OAuth registration")
	}
	if strings.TrimSpace(clientName) == "" {
		clientName = "Threadify"
	}
	if len(scopes) == 0 {
		scopes = DefaultFusedOAuthScopes
	}
	reqBody, err := json.Marshal(map[string]any{
		"name":         strings.TrimSpace(clientName),
		"redirect_uri": redirectURI,
		"scopes":       scopes,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/oauth/register", bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach Fused Engine OAuth registration at %s: %w", origin, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errText := extractFusedErrorText(raw)
		return nil, fmt.Errorf("Fused dynamic OAuth client registration failed (%d): %s", resp.StatusCode, errText)
	}
	var reg FusedDynamicClientRegistration
	if err := json.Unmarshal(raw, &reg); err != nil {
		return nil, fmt.Errorf("invalid Fused OAuth registration response: %w", err)
	}
	if strings.TrimSpace(reg.ClientID) == "" || strings.TrimSpace(reg.ClientSecret) == "" {
		return nil, errors.New("Fused OAuth registration returned incomplete client credentials")
	}
	return &reg, nil
}

// BuildPKCEAuthorizeURL creates an OAuth 2.0 S256 PKCE authorization request for a Fused Engine.
func BuildPKCEAuthorizeURL(engineOrigin, clientID, redirectURI string, scopes []string) (FusedPKCEAuthorizeArtifact, error) {
	origin, err := NormalizeFusedEngineURL(engineOrigin)
	if err != nil {
		return FusedPKCEAuthorizeArtifact{}, err
	}
	clientID = strings.TrimSpace(clientID)
	if clientID == "" {
		return FusedPKCEAuthorizeArtifact{}, errors.New("clientId is required")
	}
	redirectURI = strings.TrimSpace(redirectURI)
	if redirectURI == "" {
		return FusedPKCEAuthorizeArtifact{}, errors.New("redirectUri is required")
	}
	if len(scopes) == 0 {
		scopes = DefaultFusedOAuthScopes
	}
	state, err := randomURLSafeToken(24)
	if err != nil {
		return FusedPKCEAuthorizeArtifact{}, err
	}
	verifier, err := randomURLSafeToken(48)
	if err != nil {
		return FusedPKCEAuthorizeArtifact{}, err
	}
	challengeSum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(challengeSum[:])

	params := url.Values{}
	params.Set("response_type", "code")
	params.Set("client_id", clientID)
	params.Set("redirect_uri", redirectURI)
	params.Set("scope", strings.Join(scopes, " "))
	params.Set("state", state)
	params.Set("code_challenge", challenge)
	params.Set("code_challenge_method", "S256")

	return FusedPKCEAuthorizeArtifact{
		AuthorizeURL: origin + "/oauth/authorize?" + params.Encode(),
		State:        state,
		CodeVerifier: verifier,
	}, nil
}

type FusedOAuthTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
}

// ExchangeOAuthCode exchanges an OAuth authorization code + PKCE verifier at `{engineUrl}/oauth/token`.
func (c *FusedClient) ExchangeOAuthCode(ctx context.Context, engineOrigin, clientID, clientSecret, redirectURI, code, codeVerifier string) (*FusedOAuthTokenResponse, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", strings.TrimSpace(code))
	form.Set("redirect_uri", strings.TrimSpace(redirectURI))
	form.Set("code_verifier", strings.TrimSpace(codeVerifier))
	return c.postOAuthToken(ctx, engineOrigin, clientID, clientSecret, form)
}

// RefreshOAuthToken exchanges a refresh token for a fresh access token at `{engineUrl}/oauth/token`.
func (c *FusedClient) RefreshOAuthToken(ctx context.Context, engineOrigin, clientID, clientSecret, refreshToken string) (*FusedOAuthTokenResponse, error) {
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", strings.TrimSpace(refreshToken))
	return c.postOAuthToken(ctx, engineOrigin, clientID, clientSecret, form)
}

func (c *FusedClient) postOAuthToken(ctx context.Context, engineOrigin, clientID, clientSecret string, form url.Values) (*FusedOAuthTokenResponse, error) {
	origin, err := NormalizeFusedEngineURL(engineOrigin)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(clientSecret) == "" {
		form.Set("client_id", strings.TrimSpace(clientID))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if strings.TrimSpace(clientSecret) != "" {
		req.SetBasicAuth(strings.TrimSpace(clientID), strings.TrimSpace(clientSecret))
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fused oauth token request failed: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errPayload struct {
			Error            string `json:"error"`
			ErrorDescription string `json:"error_description"`
		}
		_ = json.Unmarshal(body, &errPayload)
		msg := strings.TrimSpace(errPayload.ErrorDescription)
		if msg == "" {
			msg = strings.TrimSpace(errPayload.Error)
		}
		if msg == "" {
			msg = fmt.Sprintf("Fused OAuth token exchange failed (%d)", resp.StatusCode)
		}
		return nil, errors.New(msg)
	}
	var tok FusedOAuthTokenResponse
	if err := json.Unmarshal(body, &tok); err != nil {
		return nil, fmt.Errorf("invalid Fused OAuth token response: %w", err)
	}
	if strings.TrimSpace(tok.AccessToken) == "" {
		return nil, errors.New("Fused OAuth server returned an empty access_token")
	}
	return &tok, nil
}

type FusedAppFamilyItem struct {
	AppFamilyID     string `json:"app_family_id"`
	Name            string `json:"name"`
	Kind            string `json:"kind"`
	DeliveryMode    string `json:"delivery_mode,omitempty"`
	TargetLanguage  string `json:"target_language,omitempty"`
	VersionCount    int    `json:"version_count"`
	LatestVersion   string `json:"latest_version,omitempty"`
	LatestVersionID string `json:"latest_version_id,omitempty"`
	LatestStatus    string `json:"latest_status,omitempty"`
}

type FusedAppVersionItem struct {
	AppFamilyID  string `json:"app_family_id"`
	AppID        string `json:"app_id"`
	Name         string `json:"name"`
	Version      string `json:"version"`
	Kind         string `json:"kind"`
	DeliveryMode string `json:"delivery_mode,omitempty"`
	Status       string `json:"status"`
	CreatedAt    string `json:"created_at"`
}

// ListAppFamilies queries Fused Engine's `/engine/graphql` for authorized SDK/API/Unified App families.
func (c *FusedClient) ListAppFamilies(ctx context.Context, engineOrigin, accessToken string) ([]FusedAppFamilyItem, error) {
	const query = `query ListFusedApps($limit: Int, $offset: Int) {
		appFamilies(limit: $limit, offset: $offset) {
			items {
				app_family_id
				name
				kind
				delivery_mode
				target_language
				version_count
				latest_version
				latest_version_id
				latest_status
			}
			total
		}
	}`
	var out struct {
		AppFamilies struct {
			Items []FusedAppFamilyItem `json:"items"`
			Total int                  `json:"total"`
		} `json:"appFamilies"`
	}
	if err := c.graphql(ctx, engineOrigin, accessToken, query, map[string]any{"limit": 100, "offset": 0}, &out); err != nil {
		return nil, err
	}
	// Filter to SDK / Unified App families (exclude pure hosted MCP if not executable via /v1/apps/{id}/executions).
	filtered := make([]FusedAppFamilyItem, 0, len(out.AppFamilies.Items))
	for _, it := range out.AppFamilies.Items {
		if it.Kind == "mcp" {
			continue
		}
		filtered = append(filtered, it)
	}
	return filtered, nil
}

// ListAppVersions queries Fused Engine's `/engine/graphql` for immutable versions of one app family.
func (c *FusedClient) ListAppVersions(ctx context.Context, engineOrigin, accessToken, appFamilyID string) ([]FusedAppVersionItem, error) {
	const query = `query ListFusedAppVersions($familyId: String!) {
		appVersions(app_family_id: $familyId) {
			app_family_id
			app_id
			name
			version
			kind
			delivery_mode
			status
			created_at
		}
	}`
	var out struct {
		AppVersions []FusedAppVersionItem `json:"appVersions"`
	}
	if err := c.graphql(ctx, engineOrigin, accessToken, query, map[string]any{"familyId": strings.TrimSpace(appFamilyID)}, &out); err != nil {
		return nil, err
	}
	if out.AppVersions == nil {
		return []FusedAppVersionItem{}, nil
	}
	return out.AppVersions, nil
}

// ResolveAppFamilyReference resolves a Fused app name or UUID to its authoritative app_family_id.
func (c *FusedClient) ResolveAppFamilyReference(ctx context.Context, engineOrigin, accessToken, reference, kind string) (string, error) {
	if strings.TrimSpace(kind) == "" {
		kind = "sdk"
	}
	const query = `query ResolveAppFamilyReference($reference: String!, $kind: String!) {
		appFamilyReference(reference: $reference, kind: $kind) { id kind }
	}`
	var out struct {
		AppFamilyReference *struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
		} `json:"appFamilyReference"`
	}
	if err := c.graphql(ctx, engineOrigin, accessToken, query, map[string]any{
		"reference": strings.TrimSpace(reference),
		"kind":      strings.TrimSpace(kind),
	}, &out); err != nil {
		return "", err
	}
	if out.AppFamilyReference == nil || strings.TrimSpace(out.AppFamilyReference.ID) == "" {
		return "", fmt.Errorf("no Fused %s app matches %q", kind, reference)
	}
	return strings.TrimSpace(out.AppFamilyReference.ID), nil
}

type FusedMintedToken struct {
	ID          string   `json:"id"`
	AppFamilyID string   `json:"app_family_id"`
	Name        string   `json:"name"`
	Token       string   `json:"token"`
	Allow       []string `json:"allow"`
	CreatedAt   string   `json:"created_at"`
}

// MintAppExecutionToken calls `POST {engineUrl}/workspace/app-tokens?app_family_id=...`
// to mint an SDK/App-family execution token (returned once by Fused Engine).
func (c *FusedClient) MintAppExecutionToken(ctx context.Context, engineOrigin, accessToken, appFamilyID, labelPrefix string) (*FusedMintedToken, error) {
	origin, err := NormalizeFusedEngineURL(engineOrigin)
	if err != nil {
		return nil, err
	}
	suffix, _ := randomURLSafeToken(4)
	if strings.TrimSpace(labelPrefix) == "" {
		labelPrefix = "threadify"
	}
	tokenName := fmt.Sprintf("%s-%s", strings.ToLower(strings.TrimSpace(labelPrefix)), strings.ToLower(strings.TrimRight(suffix, "_-")))
	bodyBytes, _ := json.Marshal(map[string]any{"name": tokenName})

	q := url.Values{}
	q.Set("app_family_id", strings.TrimSpace(appFamilyID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/workspace/app-tokens?"+q.Encode(), bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(accessToken))

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to reach Fused Engine token endpoint: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("failed to mint Fused execution token (%d): %s", resp.StatusCode, extractFusedErrorText(raw))
	}
	var minted FusedMintedToken
	if err := json.Unmarshal(raw, &minted); err != nil {
		return nil, fmt.Errorf("invalid Fused app token response: %w", err)
	}
	if strings.TrimSpace(minted.Token) == "" {
		return nil, errors.New("Fused Engine returned an empty execution token")
	}
	return &minted, nil
}

// FusedAppServiceSummary describes an integration service enabled on a Fused App version,
// including any inbound provider webhooks selected on that service.
type FusedAppServiceSummary struct {
	ServiceID        string   `json:"serviceId,omitempty"`
	ServiceSlug      string   `json:"service"`
	ServiceName      string   `json:"serviceName,omitempty"`
	EndpointCount    int      `json:"endpointCount"`
	WebhookCount     int      `json:"webhookCount"`
	WebhookSelectAll bool     `json:"webhookSelectAll,omitempty"`
	Webhooks         []string `json:"webhooks"`
}

// FusedDiscoveredWebhook describes one inbound provider webhook enabled on a Fused App version.
type FusedDiscoveredWebhook struct {
	ServiceID   string `json:"serviceId,omitempty"`
	ServiceSlug string `json:"service"`
	ServiceName string `json:"serviceName,omitempty"`
	Event       string `json:"event"`
	SelectAll   bool   `json:"selectAll,omitempty"`
}

// FusedAppDiscovery holds all enabled services and inbound provider webhooks discovered on a Fused App version.
type FusedAppDiscovery struct {
	Services []FusedAppServiceSummary `json:"services"`
	Webhooks []FusedDiscoveredWebhook `json:"webhooks"`
}

// FetchAppDiscovery queries Fused Engine's `/engine/graphql` (`app` + `appServices`) to discover
// enabled services and inbound provider webhooks attached to an immutable Fused App version.
func (c *FusedClient) FetchAppDiscovery(ctx context.Context, engineOrigin, accessToken, appID string) (*FusedAppDiscovery, error) {
	const query = `query InspectFusedAppWebhooks($appId: String!) {
		app(app_id: $appId) {
			selections {
				service_id
				webhook_names
				webhook_select_all
			}
		}
		appServices(app_id: $appId) {
			service_id
			service_slug
			service_name
			endpoint_count
			webhook_count
		}
	}`
	var out struct {
		App *struct {
			Selections []struct {
				ServiceID        string   `json:"service_id"`
				WebhookNames     []string `json:"webhook_names"`
				WebhookSelectAll bool     `json:"webhook_select_all"`
			} `json:"selections"`
		} `json:"app"`
		AppServices []struct {
			ServiceID     string `json:"service_id"`
			ServiceSlug   string `json:"service_slug"`
			ServiceName   string `json:"service_name"`
			EndpointCount int    `json:"endpoint_count"`
			WebhookCount  int    `json:"webhook_count"`
		} `json:"appServices"`
	}
	if err := c.graphql(ctx, engineOrigin, accessToken, query, map[string]any{"appId": strings.TrimSpace(appID)}, &out); err != nil {
		return nil, err
	}

	svcMap := make(map[string]*FusedAppServiceSummary, len(out.AppServices))
	svcOrder := make([]string, 0, len(out.AppServices))
	for _, svc := range out.AppServices {
		id := strings.TrimSpace(svc.ServiceID)
		slug := strings.TrimSpace(svc.ServiceSlug)
		if slug == "" {
			slug = id
		}
		if slug == "" {
			continue
		}
		item := &FusedAppServiceSummary{
			ServiceID:     id,
			ServiceSlug:   slug,
			ServiceName:   strings.TrimSpace(svc.ServiceName),
			EndpointCount: svc.EndpointCount,
			WebhookCount:  svc.WebhookCount,
			Webhooks:      []string{},
		}
		key := id
		if key == "" {
			key = slug
		}
		svcMap[key] = item
		svcOrder = append(svcOrder, key)
	}

	var webhooks []FusedDiscoveredWebhook
	seenWebhook := map[string]bool{}
	if out.App != nil {
		for _, sel := range out.App.Selections {
			svcID := strings.TrimSpace(sel.ServiceID)
			svcEntry := svcMap[svcID]
			if svcEntry == nil && svcID != "" {
				svcEntry = &FusedAppServiceSummary{
					ServiceID:   svcID,
					ServiceSlug: svcID,
					Webhooks:    []string{},
				}
				svcMap[svcID] = svcEntry
				svcOrder = append(svcOrder, svcID)
			}
			slug := svcID
			svcName := ""
			if svcEntry != nil {
				slug = svcEntry.ServiceSlug
				svcName = svcEntry.ServiceName
				if sel.WebhookSelectAll {
					svcEntry.WebhookSelectAll = true
				}
			}
			seenSvcEvent := map[string]bool{}
			if svcEntry != nil {
				for _, existingEv := range svcEntry.Webhooks {
					seenSvcEvent[strings.ToLower(existingEv)] = true
				}
			}
			for _, rawName := range sel.WebhookNames {
				ev := strings.TrimSpace(rawName)
				if ev == "" {
					continue
				}
				if svcEntry != nil && !seenSvcEvent[strings.ToLower(ev)] {
					seenSvcEvent[strings.ToLower(ev)] = true
					svcEntry.Webhooks = append(svcEntry.Webhooks, ev)
				}
				key := strings.ToLower(slug + "." + ev)
				if seenWebhook[key] {
					continue
				}
				seenWebhook[key] = true
				webhooks = append(webhooks, FusedDiscoveredWebhook{
					ServiceID:   svcID,
					ServiceSlug: slug,
					ServiceName: svcName,
					Event:       ev,
				})
			}
			if sel.WebhookSelectAll && len(sel.WebhookNames) == 0 {
				key := strings.ToLower(slug + ".*")
				if !seenWebhook[key] {
					seenWebhook[key] = true
					webhooks = append(webhooks, FusedDiscoveredWebhook{
						ServiceID:   svcID,
						ServiceSlug: slug,
						ServiceName: svcName,
						Event:       "*",
						SelectAll:   true,
					})
				}
			}
			if svcEntry != nil && len(svcEntry.Webhooks) > svcEntry.WebhookCount {
				svcEntry.WebhookCount = len(svcEntry.Webhooks)
			}
		}
	}

	services := make([]FusedAppServiceSummary, 0, len(svcOrder))
	for _, k := range svcOrder {
		if item := svcMap[k]; item != nil {
			sort.Strings(item.Webhooks)
			services = append(services, *item)
		}
	}
	sort.Slice(services, func(i, j int) bool {
		return services[i].ServiceSlug < services[j].ServiceSlug
	})
	sort.Slice(webhooks, func(i, j int) bool {
		if webhooks[i].ServiceSlug != webhooks[j].ServiceSlug {
			return webhooks[i].ServiceSlug < webhooks[j].ServiceSlug
		}
		return webhooks[i].Event < webhooks[j].Event
	})
	if webhooks == nil {
		webhooks = []FusedDiscoveredWebhook{}
	}
	return &FusedAppDiscovery{
		Services: services,
		Webhooks: webhooks,
	}, nil
}

// FetchAppWebhooks returns inbound provider webhooks attached to an immutable Fused App version.
func (c *FusedClient) FetchAppWebhooks(ctx context.Context, engineOrigin, accessToken, appID string) ([]FusedDiscoveredWebhook, error) {
	disc, err := c.FetchAppDiscovery(ctx, engineOrigin, accessToken, appID)
	if err != nil {
		return nil, err
	}
	return disc.Webhooks, nil
}

// FetchAppOpenAPI calls `GET {engineUrl}/apps/{appID}/openapi` with the management OAuth token.
func (c *FusedClient) FetchAppOpenAPI(ctx context.Context, engineOrigin, accessToken, appID string) (json.RawMessage, error) {
	origin, err := NormalizeFusedEngineURL(engineOrigin)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/apps/"+url.PathEscape(strings.TrimSpace(appID))+"/openapi", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if strings.TrimSpace(accessToken) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(accessToken))
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch Fused OpenAPI contract: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxFusedOpenAPIBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxFusedOpenAPIBytes {
		return nil, errors.New("Fused OpenAPI document exceeds 16 MiB limit")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Fused OpenAPI export failed (%d): %s", resp.StatusCode, extractFusedErrorText(raw))
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("Fused OpenAPI export was not JSON: %w", err)
	}
	if grpcHdr := strings.TrimSpace(resp.Header.Get("X-Fused-GRPC-URL")); grpcHdr != "" {
		if _, exists := doc["x-fused-grpc-url"]; !exists {
			doc["x-fused-grpc-url"] = grpcHdr
		}
	}
	normalized, _ := json.Marshal(doc)
	return json.RawMessage(normalized), nil
}

// VerifyRuntimeExecutionAuth probes `POST {engineUrl}/v1/apps/{appID}/executions` with a non-mutating
// sentinel operation to verify reachability, TLS, app version availability, and execution token validity
// without triggering any provider call.
func (c *FusedClient) VerifyRuntimeExecutionAuth(ctx context.Context, engineOrigin, appID, executionToken string) error {
	origin, err := NormalizeFusedEngineURL(engineOrigin)
	if err != nil {
		return err
	}
	if strings.TrimSpace(appID) == "" {
		return errors.New("activeVersionId is required")
	}
	if strings.TrimSpace(executionToken) == "" {
		return errors.New("executionToken is not configured")
	}
	probeBody := []byte(`{"operation":"__threadify_healthcheck__","input":{}}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/v1/apps/"+url.PathEscape(strings.TrimSpace(appID))+"/executions", bytes.NewReader(probeBody))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(executionToken))

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach Fused Engine at %s: %w", origin, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))

	switch resp.StatusCode {
	case http.StatusOK, http.StatusAccepted:
		return nil
	case http.StatusNotFound:
		var env struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &env) == nil && env.Error.Code == "operation_not_found" {
			// Token authenticated and app version runtime admitted cleanly!
			return nil
		}
		return fmt.Errorf("Fused execution endpoint returned 404 (%s)", extractFusedErrorText(raw))
	case http.StatusUnauthorized:
		return fmt.Errorf("Fused execution token rejected (401): %s", extractFusedErrorText(raw))
	case http.StatusForbidden:
		return fmt.Errorf("Fused app version scope unavailable (403): %s", extractFusedErrorText(raw))
	default:
		return fmt.Errorf("Fused Engine health check failed (%d): %s", resp.StatusCode, extractFusedErrorText(raw))
	}
}

func (c *FusedClient) graphql(ctx context.Context, engineOrigin, accessToken, query string, variables map[string]any, out any) error {
	origin, err := NormalizeFusedEngineURL(engineOrigin)
	if err != nil {
		return err
	}
	if variables == nil {
		variables = map[string]any{}
	}
	payload, _ := json.Marshal(map[string]any{
		"query":     query,
		"variables": variables,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/engine/graphql", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(accessToken))

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("failed to reach Fused GraphQL endpoint: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))

	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	_ = json.Unmarshal(raw, &envelope)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || len(envelope.Errors) > 0 {
		var msgs []string
		for _, e := range envelope.Errors {
			if strings.TrimSpace(e.Message) != "" {
				msgs = append(msgs, e.Message)
			}
		}
		if len(msgs) > 0 {
			return errors.New(strings.Join(msgs, "; "))
		}
		return fmt.Errorf("Fused GraphQL request failed (%d): %s", resp.StatusCode, extractFusedErrorText(raw))
	}
	if len(envelope.Data) == 0 {
		return errors.New("Fused GraphQL returned empty data")
	}
	return json.Unmarshal(envelope.Data, out)
}

func extractFusedErrorText(raw []byte) string {
	var parsed map[string]any
	if json.Unmarshal(raw, &parsed) == nil {
		if errObj, ok := parsed["error"].(map[string]any); ok {
			if msg, ok := errObj["message"].(string); ok && strings.TrimSpace(msg) != "" {
				return strings.TrimSpace(msg)
			}
			if code, ok := errObj["code"].(string); ok && strings.TrimSpace(code) != "" {
				return strings.TrimSpace(code)
			}
		}
		if msg, ok := parsed["message"].(string); ok && strings.TrimSpace(msg) != "" {
			return strings.TrimSpace(msg)
		}
		if errStr, ok := parsed["error"].(string); ok && strings.TrimSpace(errStr) != "" {
			return strings.TrimSpace(errStr)
		}
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 240 {
		return s[:240] + "..."
	}
	if s == "" {
		return "unknown error"
	}
	return s
}
