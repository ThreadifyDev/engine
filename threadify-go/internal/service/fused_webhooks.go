package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	sharedauth "threadify-go/shared/auth"
	shderrors "threadify-go/shared/errors"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/fusedpb"
	"github.com/threadify/engine/pkg/webhook"
)

// FusedThreadWriter is the narrow ingestion interface satisfied by *ThreadService.
type FusedThreadWriter interface {
	LookupThreadForIngestion(ctx context.Context, threadID, ownerID, companyID string) (*domain.Thread, error)
	StartThreadForIngestion(ctx context.Context, req *domain.StartThreadCmd, ownerID, companyID string) *domain.StartThreadResponse
	RecordEventForIngestion(ctx context.Context, req *domain.RecordEventCmd, ownerID, companyID string) *domain.RecordEventResponse
}

type FusedWebhookIngestResult struct {
	Duplicate       bool     `json:"duplicate"`
	DeliveryID      string   `json:"deliveryId"`
	Service         string   `json:"service"`
	Event           string   `json:"event"`
	MatchedMappings int      `json:"matchedMappings"`
	ThreadIDs       []string `json:"threadIds"`
	StepIDs         []string `json:"stepIds"`
}

// VerifyHTTPWebhookAuth validates an inbound HTTP webhook request against the team's decrypted webhook secret.
// Supports HMAC-SHA256 (`X-Fused-Signature` / `X-Webhook-Signature`: `sha256=<hex>` or `<hex>`)
// as well as token headers (`X-Fused-Webhook-Token` or `Authorization: Bearer <secret>`).
func VerifyHTTPWebhookAuth(rawBody []byte, headers http.Header, secret string) bool {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return false
	}
	for _, sigHeader := range []string{"X-Fused-Signature", "X-Webhook-Signature", "X-Hub-Signature-256"} {
		sig := strings.TrimSpace(headers.Get(sigHeader))
		if sig == "" {
			continue
		}
		sig = strings.TrimPrefix(sig, "sha256=")
		sig = strings.TrimPrefix(sig, "v1=")
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(rawBody)
		expectedHex := hex.EncodeToString(mac.Sum(nil))
		if subtle.ConstantTimeCompare([]byte(strings.ToLower(sig)), []byte(expectedHex)) == 1 {
			return true
		}
	}
	if tok := strings.TrimSpace(headers.Get("X-Fused-Webhook-Token")); tok != "" {
		if subtle.ConstantTimeCompare([]byte(tok), []byte(secret)) == 1 {
			return true
		}
	}
	if auth := strings.TrimSpace(headers.Get("Authorization")); strings.HasPrefix(auth, "Bearer ") {
		tok := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		if subtle.ConstantTimeCompare([]byte(tok), []byte(secret)) == 1 {
			return true
		}
	}
	return false
}

// ParseInboundFusedEvent extracts `(deliveryID, serviceSlug, eventName, payload)` from an HTTP webhook request.
func ParseInboundFusedEvent(rawBody []byte, headers http.Header) (string, string, string, map[string]any, error) {
	var bodyMap map[string]any
	if len(strings.TrimSpace(string(rawBody))) == 0 {
		return "", "", "", nil, errors.New("webhook request body is empty")
	}
	if err := json.Unmarshal(rawBody, &bodyMap); err != nil || bodyMap == nil {
		return "", "", "", nil, errors.New("webhook request body must be a JSON object")
	}

	deliveryID := firstNonEmptyString(
		headers.Get("X-Fused-Delivery-ID"),
		headers.Get("X-Webhook-Msg-ID"),
		headers.Get("X-Fused-Event-ID"),
		headers.Get("Idempotency-Key"),
		stringField(bodyMap, "deliveryId"),
		stringField(bodyMap, "delivery_id"),
		stringField(bodyMap, "eventId"),
		stringField(bodyMap, "event_id"),
		stringField(bodyMap, "id"),
	)
	if deliveryID == "" {
		sum := sha256.Sum256(rawBody)
		deliveryID = "sha256:" + hex.EncodeToString(sum[:16])
	}

	serviceSlug := firstNonEmptyString(
		headers.Get("X-Fused-Service"),
		stringField(bodyMap, "service"),
		stringField(bodyMap, "service_slug"),
		stringField(bodyMap, "provider"),
	)
	eventName := firstNonEmptyString(
		headers.Get("X-Fused-Event"),
		stringField(bodyMap, "event"),
		stringField(bodyMap, "event_name"),
		stringField(bodyMap, "type"),
	)

	serviceSlug, eventName = normalizeServiceAndEvent(serviceSlug, eventName)
	if eventName == "" {
		return "", "", "", nil, errors.New("missing event name (provide `event` in JSON body or `X-Fused-Event` header)")
	}
	if serviceSlug == "" {
		serviceSlug = "*"
	}
	return deliveryID, serviceSlug, eventName, bodyMap, nil
}

func normalizeServiceAndEvent(serviceSlug, eventName string) (string, string) {
	serviceSlug = strings.TrimSpace(serviceSlug)
	eventName = strings.TrimSpace(eventName)
	if serviceSlug == "" && strings.Contains(eventName, ".") {
		idx := strings.IndexByte(eventName, '.')
		if idx > 0 && idx < len(eventName)-1 {
			return eventName[:idx], eventName[idx+1:]
		}
	}
	return serviceSlug, eventName
}

