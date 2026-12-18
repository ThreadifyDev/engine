package registry

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// A handler's optimistic 200 must not mask a quota denial before any body is sent.
func TestMeteredResponseDefersSuccessUntilAdmission(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Length", "100")
	rec.Header().Set("Content-Encoding", "gzip")
	writer := &meteredWriter{ResponseWriter: rec, ctx: context.Background(), inputError: ErrLimit}
	writer.WriteHeader(http.StatusOK)
	n, err := writer.Write([]byte("must not leak"))
	if err != ErrLimit || n != 0 || rec.Code != http.StatusTooManyRequests || rec.Body.Len() != 0 {
		t.Fatalf("denied response: n=%d err=%v code=%d body=%q", n, err, rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Length") != "" || rec.Header().Get("Content-Encoding") != "" {
		t.Fatal("denial retained stale entity headers")
	}
}

// Body-read verification errors must override generic JSON parser 400 responses.
func TestMeteredInputErrorReachesResponseBoundary(t *testing.T) {
	rec := httptest.NewRecorder()
	runtime := &Runtime{snapshot: Snapshot{Suspended: true}}
	writer := &meteredWriter{ResponseWriter: rec, ctx: context.Background()}
	reader := &meteredReader{ReadCloser: io.NopCloser(strings.NewReader("{}")), r: runtime, ctx: context.Background(), onError: writer.setInputError}
	payload, err := io.ReadAll(reader)
	if err != ErrUnverified || len(payload) != 0 {
		t.Fatalf("body exposed despite suspended license: %q %v", payload, err)
	}
	writer.WriteHeader(http.StatusBadRequest)
	_, _ = writer.Write([]byte("invalid JSON"))
	if rec.Code != http.StatusServiceUnavailable || rec.Body.Len() != 0 {
		t.Fatalf("parser masked license denial: %d %s", rec.Code, rec.Body.String())
	}
}

// An allowed explicit status survives deferred headers and normal body delivery.
func TestMeteredResponsePreservesAllowedStatus(t *testing.T) {
	rec := httptest.NewRecorder()
	writer := &meteredWriter{ResponseWriter: rec, ctx: context.Background()}
	writer.WriteHeader(http.StatusCreated)
	if _, err := writer.Write([]byte("created")); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusCreated || rec.Body.String() != "created" {
		t.Fatalf("unexpected response: %d %s", rec.Code, rec.Body.String())
	}
}

// Verified dashboard sessions skip the request-rate check but not byte metering.
func TestDashboardSessionSkipsRequestRateOnly(t *testing.T) {
	// No JetStream meter: every admission check fails, so reaching the handler
	// proves the request-rate check was skipped.
	runtime := &Runtime{snapshot: testSnapshot(), verified: time.Now()}

	reached := false
	handler := runtime.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		if r.Body != nil {
			if _, err := io.ReadAll(r.Body); err == nil && r.ContentLength > 0 {
				t.Error("dashboard request body bypassed input bandwidth metering")
			}
		}
	}))

	plain := httptest.NewRequest(http.MethodGet, "/v1/rulebooks", nil)
	plain.AddCookie(&http.Cookie{Name: "threadify_session", Value: "forged"})
	handler.ServeHTTP(httptest.NewRecorder(), plain)
	if reached {
		t.Fatal("a cookie alone bypassed the request-rate check")
	}

	dashboard := httptest.NewRequest(http.MethodPost, "/v1/rulebooks", strings.NewReader("{}"))
	dashboard = dashboard.WithContext(WithDashboardSession(dashboard.Context()))
	handler.ServeHTTP(httptest.NewRecorder(), dashboard)
	if !reached {
		t.Fatal("verified dashboard request was rate limited")
	}
}

