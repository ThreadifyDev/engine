package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/webhook"
	"threadify-go/shared/teams"
)

const fusedOAuthSessionTTL = 15 * time.Minute

// FusedConnectionStatusDTO is the safe, credential-free representation returned to UI and CLI callers.
// Plaintext execution_token, OAuth tokens, and webhook_secret are NEVER included here.
type FusedConnectionStatusDTO struct {
	Connected             bool                     `json:"connected"`
	CanManage             bool                     `json:"can_manage"`
	Team                  FusedTeamRefDTO          `json:"team"`
	ID                    string                   `json:"id,omitempty"`
	EngineURL             string                   `json:"engineUrl,omitempty"`
	GRPCURL               string                   `json:"grpcUrl,omitempty"`
	AppFamilyID           string                   `json:"appFamilyId,omitempty"`
	AppName               string                   `json:"appName,omitempty"`
	ActiveVersionID       string                   `json:"activeVersionId,omitempty"`
	ActiveVersionLabel    string                   `json:"activeVersionLabel,omitempty"`
	HasExecutionToken     bool                     `json:"hasExecutionToken"`
	ExecutionTokenPreview string                   `json:"executionTokenPreview,omitempty"`
	OAuthLinked           bool                     `json:"oauthLinked"`
	OAuthClientID         string                   `json:"oauthClientId,omitempty"`
	WebhooksEnabled       bool                     `json:"webhooksEnabled"`
	HasWebhookSecret      bool                     `json:"hasWebhookSecret"`
	WebhookEndpointURL    string                   `json:"webhookEndpointUrl,omitempty"`
	Operations            []FusedOperationSummary  `json:"operations"`
	OperationCount        int                      `json:"operationCount"`
	Services              []FusedAppServiceSummary `json:"services"`
	Webhooks              []FusedDiscoveredWebhook `json:"webhooks"`
	WebhookCount          int                      `json:"webhookCount"`
	WebhookHandlers       []domain.WebhookHandler  `json:"webhookHandlers"`
	WebhookHandlersCount  int                      `json:"webhookHandlersCount"`
	EventMappingsCount    int                      `json:"eventMappingsCount"`
	LastHealthStatus      string                   `json:"lastHealthStatus,omitempty"`
	LastHealthError       string                   `json:"lastHealthError,omitempty"`
	LastHealthCheckedAt   string                   `json:"lastHealthCheckedAt,omitempty"`
	UpdatedAt             string                   `json:"updatedAt,omitempty"`
	// GeneratedWebhookSecret is populated ONLY once on initial creation or explicit secret rotation.
	GeneratedWebhookSecret string `json:"generatedWebhookSecret,omitempty"`
}

type FusedTeamRefDTO struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Slug      string `json:"slug"`
	IsDefault bool   `json:"isDefault"`
}

type FusedStartOAuthRequest struct {
	Team         string   `json:"team,omitempty"`
	EngineURL    string   `json:"engineUrl"`
	ClientID     string   `json:"clientId,omitempty"`
	ClientSecret string   `json:"clientSecret,omitempty"`
	RedirectURI  string   `json:"redirectUri,omitempty"`
	Scopes       []string `json:"scopes,omitempty"`
}

type FusedStartOAuthResponse struct {
	AuthorizeURL string          `json:"authorizeUrl"`
	State        string          `json:"state"`
	RedirectURI  string          `json:"redirectUri"`
	Team         FusedTeamRefDTO `json:"team"`
}

type FusedExchangeOAuthRequest struct {
	Code  string `json:"code"`
	State string `json:"state"`
}

type FusedExchangeOAuthResponse struct {
	Status FusedConnectionStatusDTO `json:"status"`
	Apps   []FusedAppFamilyItem     `json:"apps"`
}

type FusedSelectAppRequest struct {
	Team               string `json:"team,omitempty"`
	AppFamilyID        string `json:"appFamilyId"`
	AppName            string `json:"appName,omitempty"`
	ActiveVersionID    string `json:"activeVersionId"`
	ActiveVersionLabel string `json:"activeVersionLabel,omitempty"`
	GRPCURL            string `json:"grpcUrl,omitempty"`
	WebhooksEnabled    *bool  `json:"webhooksEnabled,omitempty"`
	MintNewToken       bool   `json:"mintNewToken,omitempty"`
}

type FusedDirectConnectRequest struct {
	Team                    string          `json:"team,omitempty"`
	EngineURL               string          `json:"engineUrl"`
	GRPCURL                 *string         `json:"grpcUrl,omitempty"`
	AppFamilyID             string          `json:"appFamilyId,omitempty"`
	AppName                 string          `json:"appName,omitempty"`
	ActiveVersionID         string          `json:"activeVersionId"`
	ActiveVersionLabel      string          `json:"activeVersionLabel,omitempty"`
	ExecutionToken          string          `json:"executionToken,omitempty"`
	WebhooksEnabled         *bool           `json:"webhooksEnabled,omitempty"`
	WebhookSecret           string          `json:"webhookSecret,omitempty"`
	RegenerateWebhookSecret bool            `json:"regenerateWebhookSecret,omitempty"`
	OpenAPI                 json.RawMessage `json:"openapi,omitempty"`
}

type FusedSwitchVersionRequest struct {
	Team               string          `json:"team,omitempty"`
	ActiveVersionID    string          `json:"activeVersionId"`
	ActiveVersionLabel string          `json:"activeVersionLabel,omitempty"`
	OpenAPI            json.RawMessage `json:"openapi,omitempty"`
}

type FusedOpenAPIResponse struct {
	Connected          bool                    `json:"connected"`
	Team               FusedTeamRefDTO         `json:"team"`
	EngineURL          string                  `json:"engineUrl,omitempty"`
	AppName            string                  `json:"appName,omitempty"`
	AppFamilyID        string                  `json:"appFamilyId,omitempty"`
	ActiveVersionID    string                  `json:"activeVersionId,omitempty"`
	ActiveVersionLabel string                  `json:"activeVersionLabel,omitempty"`
	Operations         []FusedOperationSummary `json:"operations"`
	OpenAPI            json.RawMessage         `json:"openapi,omitempty"`
	Types              string                  `json:"types"`
}

type FusedEventMappingInput struct {
	ID              string            `json:"id,omitempty"`
	Name            string            `json:"name,omitempty"`
	ServiceSlug     string            `json:"service"`
	EventName       string            `json:"event"`
	RulebookName    string            `json:"rulebook"`
	StepName        string            `json:"step"`
	ThreadRefKey    string            `json:"threadRefKey,omitempty"`
	ThreadKeyPath   string            `json:"threadKeyPath,omitempty"`
	RefMappings     map[string]string `json:"refs,omitempty"`
	ContextMappings map[string]string `json:"context,omitempty"`
	Status          string            `json:"status,omitempty"`
	Enabled         *bool             `json:"enabled,omitempty"`
}

type SyncFusedMappingsRequest struct {
	Team       string                   `json:"team,omitempty"`
	ReplaceAll bool                     `json:"replaceAll,omitempty"`
	Mappings   []FusedEventMappingInput `json:"mappings"`
}

// RuntimeFusedCredentials holds decrypted execution credentials strictly for internal Go runtime execution.
type RuntimeFusedCredentials struct {
	TeamID          string
	EngineURL       string
	GRPCURL         string
	ActiveVersionID string
	ExecutionToken  string
	WebhooksEnabled bool
}

// FusedService manages team-scoped Fused connections, OAuth PKCE sessions, version switching,
// OpenAPI/type generation, and inbound event mappings.
type FusedService struct {
	store             domain.FusedStore
	cipher            *FusedCipher
	client            *FusedClient
	publicURL         string
	logger            *zap.Logger
	onConnectionSaved func()
	webhookSvc        *WebhookService
}

func NewFusedService(store domain.FusedStore, cipher *FusedCipher, client *FusedClient, publicURL string, logger *zap.Logger) *FusedService {
	if logger == nil {
		logger = zap.NewNop()
	}
	if cipher == nil {
		cipher = NewFusedCipher()
	}
	if client == nil {
		client = NewFusedClient(nil)
	}
	return &FusedService{
		store:     store,
		cipher:    cipher,
		client:    client,
		publicURL: strings.TrimRight(strings.TrimSpace(publicURL), "/"),
		logger:    logger,
	}
}

func (s *FusedService) SetOnConnectionSaved(fn func()) {
	s.onConnectionSaved = fn
}

