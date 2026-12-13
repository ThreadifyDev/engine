package service

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/job"
	"github.com/threadify/engine/pkg/webhook"
)

type NangoService struct {
	store     domain.NangoStore
	cipher    *FusedCipher
	client    *NangoClient
	webhooks  *WebhookService
	publicURL string
}

func NewNangoService(store domain.NangoStore, cipher *FusedCipher, webhooks *WebhookService, publicURL string) *NangoService {
	return &NangoService{store: store, cipher: cipher, client: &NangoClient{}, webhooks: webhooks, publicURL: strings.TrimRight(publicURL, "/")}
}

type NangoSaveRequest struct {
	Team              string `json:"team,omitempty"`
	BaseURL           string `json:"baseUrl"`
	SecretKey         string `json:"secretKey,omitempty"`
	WebhookSigningKey string `json:"webhookSigningKey,omitempty"`
	WebhooksEnabled   bool   `json:"webhooksEnabled"`
}

type NangoStatus struct {
	Connected            bool            `json:"connected"`
	CanManage            bool            `json:"can_manage"`
	Team                 FusedTeamRefDTO `json:"team"`
	BaseURL              string          `json:"baseUrl"`
	HasSecretKey         bool            `json:"hasSecretKey"`
	HasWebhookSigningKey bool            `json:"hasWebhookSigningKey"`
	WebhooksEnabled      bool            `json:"webhooksEnabled"`
	WebhookURL           string          `json:"webhookUrl"`
}

func nangoError(status int, code, message string) (int, any) {
	return status, map[string]any{"error": code, "message": message}
}

func (s *NangoService) status(team *domain.FusedTeamInfo, c *domain.NangoConnection, canManage bool, origin string) NangoStatus {
	base := s.publicURL
	if base == "" {
		base = strings.TrimRight(origin, "/")
	}
	status := NangoStatus{CanManage: canManage, BaseURL: defaultNangoURL,
		Team:       FusedTeamRefDTO{ID: team.ID, Name: team.Name, Slug: team.Slug, IsDefault: team.IsDefault},
		WebhookURL: base + "/v1/webhooks/nango/" + url.PathEscape(team.Slug)}
	if c != nil {
		status.Connected = c.SecretKeyCiphertext != ""
		status.BaseURL = c.BaseURL
		status.HasSecretKey = c.SecretKeyCiphertext != ""
		status.HasWebhookSigningKey = c.WebhookSigningKeyCiphertext != ""
		status.WebhooksEnabled = c.WebhooksEnabled
	}
	return status
}

func (s *NangoService) GetStatus(ctx context.Context, companyID, teamRef string, canManage bool, origin string) (int, any) {
	team, code, body := resolveConnectorTeam(ctx, s.store, companyID, teamRef)
	if code != 0 {
		return code, body
	}
	c, err := s.store.GetConnection(ctx, companyID, team.ID)
	if err != nil && !errors.Is(err, domain.ErrNangoConnectionNotFound) {
		return nangoError(500, "load_failed", "Failed to load Nango connection")
	}
	return http.StatusOK, s.status(team, c, canManage, origin)
}

type nangoInputError string

func (e nangoInputError) Error() string { return string(e) }

func (s *NangoService) Save(ctx context.Context, companyID, actorID string, req NangoSaveRequest, origin string) (int, any) {
	team, code, body := resolveConnectorTeam(ctx, s.store, companyID, req.Team)
	if code != 0 {
		return code, body
	}
	baseURL, err := normalizeNangoURL(req.BaseURL)
	if err != nil {
		return nangoError(400, "invalid_url", err.Error())
	}
	secret, err := s.cipher.Encrypt(strings.TrimSpace(req.SecretKey))
	if err != nil {
		return nangoError(500, "encrypt_failed", "Failed to encrypt Nango API key")
	}
	signing, err := s.cipher.Encrypt(strings.TrimSpace(req.WebhookSigningKey))
	if err != nil {
		return nangoError(500, "encrypt_failed", "Failed to encrypt Nango signing key")
	}
	var saved domain.NangoConnection
	err = s.store.UpdateConnection(ctx, companyID, team.ID, actorID, func(c *domain.NangoConnection) error {
		if updateErr := nangoSvcApplyConnectionUpdate(c, baseURL, secret, signing, req.WebhooksEnabled); updateErr != nil {
			return updateErr
		}
		saved = *c
		return nil
	})
	var invalid nangoInputError
	if errors.As(err, &invalid) {
		return nangoError(400, "invalid_configuration", invalid.Error())
	}
	if err != nil {
		return nangoError(500, "save_failed", "Failed to save Nango connection")
	}
	return http.StatusOK, s.status(team, &saved, true, origin)
}

