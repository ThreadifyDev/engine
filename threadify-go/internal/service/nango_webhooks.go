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
	team, err := s.store.ResolveTeamBySlugPublic(ctx, teamSlug)
	if err != nil {
		return nangoError(404, "team_not_found", "Target team not found")
	}
	c, err := s.store.GetConnection(ctx, team.CompanyID, team.ID)
	if errors.Is(err, domain.ErrNangoConnectionNotFound) {
		return nangoError(404, "not_configured", "Nango is not configured for this team")
	}
	if err != nil {
		return nangoError(500, "load_failed", "Failed to load Nango connection")
	}
	if !c.WebhooksEnabled {
		return nangoError(403, "webhooks_disabled", "Nango webhooks are disabled")
	}
	key, err := s.cipher.Decrypt(c.WebhookSigningKeyCiphertext)
	if err != nil {
		return nangoError(500, "decrypt_failed", "Failed to decrypt webhook signing key")
	}
	if !verifyNangoWebhook(raw, headers.Get("X-Nango-Hmac-Sha256"), key) {
		return nangoError(401, "unauthorized", "Invalid Nango webhook signature")
	}
	var payload map[string]any
	if json.Unmarshal(raw, &payload) != nil || payload == nil {
		return nangoError(400, "invalid_body", "Webhook body must be a JSON object")
	}
	event := stringField(payload, "type")
	if event == "" {
		return nangoError(400, "invalid_event", "Nango webhook type is required")
	}
	switch event {
	case "auth", "sync", "forward", "async_action":
	default:
		return http.StatusOK, map[string]any{"ignored": true}
	}
	if stringField(payload, "providerConfigKey") == "" {
		return nangoError(400, "invalid_event", "Nango providerConfigKey is required")
	}
	if payload["unverified"] == true {
		return nangoError(400, "unverified_event", "Nango could not verify this provider webhook")
	}
	if s.webhooks == nil || threads == nil {
		return nangoError(503, "unavailable", "Webhook ingestion is unavailable")
	}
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
		for _, output := range outputs {
			threadID, stepID, err := applyCodeWebhookOutput(ctx, s.store, threads, team, "nango", id, "nango", event, output)
			if err != nil {
				return err
			}
			result.ThreadIDs = append(result.ThreadIDs, threadID)
			result.StepIDs = append(result.StepIDs, stepID)
		}
		result.MatchedMappings = len(outputs)
		return nil
	})
	if err != nil {
		return nangoError(500, "ingest_failed", "Failed to ingest Nango webhook; delivery may be retried")
	}
	result.Duplicate = duplicate
	return http.StatusOK, result
}