func (s *FusedService) SetWebhookService(ws *WebhookService) {
	s.webhookSvc = ws
}

func (s *FusedService) notifyChanged() {
	if s.onConnectionSaved != nil {
		s.onConnectionSaved()
	}
}

func (s *FusedService) resolveScopedTeam(ctx context.Context, companyID, teamRef string) (*domain.FusedTeamInfo, int, map[string]any) {
	return resolveConnectorTeam(ctx, s.store, companyID, teamRef)
}

func resolveConnectorTeam(ctx context.Context, store interface {
	ResolveTeam(context.Context, string, string) (*domain.FusedTeamInfo, error)
}, companyID, teamRef string) (*domain.FusedTeamInfo, int, map[string]any) {
	scope := postgres.TeamScopeFromContext(ctx)
	requested := strings.TrimSpace(teamRef)
	if requested == "" && !scope.All && len(scope.TeamIDs) > 0 {
		requested = scope.TeamIDs[0]
	}
	info, err := store.ResolveTeam(ctx, companyID, requested)
	if err != nil {
		if status, ok := teams.HTTPStatus(err); ok {
			return nil, status, map[string]any{"error": "team_not_found", "message": err.Error()}
		}
		return nil, http.StatusInternalServerError, map[string]any{"error": "team_lookup_failed", "message": "Failed to resolve team"}
	}
	if !scope.AllowsTeam(info.ID) {
		return nil, http.StatusForbidden, map[string]any{"error": "access_denied", "message": "Access denied for the requested team"}
	}
	return info, 0, nil
}

func (s *FusedService) webhookURLForTeam(origin string, team *domain.FusedTeamInfo) string {
	base := strings.TrimRight(strings.TrimSpace(origin), "/")
	if base == "" {
		base = s.publicURL
	}
	if base == "" {
		return "/v1/webhooks/fused/" + team.Slug
	}
	return base + "/v1/webhooks/fused/" + team.Slug
}

func (s *FusedService) toStatusDTO(ctx context.Context, conn *domain.FusedConnection, team *domain.FusedTeamInfo, canManage bool, origin string, oneTimeWebhookSecret string) FusedConnectionStatusDTO {
	teamDTO := FusedTeamRefDTO{
		ID:        team.ID,
		Name:      team.Name,
		Slug:      team.Slug,
		IsDefault: team.IsDefault,
	}
	mappings, _ := s.store.ListEventMappings(ctx, team.CompanyID, team.ID)
	handlers := []domain.WebhookHandler{}
	if s.webhookSvc != nil {
		handlers = s.webhookSvc.ListByTeamForStatus(ctx, team.CompanyID, team.ID)
	}
	if conn == nil {
		return FusedConnectionStatusDTO{
			Connected:            false,
			CanManage:            canManage,
			Team:                 teamDTO,
			WebhookEndpointURL:   s.webhookURLForTeam(origin, team),
			Operations:           []FusedOperationSummary{},
			Services:             []FusedAppServiceSummary{},
			Webhooks:             []FusedDiscoveredWebhook{},
			WebhookHandlers:      handlers,
			WebhookHandlersCount: len(handlers),
			EventMappingsCount:   len(mappings) + len(handlers),
		}
	}
	ops := ParseFusedOpenAPIOperations(conn.CachedOpenAPIJSON)
	discoveredServices, discoveredWebhooks := parseCachedDiscovery(conn.CachedWebhooksJSON)
	discoveredWebhooks = mergeOpenAPIWebhooks(discoveredWebhooks, conn.CachedOpenAPIJSON)
	var checkedAt string
	if conn.LastHealthCheckedAt != nil {
		checkedAt = conn.LastHealthCheckedAt.UTC().Format(time.RFC3339)
	}
	oauthLinked := conn.OAuthAccessTokenCipher != "" && (conn.OAuthTokenExpiresAt == nil || conn.OAuthRefreshTokenCipher != "" || time.Now().UTC().Before(*conn.OAuthTokenExpiresAt))
	connected := conn.EngineURL != "" && (conn.ActiveVersionID != "" || oauthLinked)
	return FusedConnectionStatusDTO{
		Connected:              connected,
		CanManage:              canManage,
		Team:                   teamDTO,
		ID:                     conn.ID,
		EngineURL:              conn.EngineURL,
		GRPCURL:                conn.GRPCURL,
		AppFamilyID:            conn.AppFamilyID,
		AppName:                conn.AppName,
		ActiveVersionID:        conn.ActiveVersionID,
		ActiveVersionLabel:     conn.ActiveVersionLabel,
		HasExecutionToken:      conn.ExecutionTokenCiphertext != "",
		ExecutionTokenPreview:  conn.ExecutionTokenPreview,
		OAuthLinked:            oauthLinked,
		OAuthClientID:          conn.OAuthClientID,
		WebhooksEnabled:        conn.WebhooksEnabled,
		HasWebhookSecret:       conn.WebhookSecretCiphertext != "",
		WebhookEndpointURL:     s.webhookURLForTeam(origin, team),
		Operations:             ops,
		OperationCount:         len(ops),
		Services:               discoveredServices,
		Webhooks:               discoveredWebhooks,
		WebhookCount:           len(discoveredWebhooks),
		WebhookHandlers:        handlers,
		WebhookHandlersCount:   len(handlers),
		EventMappingsCount:     len(mappings) + len(handlers),
		LastHealthStatus:       conn.LastHealthStatus,
		LastHealthError:        conn.LastHealthError,
		LastHealthCheckedAt:    checkedAt,
		UpdatedAt:              conn.UpdatedAt.UTC().Format(time.RFC3339),
		GeneratedWebhookSecret: oneTimeWebhookSecret,
	}
}

// GetConnectionStatus returns the team's Fused connector status without any plaintext secrets.
func (s *FusedService) GetConnectionStatus(ctx context.Context, companyID, teamRef string, canManage bool, requestOrigin string) (int, any) {
	team, code, errBody := s.resolveScopedTeam(ctx, companyID, teamRef)
	if code != 0 {
		return code, errBody
	}
	conn, err := s.store.GetConnection(ctx, companyID, team.ID)
	if err != nil && !errors.Is(err, domain.ErrFusedConnectionNotFound) {
		return http.StatusInternalServerError, map[string]any{"error": "load_failed", "message": "Failed to load Fused connection"}
	}
	conn = s.maybeBackfillDiscovery(ctx, conn)
	return http.StatusOK, s.toStatusDTO(ctx, conn, team, canManage, requestOrigin, "")
}

func (s *FusedService) maybeBackfillDiscovery(ctx context.Context, conn *domain.FusedConnection) *domain.FusedConnection {
	if conn == nil || conn.ActiveVersionID == "" || cachedDiscoveryHasServices(conn.CachedWebhooksJSON) || conn.OAuthAccessTokenCipher == "" {
		return conn
	}
	accessTok, aErr := s.validManagementAccessToken(ctx, conn)
	if aErr != nil {
		return conn
	}
	s.refreshAppMetadataWithOAuth(ctx, conn, accessTok, conn.ActiveVersionID)
	if updated, uErr := s.store.UpsertConnection(ctx, conn); uErr == nil && updated != nil {
		return updated
	}
	return conn
}