func nangoSvcApplyConnectionUpdate(c *domain.NangoConnection, baseURL, secret, signing string, webhooksEnabled bool) error {
	if c.BaseURL != baseURL {
		c.SecretKeyCiphertext = ""
		c.WebhookSigningKeyCiphertext = ""
	}
	if secret != "" {
		c.SecretKeyCiphertext = secret
	}
	if c.SecretKeyCiphertext == "" {
		return nangoInputError("A Nango environment API key is required for this URL")
	}
	if signing != "" {
		c.WebhookSigningKeyCiphertext = signing
	}
	if webhooksEnabled && c.WebhookSigningKeyCiphertext == "" {
		return nangoInputError("A Nango webhook signing key is required to enable webhooks")
	}
	c.BaseURL, c.WebhooksEnabled = baseURL, webhooksEnabled
	return nil
}

func (s *NangoService) Test(ctx context.Context, companyID, teamRef string) (int, any) {
	team, code, body := resolveConnectorTeam(ctx, s.store, companyID, teamRef)
	if code != 0 {
		return code, body
	}
	c, key, err := s.credentials(ctx, companyID, team.ID)
	if err != nil {
		return nangoError(400, "not_configured", err.Error())
	}
	if err := s.client.Test(ctx, c.BaseURL, key); err != nil {
		return nangoError(502, "connection_failed", err.Error())
	}
	return http.StatusOK, map[string]any{"ok": true}
}

func (s *NangoService) Disconnect(ctx context.Context, companyID, teamRef string) (int, any) {
	team, code, body := resolveConnectorTeam(ctx, s.store, companyID, teamRef)
	if code != 0 {
		return code, body
	}
	if err := s.store.DeleteConnection(ctx, companyID, team.ID); err != nil {
		return nangoError(500, "delete_failed", "Failed to disconnect Nango")
	}
	return http.StatusOK, map[string]any{"disconnected": true}
}

func (s *NangoService) credentials(ctx context.Context, companyID, teamID string) (*domain.NangoConnection, string, error) {
	if teamID == "" || teamID == "-" {
		return nil, "", errors.New("Nango requires a job team")
	}
	c, err := s.store.GetConnection(ctx, companyID, teamID)
	if errors.Is(err, domain.ErrNangoConnectionNotFound) {
		return nil, "", errors.New("Nango is not configured for this team")
	}
	if err != nil {
		return nil, "", errors.New("Failed to load Nango credentials")
	}
	key, err := s.cipher.Decrypt(c.SecretKeyCiphertext)
	if err != nil || key == "" {
		return nil, "", errors.New("Failed to decrypt Nango credentials")
	}
	return c, key, nil
}

func (s *NangoService) CallAction(ctx context.Context, companyID, teamID string, req job.NangoAction) (job.NangoResponse, error) {
	c, key, err := s.credentials(ctx, companyID, teamID)
	if err != nil {
		return job.NangoResponse{}, err
	}
	return s.client.Action(ctx, c.BaseURL, key, req)
}

func (s *NangoService) ListWebhookEventSpecs(ctx context.Context, companyID, teamID string) (string, bool, []webhook.EventSpec, error) {
	_, err := s.store.GetConnection(ctx, companyID, teamID)
	if errors.Is(err, domain.ErrNangoConnectionNotFound) {
		return "nango", false, nil, nil
	}
	if err != nil {
		return "nango", false, nil, err
	}
	var specs []webhook.EventSpec
	for _, event := range []string{"auth", "sync", "forward", "async_action"} {
		specs = append(specs, webhook.EventSpec{Key: "nango." + event, Service: "nango", Event: event, Source: "nango",
			Schema: map[string]any{"type": "object", "required": []any{"type", "providerConfigKey"}, "properties": map[string]any{
				"type":              map[string]any{"type": "string", "enum": []any{event}},
				"providerConfigKey": map[string]any{"type": "string"},
				"connectionId":      map[string]any{"type": "string"},
				"payload":           map[string]any{},
			}, "additionalProperties": true}})
	}
	return "nango", true, specs, nil
}