// HandleHTTPWebhook authenticates and ingests an inbound HTTP webhook from Fused.
func (s *FusedService) HandleHTTPWebhook(ctx context.Context, threads FusedThreadWriter, teamSlug string, headers http.Header, rawBody []byte) (int, any) {
	if s == nil || s.store == nil || threads == nil {
		return http.StatusServiceUnavailable, map[string]any{"error": "unavailable", "message": "Fused webhook ingestion is unavailable"}
	}
	if strings.TrimSpace(teamSlug) == "" {
		teamSlug = strings.TrimSpace(headers.Get("X-Threadify-Team"))
	}
	team, err := s.store.ResolveTeamBySlugPublic(ctx, teamSlug)
	if err != nil || team == nil {
		return http.StatusNotFound, map[string]any{"error": "team_not_found", "message": "Target team not found"}
	}
	conn, err := s.store.GetConnection(ctx, team.CompanyID, team.ID)
	if errors.Is(err, domain.ErrFusedConnectionNotFound) || conn == nil {
		return http.StatusNotFound, map[string]any{"error": "not_configured", "message": "Fused connector is not configured for this team"}
	}
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "load_failed", "message": "Failed to load Fused connection"}
	}
	if conn.WebhookSecretCiphertext == "" {
		return http.StatusUnauthorized, map[string]any{"error": "webhook_secret_unset", "message": "No webhook secret is configured for this team"}
	}
	secret, err := s.cipher.Decrypt(conn.WebhookSecretCiphertext)
	if err != nil || secret == "" {
		return http.StatusInternalServerError, map[string]any{"error": "decrypt_failed", "message": "Failed to verify webhook secret"}
	}
	if !VerifyHTTPWebhookAuth(rawBody, headers, secret) {
		return http.StatusUnauthorized, map[string]any{"error": "unauthorized", "message": "Invalid webhook signature or token"}
	}

	deliveryID, serviceSlug, eventName, payload, err := ParseInboundFusedEvent(rawBody, headers)
	if err != nil {
		return http.StatusBadRequest, map[string]any{"error": "invalid_event", "message": err.Error()}
	}

	res, err := s.IngestWebhookEvent(ctx, threads, team, deliveryID, serviceSlug, eventName, "http", payload)
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "ingest_failed", "message": err.Error()}
	}
	return http.StatusOK, res
}

// IngestWebhookEvent deduplicates an inbound Fused event and records mapped ledger steps onto Threadify threads.
func (s *FusedService) IngestWebhookEvent(
	ctx context.Context,
	threads FusedThreadWriter,
	team *domain.FusedTeamInfo,
	deliveryID, serviceSlug, eventName, source string,
	payload map[string]any,
) (*FusedWebhookIngestResult, error) {
	serviceSlug, eventName = normalizeServiceAndEvent(serviceSlug, eventName)
	resolvedServiceSlug := s.resolveCanonicalServiceSlug(ctx, team.CompanyID, team.ID, serviceSlug)

	claimed, err := s.store.ClaimWebhookDelivery(ctx, &domain.FusedWebhookDelivery{
		CompanyID:   team.CompanyID,
		TeamID:      team.ID,
		DeliveryID:  deliveryID,
		ServiceSlug: resolvedServiceSlug,
		EventName:   eventName,
		Source:      source,
	})
	if err != nil {
		return nil, fmt.Errorf("claim webhook delivery: %w", err)
	}
	if !claimed {
		return &FusedWebhookIngestResult{
			Duplicate:  true,
			DeliveryID: deliveryID,
			Service:    resolvedServiceSlug,
			Event:      eventName,
			ThreadIDs:  []string{},
			StepIDs:    []string{},
		}, nil
	}

	// Ensure ThreadService attaches team.ID in thread_teams and enforces team-scoped rulebooks/workflows.
	ingestCtx := context.WithValue(ctx, sharedauth.CtxCompanyID, team.CompanyID)
	ingestCtx = context.WithValue(ingestCtx, sharedauth.CtxTeamID, team.ID)

	var codeOutputs []ExecutedWebhookOutput
	if s.webhookSvc != nil {
		codeOutputs, err = s.webhookSvc.ExecuteLiveForEvent(ingestCtx, team.CompanyID, team.ID, deliveryID, resolvedServiceSlug, eventName, payload)
		if err != nil {
			_ = s.store.ReleaseWebhookDelivery(ctx, team.CompanyID, team.ID, deliveryID)
			return nil, fmt.Errorf("execute @threadify/webhooks handler: %w", err)
		}
	}

	mappings, err := s.matchMappingsFlexible(ctx, team.CompanyID, team.ID, resolvedServiceSlug, eventName)
	if err != nil {
		_ = s.store.ReleaseWebhookDelivery(ctx, team.CompanyID, team.ID, deliveryID)
		return nil, fmt.Errorf("match event mappings: %w", err)
	}

	totalMatched := len(codeOutputs) + len(mappings)
	if totalMatched == 0 {
		_ = s.store.FinalizeWebhookDelivery(ctx, team.CompanyID, team.ID, deliveryID, 0, []string{})
		return &FusedWebhookIngestResult{
			Duplicate:       false,
			DeliveryID:      deliveryID,
			Service:         resolvedServiceSlug,
			Event:           eventName,
			MatchedMappings: 0,
			ThreadIDs:       []string{},
			StepIDs:         []string{},
		}, nil
	}

	threadIDs := make([]string, 0, totalMatched)
	stepIDs := make([]string, 0, totalMatched)
	seenThread := map[string]bool{}

	for _, execOut := range codeOutputs {
		threadID, stepID, recErr := s.applyCodeWebhookOutput(ingestCtx, threads, team, deliveryID, resolvedServiceSlug, eventName, execOut)
		if recErr != nil {
			_ = s.store.ReleaseWebhookDelivery(ctx, team.CompanyID, team.ID, deliveryID)
			return nil, recErr
		}
		if threadID != "" && !seenThread[threadID] {
			seenThread[threadID] = true
			threadIDs = append(threadIDs, threadID)
		}
		if stepID != "" {
			stepIDs = append(stepIDs, stepID)
		}
	}

	for _, m := range mappings {
		threadID, stepID, recErr := s.applySingleMapping(ingestCtx, threads, team, deliveryID, resolvedServiceSlug, eventName, m, payload)
		if recErr != nil {
			_ = s.store.ReleaseWebhookDelivery(ctx, team.CompanyID, team.ID, deliveryID)
			return nil, recErr
		}
		if threadID != "" && !seenThread[threadID] {
			seenThread[threadID] = true
			threadIDs = append(threadIDs, threadID)
		}
		if stepID != "" {
			stepIDs = append(stepIDs, stepID)
		}
	}

	_ = s.store.FinalizeWebhookDelivery(ctx, team.CompanyID, team.ID, deliveryID, totalMatched, threadIDs)
	return &FusedWebhookIngestResult{
		Duplicate:       false,
		DeliveryID:      deliveryID,
		Service:         resolvedServiceSlug,
		Event:           eventName,
		MatchedMappings: totalMatched,
		ThreadIDs:       threadIDs,
		StepIDs:         stepIDs,
	}, nil
}