// StartOAuth initiates an OAuth 2.0 S256 PKCE session against the customer's Fused Engine.
func (s *FusedService) StartOAuth(ctx context.Context, companyID, userID string, req FusedStartOAuthRequest, requestOrigin string) (int, any) {
	team, code, errBody := s.resolveScopedTeam(ctx, companyID, req.Team)
	if code != 0 {
		return code, errBody
	}
	engineURL, err := NormalizeFusedEngineURL(req.EngineURL)
	if err != nil {
		return http.StatusBadRequest, map[string]any{"error": "invalid_engine_url", "message": err.Error()}
	}
	redirectURI, ok := s.resolveOAuthRedirectURI(req.RedirectURI, requestOrigin)
	if !ok {
		return http.StatusBadRequest, map[string]any{"error": "invalid_redirect_uri", "message": "redirectUri is required"}
	}
	scopes := req.Scopes
	if len(scopes) == 0 {
		scopes = DefaultFusedOAuthScopes
	}
	clientID, clientSecret, code, errBody := s.resolveOAuthClientCredentials(ctx, engineURL, redirectURI, scopes, req)
	if code != 0 {
		return code, errBody
	}

	pkce, err := BuildPKCEAuthorizeURL(engineURL, clientID, redirectURI, scopes)
	if err != nil {
		return http.StatusBadRequest, map[string]any{"error": "oauth_init_failed", "message": err.Error()}
	}
	verifierEnc, err := s.cipher.Encrypt(pkce.CodeVerifier)
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "encrypt_failed", "message": "Failed to secure PKCE verifier"}
	}
	secretEnc, err := s.cipher.Encrypt(clientSecret)
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "encrypt_failed", "message": "Failed to secure client secret"}
	}

	sess := &domain.FusedOAuthSession{
		State:                  pkce.State,
		CompanyID:              companyID,
		TeamID:                 team.ID,
		UserID:                 userID,
		EngineURL:              engineURL,
		ClientID:               clientID,
		ClientSecretCiphertext: secretEnc,
		RedirectURI:            redirectURI,
		CodeVerifierCiphertext: verifierEnc,
		ExpiresAt:              time.Now().UTC().Add(fusedOAuthSessionTTL),
	}
	if err := s.store.CreateOAuthSession(ctx, sess); err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "oauth_session_failed", "message": "Failed to store OAuth state"}
	}

	return http.StatusOK, FusedStartOAuthResponse{
		AuthorizeURL: pkce.AuthorizeURL,
		State:        pkce.State,
		RedirectURI:  redirectURI,
		Team: FusedTeamRefDTO{
			ID:        team.ID,
			Name:      team.Name,
			Slug:      team.Slug,
			IsDefault: team.IsDefault,
		},
	}
}

func (s *FusedService) resolveOAuthRedirectURI(reqRedirectURI, requestOrigin string) (string, bool) {
	if redirectURI := strings.TrimSpace(reqRedirectURI); redirectURI != "" {
		return redirectURI, true
	}
	origin := strings.TrimRight(strings.TrimSpace(requestOrigin), "/")
	if origin == "" {
		origin = s.publicURL
	}
	if origin == "" {
		return "", false
	}
	return origin + "/u/connectors/providers/fused", true
}

func (s *FusedService) resolveOAuthClientCredentials(ctx context.Context, engineURL, redirectURI string, scopes []string, req FusedStartOAuthRequest) (string, string, int, map[string]any) {
	clientID := strings.TrimSpace(req.ClientID)
	clientSecret := strings.TrimSpace(req.ClientSecret)
	if clientID != "" {
		return clientID, clientSecret, 0, nil
	}
	reg, regErr := s.client.RegisterDynamicOAuthClient(ctx, engineURL, redirectURI, "Threadify", scopes)
	if regErr != nil {
		return "", "", http.StatusBadGateway, map[string]any{"error": "oauth_register_failed", "message": regErr.Error()}
	}
	return strings.TrimSpace(reg.ClientID), strings.TrimSpace(reg.ClientSecret), 0, nil
}

// ExchangeOAuth completes the OAuth PKCE code exchange, saves encrypted management tokens, and lists Fused Apps.
func (s *FusedService) ExchangeOAuth(ctx context.Context, companyID, userID string, req FusedExchangeOAuthRequest, requestOrigin string) (int, any) {
	sess, team, code, errBody := s.consumeAndVerifyOAuthSession(ctx, companyID, req)
	if code != 0 {
		return code, errBody
	}
	tok, accessEnc, refreshEnc, code, errBody := s.exchangeAndEncryptOAuthTokens(ctx, sess, req.Code)
	if code != 0 {
		return code, errBody
	}
	existing, err := s.store.GetConnection(ctx, sess.CompanyID, team.ID)
	if err != nil && !errors.Is(err, domain.ErrFusedConnectionNotFound) {
		return http.StatusInternalServerError, map[string]any{"error": "load_failed", "message": "Failed to read existing connection"}
	}

	conn := fusedSvcBuildOAuthConnection(existing, sess, team.ID, userID, accessEnc, refreshEnc, tok.ExpiresIn)
	if conn.ActiveVersionID != "" {
		s.refreshAppMetadataWithOAuth(ctx, &conn, tok.AccessToken, conn.ActiveVersionID)
	}

	saved, secret, err := s.saveOAuthConnection(ctx, &conn)
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "save_failed", "message": "Failed to save Fused OAuth connection"}
	}

	apps, listErr := s.client.ListAppFamilies(ctx, sess.EngineURL, tok.AccessToken)
	if listErr != nil {
		s.logger.Warn("failed to list Fused apps right after OAuth exchange", zap.Error(listErr))
		apps = []FusedAppFamilyItem{}
	}
	s.notifyChanged()
	return http.StatusOK, FusedExchangeOAuthResponse{
		Status: s.toStatusDTO(ctx, saved, team, true, requestOrigin, secret),
		Apps:   apps,
	}
}

func (s *FusedService) saveOAuthConnection(ctx context.Context, conn *domain.FusedConnection) (*domain.FusedConnection, string, error) {
	var secret string
	if conn.WebhookSecretCiphertext == "" {
		var err error
		secret, err = s.generateWebhookSecret(conn)
		if err != nil {
			return nil, "", err
		}
	}
	saved, err := s.store.UpsertOAuthConnection(ctx, conn)
	if err != nil {
		return nil, "", err
	}
	// Another exchange may have installed its own secret first.
	if saved.WebhookSecretCiphertext != conn.WebhookSecretCiphertext {
		secret = ""
	}
	return saved, secret, nil
}

func (s *FusedService) consumeAndVerifyOAuthSession(ctx context.Context, companyID string, req FusedExchangeOAuthRequest) (*domain.FusedOAuthSession, *domain.FusedTeamInfo, int, any) {
	if strings.TrimSpace(req.Code) == "" || strings.TrimSpace(req.State) == "" {
		return nil, nil, http.StatusBadRequest, map[string]any{"error": "invalid_oauth_callback", "message": "Both code and state are required"}
	}
	sess, err := s.store.ConsumeOAuthSession(ctx, strings.TrimSpace(req.State), time.Now().UTC())
	if errors.Is(err, domain.ErrFusedOAuthSessionNotFound) {
		return nil, nil, http.StatusBadRequest, map[string]any{"error": "oauth_state_expired", "message": "OAuth session expired or already used. Start sign-in again."}
	}
	if err != nil {
		return nil, nil, http.StatusInternalServerError, map[string]any{"error": "oauth_session_error", "message": "Failed to verify OAuth session"}
	}
	if companyID != "" && sess.CompanyID != companyID {
		return nil, nil, http.StatusForbidden, map[string]any{"error": "access_denied", "message": "OAuth session belongs to a different workspace"}
	}
	team, code, errBody := s.resolveScopedTeam(ctx, sess.CompanyID, sess.TeamID)
	if code != 0 {
		return nil, nil, code, errBody
	}
	return sess, team, 0, nil
}

func (s *FusedService) exchangeAndEncryptOAuthTokens(ctx context.Context, sess *domain.FusedOAuthSession, authCode string) (*FusedOAuthTokenResponse, string, string, int, any) {
	verifier, err := s.cipher.Decrypt(sess.CodeVerifierCiphertext)
	if err != nil {
		return nil, "", "", http.StatusInternalServerError, map[string]any{"error": "decrypt_failed", "message": "Failed to read PKCE verifier"}
	}
	clientSecret, err := s.cipher.Decrypt(sess.ClientSecretCiphertext)
	if err != nil {
		return nil, "", "", http.StatusInternalServerError, map[string]any{"error": "decrypt_failed", "message": "Failed to read OAuth client secret"}
	}
	tok, err := s.client.ExchangeOAuthCode(ctx, sess.EngineURL, sess.ClientID, clientSecret, sess.RedirectURI, authCode, verifier)
	if err != nil {
		return nil, "", "", http.StatusBadGateway, map[string]any{"error": "oauth_exchange_failed", "message": err.Error()}
	}
	accessEnc, err := s.cipher.Encrypt(tok.AccessToken)
	if err != nil {
		return nil, "", "", http.StatusInternalServerError, map[string]any{"error": "encrypt_failed", "message": "Failed to store OAuth token"}
	}
	refreshEnc, err := s.cipher.Encrypt(tok.RefreshToken)
	if err != nil {
		return nil, "", "", http.StatusInternalServerError, map[string]any{"error": "encrypt_failed", "message": "Failed to store OAuth refresh token"}
	}
	return tok, accessEnc, refreshEnc, 0, nil
}

