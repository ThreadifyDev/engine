package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/job"
	"github.com/threadify/engine/pkg/webhook"
)

type memNangoStore struct {
	*memFusedStore
	nangoMu     sync.Mutex
	connections map[string]domain.NangoConnection
	completed   map[string]bool
}

func newMemNangoStore() *memNangoStore {
	return &memNangoStore{memFusedStore: newMemFusedStore(), connections: map[string]domain.NangoConnection{}, completed: map[string]bool{}}
}

func (s *memNangoStore) GetConnection(_ context.Context, company, team string) (*domain.NangoConnection, error) {
	s.nangoMu.Lock()
	defer s.nangoMu.Unlock()
	c, ok := s.connections[company+":"+team]
	if !ok {
		return nil, domain.ErrNangoConnectionNotFound
	}
	return &c, nil
}
func (s *memNangoStore) UpsertConnection(_ context.Context, c *domain.NangoConnection, _ string) error {
	s.nangoMu.Lock()
	defer s.nangoMu.Unlock()
	s.connections[c.CompanyID+":"+c.TeamID] = *c
	return nil
}
func (s *memNangoStore) DeleteConnection(_ context.Context, company, team string) error {
	s.nangoMu.Lock()
	defer s.nangoMu.Unlock()
	delete(s.connections, company+":"+team)
	return nil
}
func (s *memNangoStore) WithWebhookDelivery(_ context.Context, company, team, digest string, fn func(string) error) (bool, error) {
	s.nangoMu.Lock()
	defer s.nangoMu.Unlock()
	key := company + ":" + team + ":" + digest
	if s.completed[key] {
		return true, nil
	}
	if err := fn(digest); err != nil {
		return false, err
	}
	s.completed[key] = true
	return false, nil
}

func nangoTestService() (*NangoService, *memNangoStore) {
	store := newMemNangoStore()
	svc := NewNangoService(store, NewFusedCipher([]byte("nango-test")), NewWebhookService(newMemWebhookStore(), nil), "https://threadify.test")
	return svc, store
}

func TestNangoCredentialsAndTeamIsolation(t *testing.T) {
	s, store := nangoTestService()
	ctx := context.Background()
	req := NangoSaveRequest{SecretKey: "api-key-secret", WebhookSigningKey: "separate-signing-key", WebhooksEnabled: true}
	code, body := s.Save(ctx, "comp-1", "admin", req, "")
	require.Equal(t, 200, code, body)
	status := body.(NangoStatus)
	require.True(t, status.HasSecretKey)
	require.True(t, status.HasWebhookSigningKey)
	require.Equal(t, "https://threadify.test/v1/webhooks/nango/default", status.WebhookURL)
	raw, _ := json.Marshal(body)
	require.NotContains(t, string(raw), req.SecretKey)
	require.NotContains(t, string(raw), req.WebhookSigningKey)
	c, err := store.GetConnection(ctx, "comp-1", "team-default")
	require.NoError(t, err)
	require.NotEqual(t, req.SecretKey, c.SecretKeyCiphertext)
	plain, err := s.cipher.Decrypt(c.SecretKeyCiphertext)
	require.NoError(t, err)
	require.Equal(t, req.SecretKey, plain)
	code, body = s.Save(ctx, "comp-1", "admin", NangoSaveRequest{WebhooksEnabled: true}, "")
	require.Equal(t, 200, code, body)
	c2, _ := store.GetConnection(ctx, "comp-1", "team-default")
	require.Equal(t, c.SecretKeyCiphertext, c2.SecretKeyCiphertext)
	code, _ = s.Save(ctx, "comp-1", "admin", NangoSaveRequest{BaseURL: "https://another.test", WebhooksEnabled: true}, "")
	require.Equal(t, 400, code)
	restricted := postgres.WithTeamScope(ctx, postgres.TeamScope{TeamIDs: []string{"team-payments"}})
	code, _ = s.GetStatus(restricted, "comp-1", "default", false, "")
	require.Equal(t, 403, code)
	code, _ = s.Save(restricted, "comp-1", "member", NangoSaveRequest{Team: "default", SecretKey: "replace"}, "")
	require.Equal(t, 403, code)
	code, _ = s.Disconnect(restricted, "comp-1", "default")
	require.Equal(t, 403, code)
	_, err = s.CallAction(ctx, "comp-1", "team-payments", job.NangoAction{})
	require.ErrorContains(t, err, "not configured")
	code, _ = s.Disconnect(ctx, "comp-1", "default")
	require.Equal(t, 200, code)
	_, err = s.CallAction(ctx, "comp-1", "team-default", job.NangoAction{})
	require.ErrorContains(t, err, "not configured")
}

