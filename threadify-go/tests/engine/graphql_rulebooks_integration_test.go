package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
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

func createRulebookVersion(t *testing.T, token, rulebookName string, version int, terminalSteps []string) (rulebookID string) {
	t.Helper()

	source := fmt.Sprintf(`Feature: %s
Version: %d
Description: graphql test rulebook

Rule: First step
  When step "stepA" is submitted
  Then owner must be "actor1"
  And this step is an entry point
  And next step must be one of "stepB"

Rule: Second step
  When step "stepB" is submitted
  Then owner must be "actor1"
`, rulebookName, version)
	if version >= 2 {
		source += `  And next step must be one of "stepC"

Rule: Third step
  When step "stepC" is submitted
  Then owner must be "actor1"
`
	}
	for _, terminal := range terminalSteps {
		marker := fmt.Sprintf("  When step %q is submitted\n  Then owner must be \"actor1\"\n", terminal)
		source = strings.Replace(source, marker, marker+"  And this step is terminal\n", 1)
	}

	if version == 1 {
		resp := httpc.DoWithAuth(t, http.MethodPost, "/v1/rulebooks", []byte(source), "text/plain", token)
		require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", resp.Body)
		result := requireRulebookFromBody(t, resp)
		return result.Rulebook.ID
	}

	listResp := httpc.DoWithAuth(t, http.MethodGet, "/v1/rulebooks", nil, "", token)
	require.Equal(t, http.StatusOK, listResp.StatusCode, "body: %s", listResp.Body)
	list := requireRulebookList(t, listResp)
	var id string
	for _, c := range list {
		if c.Name == rulebookName {
			id = c.ID
			break
		}
	}
	require.NotEmpty(t, id)

	updateResp := httpc.DoWithAuth(t, http.MethodPut, "/v1/rulebooks/"+id, []byte(source), "text/plain", token)
	require.Equal(t, http.StatusOK, updateResp.StatusCode, "body: %s", updateResp.Body)
	return id
}

func TestGraphQL_RulebookGraph_RequiresAuth(t *testing.T) {
	rulebookName := "gql_rulebook_" + uuid.NewString()[:8]

	resp := httpc.DoJSON(t, http.MethodPost, "/graphql", map[string]interface{}{
		"query":     "query($name: String!) { rulebookGraph(name: $name) { parties } }",
		"variables": map[string]interface{}{"name": rulebookName},
	})

	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

func TestGraphQL_RulebookGraph_LatestVersion_Default(t *testing.T) {
	user := setupTestUser(t)
	rulebookName := "gql_rulebook_" + uuid.NewString()[:8]

	_ = createRulebookVersion(t, user.Token, rulebookName, 1, []string{"stepB"})
	_ = createRulebookVersion(t, user.Token, rulebookName, 2, []string{"stepC"})

	_, gqlResp := doGraphQL(t, user.Token, "", graphQLRequest{
		Query: "query($name: String!) { rulebookGraph(name: $name) { graph { terminalSteps entryPoints nodes { id } } } }",
		Variables: map[string]interface{}{
			"name": rulebookName,
		},
	})

	require.Empty(t, gqlResp.Errors, "errors: %v", gqlResp.Errors)
	require.NotNil(t, gqlResp.Data)

	cg, ok := gqlResp.Data["rulebookGraph"].(map[string]interface{})
	require.True(t, ok)
	graph, ok := cg["graph"].(map[string]interface{})
	require.True(t, ok)
	terminalSteps, ok := graph["terminalSteps"].([]interface{})
	require.True(t, ok)
	require.GreaterOrEqual(t, len(terminalSteps), 1)
	require.Equal(t, "stepC", terminalSteps[0].(string))
}

func TestGraphQL_RulebookGraph_SpecificVersion(t *testing.T) {
	user := setupTestUser(t)
	rulebookName := "gql_rulebook_" + uuid.NewString()[:8]

	_ = createRulebookVersion(t, user.Token, rulebookName, 1, []string{"stepB"})
	_ = createRulebookVersion(t, user.Token, rulebookName, 2, []string{"stepC"})

	_, gqlResp := doGraphQL(t, user.Token, "", graphQLRequest{
		Query: "query($name: String!, $version: Int) { rulebookGraph(name: $name, version: $version) { graph { terminalSteps } } }",
		Variables: map[string]interface{}{
			"name":    rulebookName,
			"version": 1,
		},
	})

	require.Empty(t, gqlResp.Errors, "errors: %v", gqlResp.Errors)
	cg, ok := gqlResp.Data["rulebookGraph"].(map[string]interface{})
	require.True(t, ok)
	graph, ok := cg["graph"].(map[string]interface{})
	require.True(t, ok)
	terminalSteps, ok := graph["terminalSteps"].([]interface{})
	require.True(t, ok)
	require.GreaterOrEqual(t, len(terminalSteps), 1)
	require.Equal(t, "stepB", terminalSteps[0].(string))
}

func TestGraphQL_RulebookGraph_NotFound(t *testing.T) {
	user := setupTestUser(t)
	rulebookName := "gql_rulebook_missing_" + uuid.NewString()[:8]

	_, gqlResp := doGraphQL(t, user.Token, "", graphQLRequest{
		Query: "query($name: String!) { rulebookGraph(name: $name) { parties } }",
		Variables: map[string]interface{}{
			"name": rulebookName,
		},
	})

	require.NotEmpty(t, gqlResp.Errors)
}

func TestGraphQL_RulebookGraph_CrossCompanyDenied(t *testing.T) {
	userA := setupTestUser(t)
	userB := setupTestUser(t)

	rulebookName := "gql_rulebook_" + uuid.NewString()[:8]
	_ = createRulebookVersion(t, userA.Token, rulebookName, 1, []string{"stepB"})

	_, gqlResp := doGraphQL(t, userB.Token, "", graphQLRequest{
		Query: "query($name: String!) { rulebookGraph(name: $name) { parties } }",
		Variables: map[string]interface{}{
			"name": rulebookName,
		},
	})

	require.NotEmpty(t, gqlResp.Errors)
}