func fusedSvcBuildOAuthConnection(existing *domain.FusedConnection, sess *domain.FusedOAuthSession, teamID, userID, accessEnc, refreshEnc string, expiresIn int64) domain.FusedConnection {
	var conn domain.FusedConnection
	if existing != nil {
		conn = *existing
		// If switching to a different Fused Engine origin, clear app-specific tokens from old origin.
		if !strings.EqualFold(conn.EngineURL, sess.EngineURL) {
			conn.AppFamilyID = ""
			conn.AppName = ""
			conn.ActiveVersionID = ""
			conn.ActiveVersionLabel = ""
			conn.ExecutionTokenCiphertext = ""
			conn.ExecutionTokenPreview = ""
			conn.CachedOpenAPIJSON = nil
		}
	} else {
		conn = domain.FusedConnection{
			ID:        uuid.NewString(),
			CompanyID: sess.CompanyID,
			TeamID:    teamID,
			CreatedBy: fallbackNonEmpty(userID, sess.UserID),
		}
	}
	var expiresAt *time.Time
	if expiresIn > 0 {
		exp := time.Now().UTC().Add(time.Duration(expiresIn) * time.Second)
		expiresAt = &exp
	}
	conn.EngineURL = sess.EngineURL
	conn.OAuthClientID = sess.ClientID
	conn.OAuthClientSecretCipher = sess.ClientSecretCiphertext
	conn.OAuthAccessTokenCipher = accessEnc
	if refreshEnc != "" {
		conn.OAuthRefreshTokenCipher = refreshEnc
	}
	conn.OAuthTokenExpiresAt = expiresAt
	conn.UpdatedBy = fallbackNonEmpty(userID, sess.UserID)
	return conn
}

func (s *FusedService) validManagementAccessToken(ctx context.Context, conn *domain.FusedConnection) (string, error) {
	if conn == nil || conn.OAuthAccessTokenCipher == "" {
		return "", errors.New("no Fused OAuth session linked for this team")
	}
	accessToken, err := s.cipher.Decrypt(conn.OAuthAccessTokenCipher)
	if err != nil {
		return "", errors.New("stored Fused OAuth token could not be decrypted")
	}
	// Refresh proactively when within 60s of expiry and a refresh token is stored.
	if conn.OAuthTokenExpiresAt != nil && time.Now().UTC().Add(60*time.Second).After(*conn.OAuthTokenExpiresAt) {
		if refreshed, ok := s.tryRefreshManagementToken(ctx, conn); ok {
			return refreshed, nil
		}
		// Dynamic OAuth client/token expired or was revoked; clear stale management OAuth tokens while keeping executionToken intact.
		conn.OAuthAccessTokenCipher = ""
		conn.OAuthRefreshTokenCipher = ""
		conn.OAuthTokenExpiresAt = nil
		_, _ = s.store.UpsertConnection(ctx, conn)
		return "", errors.New("Fused OAuth sign-in expired — click Sign in to Fused to continue")
	}
	return accessToken, nil
}

func (s *FusedService) tryRefreshManagementToken(ctx context.Context, conn *domain.FusedConnection) (string, bool) {
	if conn.OAuthRefreshTokenCipher == "" {
		return "", false
	}
	refreshToken, rErr := s.cipher.Decrypt(conn.OAuthRefreshTokenCipher)
	clientSecret, _ := s.cipher.Decrypt(conn.OAuthClientSecretCipher)
	if rErr != nil || refreshToken == "" {
		return "", false
	}
	refreshed, exErr := s.client.RefreshOAuthToken(ctx, conn.EngineURL, conn.OAuthClientID, clientSecret, refreshToken)
	if exErr != nil {
		return "", false
	}
	if enc, eErr := s.cipher.Encrypt(refreshed.AccessToken); eErr == nil {
		conn.OAuthAccessTokenCipher = enc
	}
	if refreshed.RefreshToken != "" {
		if rEnc, eErr := s.cipher.Encrypt(refreshed.RefreshToken); eErr == nil {
			conn.OAuthRefreshTokenCipher = rEnc
		}
	}
	if refreshed.ExpiresIn > 0 {
		exp := time.Now().UTC().Add(time.Duration(refreshed.ExpiresIn) * time.Second)
		conn.OAuthTokenExpiresAt = &exp
	}
	_, _ = s.store.UpsertConnection(ctx, conn)
	return refreshed.AccessToken, true
}

// ListRemoteApps lists Fused SDK/API/Unified App families using the team's OAuth token.
func (s *FusedService) ListRemoteApps(ctx context.Context, companyID, teamRef string) (int, any) {
	team, code, errBody := s.resolveScopedTeam(ctx, companyID, teamRef)
	if code != 0 {
		return code, errBody
	}
	conn, err := s.store.GetConnection(ctx, companyID, team.ID)
	if errors.Is(err, domain.ErrFusedConnectionNotFound) {
		return http.StatusBadRequest, map[string]any{"error": "not_connected", "message": "Sign in to Fused first to list apps"}
	}
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "load_failed", "message": "Failed to load Fused connection"}
	}
	accessToken, err := s.validManagementAccessToken(ctx, conn)
	if err != nil {
		return http.StatusBadRequest, map[string]any{"error": "oauth_required", "message": err.Error()}
	}
	apps, err := s.client.ListAppFamilies(ctx, conn.EngineURL, accessToken)
	if err != nil {
		return http.StatusBadGateway, map[string]any{"error": "fused_graphql_failed", "message": err.Error()}
	}
	return http.StatusOK, map[string]any{"items": apps}
}

// ListRemoteVersions lists immutable versions of a Fused App family using the team's OAuth token.
func (s *FusedService) ListRemoteVersions(ctx context.Context, companyID, teamRef, appFamilyID string) (int, any) {
	team, code, errBody := s.resolveScopedTeam(ctx, companyID, teamRef)
	if code != 0 {
		return code, errBody
	}
	conn, err := s.store.GetConnection(ctx, companyID, team.ID)
	if errors.Is(err, domain.ErrFusedConnectionNotFound) {
		return http.StatusBadRequest, map[string]any{"error": "not_connected", "message": "Sign in to Fused first"}
	}
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "load_failed", "message": "Failed to load Fused connection"}
	}
	familyID := strings.TrimSpace(appFamilyID)
	if familyID == "" {
		familyID = conn.AppFamilyID
	}
	if familyID == "" {
		return http.StatusBadRequest, map[string]any{"error": "missing_app_family_id", "message": "appFamilyId is required"}
	}
	accessToken, err := s.validManagementAccessToken(ctx, conn)
	if err != nil {
		return http.StatusBadRequest, map[string]any{"error": "oauth_required", "message": err.Error()}
	}
	versions, err := s.client.ListAppVersions(ctx, conn.EngineURL, accessToken, familyID)
	if err != nil {
		return http.StatusBadGateway, map[string]any{"error": "fused_graphql_failed", "message": err.Error()}
	}
	return http.StatusOK, map[string]any{"items": versions}
}

// SelectOAuthApp selects a Fused App + active version on an OAuth-linked Fused Engine,
// auto-mints an execution token ONLY when needed (reusing the existing family token across version switches!),
// and caches the version's OpenAPI specification.
func (s *FusedService) SelectOAuthApp(ctx context.Context, companyID, userID string, req FusedSelectAppRequest, requestOrigin string) (int, any) {
	team, conn, accessToken, code, errBody := s.loadOAuthConnection(ctx, companyID, req.Team)
	if code != 0 {
		return code, errBody
	}
	familyID, versionID, grpcURL, code, errBody := s.validateSelectAppRequest(ctx, conn.EngineURL, accessToken, req)
	if code != 0 {
		return code, errBody
	}
	if code, errBody := s.ensureFamilyExecutionToken(ctx, conn, accessToken, familyID, team.Slug, req.MintNewToken); code != 0 {
		return code, errBody
	}

	fusedSvcApplySelectAppFields(conn, familyID, versionID, grpcURL, req)
	s.refreshAppMetadataWithOAuth(ctx, conn, accessToken, versionID)

	now := time.Now().UTC()
	conn.LastHealthStatus = "healthy"
	conn.LastHealthError = ""
	conn.LastHealthCheckedAt = &now
	conn.UpdatedBy = userID

	saved, err := s.store.UpsertConnection(ctx, conn)
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "save_failed", "message": "Failed to save Fused connection"}
	}
	s.notifyChanged()
	return http.StatusOK, s.toStatusDTO(ctx, saved, team, true, requestOrigin, "")
}

