package service

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"threadify-go/shared/teams"

	"github.com/threadify/engine/internal/domain"
)

type memWebhookStore struct {
	mu       sync.Mutex
	teams    map[string]domain.FusedTeamInfo
	handlers map[string]domain.WebhookHandler
	versions map[string][]domain.WebhookHandlerVersion // key: handlerID
}

func newMemWebhookStore() *memWebhookStore {
	def := domain.FusedTeamInfo{CompanyID: "comp-1", ID: "team-default", Name: "Default", Slug: "default", IsDefault: true}
	return &memWebhookStore{
		teams:    map[string]domain.FusedTeamInfo{def.ID: def},
		handlers: map[string]domain.WebhookHandler{},
		versions: map[string][]domain.WebhookHandlerVersion{},
	}
}

func (s *memWebhookStore) ResolveTeam(_ context.Context, companyID, teamRef string) (*domain.FusedTeamInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.teams {
		if t.CompanyID == companyID && (teamRef == "" && t.IsDefault || t.ID == teamRef || strings.EqualFold(t.Slug, teamRef)) {
			cp := t
			return &cp, nil
		}
	}
	return nil, teams.ErrNotFound
}

func (s *memWebhookStore) ListByTeam(_ context.Context, companyID, teamID string) ([]domain.WebhookHandler, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []domain.WebhookHandler{}
	for _, h := range s.handlers {
		if h.CompanyID == companyID && h.TeamID == teamID {
			out = append(out, h)
		}
	}
	return out, nil
}

func (s *memWebhookStore) ListByCompany(_ context.Context, companyID string) ([]domain.WebhookHandler, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []domain.WebhookHandler{}
	for _, h := range s.handlers {
		if h.CompanyID == companyID {
			out = append(out, h)
		}
	}
	return out, nil
}

func (s *memWebhookStore) GetByName(_ context.Context, companyID, name string) (*domain.WebhookHandler, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.handlers[companyID+":"+name]
	if !ok {
		return nil, domain.ErrWebhookHandlerNotFound
	}
	return &h, nil
}

func (s *memWebhookStore) GetVersion(_ context.Context, companyID, name string, version int, wantLive bool) (*domain.WebhookHandler, *domain.WebhookHandlerVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.handlers[companyID+":"+name]
	if !ok {
		return nil, nil, domain.ErrWebhookHandlerNotFound
	}
	target := version
	if target <= 0 {
		if wantLive {
			if h.LiveVersion == nil {
				return &h, nil, domain.ErrWebhookVersionNotFound
			}
			target = *h.LiveVersion
		} else {
			target = h.LatestVersion
		}
	}
	for _, v := range s.versions[h.ID] {
		if v.Version == target {
			vc := v
			return &h, &vc, nil
		}
	}
	return &h, nil, domain.ErrWebhookVersionNotFound
}

func (s *memWebhookStore) ListVersions(_ context.Context, companyID, name string) (*domain.WebhookHandler, []domain.WebhookHandlerVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.handlers[companyID+":"+name]
	if !ok {
		return nil, nil, domain.ErrWebhookHandlerNotFound
	}
	cp := append([]domain.WebhookHandlerVersion{}, s.versions[h.ID]...)
	return &h, cp, nil
}

func (s *memWebhookStore) SaveVersion(_ context.Context, p domain.SaveWebhookVersionParams) (*domain.WebhookHandler, *domain.WebhookHandlerVersion, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := p.CompanyID + ":" + p.Name
	now := time.Now().UTC()
	h, exists := s.handlers[key]
	if !exists {
		h = domain.WebhookHandler{
			ID:        "wh-" + p.Name,
			CompanyID: p.CompanyID,
			TeamID:    p.TeamID,
			TeamSlug:  "default",
			Name:      p.Name,
			Enabled:   true,
			CreatedBy: p.ActorID,
			CreatedAt: now,
		}
	}
	vList := s.versions[h.ID]
	if len(vList) > 0 && vList[len(vList)-1].ContentHash == p.ContentHash {
		last := &vList[len(vList)-1]
		if p.Publish && last.Status != domain.WebhookVersionStatusLive {
			for i := range vList {
				if vList[i].Status == domain.WebhookVersionStatusLive {
					vList[i].Status = domain.WebhookVersionStatusReplaced
				}
			}
			last.Status = domain.WebhookVersionStatusLive
			lv := last.Version
			h.LiveVersion = &lv
			h.Events = last.Events
			h.DeclaredSteps = last.DeclaredSteps
			s.handlers[key] = h
			s.versions[h.ID] = vList
		}
		cp := *last
		return &h, &cp, false, nil
	}

	nextVer := h.LatestVersion + 1
	status := domain.WebhookVersionStatusDraft
	if p.Publish {
		status = domain.WebhookVersionStatusLive
		for i := range vList {
			if vList[i].Status == domain.WebhookVersionStatusLive {
				vList[i].Status = domain.WebhookVersionStatusReplaced
			}
		}
		h.LiveVersion = &nextVer
	}
	v := domain.WebhookHandlerVersion{
		ID:            fmt.Sprintf("%s-v%d", h.ID, nextVer),
		HandlerID:     h.ID,
		HandlerName:   p.Name,
		Version:       nextVer,
		Status:        status,
		Events:        p.Events,
		DeclaredSteps: p.DeclaredSteps,
		SourceTS:      p.SourceTS,
		CompiledJS:    p.CompiledJS,
		ContentHash:   p.ContentHash,
		CreatedBy:     p.ActorID,
		CreatedAt:     now,
	}
	vList = append(vList, v)
	s.versions[h.ID] = vList

	h.Description = p.Description
	h.LatestVersion = nextVer
	h.Events = p.Events
	h.DeclaredSteps = p.DeclaredSteps
	h.UpdatedBy = p.ActorID
	h.UpdatedAt = now
	s.handlers[key] = h
	return &h, &v, true, nil
}