func (s *FusedService) resolveCanonicalServiceSlug(ctx context.Context, companyID, teamID, serviceSlug string) string {
	if _, uErr := uuid.Parse(serviceSlug); uErr != nil {
		return serviceSlug
	}
	if conn, cErr := s.store.GetConnection(ctx, companyID, teamID); cErr == nil && conn != nil {
		services, webhooks := parseCachedDiscovery(conn.CachedWebhooksJSON)
		for _, svc := range services {
			if strings.EqualFold(svc.ServiceID, serviceSlug) && svc.ServiceSlug != "" {
				return svc.ServiceSlug
			}
		}
		for _, dw := range webhooks {
			if strings.EqualFold(dw.ServiceID, serviceSlug) && dw.ServiceSlug != "" {
				return dw.ServiceSlug
			}
		}
	}
	return serviceSlug
}

func (s *FusedService) applyCodeWebhookOutput(
	ctx context.Context,
	threads FusedThreadWriter,
	team *domain.FusedTeamInfo,
	deliveryID, serviceSlug, eventName string,
	execOut ExecutedWebhookOutput,
) (string, string, error) {
	out := execOut.Output
	if out == nil {
		return "", "", errors.New("webhook handler returned nil output")
	}

	linkRefKey := strings.TrimSpace(out.Thread.RefKey)
	corrValue := strings.TrimSpace(out.Thread.Value)
	if corrValue != "" && linkRefKey == "" {
		linkRefKey = "threadify.thread_key"
	}

	businessRefs := map[string]string{}
	if corrValue != "" && linkRefKey != "threadify.thread_key" {
		businessRefs[linkRefKey] = corrValue
	}
	for k, v := range out.Refs {
		if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
			businessRefs[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}

	ctxMap := map[string]string{}
	for k, v := range out.Context {
		ctxMap[k] = v
	}
	ctxMap["fused_service"] = serviceSlug
	ctxMap["fused_event"] = eventName
	ctxMap["fused_delivery_id"] = deliveryID
	ctxMap["webhook_handler"] = execOut.HandlerName

	ownerID := "fused:" + fallbackNonEmpty(serviceSlug, "webhook")
	serviceActor := "fused/" + fallbackNonEmpty(serviceSlug, "webhook")
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	rulebookOnNew := strings.TrimSpace(out.Thread.Rulebook)

	// 1. Join any existing active thread in `(companyID, teamID)` matching `(linkRefKey == corrValue)`,
	//    regardless of which rulebook (or general thread) governs that existing thread.
	var existingThread *domain.Thread
	threadID := ""
	if corrValue != "" {
		if foundID, fErr := s.store.FindActiveThreadByRef(ctx, team.CompanyID, team.ID, "", linkRefKey, corrValue); fErr == nil && foundID != "" {
			if th, lErr := threads.LookupThreadForIngestion(ctx, foundID, ownerID, team.CompanyID); lErr == nil && th != nil {
				existingThread = th
				threadID = foundID
			}
		}
	}

	// 2. If no active thread matched yet, start a new thread (general thread by default, or governed by `thread.rulebook`).
	seedKey := corrValue
	if seedKey == "" {
		seedKey = "fused:" + deliveryID + ":" + execOut.HandlerName
	} else if linkRefKey != "threadify.thread_key" {
		seedKey = linkRefKey + "=" + corrValue
	}
	if threadID == "" {
		threadID = deterministicFusedThreadID(team.CompanyID, team.ID, rulebookOnNew, seedKey)
		if th, lookupErr := threads.LookupThreadForIngestion(ctx, threadID, ownerID, team.CompanyID); lookupErr == nil && th != nil {
			existingThread = th
		} else if errors.Is(lookupErr, shderrors.ErrThreadNotFound) {
			startRefs := map[string]string{
				"threadify.thread_key": seedKey,
			}
			if linkRefKey == "threadify.thread_key" && corrValue != "" {
				startRefs["threadify.thread_key"] = corrValue
			}
			for k, v := range businessRefs {
				startRefs[k] = v
			}
			label := strings.TrimSpace(out.Thread.Label)
			if label == "" {
				prefix := fallbackNonEmpty(rulebookOnNew, serviceSlug+"."+eventName)
				displayKey := fallbackNonEmpty(corrValue, deliveryID)
				label = fmt.Sprintf("%s (%s)", prefix, displayKey)
			}
			startResp := threads.StartThreadForIngestion(ctx, &domain.StartThreadCmd{
				Action:       ActionStartThread,
				ThreadID:     threadID,
				Label:        label,
				ContractName: rulebookOnNew,
				Role:         "owner",
				ServiceName:  serviceActor,
				StartedAt:    nowStr,
				Refs:         startRefs,
				Tags:         []string{"fused", "fused:" + serviceSlug},
			}, ownerID, team.CompanyID)
			if startResp == nil || (startResp.Status != StepStatusSuccess && !strings.Contains(strings.ToLower(startResp.Message), "already exists")) {
				if th, recheckErr := threads.LookupThreadForIngestion(ctx, threadID, ownerID, team.CompanyID); recheckErr != nil {
					msg := "failed to start thread for @threadify/webhooks handler"
					if startResp != nil && startResp.Message != "" {
						msg = startResp.Message
					}
					return "", "", errors.New(msg)
				} else {
					existingThread = th
				}
			}
		} else if lookupErr != nil {
			return "", "", lookupErr
		}
	}
	_ = s.store.EnsureThreadTeam(ctx, threadID, team.ID)

	stepRefs := map[string]string{}
	for k, v := range businessRefs {
		if k == "threadify.thread_key" && existingThread != nil {
			continue
		}
		stepRefs[k] = v
	}

	stepStatus := strings.TrimSpace(out.Status)
	if stepStatus == "" {
		stepStatus = webhook.DefaultStepStatus()
	}
	idempKey := fmt.Sprintf("fused:%s:wh:%s", deliveryID, execOut.HandlerName)
	recResp := threads.RecordEventForIngestion(ctx, &domain.RecordEventCmd{
		Action:         ActionRecordThreadEvent,
		ThreadID:       threadID,
		StepName:       out.Step,
		Type:           "fused_webhook",
		StartedAt:      nowStr,
		FinishedAt:     nowStr,
		Context:        ctxMap,
		Refs:           stepRefs,
		Status:         stepStatus,
		ServiceName:    serviceActor,
		IdempotencyKey: idempKey,
	}, ownerID, team.CompanyID)
	if recResp == nil {
		return "", "", errors.New("record step for @threadify/webhooks handler returned nil response")
	}
	if recResp.IsDuplicate {
		return threadID, recResp.StepID, nil
	}
	if recResp.Status != StepStatusSuccess {
		return "", "", fmt.Errorf("record step %q failed: %s", out.Step, recResp.Message)
	}
	return threadID, recResp.StepID, nil
}

func (s *FusedService) matchMappingsFlexible(ctx context.Context, companyID, teamID, serviceSlug, eventName string) ([]domain.FusedEventMapping, error) {
	matched, err := s.store.MatchEventMappings(ctx, companyID, teamID, serviceSlug, eventName)
	if err != nil {
		return nil, err
	}
	if len(matched) > 0 {
		return matched, nil
	}
	// If gRPC SubscribeWebhooks sent `<serviceUUID>.<eventName>`, first resolve `<serviceUUID>` -> `<serviceSlug>`
	// from cached Fused App services/webhooks, then fall back to event-name matching when serviceSlug is a UUID.
	if _, uErr := uuid.Parse(serviceSlug); uErr == nil {
		if conn, cErr := s.store.GetConnection(ctx, companyID, teamID); cErr == nil && conn != nil {
			services, webhooks := parseCachedDiscovery(conn.CachedWebhooksJSON)
			resolvedSlug := ""
			for _, svc := range services {
				if strings.EqualFold(svc.ServiceID, serviceSlug) && svc.ServiceSlug != "" {
					resolvedSlug = svc.ServiceSlug
					break
				}
			}
			if resolvedSlug == "" {
				for _, dw := range webhooks {
					if strings.EqualFold(dw.ServiceID, serviceSlug) && dw.ServiceSlug != "" {
						resolvedSlug = dw.ServiceSlug
						break
					}
				}
			}
			if resolvedSlug != "" {
				if bySlug, mErr := s.store.MatchEventMappings(ctx, companyID, teamID, resolvedSlug, eventName); mErr == nil && len(bySlug) > 0 {
					return bySlug, nil
				}
			}
		}
		all, aErr := s.store.ListEventMappings(ctx, companyID, teamID)
		if aErr == nil {
			for _, m := range all {
				if m.Enabled && (m.EventName == "*" || strings.EqualFold(m.EventName, eventName)) {
					matched = append(matched, m)
				}
			}
		}
	}
	return matched, nil
}

func (s *FusedService) applySingleMapping(
	ctx context.Context,
	threads FusedThreadWriter,
	team *domain.FusedTeamInfo,
	deliveryID, serviceSlug, eventName string,
	m domain.FusedEventMapping,
	payload map[string]any,
) (string, string, error) {
	linkRefKey := strings.TrimSpace(m.ThreadRefKey)
	if linkRefKey == "" {
		linkRefKey = "threadify.thread_key"
	}

	corrValue := ""
	if strings.TrimSpace(m.ThreadKeyPath) != "" {
		if val, ok := ExtractDotPathString(payload, m.ThreadKeyPath); ok {
			corrValue = val
		}
	}

	businessRefs := map[string]string{}
	if corrValue != "" && linkRefKey != "threadify.thread_key" {
		businessRefs[linkRefKey] = corrValue
	}
	for refKey, dotPath := range m.RefMappings {
		if val, ok := ExtractDotPathString(payload, dotPath); ok && val != "" {
			businessRefs[refKey] = val
		}
	}

	ctxMap := map[string]string{}
	if len(m.ContextMappings) > 0 {
		for ctxKey, dotPath := range m.ContextMappings {
			if val, ok := ExtractDotPathAny(payload, dotPath); ok {
				ctxMap[ctxKey] = formatStepContextValue(val)
			}
		}
	} else {
		// Default context: include flattened top-level fields of `body` / `data` / `payload` so rules have rich context out of the box.
		root := defaultEventBodyMap(payload)
		for k, v := range root {
			if v != nil {
				ctxMap[k] = formatStepContextValue(v)
			}
		}
	}
	ctxMap["fused_service"] = serviceSlug
	ctxMap["fused_event"] = eventName
	ctxMap["fused_delivery_id"] = deliveryID

	ownerID := "fused:" + fallbackNonEmpty(serviceSlug, "webhook")
	serviceActor := "fused/" + fallbackNonEmpty(serviceSlug, "webhook")
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	labelPrefix := fallbackNonEmpty(m.ContractName, serviceSlug+"."+eventName)

	// 1. If a thread connection key + value matched, first resolve any existing active thread
	//    in this team carrying `(linkRefKey == corrValue)` so webhooks attach directly onto
	//    threads started by SDKs or OTel spans.
	var existingThread *domain.Thread
	threadID := ""
	if corrValue != "" {
		if foundID, fErr := s.store.FindActiveThreadByRef(ctx, team.CompanyID, team.ID, m.ContractName, linkRefKey, corrValue); fErr == nil && foundID != "" {
			if th, lErr := threads.LookupThreadForIngestion(ctx, foundID, ownerID, team.CompanyID); lErr == nil && th != nil {
				existingThread = th
				threadID = foundID
			}
		}
	}

	// 2. Otherwise deterministically target or create the Fused-managed thread for this correlation key.
	seedKey := corrValue
	if seedKey == "" {
		seedKey = "fused:" + deliveryID
	} else if linkRefKey != "threadify.thread_key" {
		seedKey = linkRefKey + "=" + corrValue
	}
	if threadID == "" {
		threadID = deterministicFusedThreadID(team.CompanyID, team.ID, m.ContractName, seedKey)
		if th, lookupErr := threads.LookupThreadForIngestion(ctx, threadID, ownerID, team.CompanyID); lookupErr == nil && th != nil {
			existingThread = th
		} else if errors.Is(lookupErr, shderrors.ErrThreadNotFound) {
			startRefs := map[string]string{
				"threadify.thread_key": seedKey,
			}
			for k, v := range businessRefs {
				startRefs[k] = v
			}
			displayKey := corrValue
			if displayKey == "" {
				displayKey = seedKey
			}
			startResp := threads.StartThreadForIngestion(ctx, &domain.StartThreadCmd{
				Action:       ActionStartThread,
				ThreadID:     threadID,
				Label:        fmt.Sprintf("%s (%s)", labelPrefix, displayKey),
				ContractName: m.ContractName,
				Role:         "owner",
				ServiceName:  serviceActor,
				StartedAt:    nowStr,
				Refs:         startRefs,
				Tags:         []string{"fused", "fused:" + serviceSlug},
			}, ownerID, team.CompanyID)
			if startResp == nil || (startResp.Status != StepStatusSuccess && !strings.Contains(strings.ToLower(startResp.Message), "already exists")) {
				// Recheck in case a concurrent replica created the thread simultaneously.
				if th, recheckErr := threads.LookupThreadForIngestion(ctx, threadID, ownerID, team.CompanyID); recheckErr != nil {
					msg := "failed to start thread for Fused webhook"
					if startResp != nil && startResp.Message != "" {
						msg = startResp.Message
					}
					return "", "", errors.New(msg)
				} else {
					existingThread = th
				}
			}
		} else if lookupErr != nil {
			return "", "", lookupErr
		}
	}
	_ = s.store.EnsureThreadTeam(ctx, threadID, team.ID)

	// Omit reserved `threadify.thread_key` when appending to an existing thread so we never
	// conflict with the threadKey originally set by the caller's SDK/OTel span.
	stepRefs := map[string]string{}
	for k, v := range businessRefs {
		if k == "threadify.thread_key" && existingThread != nil {
			continue
		}
		stepRefs[k] = v
	}

	stepStatus := strings.TrimSpace(m.Status)
	if stepStatus == "" {
		stepStatus = StepStatusSuccess
	}
	idempKey := fmt.Sprintf("fused:%s:%s", deliveryID, m.Name)
	recResp := threads.RecordEventForIngestion(ctx, &domain.RecordEventCmd{
		Action:         ActionRecordThreadEvent,
		ThreadID:       threadID,
		StepName:       m.StepName,
		Type:           "fused_webhook",
		StartedAt:      nowStr,
		FinishedAt:     nowStr,
		Context:        ctxMap,
		Refs:           stepRefs,
		Status:         stepStatus,
		ServiceName:    serviceActor,
		IdempotencyKey: idempKey,
	}, ownerID, team.CompanyID)
	if recResp == nil {
		return "", "", errors.New("record step for Fused webhook returned nil response")
	}
	if recResp.IsDuplicate {
		return threadID, recResp.StepID, nil
	}
	if recResp.Status != StepStatusSuccess {
		return "", "", fmt.Errorf("record step %q failed: %s", m.StepName, recResp.Message)
	}
	return threadID, recResp.StepID, nil
}

func deterministicFusedThreadID(companyID, teamID, contractName, threadKey string) string {
	seed := fmt.Sprintf("threadify:fused-thread:%s:%s:%s:%s", companyID, teamID, contractName, threadKey)
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(seed)).String()
}