func TestNangoClientActionAndConnectionTest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "Bearer api-secret", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/integrations" {
			fmt.Fprint(w, `{"data":[]}`)
			return
		}
		require.Equal(t, "/connections/customer-1/tools/send/calls", r.URL.Path)
		require.Equal(t, "POST", r.Method)
		require.Equal(t, "slack", r.Header.Get("Provider-Config-Key"))
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		require.Equal(t, map[string]any{"text": "hello"}, body["input"])
		fmt.Fprint(w, `{"sent":true}`)
	}))
	defer server.Close()
	s, _ := nangoTestService()
	code, body := s.Save(context.Background(), "comp-1", "admin", NangoSaveRequest{BaseURL: server.URL, SecretKey: "api-secret"}, "")
	require.Equal(t, 200, code, body)
	code, body = s.Test(context.Background(), "comp-1", "default")
	require.Equal(t, 200, code, body)
	resp, err := s.CallAction(context.Background(), "comp-1", "team-default", job.NangoAction{Action: "send", Input: map[string]any{"text": "hello"}, Options: job.NangoActionOptions{ProviderConfigKey: "slack", ConnectionID: "customer-1"}})
	require.NoError(t, err)
	require.True(t, resp.OK)
	require.Equal(t, map[string]any{"sent": true}, resp.Data)
	wf, err := job.Compile(`const {job} = require("@threadify/jobs"); module.exports = job("nango-live", {async run(ctx) {
  await ctx.step("send", async () => (await ctx.nango("send", {text:"hello"}, {providerConfigKey:"slack", connectionId:"customer-1"})).data);
 }});`, job.DefaultLimits)
	require.NoError(t, err)
	jobs := &JobService{nangoSvc: s}
	result, err := wf.Run(context.Background(), job.RunInput{RunID: "live-nango"}, job.RunDeps{CallNango: jobs.nangoCaller("comp-1", jobTeam{ID: "team-default"})})
	require.NoError(t, err)
	require.JSONEq(t, `{"sent":true}`, string(result.Steps[0].Result))
	_, err = wf.Run(context.Background(), job.RunInput{RunID: "wrong-team"}, job.RunDeps{CallNango: jobs.nangoCaller("comp-1", jobTeam{ID: "team-payments"})})
	require.ErrorContains(t, err, "not configured")
}

func nangoSignature(raw []byte, key string) http.Header {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(raw)
	return http.Header{"X-Nango-Hmac-Sha256": []string{hex.EncodeToString(mac.Sum(nil))}}
}

func TestNangoWebhookSignedDeliveryAndRetry(t *testing.T) {
	s, store := nangoTestService()
	ctx := context.Background()
	code, body := s.Save(ctx, "comp-1", "admin", NangoSaveRequest{SecretKey: "api-key", WebhookSigningKey: "webhook-key", WebhooksEnabled: true}, "")
	require.Equal(t, 200, code, body)
	compiled := `const { webhook } = require("@threadify/webhooks"); module.exports = webhook("nango-orders", {
 on: ["nango.forward"], handle(event) {
  if (event.body.payload.fail) throw new Error("retry me");
  if (!event.body.payload.orderId) return { skip: "not an order" };
  return { thread: {ref: "order_id", value: event.body.payload.orderId}, step: "order_updated",
   context: {connection: event.body.connectionId, integration: event.body.providerConfigKey} };
 }});`
	code, body = s.webhooks.SyncWebhook(ctx, "comp-1", "admin", SyncWebhookRequest{Compiled: compiled, Publish: true})
	require.Equal(t, 200, code, body)
	writer := newMemThreadWriter()
	raw := []byte(`{"type":"forward","providerConfigKey":"shopify","connectionId":"customer-1","payload":{"orderId":"order-1"}}`)
	for _, hdrs := range []http.Header{nil, nangoSignature(raw, "api-key"), nangoSignature(append(raw, ' '), "webhook-key")} {
		code, _ = s.HandleWebhook(ctx, writer, "default", hdrs, raw)
		require.Equal(t, 401, code)
	}
	require.Empty(t, writer.events)
	code, body = s.HandleWebhook(ctx, writer, "default", nangoSignature(raw, "webhook-key"), raw)
	require.Equal(t, 200, code, body)
	require.Len(t, writer.events, 1)
	require.Equal(t, "nango_webhook", writer.events[0].Type)
	require.Equal(t, "customer-1", writer.events[0].Context["connection"])
	require.Equal(t, "shopify", writer.events[0].Context["integration"])
	require.Equal(t, "team-default", store.threadTeams[writer.events[0].ThreadID])
	code, body = s.HandleWebhook(ctx, writer, "default", nangoSignature(raw, "webhook-key"), raw)
	require.Equal(t, 200, code)
	require.True(t, body.(*WebhookIngestResult).Duplicate)
	require.Len(t, writer.events, 1)
	bad := []byte(`{"type":"forward","providerConfigKey":"shopify","payload":{"fail":true}}`)
	for i := 0; i < 2; i++ {
		code, _ = s.HandleWebhook(ctx, writer, "default", nangoSignature(bad, "webhook-key"), bad)
		require.Equal(t, 500, code)
	}
	// One nango.forward stream carries every integration, so handlers skip what isn't theirs.
	other := []byte(`{"type":"forward","providerConfigKey":"hubspot","payload":{"contactId":"c-1"}}`)
	code, body = s.HandleWebhook(ctx, writer, "default", nangoSignature(other, "webhook-key"), other)
	require.Equal(t, 200, code, body)
	require.Equal(t, []SkippedWebhook{{Handler: "nango-orders", Reason: "not an order"}}, body.(*WebhookIngestResult).Skipped)
	require.Len(t, writer.events, 1)
	unknown := []byte(`{"type":"future_event"}`)
	code, _ = s.HandleWebhook(ctx, writer, "default", nangoSignature(unknown, "webhook-key"), unknown)
	require.Equal(t, 200, code)
	unverified := []byte(`{"type":"forward","providerConfigKey":"shopify","unverified":true}`)
	code, _ = s.HandleWebhook(ctx, writer, "default", nangoSignature(unverified, "webhook-key"), unverified)
	require.Equal(t, 400, code)
	code, _ = s.Save(ctx, "comp-1", "admin", NangoSaveRequest{}, "")
	require.Equal(t, 200, code)
	code, _ = s.HandleWebhook(ctx, writer, "default", nangoSignature(raw, "webhook-key"), raw)
	require.Equal(t, 403, code)
	_, connected, specs, err := s.ListWebhookEventSpecs(ctx, "comp-1", "team-default")
	require.NoError(t, err)
	require.True(t, connected)
	require.Len(t, specs, 4)
	dts, events := webhook.GenerateWebhookEventsDTS([]string{"nango"}, specs)
	require.Contains(t, events, "nango.forward")
	require.Contains(t, dts, `type: "forward"`)
	require.Contains(t, dts, `providerConfigKey: string`)
}

