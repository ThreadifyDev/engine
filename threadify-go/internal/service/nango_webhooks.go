package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/threadify/engine/internal/domain"
	sharedauth "threadify-go/shared/auth"
)

func verifyNangoWebhook(raw []byte, signature, key string) bool {
	provided, err := hex.DecodeString(signature)
	if err != nil || key == "" {
		return false
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(raw)
	return hmac.Equal(provided, mac.Sum(nil))
}

func (s *NangoService) HandleWebhook(ctx context.Context, threads WebhookThreadWriter, teamSlug string, headers http.Header, raw []byte) (int, any) {
	ctx, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()

	team, code, body := s.verifyWebhookRequest(ctx, teamSlug, headers, raw)
	if code != 0 {
		return code, body
	}
	event, payload, code, body := nangoWhParsePayload(raw)
	if code != 0 {
		return code, body
	}
	if s.webhooks == nil || threads == nil {
		return nangoError(503, "unavailable", "Webhook ingestion is unavailable")
	}
	return s.ingestWebhookDelivery(ctx, threads, team, event, payload, raw)
}

func (s *NangoService) verifyWebhookRequest(ctx context.Context, teamSlug string, headers http.Header, raw []byte) (*domain.FusedTeamInfo, int, any) {
	team, err := s.store.ResolveTeamBySlugPublic(ctx, teamSlug)
	if err != nil {
		code, body := nangoError(404, "team_not_found", "Target team not found")
		return nil, code, body
	}
	c, err := s.store.GetConnection(ctx, team.CompanyID, team.ID)
	if errors.Is(err, domain.ErrNangoConnectionNotFound) {
		code, body := nangoError(404, "not_configured", "Nango is not configured for this team")
		return nil, code, body
	}
	if err != nil {
		code, body := nangoError(500, "load_failed", "Failed to load Nango connection")
		return nil, code, body
	}
	if !c.WebhooksEnabled {
		code, body := nangoError(403, "webhooks_disabled", "Nango webhooks are disabled")
		return nil, code, body
	}
	key, err := s.cipher.Decrypt(c.WebhookSigningKeyCiphertext)
	if err != nil {
		code, body := nangoError(500, "decrypt_failed", "Failed to decrypt webhook signing key")
		return nil, code, body
	}
	if !verifyNangoWebhook(raw, headers.Get("X-Nango-Hmac-Sha256"), key) {
		code, body := nangoError(401, "unauthorized", "Invalid Nango webhook signature")
		return nil, code, body
	}
	return team, 0, nil
}

func nangoWhParsePayload(raw []byte) (string, map[string]any, int, any) {
	var payload map[string]any
	if json.Unmarshal(raw, &payload) != nil || payload == nil {
		code, body := nangoError(400, "invalid_body", "Webhook body must be a JSON object")
		return "", nil, code, body
	}
	event := stringField(payload, "type")
	if event == "" {
		code, body := nangoError(400, "invalid_event", "Nango webhook type is required")
		return "", nil, code, body
	}
	switch event {
	case "auth", "sync", "forward", "async_action":
	default:
		return "", nil, http.StatusOK, map[string]any{"ignored": true}
	}
	if stringField(payload, "providerConfigKey") == "" {
		code, body := nangoError(400, "invalid_event", "Nango providerConfigKey is required")
		return "", nil, code, body
	}
	if payload["unverified"] == true {
		code, body := nangoError(400, "unverified_event", "Nango could not verify this provider webhook")
		return "", nil, code, body
	}
	return event, payload, 0, nil
}

func (s *NangoService) ingestWebhookDelivery(ctx context.Context, threads WebhookThreadWriter, team *domain.FusedTeamInfo, event string, payload map[string]any, raw []byte) (int, any) {
	ctx = context.WithValue(ctx, sharedauth.CtxCompanyID, team.CompanyID)
	ctx = context.WithValue(ctx, sharedauth.CtxTeamID, team.ID)
	digest := sha256.Sum256(raw)
	result := &WebhookIngestResult{Service: "nango", Event: event, ThreadIDs: []string{}, StepIDs: []string{}}
	duplicate, err := s.store.WithWebhookDelivery(ctx, team.CompanyID, team.ID, hex.EncodeToString(digest[:]), func(id string) error {
		result.DeliveryID = id
		// Preserve the Nango envelope, including connection attribution, as event.body.
		outputs, err := s.webhooks.ExecuteLiveForEvent(ctx, team.CompanyID, team.ID, id, "nango", event, payload)
		if err != nil {
			return err
		}
		result.MatchedMappings = len(outputs)
		outputs, result.Skipped = splitSkippedWebhooks(outputs)
		for _, output := range outputs {
			threadID, stepID, err := applyCodeWebhookOutput(ctx, s.store, threads, team, "nango", id, "nango", event, output)
			if err != nil {
				return err
			}
			result.ThreadIDs = append(result.ThreadIDs, threadID)
			result.StepIDs = append(result.StepIDs, stepID)
		}
		return nil
	})
	if err != nil {
		return nangoError(500, "ingest_failed", "Failed to ingest Nango webhook; delivery may be retried")
	}
	result.Duplicate = duplicate
	return http.StatusOK, result
}
