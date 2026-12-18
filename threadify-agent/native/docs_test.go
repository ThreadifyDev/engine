package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

const sampleLLMsTxt = `# Threadify Documentation

- [Threads](https://docs.threadify.dev/core-concepts/threads.md): Connect an SDK, open a thread, tag it with refs, and resume it.
- [Finish a thread](https://docs.threadify.dev/core-concepts/ending-threads.md): End threads from the SDK, CLI, REST API, or rulebooks.
- [Connectors](https://docs.threadify.dev/connectors.md): Connect OpenTelemetry, Fused, Nango, and inbound webhooks.
- [External ignored](https://evil.example.com/bad.md): Must never be indexed.
`

const sampleLLMsFullTxt = `# Threadify Documentation

> Large index.

# Record steps
Source: https://docs.threadify.dev/core-concepts/tracking-workflows

Overview of recording steps.

## Business failures and idempotency

Use ctx.failed("Card declined") for business rejections and ctx.idempotency_key("pay:1") for retries.

` + "```python\n# not a heading\nasync with conn.step(\"order:1\", \"charge\") as ctx:\n    ctx.idempotency_key(\"pay:1\")\n    ctx.failed(\"declined\")\n```" + `

# Check before acting
Source: https://docs.threadify.dev/core-concepts/execution-waits

## Waiting for another step

Call await thread.wait_for("funds_settled", WaitOptions(timeout=30)) to pause until another service reports.

# Write and use a rulebook
Source: https://docs.threadify.dev/core-concepts/creating-rulebooks

## Triggering jobs from rules

Call triggerStep("payment_receipt_requested", { orderId }) when a rule needs corrective or follow-up work.

# External ignored
Source: https://evil.example.com/bad

## Bad section
Must never be indexed.
`

func resetDocsCache() {
	docsIndexCache.mu.Lock()
	docsIndexCache.baseURL = ""
	docsIndexCache.pages = nil
	docsIndexCache.mu.Unlock()
	docsFullCache.mu.Lock()
	docsFullCache.baseURL = ""
	docsFullCache.sections = nil
	docsFullCache.mu.Unlock()
}

func TestSearchDocsIndexAndFallbackQuery(t *testing.T) {
	resetDocsCache()
	llmsCalls := 0
	httpClient := *client
	httpClient.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case docs + "llms-full.txt":
			// Simulate llms-full.txt unavailable -> must fall back cleanly to llms.txt.
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("not found"))}, nil
		case docs + "llms.txt":
			llmsCalls++
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sampleLLMsTxt))}, nil
		default:
			t.Fatalf("unexpected URL %s", r.URL.String())
			return nil, nil
		}
	})

	// Empty query lists all valid docs.threadify.dev entries (filtering external hosts).
	all := fetchDocs(context.Background(), &httpClient, docs, docsInput{})
	if all["status"] != "ok" || all["reachable"] != true || all["count"] != 3 {
		t.Fatalf("unexpected list result: %v", all)
	}

	// Query falls back to cached llms.txt when llms-full.txt returns 404.
	found := fetchDocs(context.Background(), &httpClient, docs, docsInput{Query: "finish ending thread"})
	if found["status"] != "ok" || llmsCalls != 1 {
		t.Fatalf("expected cached fallback search ok (calls=%d): %v", llmsCalls, found)
	}
	matches, ok := found["matches"].([]docPage)
	if !ok || len(matches) == 0 || matches[0].Path != "core-concepts/ending-threads.md" {
		t.Fatalf("expected ending-threads.md first, got %+v", found["matches"])
	}
}

