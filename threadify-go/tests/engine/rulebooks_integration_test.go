package engine

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/tests/internal/enginetest"
)

type testRulebook struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	LatestVersion int    `json:"latestVersion"`
	CompanyID     string `json:"companyId"`
	OwnerID       string `json:"ownerId"`
	IsPublic      bool   `json:"isPublic"`
	IsDeleted     bool   `json:"isDeleted"`
}

type testRulebookVersion struct {
	ID         string `json:"id"`
	Version    int    `json:"version"`
	RulebookID string `json:"rulebookId"`
	Content    string `json:"content"` // add this
	Source     string `json:"source"`
}

type testRulebookResponse struct {
	Rulebook        testRulebook        `json:"rulebook"`
	RulebookVersion testRulebookVersion `json:"rulebookVersion"`
}

const (
	initialSource = `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("integration_test_engine", [
  buildRule("Place an order", {
    description: "Order must include order_id and customer_id",
    on: "order_placed",
    check({ step, violate }) {
      if (!step.context.order_id) violate("order_id is required");
      if (!step.context.customer_id) violate("customer_id is required");
    },
  }),
  buildRule("Validate payment", {
    on: "payment_validation",
    check({ thread, step, violate }) {
      if (!thread.succeeded("order_placed")) violate("order_placed must succeed first");
      if (!step.context.amount) violate("amount is required");
    },
  }),
]);`
	updatedSource = `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("integration_test_engine", [
  buildRule("Place an order", {
    description: "Order must include order_id and customer_id",
    on: "order_placed",
    check({ step, violate }) {
      if (!step.context.order_id) violate("order_id is required");
      if (!step.context.customer_id) violate("customer_id is required");
    },
  }),
  buildRule("Validate payment", {
    on: "payment_validation",
    check({ thread, step, violate }) {
      if (!thread.succeeded("order_placed")) violate("order_placed must succeed first");
      if (!step.context.amount) violate("amount is required");
    },
  }),
  buildRule("Ship order", {
    on: "shipped",
    check({ thread, step, violate }) {
      if (!thread.succeeded("payment_validated")) violate("payment_validated must succeed first");
      if (!step.context.tracking_number) violate("tracking_number is required");
    },
  }),
]);`
	invalidSource = `not valid javascript {{{`
)