func (s *FusedService) loadOAuthConnection(ctx context.Context, companyID, teamRef string) (*domain.FusedTeamInfo, *domain.FusedConnection, string, int, any) {
	team, code, errBody := s.resolveScopedTeam(ctx, companyID, teamRef)
	if code != 0 {
		return nil, nil, "", code, errBody
	}
	conn, err := s.store.GetConnection(ctx, companyID, team.ID)
	if errors.Is(err, domain.ErrFusedConnectionNotFound) {
		return nil, nil, "", http.StatusBadRequest, map[string]any{"error": "not_connected", "message": "Connect to Fused via OAuth first"}
	}
	if err != nil {
		return nil, nil, "", http.StatusInternalServerError, map[string]any{"error": "load_failed", "message": "Failed to load Fused connection"}
	}
	accessToken, err := s.validManagementAccessToken(ctx, conn)
	if err != nil {
		return nil, nil, "", http.StatusBadRequest, map[string]any{"error": "oauth_required", "message": err.Error()}
	}
	return team, conn, accessToken, 0, nil
}

func (s *FusedService) validateSelectAppRequest(ctx context.Context, engineURL, accessToken string, req FusedSelectAppRequest) (string, string, string, int, any) {
	familyID := strings.TrimSpace(req.AppFamilyID)
	versionID := strings.TrimSpace(req.ActiveVersionID)
	if familyID == "" && req.AppName != "" {
		resolved, rErr := s.client.ResolveAppFamilyReference(ctx, engineURL, accessToken, req.AppName, "sdk")
		if rErr != nil {
			return "", "", "", http.StatusBadRequest, map[string]any{"error": "app_not_found", "message": rErr.Error()}
		}
		familyID = resolved
	}
	if familyID == "" || versionID == "" {
		return "", "", "", http.StatusBadRequest, map[string]any{"error": "invalid_selection", "message": "Both appFamilyId and activeVersionId are required"}
	}
	grpcURL, err := NormalizeFusedGRPCURL(req.GRPCURL)
	if err != nil {
		return "", "", "", http.StatusBadRequest, map[string]any{"error": "invalid_grpc_url", "message": err.Error()}
	}
	return familyID, versionID, grpcURL, 0, nil
}

func (s *FusedService) ensureFamilyExecutionToken(ctx context.Context, conn *domain.FusedConnection, accessToken, familyID, teamSlug string, mintNew bool) (int, any) {
	// Mint a family execution token only if switching families, none is stored yet, or explicitly requested.
	needMint := mintNew || conn.ExecutionTokenCiphertext == "" || (conn.AppFamilyID != "" && !strings.EqualFold(conn.AppFamilyID, familyID))
	if !needMint {
		return 0, nil
	}
	minted, mErr := s.client.MintAppExecutionToken(ctx, conn.EngineURL, accessToken, familyID, "threadify-"+teamSlug)
	if mErr != nil {
		return http.StatusBadGateway, map[string]any{"error": "token_mint_failed", "message": mErr.Error()}
	}
	encTok, eErr := s.cipher.Encrypt(minted.Token)
	if eErr != nil {
		return http.StatusInternalServerError, map[string]any{"error": "encrypt_failed", "message": "Failed to encrypt execution token"}
	}
	conn.ExecutionTokenCiphertext = encTok
	conn.ExecutionTokenPreview = MaskSecretPreview(minted.Token)
	return 0, nil
}

func fusedSvcApplySelectAppFields(conn *domain.FusedConnection, familyID, versionID, grpcURL string, req FusedSelectAppRequest) {
	conn.AppFamilyID = familyID
	if strings.TrimSpace(req.AppName) != "" {
		conn.AppName = strings.TrimSpace(req.AppName)
	}
	conn.ActiveVersionID = versionID
	conn.ActiveVersionLabel = strings.TrimSpace(req.ActiveVersionLabel)
	if req.GRPCURL != "" {
		conn.GRPCURL = grpcURL
	}
	if req.WebhooksEnabled != nil {
		conn.WebhooksEnabled = *req.WebhooksEnabled
	} else {
		conn.WebhooksEnabled = true
	}
}

// SaveDirectConnection saves or updates a Fused Engine connection via App ID & Execution Token.
// Crucially, omitting `executionToken` when updating an existing connection preserves the stored
// App-family execution token so switching `activeVersionId` (e.g. 1.1.0 -> 1.2.0) needs zero token rotation!
func (s *FusedService) SaveDirectConnection(ctx context.Context, companyID, userID string, req FusedDirectConnectRequest, requestOrigin string) (int, any) {
	team, code, errBody := s.resolveScopedTeam(ctx, companyID, req.Team)
	if code != 0 {
		return code, errBody
	}
	existing, err := s.store.GetConnection(ctx, companyID, team.ID)
	if err != nil && !errors.Is(err, domain.ErrFusedConnectionNotFound) {
		return http.StatusInternalServerError, map[string]any{"error": "load_failed", "message": "Failed to load existing Fused connection"}
	}

	engineURL, grpcURL, versionID, code, errBody := fusedSvcParseDirectTargets(req, existing)
	if code != 0 {
		return code, errBody
	}
	conn := fusedSvcInitDirectConnection(existing, companyID, team.ID, userID)
	if code, errBody := s.applyDirectExecutionToken(&conn, req.ExecutionToken); code != 0 {
		return code, errBody
	}

	versionChanged := conn.ActiveVersionID != versionID
	fusedSvcApplyDirectFields(&conn, engineURL, grpcURL, versionID, req)

	oneTimeWebhookSecret, code, errBody := s.applyDirectWebhookSecret(&conn, req)
	if code != 0 {
		return code, errBody
	}
	if code, errBody := s.applyDirectOpenAPI(ctx, &conn, req.OpenAPI, versionChanged, versionID); code != 0 {
		return code, errBody
	}

	conn.UpdatedBy = userID
	saved, err := s.store.UpsertConnection(ctx, &conn)
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "save_failed", "message": "Failed to save Fused connection"}
	}
	s.notifyChanged()
	return http.StatusOK, s.toStatusDTO(ctx, saved, team, true, requestOrigin, oneTimeWebhookSecret)
}

func fusedSvcParseDirectTargets(req FusedDirectConnectRequest, existing *domain.FusedConnection) (string, string, string, int, map[string]any) {
	rawEngineURL := strings.TrimSpace(req.EngineURL)
	if rawEngineURL == "" && existing != nil {
		rawEngineURL = existing.EngineURL
	}
	engineURL, err := NormalizeFusedEngineURL(rawEngineURL)
	if err != nil {
		return "", "", "", http.StatusBadRequest, map[string]any{"error": "invalid_engine_url", "message": err.Error()}
	}
	var grpcURL string
	if req.GRPCURL != nil {
		grpcURL, err = NormalizeFusedGRPCURL(*req.GRPCURL)
		if err != nil {
			return "", "", "", http.StatusBadRequest, map[string]any{"error": "invalid_grpc_url", "message": err.Error()}
		}
	}
	versionID := strings.TrimSpace(req.ActiveVersionID)
	if versionID == "" && existing != nil {
		versionID = existing.ActiveVersionID
	}
	if _, uErr := uuid.Parse(versionID); uErr != nil {
		return "", "", "", http.StatusBadRequest, map[string]any{"error": "invalid_version_id", "message": "activeVersionId must be an immutable Fused App Version UUID"}
	}
	return engineURL, grpcURL, versionID, 0, nil
}

func fusedSvcInitDirectConnection(existing *domain.FusedConnection, companyID, teamID, userID string) domain.FusedConnection {
	if existing != nil {
		return *existing
	}
	return domain.FusedConnection{
		ID:        uuid.NewString(),
		CompanyID: companyID,
		TeamID:    teamID,
		CreatedBy: userID,
	}
}

func (s *FusedService) applyDirectExecutionToken(conn *domain.FusedConnection, rawToken string) (int, any) {
	tokPlain := strings.TrimSpace(rawToken)
	if tokPlain == "" && conn.ExecutionTokenCiphertext == "" {
		return http.StatusBadRequest, map[string]any{"error": "missing_execution_token", "message": "executionToken is required when creating a direct Fused connection"}
	}
	if tokPlain == "" {
		return 0, nil
	}
	if strings.ContainsAny(tokPlain, " \t\r\n") {
		return http.StatusBadRequest, map[string]any{"error": "invalid_execution_token", "message": "executionToken must not contain whitespace"}
	}
	encTok, eErr := s.cipher.Encrypt(tokPlain)
	if eErr != nil {
		return http.StatusInternalServerError, map[string]any{"error": "encrypt_failed", "message": "Failed to encrypt execution token"}
	}
	conn.ExecutionTokenCiphertext = encTok
	conn.ExecutionTokenPreview = MaskSecretPreview(tokPlain)
	return 0, nil
}