func TestSearchDocsFullSectionBodySearch(t *testing.T) {
	resetDocsCache()
	fullCalls := 0
	httpClient := *client
	httpClient.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != docs+"llms-full.txt" {
			t.Fatalf("unexpected URL %s", r.URL.String())
		}
		fullCalls++
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sampleLLMsFullTxt))}, nil
	})

	cases := []struct {
		query    string
		wantPath string
		wantText string
	}{
		{"wait_for", "core-concepts/execution-waits.md", "thread.wait_for"},
		{"ctx.failed idempotency_key", "core-concepts/tracking-workflows.md", "ctx.failed"},
		{"triggerStep", "core-concepts/creating-rulebooks.md", "triggerStep"},
	}
	for _, tc := range cases {
		got := fetchDocs(context.Background(), &httpClient, docs, docsInput{Query: tc.query})
		if got["status"] != "ok" || got["search_mode"] != "sections" {
			t.Fatalf("query %q: expected sections ok, got %v", tc.query, got)
		}
		hits, ok := got["matches"].([]docSectionHit)
		if !ok || len(hits) == 0 {
			t.Fatalf("query %q: expected section hits, got %+v", tc.query, got["matches"])
		}
		if hits[0].Path != tc.wantPath || !strings.Contains(hits[0].Content, tc.wantText) {
			t.Fatalf("query %q: got first hit %+v, want path %s containing %q", tc.query, hits[0], tc.wantPath, tc.wantText)
		}
		if strings.Contains(hits[0].Heading, "not a heading") {
			t.Fatalf("comment inside code fence treated as heading: %+v", hits[0])
		}
	}
	// Cached across all queries (only 1 network fetch).
	if fullCalls != 1 {
		t.Fatalf("expected 1 llms-full.txt fetch, got %d", fullCalls)
	}
	// External host pages in llms-full.txt are ignored.
	bad := fetchDocs(context.Background(), &httpClient, docs, docsInput{Query: "Bad section"})
	if hits, ok := bad["matches"].([]docSectionHit); !ok || len(hits) != 0 {
		t.Fatalf("expected external host ignored, got %+v", bad["matches"])
	}
}

func TestSearchDocsFetchPageAndNotFound(t *testing.T) {
	resetDocsCache()
	httpClient := *client
	httpClient.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case docs + "connectors.md":
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("# Connectors\nFused and Nango"))}, nil
		case docs + "missing.md":
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("not found"))}, nil
		default:
			t.Fatalf("unexpected URL %s", r.URL.String())
			return nil, nil
		}
	})

	got := fetchDocs(context.Background(), &httpClient, docs, docsInput{Path: "/connectors"})
	if got["status"] != "ok" || got["path"] != "connectors.md" || !strings.Contains(got["content"].(string), "Fused and Nango") {
		t.Fatalf("unexpected fetch result: %v", got)
	}

	missing := fetchDocs(context.Background(), &httpClient, docs, docsInput{Path: "missing.md"})
	if missing["status"] != "not_found" || missing["reachable"] != true {
		t.Fatalf("unexpected 404 result: %v", missing)
	}
}

func TestSearchDocsRejectsUnsafePathsWithoutNetwork(t *testing.T) {
	for _, bad := range []string{
		"../secret.md",
		"https://evil.example.com/foo.md",
		"core-concepts/threads.md?x=1",
		"core-concepts/threads.md#frag",
		"core-concepts//threads.md",
		"/",
		".md",
	} {
		got := fetchDocs(context.Background(), nil, docs, docsInput{Path: bad})
		if got["status"] != "invalid_path" {
			t.Fatalf("path %q: expected invalid_path, got %v", bad, got)
		}
	}
}

func TestSearchDocsFailsSoftWhenUnreachable(t *testing.T) {
	resetDocsCache()
	httpClient := *client
	httpClient.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("dial tcp: no such host")
	})

	for _, in := range []docsInput{{Query: "nango"}, {Path: "connectors.md"}} {
		got := fetchDocs(context.Background(), &httpClient, docs, in)
		if got["status"] != "unavailable" || got["reachable"] != false {
			t.Fatalf("expected fail-soft unavailable for %+v, got %v", in, got)
		}
		if !strings.Contains(got["message"].(string), "unreachable") {
			t.Fatalf("expected clear unreachable message, got %v", got["message"])
		}
	}

	// HTTP 500 also fails soft cleanly.
	resetDocsCache()
	httpClient.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader("error"))}, nil
	})
	got := fetchDocs(context.Background(), &httpClient, docs, docsInput{Query: "threads"})
	if got["status"] != "unavailable" || got["reachable"] != false {
		t.Fatalf("expected fail-soft unavailable on 500, got %v", got)
	}
}
