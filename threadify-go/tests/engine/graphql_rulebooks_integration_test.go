package engine

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/tests/internal/dbhelpers"
	"github.com/threadify/engine/tests/internal/enginetest"
)

type graphQLRequest struct {
	Query     string                 `json:"query"`
	Variables map[string]interface{} `json:"variables,omitempty"`
}

type graphQLResponse struct {
	Data   map[string]interface{}   `json:"data"`
	Errors []map[string]interface{} `json:"errors"`
}

func doGraphQL(t *testing.T, token, apiKey string, reqBody graphQLRequest) (*enginetest.TestResponse, graphQLResponse) {
	t.Helper()

	bodyBytes, err := json.Marshal(reqBody)
	require.NoError(t, err)

	req, err := http.NewRequest(http.MethodPost, httpc.BaseURL+"/graphql", bytes.NewReader(bodyBytes))
	require.NoError(t, err)

	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if apiKey != "" {
		req.Header.Set("X-API-Key", apiKey)
	}

	resp, err := httpc.Client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	tr := &enginetest.TestResponse{StatusCode: resp.StatusCode, Body: respBody}

	var gqlResp graphQLResponse
	_ = json.Unmarshal(respBody, &gqlResp)

	return tr, gqlResp
}

const rulebookVersionQuery = `query($name: String!, $version: Int) {
  rulebook(name: $name, version: $version) { version { version rules { name on } } }
}`

func rulebookDeployerKey(t *testing.T, companyID string) string {
	t.Helper()
	db := dbhelpers.New(env.Postgres.Pool)
	id := uuid.NewString()
	db.CreateTestServiceAccount(t, id, "Rulebook deployer "+id, companyID)
	db.AssignRole(t, id, "service_account", "ci_deployer")
	return db.CreateTestAPIKey(t, id, companyID, "tf_")
}

func TestGraphQL_Rulebook_RequiresAuth(t *testing.T) {
	resp := httpc.DoJSON(t, http.MethodPost, "/graphql", graphQLRequest{
		Query: rulebookVersionQuery, Variables: map[string]any{"name": "orders"},
	})
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

func TestGraphQL_Rulebook_Versions(t *testing.T) {
	user := setupTestUser(t)
	key := rulebookDeployerKey(t, user.CompanyID)
	name := "gql_rulebook_" + uuid.NewString()[:8]
	upload := func(method, path, source string) testRulebookResponse {
		t.Helper()
		body := strings.Replace(source, "integration_test_engine", name, 1)
		req, err := http.NewRequestWithContext(t.Context(), method, httpc.BaseURL+path, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "text/plain")
		req.Header.Set("X-API-Key", key)
		resp, err := httpc.Client.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s", data)
		return requireRulebookFromBody(t, &enginetest.TestResponse{Body: data})
	}
	first := upload(http.MethodPost, "/v1/rulebooks", initialSource)
	upload(http.MethodPut, "/v1/rulebooks/"+first.Rulebook.ID, updatedSource)

	for _, tc := range []struct {
		label    string
		vars     map[string]any
		version  int
		rules    int
		lastStep string
	}{
		{"latest", map[string]any{"name": name}, 2, 3, "shipped"},
		{"pinned", map[string]any{"name": name, "version": 1}, 1, 2, "payment_validation"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			resp, result := doGraphQL(t, "", key, graphQLRequest{Query: rulebookVersionQuery, Variables: tc.vars})
			require.Equal(t, http.StatusOK, resp.StatusCode, "%s", resp.Body)
			require.Empty(t, result.Errors)
			book, ok := result.Data["rulebook"].(map[string]any)
			require.True(t, ok)
			version, ok := book["version"].(map[string]any)
			require.True(t, ok)
			require.EqualValues(t, tc.version, version["version"])
			rules, ok := version["rules"].([]any)
			require.True(t, ok)
			require.Len(t, rules, tc.rules)
			last, ok := rules[tc.rules-1].(map[string]any)
			require.True(t, ok)
			require.Equal(t, []any{tc.lastStep}, last["on"])
		})
	}

	// The standard service account can record steps but cannot read rulebooks.
	_, denied := doGraphQL(t, "", user.ApiKey, graphQLRequest{Query: rulebookVersionQuery, Variables: map[string]any{"name": name}})
	require.NotEmpty(t, denied.Errors)
	require.Contains(t, denied.Errors[0]["message"], "permission")
	require.Empty(t, denied.Data)
}

func TestGraphQL_Rulebook_NotFound(t *testing.T) {
	user := setupTestUser(t)
	key := rulebookDeployerKey(t, user.CompanyID)
	_, result := doGraphQL(t, "", key, graphQLRequest{
		Query:     rulebookVersionQuery,
		Variables: map[string]any{"name": "gql_rulebook_missing_" + uuid.NewString()[:8]},
	})
	require.NotEmpty(t, result.Errors)
	require.Contains(t, result.Errors[0]["message"], "not found")
}
