package e2e

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Exercise management through cookie-protected Engine routes, with no Web API.
func testEngineManagement(t *testing.T, base string, client *http.Client) {
	t.Helper()
	request := func(method, path string, payload any, key string, want int) map[string]any {
		t.Helper()
		body, err := json.Marshal(payload)
		require.NoError(t, err)
		req, err := http.NewRequest(method, base+path, bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", base)
		active := client
		if key != "" {
			req.Header.Set("X-API-Key", key)
			active = &http.Client{Timeout: 10 * time.Second}
		} else {
			for _, cookie := range client.Jar.Cookies(req.URL) {
				if strings.Contains(cookie.Name, "csrf") {
					req.Header.Set("X-Threadify-CSRF", cookie.Value)
				}
			}
		}
		resp, err := active.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, want, resp.StatusCode, "%s %s: %s", method, path, data)
		var out map[string]any
		require.NoError(t, json.Unmarshal(data, &out), string(data))
		return out
	}
	// Reads are GraphQL, as in the dashboard and the CLI; writes stay REST.
	// want is the status a refused read reports, at the HTTP or the query level.
	read := func(query, field string, variables map[string]any, key string, want int) map[string]any {
		t.Helper()
		payload := map[string]any{"query": query, "variables": variables}
		if want == http.StatusUnauthorized {
			request("POST", "/graphql", payload, key, want)
			return nil
		}
		out := request("POST", "/graphql", payload, key, 200)
		errs, _ := out["errors"].([]any)
		if want != 200 {
			require.NotEmpty(t, errs, "%s: expected HTTP %d", field, want)
			require.EqualValues(t, want, errs[0].(map[string]any)["extensions"].(map[string]any)["status"], "%s: %v", field, errs)
			return nil
		}
		require.Empty(t, errs, "%s: %v", field, errs)
		doc, ok := out["data"].(map[string]any)[field].(map[string]any)
		require.True(t, ok, "%s: %v", field, out)
		return doc
	}
	profileTypes := func(key string, want int) {
		read(`{ entityProfileTypeDefinitions }`, "entityProfileTypeDefinitions", nil, key, want)
	}
	view := func(id, key string, want int) map[string]any {
		return read(`query($id: ID!) { entityProfileView(typeId: $id) }`, "entityProfileView", map[string]any{"id": id}, key, want)
	}
	for field, query := range map[string]string{
		"userProfile":                  `{ userProfile }`,
		"roles":                        `{ roles(level: "api_level") }`,
		"apiKeys":                      `{ apiKeys }`,
		"serviceAccounts":              `{ serviceAccounts }`,
		"entityProfileTypeDefinitions": `{ entityProfileTypeDefinitions }`,
		"metricsTemplates":             `{ metricsTemplates }`,
		"billingPlan":                  `{ billingPlan }`,
		"codeSamples":                  `{ codeSamples }`,
	} {
		read(query, field, nil, "", 200)
	}
	request("POST", "/v1/user/profile", map[string]any{"full_name": "Engine Tester", "job_role": "Engineer"}, "", 200)
	request("POST", "/v1/user/profile", map[string]any{"full_name": "Engine Tester", "job_role": "Engineer", "industry": "Technology", "company_size": "small", "use_case": "Support"}, "", 200)
	request("POST", "/v1/user/profile", map[string]any{"full_name": "Engine Tester", "job_role": "Engineer", "industry": "Technology", "company_size": "medium", "use_case": "Operations"}, "", 200)
	name := "management_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	path := "/v1/entity-profile-types/" + name
	syncInitial := map[string]any{
		"compiled": `const { profile } = require("@threadify/profiles"); module.exports = profile(` + `"` + name + `", { name: "` + name + `", description: "Engine UI test", refs: ["` + name + `_id"] });`,
		"publish":  true,
	}
	created := request("POST", "/v1/profiles/sync", syncInitial, "", 201)
	require.Equal(t, true, created["created"])
	viewID := created["profile"].(map[string]any)["id"].(string)
	emptyView := view(viewID, "", 200)
	require.Nil(t, emptyView["data"].(map[string]any)["definition"])
	require.Equal(t, true, emptyView["can_manage"])

	syncWithView := map[string]any{
		"compiled": `const { profile, view } = require("@threadify/profiles"); module.exports = profile("` + name + `", { name: "` + name + `", description: "updated through Engine", refs: ["` + name + `_id"], overview: view({ title: "Customer health", description: "Live delivery health", range: "30d", columns: 2, blocks: [{ id: "health", source: "deliveryHealth", title: "Health" }] }) });`,
		"publish":  true,
	}
	updated := request("POST", "/v1/profiles/sync", syncWithView, "", 200)
	require.Equal(t, false, updated["unchanged"])
	persistedView := view(viewID, "", 200)
	require.NotNil(t, persistedView["data"].(map[string]any)["definition"])

	// A cookie-authenticated write must also carry the session CSRF value.
	csrfBody, err := json.Marshal(syncWithView)
	require.NoError(t, err)
	csrfRequest, err := http.NewRequest("POST", base+"/v1/profiles/sync", bytes.NewReader(csrfBody))
	require.NoError(t, err)
	csrfRequest.Header.Set("Content-Type", "application/json")
	csrfRequest.Header.Set("Origin", base)
	csrfResponse, err := client.Do(csrfRequest)
	require.NoError(t, err)
	require.Equal(t, 403, csrfResponse.StatusCode)
	csrfResponse.Body.Close()

	repeat := request("POST", "/v1/profiles/sync", syncWithView, "", 200)
	require.Equal(t, true, repeat["unchanged"])

	account := request("POST", "/v1/service-accounts", map[string]any{"name": name, "description": "Test account", "role": "reader"}, "", 201)
	id := account["service_account"].(map[string]any)["id"].(string)
	credential := request("POST", "/v1/api-keys", map[string]any{"name": name, "service_account_id": id}, "", 201)
	key := credential["key"].(string)
	keyID := credential["api_key"].(map[string]any)["id"].(string)
	profileTypes(key, 200)
	request("POST", "/v1/profiles/sync", syncWithView, key, 403)
	readerView := view(viewID, key, 200)
	require.Equal(t, false, readerView["can_manage"])
	require.Equal(t, persistedView["data"], readerView["data"])
	read(`{ serviceAccounts }`, "serviceAccounts", nil, key, 403)
	request("POST", "/v1/api-keys", map[string]any{"name": "forbidden"}, key, 403)
	request("PUT", "/v1/service-accounts/"+id, map[string]any{"name": name, "description": "Disabled", "is_active": false}, "", 200)
	profileTypes(key, 401)
	request("PUT", "/v1/service-accounts/"+id, map[string]any{"name": name, "description": "Re-enabled", "is_active": true}, "", 200)
	profileTypes(key, 200)
	request("DELETE", "/v1/api-keys/"+keyID, nil, "", 200)
	profileTypes(key, 401)
	request("DELETE", "/v1/service-accounts/"+id, nil, "", 200)
	request("DELETE", path, nil, "", 200)
	view(viewID, "", 404)
}