func (s *memWebhookStore) TransitionVersionStatus(_ context.Context, companyID, name string, version int, status, actorID string) (*domain.WebhookHandler, *domain.WebhookHandlerVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := companyID + ":" + name
	h, ok := s.handlers[key]
	if !ok {
		return nil, nil, domain.ErrWebhookHandlerNotFound
	}
	vList := s.versions[h.ID]
	var found *domain.WebhookHandlerVersion
	for i := range vList {
		if status == domain.WebhookVersionStatusLive && vList[i].Status == domain.WebhookVersionStatusLive && vList[i].Version != version {
			vList[i].Status = domain.WebhookVersionStatusReplaced
		}
		if vList[i].Version == version {
			vList[i].Status = status
			found = &vList[i]
		}
	}
	if found == nil {
		return nil, nil, domain.ErrWebhookVersionNotFound
	}
	if status == domain.WebhookVersionStatusLive {
		lv := version
		h.LiveVersion = &lv
		h.Events = found.Events
		h.DeclaredSteps = found.DeclaredSteps
	}
	h.UpdatedBy = actorID
	s.handlers[key] = h
	s.versions[h.ID] = vList
	cp := *found
	return &h, &cp, nil
}

func (s *memWebhookStore) SetEnabled(_ context.Context, companyID, _, name string, enabled bool, actorID string) (*domain.WebhookHandler, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := companyID + ":" + name
	h, ok := s.handlers[key]
	if !ok {
		return nil, domain.ErrWebhookHandlerNotFound
	}
	h.Enabled = enabled
	h.UpdatedBy = actorID
	s.handlers[key] = h
	return &h, nil
}

func (s *memWebhookStore) ListActiveLiveByTeam(_ context.Context, companyID, teamID string) ([]domain.LiveWebhookRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.LiveWebhookRecord
	for _, h := range s.handlers {
		if h.CompanyID != companyID || h.TeamID != teamID || !h.Enabled || h.LiveVersion == nil {
			continue
		}
		for _, v := range s.versions[h.ID] {
			if v.Version == *h.LiveVersion {
				out = append(out, domain.LiveWebhookRecord{Handler: h, Version: v})
			}
		}
	}
	return out, nil
}

func (s *memWebhookStore) ListAllActiveLive(_ context.Context) ([]domain.LiveWebhookRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.LiveWebhookRecord
	for _, h := range s.handlers {
		if !h.Enabled || h.LiveVersion == nil {
			continue
		}
		for _, v := range s.versions[h.ID] {
			if v.Version == *h.LiveVersion {
				out = append(out, domain.LiveWebhookRecord{Handler: h, Version: v})
			}
		}
	}
	return out, nil
}

type stubThreadLookup struct {
	threadID string
	rulebook string
	label    string
}

func (s *stubThreadLookup) FindActiveThreadSummaryByRef(_ context.Context, _, _, _, _ string) (string, string, string, error) {
	return s.threadID, s.rulebook, s.label, nil
}