func TestRulebooks_Engine_Lifecycle(t *testing.T) {
	user := setupTestUser(t)
	t.Logf("test user: ID=%s CompanyID=%s", user.ID, user.CompanyID)

	var rulebookID string

	t.Run("create", func(t *testing.T) {
		resp := httpc.DoWithAuth(t, http.MethodPost, "/v1/rulebooks",
			[]byte(initialSource), "text/plain", user.Token)
		require.Equal(t, http.StatusOK, resp.StatusCode,
			"create body: %s", resp.Body)

		result := requireRulebookFromBody(t, resp)
		rulebookID = result.Rulebook.ID

		assert.Equal(t, "integration_test_engine", result.Rulebook.Name)
		assert.Equal(t, 1, result.Rulebook.LatestVersion)
		assert.Equal(t, 1, result.RulebookVersion.Version)
		assert.Equal(t, rulebookID, result.RulebookVersion.RulebookID)
		assert.Contains(t, result.RulebookVersion.Source, "Place an order")
	})

	t.Run("read", func(t *testing.T) {
		resp := httpc.DoWithAuth(t, http.MethodGet, "/v1/rulebooks/"+rulebookID,
			nil, "", user.Token)
		require.Equal(t, http.StatusOK, resp.StatusCode)

		result := requireRulebookFromBody(t, resp)
		assert.Equal(t, rulebookID, result.Rulebook.ID)
		assert.Equal(t, "integration_test_engine", result.Rulebook.Name)
		assert.Equal(t, 1, result.Rulebook.LatestVersion)
		assert.Contains(t, result.RulebookVersion.Source, "Validate payment")
	})

	t.Run("update", func(t *testing.T) {
		resp := httpc.DoWithAuth(t, http.MethodPut, "/v1/rulebooks/"+rulebookID,
			[]byte(updatedSource), "text/plain", user.Token)
		require.Equal(t, http.StatusOK, resp.StatusCode,
			"update body: %s", resp.Body)

		resp = httpc.DoWithAuth(t, http.MethodGet, "/v1/rulebooks/"+rulebookID,
			nil, "", user.Token)
		require.Equal(t, http.StatusOK, resp.StatusCode)

		result := requireRulebookFromBody(t, resp)
		assert.Equal(t, 2, result.Rulebook.LatestVersion)
		assert.Contains(t, result.RulebookVersion.Source, "Ship order")
	})

	t.Run("delete", func(t *testing.T) {
		resp := httpc.DoWithAuth(t, http.MethodDelete, "/v1/rulebooks/"+rulebookID,
			nil, "", user.Token)

		resp = httpc.DoWithAuth(t, http.MethodGet, "/v1/rulebooks/"+rulebookID,
			nil, "", user.Token)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode,
			"deleted rulebook must return 404")

		listResp := httpc.DoWithAuth(t, http.MethodGet, "/v1/rulebooks",
			nil, "", user.Token)
		require.Equal(t, http.StatusOK, listResp.StatusCode)
		list := requireRulebookList(t, listResp)
		assert.Nil(t, findRulebookInList(list, rulebookID),
			"deleted rulebook must not appear in list")
	})

	t.Run("create_invalid_source", func(t *testing.T) {
		resp := httpc.DoWithAuth(t, http.MethodPost, "/v1/rulebooks",
			[]byte(invalidSource), "text/plain", user.Token)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode,
			"body: %s", resp.Body)

		body := enginetest.DecodeJSONBody(t, resp)
		msg, _ := body["message"].(string)
		assert.NotEmpty(t, msg, "error response must include a message")
	})

	t.Run("read_not_found", func(t *testing.T) {
		resp := httpc.DoWithAuth(t, http.MethodGet,
			"/v1/rulebooks/nonexistent_"+uuid.NewString()[:8],
			nil, "", user.Token)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	})

	t.Run("update_not_found", func(t *testing.T) {
		resp := httpc.DoWithAuth(t, http.MethodPut,
			"/v1/rulebooks/nonexistent_"+uuid.NewString()[:8],
			[]byte(initialSource), "text/plain", user.Token)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	})

	t.Run("delete_not_found", func(t *testing.T) {
		resp := httpc.DoWithAuth(t, http.MethodDelete,
			"/v1/rulebooks/nonexistent_"+uuid.NewString()[:8],
			nil, "", user.Token)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	})

	t.Run("create_duplicate_name", func(t *testing.T) {
		resp := httpc.DoWithAuth(t, http.MethodPost, "/v1/rulebooks",
			[]byte(initialSource), "text/plain", user.Token)
		require.Equal(t, http.StatusOK, resp.StatusCode,
			"first create body: %s", resp.Body)
		first := requireRulebookFromBody(t, resp)

		capturedToken := user.Token
		t.Cleanup(func() {
			req, err := http.NewRequestWithContext(testCtx,
				http.MethodDelete,
				engineApp.BaseURL+"/v1/rulebooks/"+first.Rulebook.ID, nil)
			if err != nil {
				return
			}
			req.Header.Set("Authorization", "Bearer "+capturedToken)
			res, err := engineApp.Client.Do(req)
			if err != nil {
				return
			}
			defer res.Body.Close()
		})

		resp = httpc.DoWithAuth(t, http.MethodPost, "/v1/rulebooks",
			[]byte(initialSource), "text/plain", user.Token)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode,
			"duplicate rulebook name must be rejected; body: %s", resp.Body)

		body := enginetest.DecodeJSONBody(t, resp)
		msg, _ := body["message"].(string)
		assert.Contains(t, msg, "already exists",
			"error message should explain the conflict")
	})

	t.Run("unauthenticated_requests_rejected", func(t *testing.T) {
		for _, tc := range []struct {
			method string
			path   string
			body   []byte
		}{
			{http.MethodGet, "/v1/rulebooks", nil},
			{http.MethodPost, "/v1/rulebooks", []byte(initialSource)},
			{http.MethodGet, "/v1/rulebooks/" + rulebookID, nil},
			{http.MethodPut, "/v1/rulebooks/" + rulebookID, []byte(updatedSource)},
			{http.MethodDelete, "/v1/rulebooks/" + rulebookID, nil},
		} {
			resp := httpc.DoWithAuth(t, tc.method, tc.path, tc.body, "text/plain", "")
			assert.Equal(t, http.StatusUnauthorized, resp.StatusCode,
				"%s %s should require auth", tc.method, tc.path)
		}
	})
}

