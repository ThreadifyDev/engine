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
	// Skipped lists handlers that chose to ignore this event, with their reasons.
	Skipped []SkippedWebhook `json:"skipped,omitempty"`
}

// SkippedWebhook is one handler's `{ skip: "reason" }` result.
type SkippedWebhook struct {
	Handler string `json:"handler"`
	Reason  string `json:"reason"`
}

// splitSkippedWebhooks separates the steps to record from the events handlers ignored.
func splitSkippedWebhooks(outputs []ExecutedWebhookOutput) ([]ExecutedWebhookOutput, []SkippedWebhook) {
	var record []ExecutedWebhookOutput
	var skipped []SkippedWebhook
	for _, o := range outputs {
		if o.Output != nil && o.Output.Skip != "" {
			skipped = append(skipped, SkippedWebhook{Handler: o.HandlerName, Reason: o.Output.Skip})
			continue
		}
		record = append(record, o)
	}
	return record, skipped
}

type webhookIngestContext struct {
	provider      string
	deliveryID    string
	serviceSlug   string
	eventName     string
	handlerName   string
	ownerID       string
	serviceActor  string
	nowStr        string
	rulebookOnNew string
	linkRefKey    string
	corrValue     string
	businessRefs  map[string]string
	ctxMap        map[string]string
	out           *webhook.StepOutput
}

func applyCodeWebhookOutput(
	ctx context.Context, store domain.WebhookThreadStore, threads WebhookThreadWriter,
	team *domain.FusedTeamInfo, provider, deliveryID, serviceSlug, eventName string,
	execOut ExecutedWebhookOutput,
) (string, string, error) {
	if execOut.Output == nil {
		return "", "", errors.New("webhook handler returned nil output")
	}
	ic := webhookIngestBuildContext(provider, deliveryID, serviceSlug, eventName, execOut)

	// 1. Join any existing active thread in `(companyID, teamID)` matching `(linkRefKey == corrValue)`,
	//    regardless of which rulebook (or general thread) governs that existing thread.
	threadID, existingThread := webhookIngestFindActiveThread(ctx, store, threads, team, ic)

	// 2. If no active thread matched yet, start a new thread (general thread by default, or governed by `thread.rulebook`).
	if threadID == "" {
		var err error
		threadID, existingThread, err = webhookIngestResolveOrStartThread(ctx, threads, team, ic)
		if err != nil {
			return "", "", err
		}
	}
	if err := store.EnsureThreadTeam(ctx, threadID, team.ID); err != nil {
		return "", "", err
	}

	stepID, err := webhookIngestRecordStep(ctx, threads, team, threadID, ic, existingThread != nil)
	if err != nil {
		return "", "", err
	}
	return threadID, stepID, nil
}

func webhookIngestBuildContext(provider, deliveryID, serviceSlug, eventName string, execOut ExecutedWebhookOutput) *webhookIngestContext {
	out := execOut.Output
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

	return &webhookIngestContext{
		provider:      provider,
		deliveryID:    deliveryID,
		serviceSlug:   serviceSlug,
		eventName:     eventName,
		handlerName:   execOut.HandlerName,
		ownerID:       provider + ":" + fallbackNonEmpty(serviceSlug, "webhook"),
		serviceActor:  provider + "/" + fallbackNonEmpty(serviceSlug, "webhook"),
		nowStr:        time.Now().UTC().Format(time.RFC3339Nano),
		rulebookOnNew: strings.TrimSpace(out.Thread.Rulebook),
		linkRefKey:    linkRefKey,
		corrValue:     corrValue,
		businessRefs:  businessRefs,
		ctxMap:        ctxMap,
		out:           out,
	}
}

func webhookIngestFindActiveThread(ctx context.Context, store domain.WebhookThreadStore, threads WebhookThreadWriter, team *domain.FusedTeamInfo, ic *webhookIngestContext) (string, *domain.Thread) {
	if ic.corrValue == "" {
		return "", nil
	}
	foundID, fErr := store.FindActiveThreadByRef(ctx, team.CompanyID, team.ID, "", ic.linkRefKey, ic.corrValue)
	if fErr != nil || foundID == "" {
		return "", nil
	}
	th, lErr := threads.LookupThreadForIngestion(ctx, foundID, ic.ownerID, team.CompanyID)
	if lErr != nil || th == nil {
		return "", nil
	}
	return foundID, th
}

func webhookIngestSeedKey(ic *webhookIngestContext) string {
	if ic.corrValue == "" {
		return ic.provider + ":" + ic.deliveryID + ":" + ic.handlerName
	}
	if ic.linkRefKey != "threadify.thread_key" {
		return ic.linkRefKey + "=" + ic.corrValue
	}
	return ic.corrValue
}

