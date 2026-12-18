// Command threadify-tools serves the agent's native tools over Harnest's unit protocol.
package main

import (
	"context"
	"net/http"
	"os"
	"sort"
	"time"

	"github.com/usefused/harnest/sdk/go/unit"
)

type referenceInput struct {
	Kind  string `json:"kind" desc:"One of javascript, python, go, cli, profiles."`
	Topic string `json:"topic" desc:"SDKs: install, quickstart, connect, workflows, ending_threads, triggered, rulebooks, rulebook_rules, hosted_jobs, job_context, job_durability, connectors, webhooks, waits, idempotency, refs, otel, api (plus browser for javascript). CLI: commands. Profiles: overview, defining, metrics, queries."`
}

const (
	docs     = "https://docs.threadify.dev/"
	readme   = "https://raw.githubusercontent.com/ThreadifyDev/"
	maxBytes = 64 << 10
)

// Never accept a caller-supplied URL or use ambient proxies or credentials.
var client = &http.Client{
	Transport:     &http.Transport{},
	Timeout:       6 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

var sources = referenceSources()

func main() {
	if len(os.Args) == 2 && os.Args[1] == "hook" {
		runHook()
		return
	}
	tool := unit.Tool(func(ctx *unit.Ctx, in referenceInput) (any, error) {
		return lookup(ctx, client, in), nil
	})
	docsTool := unit.Tool(func(ctx *unit.Ctx, in docsInput) (any, error) {
		return fetchDocs(ctx, client, docs, in), nil
	})
	unit.Run(append(registrations(),
		unit.Named("get_developer_reference", tool).WithDoc(
			"Get current public SDK, CLI, or entity profile documentation to ground code examples."),
		unit.Named("search_docs", docsTool).WithDoc(
			"Search across full live Threadify documentation sections on docs.threadify.dev (llms-full.txt with llms.txt fallback) or fetch one Markdown page by path. Fails soft when documentation is unreachable."),
	)...)
}

func referenceSources() map[string]map[string]string {
	all := map[string]map[string]string{
		"cli": {"commands": docs + "cli.md"},
		"profiles": {
			"overview": docs + "entity-profiles/overview.md",
			"defining": docs + "entity-profiles/defining-profiles.md",
			"metrics":  docs + "entity-profiles/metrics-and-views.md",
			"queries":  docs + "entity-profiles/queries.md",
		},
	}
	for kind, repo := range map[string]string{"javascript": "node-sdk", "go": "go-sdk", "python": "python-sdk"} {
		all[kind] = map[string]string{
			"api":            readme + repo + "/main/README.md",
			"install":        docs + "quickstart.md",
			"quickstart":     docs + "quickstart.md",
			"connect":        docs + "core-concepts/threads.md",
			"triggered":      docs + "core-concepts/jobs/triggered-steps.md",
			"workflows":      docs + "core-concepts/tracking-workflows.md",
			"ending_threads": docs + "core-concepts/ending-threads.md",
			"rulebooks":      docs + "core-concepts/creating-rulebooks.md",
			"rulebook_rules": docs + "core-concepts/rulebook-rules.md",
			"hosted_jobs":    docs + "core-concepts/hosted-jobs.md",
			"job_context":    docs + "core-concepts/jobs/ctx-reference.md",
			"job_durability": docs + "core-concepts/jobs/durability.md",
			"connectors":     docs + "connectors.md",
			"webhooks":       docs + "core-concepts/webhooks.md",
			"waits":          docs + "core-concepts/execution-waits.md",
			"idempotency":    docs + "core-concepts/tracking-workflows.md",
			"refs":           docs + "core-concepts/threads.md",
			"otel":           docs + "opentelemetry.md",
		}
	}
	all["javascript"]["browser"] = docs + "core-concepts/browser.md"
	return all
}

func validTopics() map[string][]string {
	valid := make(map[string][]string)
	for kind, topics := range sources {
		for topic := range topics {
			valid[kind] = append(valid[kind], topic)
		}
		sort.Strings(valid[kind])
	}
	return valid
}

func lookup(ctx context.Context, httpClient *http.Client, in referenceInput) map[string]any {
	url := sources[in.Kind][in.Topic]
	if url == "" {
		return map[string]any{"status": "invalid_reference", "valid": validTopics()}
	}
	body, reason := readGuide(ctx, httpClient, url)
	if reason != "" {
		return map[string]any{"status": "unavailable", "source": url, "reason": reason}
	}
	return map[string]any{
		"status": "ok", "source": url, "content": body,
		"fetched_at": time.Now().UTC().Format(time.RFC3339Nano),
	}
}

func readGuide(ctx context.Context, httpClient *http.Client, url string) (string, string) {
	body, _, reason := readGuideWithStatus(ctx, httpClient, url)
	return body, reason
}

func readGuideWithStatus(ctx context.Context, httpClient *http.Client, url string) (string, int, string) {
	return readBoundedWithStatus(ctx, httpClient, url, maxBytes)
}