// ExtractDotPathAny traverses a JSON map by dot-separated path (e.g. "data.object.id").
// If not found at the root and `payload["body"]` or `payload["data"]` is an object, it also checks inside `body` / `data`.
func ExtractDotPathAny(payload map[string]any, dotPath string) (any, bool) {
	dotPath = strings.TrimSpace(dotPath)
	if dotPath == "" || payload == nil {
		return nil, false
	}
	if val, ok := walkDotSegments(payload, strings.Split(dotPath, ".")); ok {
		return val, true
	}
	for _, wrapperKey := range []string{"body", "payload", "data"} {
		if sub, ok := payload[wrapperKey].(map[string]any); ok {
			if val, found := walkDotSegments(sub, strings.Split(dotPath, ".")); found {
				return val, true
			}
		}
	}
	return nil, false
}

// ExtractDotPathString extracts a scalar string representation at dotPath.
func ExtractDotPathString(payload map[string]any, dotPath string) (string, bool) {
	val, ok := ExtractDotPathAny(payload, dotPath)
	if !ok || val == nil {
		return "", false
	}
	switch v := val.(type) {
	case string:
		return strings.TrimSpace(v), strings.TrimSpace(v) != ""
	case float64:
		if v == float64(int64(v)) {
			return strconv.FormatInt(int64(v), 10), true
		}
		return strconv.FormatFloat(v, 'f', -1, 64), true
	case bool:
		return strconv.FormatBool(v), true
	case json.Number:
		return v.String(), v.String() != ""
	default:
		return "", false
	}
}