func TestMCPSkillMeteringSkip(t *testing.T) {
	// No JetStream meter: any metered request is rejected (503) before reaching next,
	// whereas an unmetered skill request reaches next and preserves its exact body.
	runtime := &Runtime{snapshot: testSnapshot(), verified: time.Now()}

	unmeteredCases := []struct {
		name string
		path string
		body string
	}{
		{
			name: "skills/list",
			path: "/mcp",
			body: `{"jsonrpc":"2.0","id":1,"method":"skills/list","params":{}}`,
		},
		{
			name: "skills/get with trailing slash",
			path: "/mcp/",
			body: `{"jsonrpc":"2.0","id":2,"method":"skills/get","params":{"uri":"skill://threadify-cli/SKILL.md"}}`,
		},
		{
			name: "resources/read skill URI",
			path: "/mcp",
			body: `{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"skill://threadify-cli/references/rulebooks.md"}}`,
		},
		{
			name: "tools/call skill_overview",
			path: "/mcp",
			body: `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"skill_overview","arguments":{}}}`,
		},
		{
			name: "tools/call search_skill",
			path: "/mcp",
			body: `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"search_skill","arguments":{"query":"rulebook"}}}`,
		},
	}

	for _, tc := range unmeteredCases {
		t.Run("skips_"+tc.name, func(t *testing.T) {
			var gotBody string
			reached := false
			handler := runtime.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reached = true
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read restored body: %v", err)
				}
				gotBody = string(raw)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"ok":true}`))
			}))
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			handler.ServeHTTP(rec, req)
			if !reached || rec.Code != http.StatusOK {
				t.Fatalf("expected unmetered pass-through, got reached=%v code=%d", reached, rec.Code)
			}
			if gotBody != tc.body {
				t.Fatalf("restored body mismatch: got %q, want %q", gotBody, tc.body)
			}
		})
	}

	oversized := `{"jsonrpc":"2.0","id":9,"method":"skills/list","params":{"pad":"` + strings.Repeat("a", mcpSkillMeterMaxBodyBytes) + `"}}`
	meteredCases := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{
			name:   "search_threads tool call",
			method: http.MethodPost,
			path:   "/mcp",
			body:   `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search_threads","arguments":{"limit":5}}}`,
		},
		{
			name:   "resources/read graphql schema",
			method: http.MethodPost,
			path:   "/mcp",
			body:   `{"jsonrpc":"2.0","id":2,"method":"resources/read","params":{"uri":"graphql://schema"}}`,
		},
		{
			name:   "batch mixing skill call and search_threads",
			method: http.MethodPost,
			path:   "/mcp",
			body:   `[{"jsonrpc":"2.0","id":1,"method":"skills/list","params":{}},{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search_threads","arguments":{}}}]`,
		},
		{
			name:   "batch of skill calls only",
			method: http.MethodPost,
			path:   "/mcp",
			body:   `[{"jsonrpc":"2.0","id":1,"method":"skills/list","params":{}}]`,
		},
		{
			name:   "oversized body over 16KB",
			method: http.MethodPost,
			path:   "/mcp",
			body:   oversized,
		},
		{
			name:   "invalid JSON",
			method: http.MethodPost,
			path:   "/mcp",
			body:   `{"jsonrpc":"2.0","method":"skills/list"`,
		},
		{
			name:   "duplicate key smuggling",
			method: http.MethodPost,
			path:   "/mcp",
			body:   `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search_threads","name":"skill_overview"}}`,
		},
		{
			name:   "wrong path",
			method: http.MethodPost,
			path:   "/graphql",
			body:   `{"jsonrpc":"2.0","id":1,"method":"skills/list","params":{}}`,
		},
		{
			name:   "GET /mcp",
			method: http.MethodGet,
			path:   "/mcp",
			body:   `{"jsonrpc":"2.0","id":1,"method":"skills/list","params":{}}`,
		},
		{
			name:   "tools/list",
			method: http.MethodPost,
			path:   "/mcp",
			body:   `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`,
		},
	}

	for _, tc := range meteredCases {
		t.Run("meters_"+tc.name, func(t *testing.T) {
			reached := false
			handler := runtime.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reached = true
				w.WriteHeader(http.StatusOK)
			}))
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			handler.ServeHTTP(rec, req)
			if reached {
				t.Fatalf("expected request to be metered and blocked without JetStream, but handler ran")
			}
		})
	}

	// Oversized body (>16KB) must still be preserved intact when passed downstream.
	t.Run("oversized_body_restored_intact", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(oversized))
		if isUnmeteredMCPSkillRequest(req) {
			t.Fatal("oversized request must not skip metering")
		}
		got, err := io.ReadAll(req.Body)
		if err != nil {
			t.Fatalf("read restored oversized body: %v", err)
		}
		if string(got) != oversized {
			t.Fatalf("oversized body truncated: got %d bytes, want %d bytes", len(got), len(oversized))
		}
	})
}

type memKVEntry struct {
	jetstream.KeyValueEntry
	key string
	val []byte
	rev uint64
}

func (e *memKVEntry) Key() string      { return e.key }
func (e *memKVEntry) Value() []byte    { return append([]byte(nil), e.val...) }
func (e *memKVEntry) Revision() uint64 { return e.rev }

type memUsageKV struct {
	jetstream.KeyValue
	mu   sync.Mutex
	vals map[string]*memKVEntry
}

func (m *memUsageKV) Get(_ context.Context, key string) (jetstream.KeyValueEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.vals[key]
	if !ok {
		return nil, jetstream.ErrKeyNotFound
	}
	cp := *e
	cp.val = append([]byte(nil), e.val...)
	return &cp, nil
}