func fusedSvcApplyDirectFields(conn *domain.FusedConnection, engineURL, grpcURL, versionID string, req FusedDirectConnectRequest) {
	conn.EngineURL = engineURL
	if req.GRPCURL != nil {
		conn.GRPCURL = grpcURL
	}
	if strings.TrimSpace(req.AppFamilyID) != "" {
		conn.AppFamilyID = strings.TrimSpace(req.AppFamilyID)
	}
	if strings.TrimSpace(req.AppName) != "" {
		conn.AppName = strings.TrimSpace(req.AppName)
	}
	conn.ActiveVersionID = versionID
	if strings.TrimSpace(req.ActiveVersionLabel) != "" {
		conn.ActiveVersionLabel = strings.TrimSpace(req.ActiveVersionLabel)
	}
	if req.WebhooksEnabled != nil {
		conn.WebhooksEnabled = *req.WebhooksEnabled
	}
}

func (s *FusedService) generateWebhookSecret(conn *domain.FusedConnection) (string, error) {
	secret, err := randomURLSafeToken(24)
	if err != nil {
		return "", err
	}
	ciphertext, err := s.cipher.Encrypt(secret)
	if err != nil {
		return "", err
	}
	conn.WebhookSecretCiphertext = ciphertext
	return secret, nil
}

func (s *FusedService) applyDirectWebhookSecret(conn *domain.FusedConnection, req FusedDirectConnectRequest) (string, int, map[string]any) {
	switch {
	case strings.TrimSpace(req.WebhookSecret) != "":
		encSec, eErr := s.cipher.Encrypt(strings.TrimSpace(req.WebhookSecret))
		if eErr != nil {
			return "", http.StatusInternalServerError, map[string]any{"error": "encrypt_failed", "message": "Failed to encrypt webhook secret"}
		}
		conn.WebhookSecretCiphertext = encSec
		return "", 0, nil
	case req.RegenerateWebhookSecret:
		secret, err := s.generateWebhookSecret(conn)
		if err != nil {
			return "", http.StatusInternalServerError, map[string]any{"error": "secret_failed", "message": "Failed to generate webhook secret"}
		}
		return secret, 0, nil
	}
	return "", 0, nil
}

func (s *FusedService) applyDirectOpenAPI(ctx context.Context, conn *domain.FusedConnection, rawOpenAPI json.RawMessage, versionChanged bool, versionID string) (int, any) {
	if len(rawOpenAPI) > 0 {
		var check map[string]any
		if json.Unmarshal(rawOpenAPI, &check) != nil {
			return http.StatusBadRequest, map[string]any{"error": "invalid_openapi", "message": "openapi must be a JSON object"}
		}
		conn.CachedOpenAPIJSON = rawOpenAPI
		return 0, nil
	}
	if versionChanged && conn.OAuthAccessTokenCipher != "" {
		if accessTok, aErr := s.validManagementAccessToken(ctx, conn); aErr == nil {
			s.refreshAppMetadataWithOAuth(ctx, conn, accessTok, versionID)
		}
	}
	return 0, nil
}

// SwitchActiveVersion switches `activeVersionId` in one click while keeping the existing
// App-family `executionToken`, and refreshes cached OpenAPI operations when available.
func (s *FusedService) SwitchActiveVersion(ctx context.Context, companyID, userID string, req FusedSwitchVersionRequest, requestOrigin string) (int, any) {
	team, code, errBody := s.resolveScopedTeam(ctx, companyID, req.Team)
	if code != 0 {
		return code, errBody
	}
	conn, err := s.store.GetConnection(ctx, companyID, team.ID)
	if errors.Is(err, domain.ErrFusedConnectionNotFound) {
		return http.StatusNotFound, map[string]any{"error": "not_connected", "message": "No Fused connection configured for this team"}
	}
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "load_failed", "message": "Failed to load Fused connection"}
	}
	versionID := strings.TrimSpace(req.ActiveVersionID)
	if _, uErr := uuid.Parse(versionID); uErr != nil {
		return http.StatusBadRequest, map[string]any{"error": "invalid_version_id", "message": "activeVersionId must be an immutable Fused App Version UUID"}
	}

	conn.ActiveVersionID = versionID
	if strings.TrimSpace(req.ActiveVersionLabel) != "" {
		conn.ActiveVersionLabel = strings.TrimSpace(req.ActiveVersionLabel)
	}
	s.refreshSwitchedVersionMetadata(ctx, conn, req, versionID)

	conn.UpdatedBy = userID
	saved, err := s.store.UpsertConnection(ctx, conn)
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "save_failed", "message": "Failed to update active Fused version"}
	}
	s.notifyChanged()
	return http.StatusOK, s.toStatusDTO(ctx, saved, team, true, requestOrigin, "")
}

func (s *FusedService) refreshSwitchedVersionMetadata(ctx context.Context, conn *domain.FusedConnection, req FusedSwitchVersionRequest, versionID string) {
	if len(req.OpenAPI) > 0 {
		conn.CachedOpenAPIJSON = req.OpenAPI
		return
	}
	accessTok, aErr := s.validManagementAccessToken(ctx, conn)
	if aErr != nil {
		return
	}
	prevLabel := conn.ActiveVersionLabel
	if strings.TrimSpace(req.ActiveVersionLabel) == "" {
		conn.ActiveVersionLabel = ""
	}
	s.refreshAppMetadataWithOAuth(ctx, conn, accessTok, versionID)
	if conn.ActiveVersionLabel == "" {
		conn.ActiveVersionLabel = prevLabel
	}
}

// TestConnection verifies runtime reachability and execution token validity against Fused Engine.
func (s *FusedService) TestConnection(ctx context.Context, companyID, teamRef string, canManage bool, requestOrigin string) (int, any) {
	team, code, errBody := s.resolveScopedTeam(ctx, companyID, teamRef)
	if code != 0 {
		return code, errBody
	}
	conn, err := s.store.GetConnection(ctx, companyID, team.ID)
	if errors.Is(err, domain.ErrFusedConnectionNotFound) {
		return http.StatusNotFound, map[string]any{"error": "not_connected", "message": "No Fused connection configured for this team"}
	}
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "load_failed", "message": "Failed to load Fused connection"}
	}
	execToken, decErr := s.cipher.Decrypt(conn.ExecutionTokenCiphertext)
	if decErr != nil || execToken == "" {
		return http.StatusBadRequest, map[string]any{"error": "missing_execution_token", "message": "No execution token is stored for this connection"}
	}

	now := time.Now().UTC()
	checkErr := s.client.VerifyRuntimeExecutionAuth(ctx, conn.EngineURL, conn.ActiveVersionID, execToken)
	if checkErr != nil {
		_ = s.store.UpdateHealthStatus(ctx, companyID, team.ID, "unhealthy", checkErr.Error(), now)
		conn.LastHealthStatus = "unhealthy"
		conn.LastHealthError = checkErr.Error()
		conn.LastHealthCheckedAt = &now
		return http.StatusOK, map[string]any{
			"ok":     false,
			"error":  checkErr.Error(),
			"status": s.toStatusDTO(ctx, conn, team, canManage, requestOrigin, ""),
		}
	}

	// Refresh cached OpenAPI & webhook metadata opportunistically if OAuth is linked.
	if accessTok, aErr := s.validManagementAccessToken(ctx, conn); aErr == nil {
		s.refreshAppMetadataWithOAuth(ctx, conn, accessTok, conn.ActiveVersionID)
		_, _ = s.store.UpsertConnection(ctx, conn)
	}
	_ = s.store.UpdateHealthStatus(ctx, companyID, team.ID, "healthy", "", now)
	conn.LastHealthStatus = "healthy"
	conn.LastHealthError = ""
	conn.LastHealthCheckedAt = &now
	return http.StatusOK, map[string]any{
		"ok":     true,
		"status": s.toStatusDTO(ctx, conn, team, canManage, requestOrigin, ""),
	}
}

// Disconnect deletes the team's Fused connection.
func (s *FusedService) Disconnect(ctx context.Context, companyID, teamRef string) (int, any) {
	team, code, errBody := s.resolveScopedTeam(ctx, companyID, teamRef)
	if code != 0 {
		return code, errBody
	}
	err := s.store.DeleteConnection(ctx, companyID, team.ID)
	if errors.Is(err, domain.ErrFusedConnectionNotFound) {
		return http.StatusOK, map[string]any{"disconnected": true}
	}
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "delete_failed", "message": "Failed to disconnect Fused"}
	}
	s.notifyChanged()
	return http.StatusOK, map[string]any{"disconnected": true}
}