func walkDotSegments(root any, segments []string) (any, bool) {
	cur := root
	for _, seg := range segments {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		switch node := cur.(type) {
		case map[string]any:
			next, exists := node[seg]
			if !exists {
				return nil, false
			}
			cur = next
		case []any:
			idx, err := strconv.Atoi(seg)
			if err != nil || idx < 0 || idx >= len(node) {
				return nil, false
			}
			cur = node[idx]
		default:
			return nil, false
		}
	}
	return cur, cur != nil
}

func defaultEventBodyMap(payload map[string]any) map[string]any {
	for _, k := range []string{"body", "data", "payload"} {
		if sub, ok := payload[k].(map[string]any); ok && len(sub) > 0 {
			return sub
		}
	}
	return payload
}

func formatStepContextValue(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case float64, bool, int, int64, json.Number:
		raw, _ := json.Marshal(val)
		return string(raw)
	default:
		raw, err := json.Marshal(val)
		if err != nil {
			return fmt.Sprint(val)
		}
		return string(raw)
	}
}

func stringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if s, ok := m[key].(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// --- Background Multi-Instance-Safe gRPC SubscribeWebhooks Manager ---

type activeGRPCSubscriber struct {
	fingerprint string
	cancel      context.CancelFunc
	done        chan struct{}
}

// FusedWebhookSubscriberManager maintains durable gRPC `EngineService.SubscribeWebhooks`
// streams for all teams with `grpcUrl` and `webhooksEnabled` configured.
type FusedWebhookSubscriberManager struct {
	fusedSvc *FusedService
	threads  FusedThreadWriter
	logger   *zap.Logger

	mu      sync.Mutex
	workers map[string]*activeGRPCSubscriber // key: companyID + ":" + teamID
	wakeCh  chan struct{}
	stopCh  chan struct{}
	doneCh  chan struct{}
}

func NewFusedWebhookSubscriberManager(fusedSvc *FusedService, threads FusedThreadWriter, logger *zap.Logger) *FusedWebhookSubscriberManager {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &FusedWebhookSubscriberManager{
		fusedSvc: fusedSvc,
		threads:  threads,
		logger:   logger,
		workers:  make(map[string]*activeGRPCSubscriber),
		wakeCh:   make(chan struct{}, 1),
	}
}

func (m *FusedWebhookSubscriberManager) Start() {
	if m == nil || m.fusedSvc == nil || m.threads == nil {
		return
	}
	m.mu.Lock()
	if m.stopCh != nil {
		m.mu.Unlock()
		return
	}
	m.stopCh = make(chan struct{})
	m.doneCh = make(chan struct{})
	stopCh, doneCh := m.stopCh, m.doneCh
	m.mu.Unlock()

	go m.reconcileLoop(stopCh, doneCh)
}

func (m *FusedWebhookSubscriberManager) TriggerSync() {
	if m == nil {
		return
	}
	select {
	case m.wakeCh <- struct{}{}:
	default:
	}
}

func (m *FusedWebhookSubscriberManager) Stop(ctx context.Context) error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	stopCh, doneCh := m.stopCh, m.doneCh
	m.stopCh, m.doneCh = nil, nil
	workers := make([]*activeGRPCSubscriber, 0, len(m.workers))
	for k, w := range m.workers {
		w.cancel()
		workers = append(workers, w)
		delete(m.workers, k)
	}
	m.mu.Unlock()

	if stopCh != nil {
		close(stopCh)
		select {
		case <-doneCh:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	for _, w := range workers {
		select {
		case <-w.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (m *FusedWebhookSubscriberManager) reconcileLoop(stopCh <-chan struct{}, doneCh chan<- struct{}) {
	defer close(doneCh)
	m.reconcileOnce()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-m.wakeCh:
			m.reconcileOnce()
		case <-ticker.C:
			m.reconcileOnce()
		}
	}
}

func (m *FusedWebhookSubscriberManager) reconcileOnce() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conns, err := m.fusedSvc.store.ListActiveGRPCWebhookConnections(ctx)
	if err != nil {
		m.logger.Warn("failed to list active Fused gRPC webhook connections", zap.Error(err))
		return
	}

	desired := make(map[string]struct {
		conn   *domain.FusedConnection
		events []string
		fp     string
	}, len(conns))

	codeEventsByTeam := map[string][]string{}
	if m.fusedSvc.webhookSvc != nil {
		if byTeam, wErr := m.fusedSvc.webhookSvc.SubscribedEventsByTeam(ctx); wErr == nil {
			codeEventsByTeam = byTeam
		}
	}

	for _, conn := range conns {
		teamKey := conn.CompanyID + ":" + conn.TeamID
		mappings, _ := m.fusedSvc.store.ListEventMappings(ctx, conn.CompanyID, conn.TeamID)
		codeEvents := codeEventsByTeam[teamKey]
		if len(mappings) == 0 && len(codeEvents) == 0 {
			continue
		}
		slugToServiceID := map[string]string{}
		services, webhooks := parseCachedDiscovery(conn.CachedWebhooksJSON)
		for _, svc := range services {
			if svc.ServiceSlug != "" && svc.ServiceID != "" {
				slugToServiceID[strings.ToLower(svc.ServiceSlug)] = svc.ServiceID
			}
		}
		for _, dw := range webhooks {
			if dw.ServiceSlug != "" && dw.ServiceID != "" {
				slugToServiceID[strings.ToLower(dw.ServiceSlug)] = dw.ServiceID
			}
		}
		evSet := map[string]bool{}
		for _, rawEv := range codeEvents {
			svcSlug, evName := normalizeServiceAndEvent("", rawEv)
			if svcSlug == "" || evName == "" || strings.Contains(rawEv, "*") {
				continue
			}
			svcPrefix := svcSlug
			if svcID, ok := slugToServiceID[strings.ToLower(svcSlug)]; ok && svcID != "" {
				svcPrefix = svcID
			}
			evSet[svcPrefix+"."+evName] = true
		}
		for _, mp := range mappings {
			if !mp.Enabled {
				continue
			}
			svcPrefix := mp.ServiceSlug
			if svcID, ok := slugToServiceID[strings.ToLower(mp.ServiceSlug)]; ok && svcID != "" {
				svcPrefix = svcID
			}
			if svcPrefix != "" && svcPrefix != "*" && mp.EventName != "" && mp.EventName != "*" {
				evSet[svcPrefix+"."+mp.EventName] = true
			} else if mp.EventName != "" && mp.EventName != "*" {
				evSet[mp.EventName] = true
			} else {
				evSet["*"] = true
			}
		}
		if len(evSet) == 0 {
			continue
		}
		events := make([]string, 0, len(evSet))
		for e := range evSet {
			events = append(events, e)
		}
		sort.Strings(events)
		fp := strings.Join([]string{
			conn.GRPCURL,
			conn.ActiveVersionID,
			conn.ExecutionTokenCiphertext,
			strings.Join(events, ","),
		}, "|")
		key := conn.CompanyID + ":" + conn.TeamID
		desired[key] = struct {
			conn   *domain.FusedConnection
			events []string
			fp     string
		}{conn: conn, events: events, fp: fp}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopCh == nil {
		return
	}

	// Stop removed or changed subscribers.
	for key, existing := range m.workers {
		d, keep := desired[key]
		if !keep || d.fp != existing.fingerprint {
			existing.cancel()
			delete(m.workers, key)
		}
	}
	// Start new or updated subscribers.
	for key, d := range desired {
		if _, running := m.workers[key]; running {
			continue
		}
		subCtx, subCancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		m.workers[key] = &activeGRPCSubscriber{
			fingerprint: d.fp,
			cancel:      subCancel,
			done:        done,
		}
		go m.runSingleSubscriber(subCtx, done, d.conn, d.events)
	}
}

func (m *FusedWebhookSubscriberManager) runSingleSubscriber(ctx context.Context, done chan<- struct{}, conn *domain.FusedConnection, events []string) {
	defer close(done)

	execToken, err := m.fusedSvc.cipher.Decrypt(conn.ExecutionTokenCiphertext)
	if err != nil || execToken == "" {
		m.logger.Warn("cannot start Fused gRPC webhook subscriber: execution token decryption failed",
			zap.String("team_id", conn.TeamID))
		return
	}
	team := &domain.FusedTeamInfo{
		CompanyID: conn.CompanyID,
		ID:        conn.TeamID,
		Name:      conn.TeamName,
		Slug:      conn.TeamSlug,
	}

	backoff := 1 * time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		err := m.streamOnce(ctx, conn.GRPCURL, conn.ActiveVersionID, execToken, team, events)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			m.logger.Warn("Fused gRPC webhook stream disconnected; reconnecting",
				zap.String("team_id", conn.TeamID),
				zap.String("grpc_url", conn.GRPCURL),
				zap.Error(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}
}

func (m *FusedWebhookSubscriberManager) streamOnce(
	ctx context.Context,
	rawGRPCURL, appID, execToken string,
	team *domain.FusedTeamInfo,
	events []string,
) error {
	target, useTLS, err := parseGRPCTarget(rawGRPCURL)
	if err != nil {
		return err
	}
	var dialOpt grpc.DialOption
	if useTLS {
		dialOpt = grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12}))
	} else {
		dialOpt = grpc.WithTransportCredentials(insecure.NewCredentials())
	}

	grpcConn, err := grpc.NewClient(target, dialOpt)
	if err != nil {
		return err
	}
	defer grpcConn.Close()

	client := fusedpb.NewEngineServiceClient(grpcConn)
	md := metadata.Pairs(
		"x-app-id", strings.TrimSpace(appID),
		"x-api-key", strings.TrimSpace(execToken),
	)
	streamCtx := metadata.NewOutgoingContext(ctx, md)
	stream, err := client.SubscribeWebhooks(streamCtx)
	if err != nil {
		return err
	}

	receiverName := "threadify-" + team.ID
	if err := stream.Send(&fusedpb.WebhookClientMessage{
		Payload: &fusedpb.WebhookClientMessage_Subscribe{
			Subscribe: &fusedpb.WebhookSubscribe{
				ReceiverName: receiverName,
				Events:       events,
			},
		},
	}); err != nil {
		return err
	}

	for {
		msg, err := stream.Recv()
		if err != nil {
			return err
		}
		if ack := msg.GetSubscribed(); ack != nil {
			m.logger.Info("Fused gRPC webhook subscription active",
				zap.String("team_id", team.ID),
				zap.String("receiver_name", ack.GetReceiverName()))
			continue
		}
		ev := msg.GetEvent()
		if ev == nil {
			continue
		}

		var payload map[string]any
		if len(ev.GetPayload()) > 0 {
			_ = json.Unmarshal(ev.GetPayload(), &payload)
		}
		if payload == nil {
			payload = map[string]any{}
		}
		deliveryID := strings.TrimSpace(ev.GetId())
		if deliveryID == "" {
			deliveryID = uuid.NewString()
		}
		svcSlug, evName := normalizeServiceAndEvent("", ev.GetEvent())
		if evName == "" {
			evName = ev.GetEvent()
		}

		_, ingestErr := m.fusedSvc.IngestWebhookEvent(ctx, m.threads, team, deliveryID, svcSlug, evName, "grpc", payload)
		if ingestErr != nil {
			_ = stream.Send(&fusedpb.WebhookClientMessage{
				Payload: &fusedpb.WebhookClientMessage_Nack{
					Nack: &fusedpb.WebhookNack{
						EventId: ev.GetId(),
						Reason:  ingestErr.Error(),
					},
				},
			})
			continue
		}
		if err := stream.Send(&fusedpb.WebhookClientMessage{
			Payload: &fusedpb.WebhookClientMessage_Ack{
				Ack: &fusedpb.WebhookAck{EventId: ev.GetId()},
			},
		}); err != nil {
			return err
		}
	}
}

func parseGRPCTarget(raw string) (target string, secure bool, err error) {
	normalized, err := NormalizeFusedGRPCURL(raw)
	if err != nil {
		return "", false, err
	}
	u, err := url.Parse(normalized)
	if err != nil || u.Hostname() == "" {
		return "", false, errors.New("invalid Fused gRPC URL")
	}
	secure = u.Scheme == "grpcs" || u.Scheme == "https"
	host := u.Host
	if u.Port() == "" {
		if secure {
			host = net.JoinHostPort(u.Hostname(), "443")
		} else {
			host = net.JoinHostPort(u.Hostname(), "50051")
		}
	}
	return host, secure, nil
}