func (m *memUsageKV) Create(_ context.Context, key string, value []byte, _ ...jetstream.KVCreateOpt) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.vals == nil {
		m.vals = map[string]*memKVEntry{}
	}
	if _, exists := m.vals[key]; exists {
		return 0, jetstream.ErrKeyExists
	}
	m.vals[key] = &memKVEntry{key: key, val: append([]byte(nil), value...), rev: 1}
	return 1, nil
}

func (m *memUsageKV) Update(_ context.Context, key string, value []byte, last uint64) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.vals[key]
	if !ok || e.rev != last {
		return 0, jetstream.ErrKeyExists
	}
	next := e.rev + 1
	m.vals[key] = &memKVEntry{key: key, val: append([]byte(nil), value...), rev: next}
	return next, nil
}

func TestMCPSkillReadsLeaveJetStreamUsageCountersUnchanged(t *testing.T) {
	ctx := context.Background()
	snap := testSnapshot()

	r := &Runtime{
		cfg:       Config{CompanyID: "company", InstallationID: "inst-mcp-skill"},
		accountID: snap.AccountID,
		snapshot:  snap,
		verified:  time.Now(),
	}
	kv := &memUsageKV{}
	initial := usageState{
		Version:      1,
		Epoch:        "epoch-mcp-skill",
		Account:      r.accountID,
		Installation: r.cfg.InstallationID,
		Totals:       map[string]usageTotal{},
	}
	raw, err := json.Marshal(initial)
	if err != nil {
		t.Fatal(err)
	}
	const kvKey = "mcp-skill-meter-test"
	initialRev, err := kv.Create(ctx, kvKey, raw)
	if err != nil {
		t.Fatal(err)
	}
	r.meter.Store(&usageMeter{
		kv:        kv,
		key:       kvKey,
		epoch:     initial.Epoch,
		admission: make(chan struct{}, 1),
	})

	const respBody = `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`
	handler := r.Wrap(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.ReadAll(req.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(respBody))
	}))

	readTotals := func() (uint64, map[string]int64) {
		t.Helper()
		entry, err := kv.Get(ctx, kvKey)
		if err != nil {
			t.Fatalf("read usage KV: %v", err)
		}
		var st usageState
		if err := json.Unmarshal(entry.Value(), &st); err != nil {
			t.Fatalf("decode usage KV: %v", err)
		}
		out := map[string]int64{}
		for _, total := range st.Totals {
			out[total.Metric] += total.Count
		}
		return entry.Revision(), out
	}

	// All unmetered skill calls must succeed without touching any JetStream usage counter.
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"skills/list","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"skills/get","params":{"uri":"skill://threadify-cli/SKILL.md"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"skill://threadify-cli/SKILL.md"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"skill_overview","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"search_skill","arguments":{"query":"rulebook"}}}`,
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("skill call failed: code=%d body=%q", rec.Code, rec.Body.String())
		}
	}

	revAfterSkills, totalsAfterSkills := readTotals()
	if revAfterSkills != initialRev || len(totalsAfterSkills) != 0 {
		t.Fatalf("skill calls modified usage counters: rev %d->%d totals=%v", initialRev, revAfterSkills, totalsAfterSkills)
	}

	// search_threads must still meter requests, input bytes, output messages, and output bytes.
	searchBody := `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"search_threads","arguments":{"limit":1}}}`
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(searchBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("search_threads failed: code=%d body=%q", rec.Code, rec.Body.String())
	}

	_, totalsAfterSearch := readTotals()
	if totalsAfterSearch[InputRequests] != 1 ||
		totalsAfterSearch[InputBytes] != int64(len(searchBody)) ||
		totalsAfterSearch[OutputMessages] != 1 ||
		totalsAfterSearch[OutputBytes] != int64(len(respBody)) {
		t.Fatalf("unexpected counters after search_threads: %v (want req=1 inBytes=%d outMsg=1 outBytes=%d)",
			totalsAfterSearch, len(searchBody), len(respBody))
	}

	// A batch mixing skills/list and search_threads must also be metered.
	batchBody := `[{"jsonrpc":"2.0","id":7,"method":"skills/list","params":{}},{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"search_threads","arguments":{}}}]`
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(batchBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("batch call failed: code=%d body=%q", rec.Code, rec.Body.String())
	}

	_, totalsAfterBatch := readTotals()
	if totalsAfterBatch[InputRequests] != 2 ||
		totalsAfterBatch[InputBytes] != int64(len(searchBody)+len(batchBody)) ||
		totalsAfterBatch[OutputMessages] != 2 ||
		totalsAfterBatch[OutputBytes] != int64(2*len(respBody)) {
		t.Fatalf("unexpected counters after mixed batch: %v", totalsAfterBatch)
	}
}