func TestCodeWebhookMultiEventSyncTestIngestAndPause(t *testing.T) {
	whStore := newMemWebhookStore()
	whSvc := NewWebhookService(whStore, nil)
	lookup := &stubThreadLookup{}
	whSvc.SetThreadLookup(lookup)

	fusedStore := newMemFusedStore()
	cipher := NewFusedCipher([]byte("test-32-byte-master-key-material"))
	fusedSvc := NewFusedService(fusedStore, cipher, nil, "http://127.0.0.1:8080", nil)
	fusedSvc.SetWebhookService(whSvc)

	writer := newMemThreadWriter()
	ctx := context.Background()

	compiledJS := `
const { webhook } = require("@threadify/webhooks");
module.exports.default = webhook("stripe-charges", {
  description: "Route Stripe charges onto order threads",
  on: ["stripe.charge.disputed", "stripe.charge.succeeded"],
  handle(event) {
    const obj = (event.body && event.body.data && event.body.data.object) || {};
    const disputed = event.event === "charge.disputed";
    return {
      thread: {
        ref: "order_id",
        value: String((obj.metadata && obj.metadata.order_id) || ""),
      },
      step: disputed ? "charge_disputed" : "charge_succeeded",
      status: disputed ? "failed" : "success",
      context: {
        chargeId: obj.id,
        amount: obj.amount,
      },
      refs: {
        stripe_charge_id: obj.id,
      },
    };
  },
});
`

	// 1. Dry-run test rejects unsubscribed event and succeeds for subscribed event,
	// reporting both start_new (no matching active thread) and join_existing (matched active thread).
	code, _ := whSvc.TestWebhook(ctx, "comp-1", TestWebhookRequest{
		Compiled: compiledJS,
		Event:    "stripe.customer.deleted",
	})
	require.Equal(t, http.StatusBadRequest, code)

	testPayload := map[string]any{
		"data": map[string]any{
			"object": map[string]any{
				"id":       "ch_1",
				"amount":   1500,
				"secret":   "never_stored",
				"metadata": map[string]any{"order_id": "ord_100"},
			},
		},
	}
	code, testResp := whSvc.TestWebhook(ctx, "comp-1", TestWebhookRequest{
		Compiled: compiledJS,
		Event:    "stripe.charge.succeeded",
		Payload:  testPayload,
	})
	require.Equal(t, http.StatusOK, code)
	require.NotNil(t, testResp)
	testMap := testResp.(map[string]any)
	resStart := testMap["threadResolution"].(*WebhookThreadResolution)
	require.Equal(t, "start_new", resStart.Action)
	require.True(t, resStart.General)
	require.Equal(t, "order_id", resStart.RefKey)
	require.Equal(t, "ord_100", resStart.RefValue)

	lookup.threadID = "sdk-order-100"
	lookup.rulebook = "order_flow"
	lookup.label = "Checkout 100"
	code, testRespJoin := whSvc.TestWebhook(ctx, "comp-1", TestWebhookRequest{
		Compiled: compiledJS,
		Event:    "stripe.charge.succeeded",
		Payload:  testPayload,
	})
	require.Equal(t, http.StatusOK, code)
	resJoin := testRespJoin.(map[string]any)["threadResolution"].(*WebhookThreadResolution)
	require.Equal(t, "join_existing", resJoin.Action)
	require.Equal(t, "sdk-order-100", resJoin.ThreadID)
	require.Equal(t, "order_flow", resJoin.Rulebook)
	require.Equal(t, "Checkout 100", resJoin.Label)

	// 2. Sync & publish live.
	code, syncAny := whSvc.SyncWebhook(ctx, "comp-1", "user-1", SyncWebhookRequest{
		Source:   "// ts source",
		Compiled: compiledJS,
		Publish:  true,
	})
	require.Equal(t, http.StatusOK, code)
	syncMap := syncAny.(map[string]any)
	require.True(t, syncMap["created"].(bool))

	team, err := fusedStore.ResolveTeam(ctx, "comp-1", "")
	require.NoError(t, err)

	// Pre-existing SDK thread governed by `order_flow` with `order_id == "ord_100"`.
	existingThreadID := "sdk-order-100"
	writer.StartThreadForIngestion(ctx, &domain.StartThreadCmd{
		ThreadID:     existingThreadID,
		Label:        "Checkout 100",
		RulebookName: "order_flow",
		Refs: map[string]string{
			"threadify.thread_key": "checkout-key-100",
			"order_id":             "ord_100",
		},
	}, "svc_checkout", "comp-1")
	fusedStore.refThreads[fmt.Sprintf("comp-1:%s::order_id:ord_100", team.ID)] = existingThreadID

	// 3. Event 1 (`stripe.charge.succeeded`) joins existing thread `sdk-order-100` regardless of rulebook!
	res1, err := fusedSvc.IngestWebhookEvent(ctx, writer, team, "deliv-wh-1", "stripe", "charge.succeeded", "grpc", map[string]any{
		"body": map[string]any{
			"data": map[string]any{
				"object": map[string]any{
					"id":       "ch_100",
					"amount":   2500,
					"raw_pii":  "redacted_by_omission",
					"metadata": map[string]any{"order_id": "ord_100"},
				},
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, 1, res1.MatchedMappings)
	require.Equal(t, []string{existingThreadID}, res1.ThreadIDs)

	// 4. Event 2 (`stripe.charge.disputed`) for unknown `ord_999` starts a new general thread (`RulebookName == ""`)!
	res2, err := fusedSvc.IngestWebhookEvent(ctx, writer, team, "deliv-wh-2", "stripe", "charge.disputed", "grpc", map[string]any{
		"body": map[string]any{
			"data": map[string]any{
				"object": map[string]any{
					"id":       "ch_999",
					"amount":   9900,
					"metadata": map[string]any{"order_id": "ord_999"},
				},
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, 1, res2.MatchedMappings)
	require.Len(t, res2.ThreadIDs, 1)
	newThreadID := res2.ThreadIDs[0]
	require.NotEqual(t, existingThreadID, newThreadID)

	writer.mu.Lock()
	require.Len(t, writer.events, 2)
	// First event joined existing thread, stored ONLY shaped context, and did NOT touch reserved threadify.thread_key.
	require.Equal(t, existingThreadID, writer.events[0].ThreadID)
	require.Equal(t, "charge_succeeded", writer.events[0].StepName)
	require.Equal(t, "success", writer.events[0].Status)
	require.Equal(t, "2500", writer.events[0].Context["amount"])
	_, leakedPII := writer.events[0].Context["raw_pii"]
	require.False(t, leakedPII)
	_, overwroteKey := writer.events[0].Refs["threadify.thread_key"]
	require.False(t, overwroteKey)
	// Second event started a new general thread (`RulebookName == ""`) and recorded failed dispute step.
	require.Equal(t, "", writer.threads[newThreadID].RulebookName)
	require.Equal(t, "ord_999", writer.threads[newThreadID].Refs["order_id"])
	require.Equal(t, "charge_disputed", writer.events[1].StepName)
	require.Equal(t, "failed", writer.events[1].Status)
	writer.mu.Unlock()

	// 5. Pause handler -> removes events from active subscriptions.
	code, _ = whSvc.SetEnabled(ctx, "comp-1", "user-1", "stripe-charges", SetWebhookEnabledRequest{Enabled: false})
	require.Equal(t, http.StatusOK, code)
	subs, err := whSvc.SubscribedEventsByTeam(ctx)
	require.NoError(t, err)
	require.Empty(t, subs)
}

func TestCodeWebhookSkipRecordsNothingAndIsNotRetried(t *testing.T) {
	whSvc := NewWebhookService(newMemWebhookStore(), nil)
	fusedStore := newMemFusedStore()
	fusedSvc := NewFusedService(fusedStore, NewFusedCipher([]byte("test-32-byte-master-key-material")), nil, "http://127.0.0.1:8080", nil)
	fusedSvc.SetWebhookService(whSvc)
	writer := newMemThreadWriter()
	ctx := context.Background()

	compiled := `
const { webhook } = require("@threadify/webhooks");
module.exports.default = webhook("okta-sso", {
  on: ["okta.user.activated"],
  handle(event) {
    if (!event.body.admin) return { skip: "not an admin" };
    return { thread: { key: "workspace:acme" }, step: "sso_configured" };
  },
});
`
	code, resp := whSvc.TestWebhook(ctx, "comp-1", TestWebhookRequest{Compiled: compiled, Payload: map[string]any{}})
	require.Equal(t, http.StatusOK, code)
	require.Nil(t, resp.(map[string]any)["threadResolution"].(*WebhookThreadResolution))

	code, _ = whSvc.SyncWebhook(ctx, "comp-1", "user-1", SyncWebhookRequest{Source: "// ts", Compiled: compiled, Publish: true})
	require.Equal(t, http.StatusOK, code)
	team, err := fusedStore.ResolveTeam(ctx, "comp-1", "")
	require.NoError(t, err)
	ingest := func(id string, body map[string]any) *FusedWebhookIngestResult {
		t.Helper()
		res, err := fusedSvc.IngestWebhookEvent(ctx, writer, team, id, "okta", "user.activated", "grpc", map[string]any{"body": body})
		require.NoError(t, err)
		return res
	}

	res := ingest("d1", map[string]any{})
	require.Equal(t, []SkippedWebhook{{Handler: "okta-sso", Reason: "not an admin"}}, res.Skipped)
	require.Empty(t, res.ThreadIDs)
	require.Empty(t, writer.events)
	require.Empty(t, writer.threads)
	require.True(t, ingest("d1", map[string]any{}).Duplicate, "a skipped delivery counts as handled")

	res = ingest("d2", map[string]any{"admin": true})
	require.Empty(t, res.Skipped)
	require.Len(t, writer.events, 1)
}