func TestNangoClientBoundsAndRedirects(t *testing.T) {
	for _, path := range []string{"redirect", "large", "invalid", "unauthorized"} {
		t.Run(path, func(t *testing.T) {
			called := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/other" {
					called = true
					return
				}
				switch path {
				case "redirect":
					w.Header().Set("Location", "/other")
					w.WriteHeader(307)
					fmt.Fprint(w, `{}`)
				case "large":
					fmt.Fprint(w, strings.Repeat("x", (4<<20)+1))
				case "invalid":
					fmt.Fprint(w, "not JSON")
				case "unauthorized":
					w.WriteHeader(401)
					fmt.Fprint(w, `{"error":"secret echo"}`)
				}
			}))
			defer srv.Close()
			err := (&NangoClient{}).Test(context.Background(), srv.URL, "api-secret")
			require.Error(t, err)
			require.NotContains(t, err.Error(), "secret echo")
			require.False(t, called)
		})
	}
}

func TestNangoActionEscapesPathSegments(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/connections/customer%2Fone/tools/send%3Fadmin=true/calls", r.URL.EscapedPath())
		require.Empty(t, r.URL.RawQuery)
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	_, err := (&NangoClient{}).Action(context.Background(), server.URL, "test-key", job.NangoAction{
		Action: "send?admin=true", Options: job.NangoActionOptions{ConnectionID: "customer/one", ProviderConfigKey: "test"},
	})
	require.NoError(t, err)
}

func TestNangoRejectsUnsafeURLsAndHonorsCancellation(t *testing.T) {
	s, _ := nangoTestService()
	for _, raw := range []string{"file:///tmp/key", "https://user:pass@example.test", "https://example.test?token=secret", "https://example.test/#fragment", "not-a-url"} {
		code, _ := s.Save(context.Background(), "comp-1", "admin", NangoSaveRequest{BaseURL: raw, SecretKey: "secret"}, "")
		require.Equal(t, 400, code, raw)
	}
	client := &NangoClient{}
	_, err := client.request(context.Background(), "http://169.254.169.254", "secret", "GET", "/integrations", nil, nil, 0)
	require.Error(t, err, "cloud metadata must stay blocked even when explicitly configured")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = client.request(ctx, "https://api.nango.dev", "secret", "GET", "/integrations", nil, nil, 0)
	require.Error(t, err)
}

func (s *memNangoStore) UpdateConnection(_ context.Context, company, team, actor string, update func(*domain.NangoConnection) error) error {
	s.nangoMu.Lock()
	defer s.nangoMu.Unlock()
	c := s.connections[company+":"+team]
	c.CompanyID, c.TeamID = company, team
	if err := update(&c); err != nil {
		return err
	}
	s.connections[company+":"+team] = c
	return nil
}