func requireRulebookFromBody(t *testing.T, resp *enginetest.TestResponse) testRulebookResponse {
	t.Helper()
	var result testRulebookResponse
	require.NoError(t, json.Unmarshal(resp.Body, &result),
		"failed to decode rulebook response; body: %s", resp.Body)
	require.NotEmpty(t, result.Rulebook.ID,
		"rulebook.id must not be empty; body: %s", resp.Body)
	return result
}

func requireRulebookList(t *testing.T, resp *enginetest.TestResponse) []testRulebook {
	t.Helper()
	body := enginetest.DecodeJSONBody(t, resp)

	if raw, ok := body["rulebooks"]; ok {
		if raw == nil {
			return []testRulebook{}
		}
		if l, ok := raw.([]interface{}); ok {
			return decodeRulebookList(t, l)
		}
	}
	if raw, ok := body["data"]; ok && raw != nil {
		if l, ok := raw.([]interface{}); ok {
			return decodeRulebookList(t, l)
		}
	}

	var rawList []interface{}
	err := json.Unmarshal(resp.Body, &rawList)
	require.NoError(t, err,
		"list response must have a 'rulebooks'/'data' key or be a bare array; body: %s", resp.Body)
	return decodeRulebookList(t, rawList)
}

func decodeRulebookList(t *testing.T, rawList []interface{}) []testRulebook {
	t.Helper()
	rulebooks := make([]testRulebook, 0, len(rawList))
	for _, item := range rawList {
		b, err := json.Marshal(item)
		require.NoError(t, err)
		var c testRulebook
		require.NoError(t, json.Unmarshal(b, &c))
		rulebooks = append(rulebooks, c)
	}
	return rulebooks
}

func findRulebookInList(list []testRulebook, id string) *testRulebook {
	for i := range list {
		if list[i].ID == id {
			return &list[i]
		}
	}
	return nil
}

func extractIDs(list []testRulebook) []string {
	ids := make([]string, len(list))
	for i, c := range list {
		ids[i] = c.ID
	}
	return ids
}

func getMapKeys(m map[string]interface{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

type rulebookContent struct {
	RulebookName  string               `json:"RulebookName"`
	Version       int                  `json:"Version"`
	Description   string               `json:"Description"`
	Parties       []string             `json:"Parties"`
	EntryPoints   []string             `json:"EntryPoints"`
	TerminalSteps []string             `json:"TerminalSteps"`
	Steps         []rulebookStep       `json:"Steps"`
	Transitions   []rulebookTransition `json:"Transitions"`
}

type rulebookStep struct {
	ID              string              `json:"ID"`
	Owner           string              `json:"Owner"`
	Type            string              `json:"Type"`
	Timeout         string              `json:"Timeout"`
	BusinessContext *rulebookBizContext `json:"BusinessContext"`
}

type rulebookBizContext struct {
	Required []string `json:"Required"`
	Optional []string `json:"Optional"`
}

type rulebookTransition struct {
	From       string   `json:"From"`
	To         []string `json:"To"`
	Timeout    string   `json:"Timeout"`
	MaxRetries int      `json:"MaxRetries"`
}

func requireParsedContent(t *testing.T, raw string) rulebookContent {
	t.Helper()
	var c rulebookContent
	require.NoError(t, json.Unmarshal([]byte(raw), &c),
		"rulebookVersion.content must be valid JSON; raw: %s", raw)
	return c
}

func findStep(steps []rulebookStep, id string) *rulebookStep {
	for i := range steps {
		if steps[i].ID == id {
			return &steps[i]
		}
	}
	return nil
}

func findTransition(transitions []rulebookTransition, from string) *rulebookTransition {
	for i := range transitions {
		if transitions[i].From == from {
			return &transitions[i]
		}
	}
	return nil
}
