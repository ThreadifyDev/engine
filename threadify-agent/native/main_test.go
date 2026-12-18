package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (fn roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestReferenceGuides(t *testing.T) {
	cases := map[referenceInput]string{
		{"cli", "commands"}:       "https://docs.threadify.dev/cli.md",
		{"profiles", "defining"}:  docs + "entity-profiles/defining-profiles.md",
		{"javascript", "browser"}: docs + "core-concepts/browser.md",
		{"javascript", "api"}:     readme + "node-sdk/main/README.md",
		{"go", "api"}:             readme + "go-sdk/main/README.md",
		{"python", "api"}:         readme + "python-sdk/main/README.md",
	}
	for _, language := range []string{"javascript", "python", "go"} {
		for topic, page := range map[string]string{
			"ending_threads": "ending-threads", "triggered": "jobs/triggered-steps",
			"rulebooks": "creating-rulebooks", "idempotency": "tracking-workflows", "refs": "threads",
		} {
			cases[referenceInput{language, topic}] = docs + "core-concepts/" + page + ".md"
		}
		cases[referenceInput{language, "connectors"}] = docs + "connectors.md"
	}
	for input, url := range cases {
		t.Run(input.Kind+"/"+input.Topic, func(t *testing.T) {
			httpClient := *client
			httpClient.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != url || r.Method != http.MethodGet || r.Header.Get("Accept") != "text/plain" ||
					r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
					t.Fatalf("unexpected request %v", r)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("# Threadify"))}, nil
			})
			result := lookup(context.Background(), &httpClient, input)
			if result["status"] != "ok" || result["source"] != url || result["content"] != "# Threadify" {
				t.Fatalf("unexpected response %v", result)
			}
			if _, err := time.Parse(time.RFC3339Nano, fmt.Sprint(result["fetched_at"])); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUnknownReferenceNeverFetches(t *testing.T) {
	for _, input := range []referenceInput{{"other", "api"}, {"cli", "https://example.com/"}, {"python", "browser"}} {
		if got := lookup(context.Background(), nil, input); got["status"] != "invalid_reference" {
			t.Fatalf("unexpected result %v", got)
		}
	}
}

func TestReferenceLimits(t *testing.T) {
	if client.Transport.(*http.Transport).Proxy != nil || client.Timeout != 6*time.Second {
		t.Fatal("the guide reader must not inherit proxies and must bound request time")
	}
	for _, tc := range []struct {
		name         string
		code         int
		body, reason string
	}{
		{"redirect", 302, "", "HTTPError"},
		{"missing", 404, "", "HTTPError"},
		{"oversize", 200, strings.Repeat("x", maxBytes+1), "ValueError"},
		{"invalid UTF-8", 200, "\xff", "UnicodeDecodeError"},
		{"at limit", 200, strings.Repeat("x", maxBytes), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			httpClient := *client
			calls := 0
			httpClient.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{
					StatusCode: tc.code,
					Header:     http.Header{"Location": {"https://other.example/"}},
					Body:       io.NopCloser(strings.NewReader(tc.body)),
				}, nil
			})
			_, reason := readGuide(context.Background(), &httpClient, docs)
			if calls != 1 || reason != tc.reason {
				t.Fatalf("requests=%d, reason=%q", calls, reason)
			}
		})
	}
}