// GetOpenAPIAndTypes returns the team's cached OpenAPI specification, operation summaries,
// and generated TypeScript `.d.ts` declaration for `.threadify/types/fused-operations.d.ts`.
func (s *FusedService) GetOpenAPIAndTypes(ctx context.Context, companyID, teamRef string) (int, any) {
	team, code, errBody := s.resolveScopedTeam(ctx, companyID, teamRef)
	if code != 0 {
		return code, errBody
	}
	teamDTO := FusedTeamRefDTO{ID: team.ID, Name: team.Name, Slug: team.Slug, IsDefault: team.IsDefault}
	conn, err := s.store.GetConnection(ctx, companyID, team.ID)
	if errors.Is(err, domain.ErrFusedConnectionNotFound) {
		return http.StatusOK, FusedOpenAPIResponse{
			Connected:  false,
			Team:       teamDTO,
			Operations: []FusedOperationSummary{},
			Types:      GenerateFusedOperationsDTS("", "", nil),
		}
	}
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "load_failed", "message": "Failed to load Fused connection"}
	}
	// If OpenAPI isn't cached yet and OAuth management token is available, fetch once lazily.
	if len(conn.CachedOpenAPIJSON) == 0 && conn.OAuthAccessTokenCipher != "" && conn.ActiveVersionID != "" {
		if accessTok, aErr := s.validManagementAccessToken(ctx, conn); aErr == nil {
			if openapiRaw, oErr := s.client.FetchAppOpenAPI(ctx, conn.EngineURL, accessTok, conn.ActiveVersionID); oErr == nil {
				conn.CachedOpenAPIJSON = openapiRaw
				_, _ = s.store.UpsertConnection(ctx, conn)
			}
		}
	}
	ops := ParseFusedOpenAPIOperations(conn.CachedOpenAPIJSON)
	return http.StatusOK, FusedOpenAPIResponse{
		Connected:          conn.ActiveVersionID != "",
		Team:               teamDTO,
		EngineURL:          conn.EngineURL,
		AppName:            conn.AppName,
		AppFamilyID:        conn.AppFamilyID,
		ActiveVersionID:    conn.ActiveVersionID,
		ActiveVersionLabel: conn.ActiveVersionLabel,
		Operations:         ops,
		OpenAPI:            conn.CachedOpenAPIJSON,
		Types:              GenerateFusedOperationsDTS(conn.AppName, conn.ActiveVersionLabel, conn.CachedOpenAPIJSON),
	}
}

// ListWebhookEventSpecs implements WebhookEventCatalogProvider so Fused's connected
// App webhooks (and OpenAPI 3.1 payload schemas) merge into `@threadify/webhooks`
// alongside any future webhook providers (such as Nango).
func (s *FusedService) ListWebhookEventSpecs(ctx context.Context, companyID, teamID string) (string, bool, []webhook.EventSpec, error) {
	conn, err := s.store.GetConnection(ctx, companyID, teamID)
	if errors.Is(err, domain.ErrFusedConnectionNotFound) {
		return "", false, nil, nil
	}
	if err != nil {
		return "", false, nil, err
	}
	conn = s.maybeBackfillDiscovery(ctx, conn)

	specs := webhook.ParseOpenAPIWebhooks(conn.CachedOpenAPIJSON)
	for i := range specs {
		specs[i].Source = "fused"
	}
	specs = fusedSvcAppendDiscoveredEventSpecs(specs, conn.CachedWebhooksJSON)
	return fusedSvcWebhookSourceLabel(conn), conn.ActiveVersionID != "", specs, nil
}

func fusedSvcWebhookSourceLabel(conn *domain.FusedConnection) string {
	appName := strings.TrimSpace(conn.AppName)
	if appName == "" {
		return "fused"
	}
	label := "fused: " + appName
	if ver := strings.TrimSpace(conn.ActiveVersionLabel); ver != "" {
		label += " (v" + ver + ")"
	}
	return label
}

func fusedSvcAppendDiscoveredEventSpecs(specs []webhook.EventSpec, cachedWebhooks json.RawMessage) []webhook.EventSpec {
	_, discoveredWebhooks := parseCachedDiscovery(cachedWebhooks)
	for _, wh := range discoveredWebhooks {
		if wh.ServiceSlug != "" && wh.Event != "" && !strings.Contains(wh.Event, "*") {
			specs = append(specs, webhook.EventSpec{
				Key:     wh.ServiceSlug + "." + wh.Event,
				Service: wh.ServiceSlug,
				Event:   wh.Event,
				Source:  "fused",
			})
		}
	}
	return specs
}

func mergeOpenAPIWebhooks(existing []FusedDiscoveredWebhook, openapiJSON json.RawMessage) []FusedDiscoveredWebhook {
	parsed := webhook.ParseOpenAPIWebhooks(openapiJSON)
	if len(parsed) == 0 {
		return existing
	}
	seen := make(map[string]bool, len(existing))
	out := make([]FusedDiscoveredWebhook, 0, len(existing)+len(parsed))
	for _, wh := range existing {
		key := strings.ToLower(strings.TrimSpace(wh.ServiceSlug)) + "." + strings.TrimSpace(wh.Event)
		seen[key] = true
		out = append(out, wh)
	}
	for _, owh := range parsed {
		if owh.Service == "" || owh.Event == "" {
			continue
		}
		key := strings.ToLower(owh.Service) + "." + owh.Event
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, FusedDiscoveredWebhook{
			ServiceSlug: owh.Service,
			Event:       owh.Event,
		})
	}
	return out
}

// ResolveRuntimeCredentials loads and decrypts the team's Fused execution credentials for `ctx.fused(...)`.
func (s *FusedService) ResolveRuntimeCredentials(ctx context.Context, companyID, teamID string) (*RuntimeFusedCredentials, error) {
	if s == nil || s.store == nil {
		return nil, errors.New("Fused connector service is unavailable")
	}
	resolvedTeamID, err := s.resolveRuntimeTeamID(ctx, companyID, teamID)
	if err != nil {
		return nil, err
	}
	conn, err := s.store.GetConnection(ctx, companyID, resolvedTeamID)
	if errors.Is(err, domain.ErrFusedConnectionNotFound) {
		return nil, errors.New("Fused connector is not configured for this team (connect Fused in /u/connectors/providers/fused)")
	}
	if err != nil {
		return nil, fmt.Errorf("failed to load Fused connection: %w", err)
	}
	if conn.EngineURL == "" || conn.ActiveVersionID == "" {
		return nil, errors.New("Fused connection has no active App Version configured")
	}
	execToken, err := s.cipher.Decrypt(conn.ExecutionTokenCiphertext)
	if err != nil || execToken == "" {
		return nil, errors.New("Fused connection has no valid execution token configured")
	}
	return &RuntimeFusedCredentials{
		TeamID:          conn.TeamID,
		EngineURL:       conn.EngineURL,
		GRPCURL:         conn.GRPCURL,
		ActiveVersionID: conn.ActiveVersionID,
		ExecutionToken:  execToken,
		WebhooksEnabled: conn.WebhooksEnabled,
	}, nil
}

func (s *FusedService) resolveRuntimeTeamID(ctx context.Context, companyID, teamID string) (string, error) {
	if strings.TrimSpace(teamID) != "" {
		return teamID, nil
	}
	team, err := s.store.ResolveTeam(ctx, companyID, "")
	if err != nil {
		return "", fmt.Errorf("failed to resolve team for Fused execution: %w", err)
	}
	return team.ID, nil
}

// --- Declarative Inbound Event Mappings ---

func (s *FusedService) ListEventMappings(ctx context.Context, companyID, teamRef string) (int, any) {
	team, code, errBody := s.resolveScopedTeam(ctx, companyID, teamRef)
	if code != 0 {
		return code, errBody
	}
	items, err := s.store.ListEventMappings(ctx, companyID, team.ID)
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "load_failed", "message": "Failed to list Fused event mappings"}
	}
	return http.StatusOK, map[string]any{
		"team":  FusedTeamRefDTO{ID: team.ID, Name: team.Name, Slug: team.Slug, IsDefault: team.IsDefault},
		"items": items,
	}
}

