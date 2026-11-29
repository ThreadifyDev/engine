package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// verifyReadsAreGraphQL checks every read the CLI and the dashboard make on a
// running Engine: each GraphQL query answers with its document, and the GET it
// replaced no longer exists.
func verifyReadsAreGraphQL(t *testing.T, apiURL, apiKey string) {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
	type answer struct {
		Data   map[string]json.RawMessage `json:"data"`
		Errors []struct {
			Message    string         `json:"message"`
			Extensions map[string]any `json:"extensions"`
		} `json:"errors"`
	}
	query := func(q string) answer {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"query": q})
		req, _ := http.NewRequest(http.MethodPost, apiURL+"/graphql", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", apiKey)
		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		defer res.Body.Close()
		var out answer
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatalf("%s: HTTP %d, %v", q, res.StatusCode, err)
		}
		return out
	}
	for _, read := range []struct {
		query, field, oldPath string
		// What the document must contain, or the error a service account gets.
		has, wantError string
		wantStatus     int
	}{
		{`{ engineSettings }`, "engineSettings", "/v1/engine/settings", "public_url", "", 0},
		{`{ aiSettings }`, "aiSettings", "/v1/engine/settings/ai", "enabled", "", 0},
		{`{ ingestionRules }`, "ingestionRules", "/v1/engine/ingestion-rules", "revision", "", 0},
		{`{ browserActionMappings }`, "browserActionMappings", "/v1/engine/browser-action-mappings", "rules", "", 0},
		{`{ observedBrowserActions }`, "observedBrowserActions", "/v1/engine/browser-action-mappings/observed", "actions", "", 0},
		{`{ engineUsers }`, "engineUsers", "/v1/users", "users", "", 0},
		{`{ serviceAccounts }`, "serviceAccounts", "/v1/service-accounts", "Test service", "", 0},
		{`{ roles(level: "app_level") }`, "roles", "/v1/roles/app_level", "admin", "", 0},
		{`{ apiKeys }`, "apiKeys", "/v1/api-keys", "tf_", "", 0},
		{`{ codeSamples(codeType: "basic_instrumentation") }`, "codeSamples", "/v1/code-samples", "samples", "", 0},
		{`{ billingPlan }`, "billingPlan", "/v1/billing/plan", "entitlements", "", 0},
		{`{ entityProfileTypeDefinitions }`, "entityProfileTypeDefinitions", "/v1/entity-profile-types", "data", "", 0},
		{`{ metricsTemplates }`, "metricsTemplates", "/v1/metrics-templates", "data", "", 0},
		{`{ entityProfileView(typeId: "missing-type") }`, "entityProfileView", "/v1/entity-profile-views/missing-type", "", "*", 0},
		// An integration key isn't a person, and the agent is for dashboard sessions.
		{`{ userProfile }`, "userProfile", "/v1/user/profile", "", "human_profile_required", 0},
		{`{ agentStatus }`, "agentStatus", "/v1/agent/status", "", "*", http.StatusUnauthorized},
		{`{ rulebooks { totalCount } }`, "rulebooks", "/v1/contracts", "totalCount", "", 0},
	} {
		got := query(read.query)
		switch {
		case read.wantError != "":
			if len(got.Errors) == 0 {
				t.Fatalf("%s: expected an error, got %s", read.query, got.Data[read.field])
			}
			if msg := got.Errors[0].Message; read.wantError != "*" && msg != read.wantError {
				t.Fatalf("%s: error %q, want %q", read.query, msg, read.wantError)
			}
			if code, _ := got.Errors[0].Extensions["code"].(string); code == "read_moved_to_graphql" {
				t.Fatalf("%s: the in-process read was turned away", read.query)
			}
			status, _ := got.Errors[0].Extensions["status"].(float64)
			if status == http.StatusNotFound && read.field != "entityProfileView" {
				t.Fatalf("%s: the in-process read found no route", read.query)
			}
			if read.wantStatus != 0 && int(status) != read.wantStatus {
				t.Fatalf("%s: status %v, want %d (%v)", read.query, status, read.wantStatus, got.Errors[0].Extensions)
			}
		default:
			if len(got.Errors) > 0 {
				t.Fatalf("%s: %s %v", read.query, got.Errors[0].Message, got.Errors[0].Extensions)
			}
			if doc := string(got.Data[read.field]); !strings.Contains(doc, read.has) {
				t.Fatalf("%s: %q missing from %s", read.query, read.has, doc)
			}
		}

		assertNoRESTRead(t, client, apiURL+read.oldPath, apiKey)
	}
	// Reads nothing used any more are gone too, answered like a path never served.
	for _, path := range []string{"/v1/no-such-route", "/v1/roles", "/v1/service-accounts/missing", "/v1/service-accounts/scopes/api_level/permissions"} {
		assertNoRESTRead(t, client, apiURL+path, apiKey)
	}
}

// assertNoRESTRead checks a GET gets the answer any unknown path gets.
func assertNoRESTRead(t *testing.T, client *http.Client, target, apiKey string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("X-API-Key", apiKey)
	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound || string(body) != "404 page not found" {
		t.Fatalf("GET %s: HTTP %d %s, want the plain 404 of a path with no route", target, res.StatusCode, body)
	}
}
