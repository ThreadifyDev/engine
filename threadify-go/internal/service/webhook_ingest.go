package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/webhook"
	shderrors "threadify-go/shared/errors"
)

// WebhookThreadWriter is the narrow ingestion interface satisfied by *ThreadService.
type WebhookThreadWriter interface {
	LookupThreadForIngestion(ctx context.Context, threadID, ownerID, companyID string) (*domain.Thread, error)
	StartThreadForIngestion(ctx context.Context, req *domain.StartThreadCmd, ownerID, companyID string) *domain.StartThreadResponse
	RecordEventForIngestion(ctx context.Context, req *domain.RecordEventCmd, ownerID, companyID string) *domain.RecordEventResponse
}

type WebhookIngestResult struct {
	Duplicate       bool     `json:"duplicate"`
	DeliveryID      string   `json:"deliveryId"`
	Service         string   `json:"service"`
	Event           string   `json:"event"`
	MatchedMappings int      `json:"matchedMappings"`
	ThreadIDs       []string `json:"threadIds"`
	StepIDs         []string `json:"stepIds"`
}

func applyCodeWebhookOutput(
	ctx context.Context, store domain.WebhookThreadStore, threads WebhookThreadWriter,
	team *domain.FusedTeamInfo, provider, deliveryID, serviceSlug, eventName string,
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
	ctxMap[provider+"_service"] = serviceSlug
	ctxMap[provider+"_event"] = eventName
	ctxMap[provider+"_delivery_id"] = deliveryID
	ctxMap["webhook_handler"] = execOut.HandlerName

	ownerID := provider + ":" + fallbackNonEmpty(serviceSlug, "webhook")
	serviceActor := provider + "/" + fallbackNonEmpty(serviceSlug, "webhook")
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	rulebookOnNew := strings.TrimSpace(out.Thread.Rulebook)

	// 1. Join any existing active thread in `(companyID, teamID)` matching `(linkRefKey == corrValue)`,
	//    regardless of which rulebook (or general thread) governs that existing thread.
	var existingThread *domain.Thread
	threadID := ""
	if corrValue != "" {
		if foundID, fErr := store.FindActiveThreadByRef(ctx, team.CompanyID, team.ID, "", linkRefKey, corrValue); fErr == nil && foundID != "" {
			if th, lErr := threads.LookupThreadForIngestion(ctx, foundID, ownerID, team.CompanyID); lErr == nil && th != nil {
				existingThread = th
				threadID = foundID
			}
		}
	}

	// 2. If no active thread matched yet, start a new thread (general thread by default, or governed by `thread.rulebook`).
	seedKey := corrValue
	if seedKey == "" {
		seedKey = provider + ":" + deliveryID + ":" + execOut.HandlerName
	} else if linkRefKey != "threadify.thread_key" {
		seedKey = linkRefKey + "=" + corrValue
	}
	if threadID == "" {
		threadID = deterministicWebhookThreadID(provider, team.CompanyID, team.ID, rulebookOnNew, seedKey)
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
				RulebookName: rulebookOnNew,
				Role:         "owner",
				ServiceName:  serviceActor,
				StartedAt:    nowStr,
				Refs:         startRefs,
				Tags:         []string{provider, provider + ":" + serviceSlug},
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
	if err := store.EnsureThreadTeam(ctx, threadID, team.ID); err != nil {
		return "", "", err
	}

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
	idempKey := fmt.Sprintf("%s:%s:wh:%s", provider, deliveryID, execOut.HandlerName)
	recResp := threads.RecordEventForIngestion(ctx, &domain.RecordEventCmd{
		Action:         ActionRecordThreadEvent,
		ThreadID:       threadID,
		StepName:       out.Step,
		Type:           provider + "_webhook",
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

func deterministicWebhookThreadID(provider, companyID, teamID, rulebookName, threadKey string) string {
	seed := fmt.Sprintf("threadify:%s-thread:%s:%s:%s:%s", provider, companyID, teamID, rulebookName, threadKey)
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(seed)).String()
}