func webhookIngestResolveOrStartThread(ctx context.Context, threads WebhookThreadWriter, team *domain.FusedTeamInfo, ic *webhookIngestContext) (string, *domain.Thread, error) {
	seedKey := webhookIngestSeedKey(ic)
	threadID := deterministicWebhookThreadID(ic.provider, team.CompanyID, team.ID, ic.rulebookOnNew, seedKey)
	th, lookupErr := threads.LookupThreadForIngestion(ctx, threadID, ic.ownerID, team.CompanyID)
	if lookupErr == nil {
		return threadID, th, nil
	}
	if !errors.Is(lookupErr, shderrors.ErrThreadNotFound) {
		return "", nil, lookupErr
	}
	existingThread, err := webhookIngestStartThread(ctx, threads, team, threadID, seedKey, ic)
	if err != nil {
		return "", nil, err
	}
	return threadID, existingThread, nil
}

func webhookIngestStartThread(ctx context.Context, threads WebhookThreadWriter, team *domain.FusedTeamInfo, threadID, seedKey string, ic *webhookIngestContext) (*domain.Thread, error) {
	startRefs := webhookIngestBuildStartRefs(seedKey, ic)
	label := strings.TrimSpace(ic.out.Thread.Label)
	if label == "" {
		prefix := fallbackNonEmpty(ic.rulebookOnNew, ic.serviceSlug+"."+ic.eventName)
		displayKey := fallbackNonEmpty(ic.corrValue, ic.deliveryID)
		label = fmt.Sprintf("%s (%s)", prefix, displayKey)
	}
	startResp := threads.StartThreadForIngestion(ctx, &domain.StartThreadCmd{
		Action:       ActionStartThread,
		ThreadID:     threadID,
		Label:        label,
		RulebookName: ic.rulebookOnNew,
		Role:         "owner",
		ServiceName:  ic.serviceActor,
		StartedAt:    ic.nowStr,
		Refs:         startRefs,
		Tags:         []string{ic.provider, ic.provider + ":" + ic.serviceSlug},
	}, ic.ownerID, team.CompanyID)
	if startResp != nil && (startResp.Status == StepStatusSuccess || strings.Contains(strings.ToLower(startResp.Message), "already exists")) {
		return nil, nil
	}
	th, recheckErr := threads.LookupThreadForIngestion(ctx, threadID, ic.ownerID, team.CompanyID)
	if recheckErr != nil {
		msg := "failed to start thread for @threadify/webhooks handler"
		if startResp != nil && startResp.Message != "" {
			msg = startResp.Message
		}
		return nil, errors.New(msg)
	}
	return th, nil
}

func webhookIngestBuildStartRefs(seedKey string, ic *webhookIngestContext) map[string]string {
	startRefs := map[string]string{
		"threadify.thread_key": seedKey,
	}
	if ic.linkRefKey == "threadify.thread_key" && ic.corrValue != "" {
		startRefs["threadify.thread_key"] = ic.corrValue
	}
	for k, v := range ic.businessRefs {
		startRefs[k] = v
	}
	return startRefs
}

func webhookIngestRecordStep(ctx context.Context, threads WebhookThreadWriter, team *domain.FusedTeamInfo, threadID string, ic *webhookIngestContext, hasExistingThread bool) (string, error) {
	stepRefs := map[string]string{}
	for k, v := range ic.businessRefs {
		if k == "threadify.thread_key" && hasExistingThread {
			continue
		}
		stepRefs[k] = v
	}
	stepStatus := strings.TrimSpace(ic.out.Status)
	if stepStatus == "" {
		stepStatus = webhook.DefaultStepStatus()
	}
	idempKey := fmt.Sprintf("%s:%s:wh:%s", ic.provider, ic.deliveryID, ic.handlerName)
	recResp := threads.RecordEventForIngestion(ctx, &domain.RecordEventCmd{
		Action:         ActionRecordThreadEvent,
		ThreadID:       threadID,
		StepName:       ic.out.Step,
		Type:           ic.provider + "_webhook",
		StartedAt:      ic.nowStr,
		FinishedAt:     ic.nowStr,
		Context:        ic.ctxMap,
		Refs:           stepRefs,
		Status:         stepStatus,
		ServiceName:    ic.serviceActor,
		IdempotencyKey: idempKey,
	}, ic.ownerID, team.CompanyID)
	if recResp == nil {
		return "", errors.New("record step for @threadify/webhooks handler returned nil response")
	}
	if recResp.IsDuplicate {
		return recResp.StepID, nil
	}
	if recResp.Status != StepStatusSuccess {
		return "", fmt.Errorf("record step %q failed: %s", ic.out.Step, recResp.Message)
	}
	return recResp.StepID, nil
}

func deterministicWebhookThreadID(provider, companyID, teamID, rulebookName, threadKey string) string {
	seed := fmt.Sprintf("threadify:%s-thread:%s:%s:%s:%s", provider, companyID, teamID, rulebookName, threadKey)
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(seed)).String()
}