func (s *FusedService) SyncEventMappings(ctx context.Context, companyID, userID string, req SyncFusedMappingsRequest) (int, any) {
	team, code, errBody := s.resolveScopedTeam(ctx, companyID, req.Team)
	if code != 0 {
		return code, errBody
	}
	seenNames := make(map[string]bool, len(req.Mappings))
	normalized := make([]domain.FusedEventMapping, 0, len(req.Mappings))
	for i, in := range req.Mappings {
		m := fusedSvcNormalizeEventMapping(in)
		if code, errBody := fusedSvcValidateEventMapping(i, m, seenNames); code != 0 {
			return code, errBody
		}
		seenNames[m.Name] = true
		normalized = append(normalized, m)
	}

	items, err := s.store.SyncEventMappings(ctx, companyID, team.ID, userID, normalized, req.ReplaceAll)
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "sync_failed", "message": "Failed to sync Fused event mappings"}
	}
	s.notifyChanged()
	return http.StatusOK, map[string]any{
		"team":  FusedTeamRefDTO{ID: team.ID, Name: team.Name, Slug: team.Slug, IsDefault: team.IsDefault},
		"items": items,
	}
}

func fusedSvcNormalizeEventMapping(in FusedEventMappingInput) domain.FusedEventMapping {
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	threadKeyPath := strings.TrimSpace(in.ThreadKeyPath)
	threadRefKey := strings.TrimSpace(in.ThreadRefKey)
	if threadKeyPath != "" && threadRefKey == "" {
		threadRefKey = "threadify.thread_key"
	}
	m := domain.FusedEventMapping{
		ID:              strings.TrimSpace(in.ID),
		Name:            strings.TrimSpace(in.Name),
		ServiceSlug:     strings.TrimSpace(in.ServiceSlug),
		EventName:       strings.TrimSpace(in.EventName),
		RulebookName:    strings.TrimSpace(in.RulebookName),
		StepName:        strings.TrimSpace(in.StepName),
		ThreadRefKey:    threadRefKey,
		ThreadKeyPath:   threadKeyPath,
		RefMappings:     in.RefMappings,
		ContextMappings: in.ContextMappings,
		Status:          strings.ToLower(strings.TrimSpace(in.Status)),
		Enabled:         enabled,
	}
	if m.Status == "" {
		m.Status = "success"
	}
	if m.Name == "" && m.ServiceSlug != "" && m.EventName != "" && m.RulebookName != "" && m.StepName != "" {
		m.Name = fmt.Sprintf("%s.%s->%s.%s", m.ServiceSlug, m.EventName, m.RulebookName, m.StepName)
	}
	return m
}

func fusedSvcValidateEventMapping(i int, m domain.FusedEventMapping, seenNames map[string]bool) (int, any) {
	if m.ServiceSlug == "" || m.EventName == "" || m.RulebookName == "" || m.StepName == "" || m.Name == "" {
		return http.StatusBadRequest, map[string]any{
			"error":   "invalid_mapping",
			"message": fmt.Sprintf("mapping[%d] requires service, event, rulebook, and step", i),
		}
	}
	switch m.Status {
	case "success", "failed", "error", "in_progress":
	default:
		return http.StatusBadRequest, map[string]any{
			"error":   "invalid_mapping_status",
			"message": fmt.Sprintf("mapping %q status must be success, failed, error, or in_progress", m.Name),
		}
	}
	if seenNames[m.Name] {
		return http.StatusBadRequest, map[string]any{
			"error":   "duplicate_mapping_name",
			"message": fmt.Sprintf("duplicate mapping name %q in sync request", m.Name),
		}
	}
	return 0, nil
}

func (s *FusedService) DeleteEventMapping(ctx context.Context, companyID, teamRef, mappingID string) (int, any) {
	team, code, errBody := s.resolveScopedTeam(ctx, companyID, teamRef)
	if code != 0 {
		return code, errBody
	}
	err := s.store.DeleteEventMapping(ctx, companyID, team.ID, mappingID)
	if errors.Is(err, domain.ErrFusedMappingNotFound) {
		return http.StatusNotFound, map[string]any{"error": "not_found", "message": "Webhook route not found"}
	}
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "delete_failed", "message": "Failed to delete webhook route"}
	}
	s.notifyChanged()
	items, _ := s.store.ListEventMappings(ctx, companyID, team.ID)
	if items == nil {
		items = []domain.FusedEventMapping{}
	}
	return http.StatusOK, map[string]any{
		"team":  FusedTeamRefDTO{ID: team.ID, Name: team.Name, Slug: team.Slug, IsDefault: team.IsDefault},
		"items": items,
	}
}

func (s *FusedService) refreshAppMetadataWithOAuth(ctx context.Context, conn *domain.FusedConnection, accessToken, versionID string) {
	if openapiRaw, oErr := s.client.FetchAppOpenAPI(ctx, conn.EngineURL, accessToken, versionID); oErr == nil {
		conn.CachedOpenAPIJSON = openapiRaw
		fusedSvcApplyOpenAPIMeta(conn, openapiRaw)
	} else {
		s.logger.Warn("could not export Fused OpenAPI for app version", zap.Error(oErr))
	}

	if disc, wErr := s.client.FetchAppDiscovery(ctx, conn.EngineURL, accessToken, versionID); wErr == nil && disc != nil {
		if rawWH, mErr := json.Marshal(disc); mErr == nil {
			conn.CachedWebhooksJSON = rawWH
		}
	}
}

func fusedSvcApplyOpenAPIMeta(conn *domain.FusedConnection, openapiRaw json.RawMessage) {
	var meta map[string]any
	if json.Unmarshal(openapiRaw, &meta) != nil {
		return
	}
	if conn.AppName == "" {
		if n, ok := meta["x-fused-app-name"].(string); ok {
			conn.AppName = n
		}
	}
	if conn.ActiveVersionLabel == "" {
		if v, ok := meta["x-fused-app-version"].(string); ok {
			conn.ActiveVersionLabel = v
		}
	}
	if conn.GRPCURL == "" {
		if g, ok := meta["x-fused-grpc-url"].(string); ok && strings.TrimSpace(g) != "" {
			if normalized, nErr := NormalizeFusedGRPCURL(g); nErr == nil {
				conn.GRPCURL = normalized
			}
		}
	}
}

func cachedDiscoveryHasServices(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return false
	}
	_, ok := obj["services"]
	return ok
}

func parseCachedDiscovery(raw json.RawMessage) ([]FusedAppServiceSummary, []FusedDiscoveredWebhook) {
	if len(raw) == 0 {
		return []FusedAppServiceSummary{}, []FusedDiscoveredWebhook{}
	}
	var structured FusedAppDiscovery
	if err := json.Unmarshal(raw, &structured); err == nil && (structured.Services != nil || structured.Webhooks != nil) {
		if structured.Services == nil {
			structured.Services = []FusedAppServiceSummary{}
		}
		if structured.Webhooks == nil {
			structured.Webhooks = []FusedDiscoveredWebhook{}
		}
		return structured.Services, structured.Webhooks
	}
	var legacy []FusedDiscoveredWebhook
	if err := json.Unmarshal(raw, &legacy); err == nil && legacy != nil {
		return fusedSvcServicesFromLegacyWebhooks(legacy), legacy
	}
	return []FusedAppServiceSummary{}, []FusedDiscoveredWebhook{}
}

func fusedSvcServicesFromLegacyWebhooks(legacy []FusedDiscoveredWebhook) []FusedAppServiceSummary {
	svcBySlug := map[string]*FusedAppServiceSummary{}
	var slugs []string
	for _, wh := range legacy {
		entry := svcBySlug[wh.ServiceSlug]
		if entry == nil {
			entry = &FusedAppServiceSummary{
				ServiceID:   wh.ServiceID,
				ServiceSlug: wh.ServiceSlug,
				ServiceName: wh.ServiceName,
				Webhooks:    []string{},
			}
			svcBySlug[wh.ServiceSlug] = entry
			slugs = append(slugs, wh.ServiceSlug)
		}
		if wh.SelectAll || wh.Event == "*" {
			entry.WebhookSelectAll = true
		} else if wh.Event != "" {
			entry.Webhooks = append(entry.Webhooks, wh.Event)
			entry.WebhookCount++
		}
	}
	services := make([]FusedAppServiceSummary, 0, len(slugs))
	for _, slug := range slugs {
		services = append(services, *svcBySlug[slug])
	}
	return services
}

func parseCachedWebhooks(raw json.RawMessage) []FusedDiscoveredWebhook {
	_, wh := parseCachedDiscovery(raw)
	return wh
}
