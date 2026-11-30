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

type testContract struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	LatestVersion int    `json:"latestVersion"`
	CompanyID     string `json:"companyId"`
	OwnerID       string `json:"ownerId"`
	IsPublic      bool   `json:"isPublic"`
	IsDeleted     bool   `json:"isDeleted"`
}

type testContractVersion struct {
	ID         string `json:"id"`
	Version    int    `json:"version"`
	ContractID string `json:"contractId"`
	Content    string `json:"content"` // add this
	Source     string `json:"source"`
}

type testContractResponse struct {
	Contract        testContract        `json:"contract"`
	ContractVersion testContractVersion `json:"contractVersion"`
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

func TestContracts_Engine_Lifecycle(t *testing.T) {
	user := setupTestUser(t)
	t.Logf("test user: ID=%s CompanyID=%s", user.ID, user.CompanyID)

	var contractID string

	t.Run("create", func(t *testing.T) {
		resp := httpc.DoWithAuth(t, http.MethodPost, "/v1/contracts",
			[]byte(initialSource), "text/plain", user.Token)
		require.Equal(t, http.StatusOK, resp.StatusCode,
			"create body: %s", resp.Body)

		result := requireContractFromBody(t, resp)
		contractID = result.Contract.ID

		assert.Equal(t, "integration_test_engine", result.Contract.Name)
		assert.Equal(t, 1, result.Contract.LatestVersion)
		assert.Equal(t, 1, result.ContractVersion.Version)
		assert.Equal(t, contractID, result.ContractVersion.ContractID)
		assert.Contains(t, result.ContractVersion.Source, "Place an order")
	})

	t.Run("read", func(t *testing.T) {
		resp := httpc.DoWithAuth(t, http.MethodGet, "/v1/contracts/"+contractID,
			nil, "", user.Token)
		require.Equal(t, http.StatusOK, resp.StatusCode)

		result := requireContractFromBody(t, resp)
		assert.Equal(t, contractID, result.Contract.ID)
		assert.Equal(t, "integration_test_engine", result.Contract.Name)
		assert.Equal(t, 1, result.Contract.LatestVersion)
		assert.Contains(t, result.ContractVersion.Source, "Validate payment")
	})

	t.Run("update", func(t *testing.T) {
		resp := httpc.DoWithAuth(t, http.MethodPut, "/v1/contracts/"+contractID,
			[]byte(updatedSource), "text/plain", user.Token)
		require.Equal(t, http.StatusOK, resp.StatusCode,
			"update body: %s", resp.Body)

		resp = httpc.DoWithAuth(t, http.MethodGet, "/v1/contracts/"+contractID,
			nil, "", user.Token)
		require.Equal(t, http.StatusOK, resp.StatusCode)

		result := requireContractFromBody(t, resp)
		assert.Equal(t, 2, result.Contract.LatestVersion)
		assert.Contains(t, result.ContractVersion.Source, "Ship order")
	})

	t.Run("delete", func(t *testing.T) {
		resp := httpc.DoWithAuth(t, http.MethodDelete, "/v1/contracts/"+contractID,
			nil, "", user.Token)

		resp = httpc.DoWithAuth(t, http.MethodGet, "/v1/contracts/"+contractID,
			nil, "", user.Token)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode,
			"deleted contract must return 404")

		listResp := httpc.DoWithAuth(t, http.MethodGet, "/v1/contracts",
			nil, "", user.Token)
		require.Equal(t, http.StatusOK, listResp.StatusCode)
		list := requireContractList(t, listResp)
		assert.Nil(t, findContractInList(list, contractID),
			"deleted contract must not appear in list")
	})

	t.Run("create_invalid_source", func(t *testing.T) {
		resp := httpc.DoWithAuth(t, http.MethodPost, "/v1/contracts",
			[]byte(invalidSource), "text/plain", user.Token)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode,
			"body: %s", resp.Body)

		body := enginetest.DecodeJSONBody(t, resp)
		msg, _ := body["message"].(string)
		assert.NotEmpty(t, msg, "error response must include a message")
	})

	t.Run("read_not_found", func(t *testing.T) {
		resp := httpc.DoWithAuth(t, http.MethodGet,
			"/v1/contracts/nonexistent_"+uuid.NewString()[:8],
			nil, "", user.Token)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	})

	t.Run("update_not_found", func(t *testing.T) {
		resp := httpc.DoWithAuth(t, http.MethodPut,
			"/v1/contracts/nonexistent_"+uuid.NewString()[:8],
			[]byte(initialSource), "text/plain", user.Token)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	})

	t.Run("delete_not_found", func(t *testing.T) {
		resp := httpc.DoWithAuth(t, http.MethodDelete,
			"/v1/contracts/nonexistent_"+uuid.NewString()[:8],
			nil, "", user.Token)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	})

	t.Run("create_duplicate_name", func(t *testing.T) {
		resp := httpc.DoWithAuth(t, http.MethodPost, "/v1/contracts",
			[]byte(initialSource), "text/plain", user.Token)
		require.Equal(t, http.StatusOK, resp.StatusCode,
			"first create body: %s", resp.Body)
		first := requireContractFromBody(t, resp)

		capturedToken := user.Token
		t.Cleanup(func() {
			req, err := http.NewRequestWithContext(testCtx,
				http.MethodDelete,
				engineApp.BaseURL+"/v1/contracts/"+first.Contract.ID, nil)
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

		resp = httpc.DoWithAuth(t, http.MethodPost, "/v1/contracts",
			[]byte(initialSource), "text/plain", user.Token)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode,
			"duplicate contract name must be rejected; body: %s", resp.Body)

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
			{http.MethodGet, "/v1/contracts", nil},
			{http.MethodPost, "/v1/contracts", []byte(initialSource)},
			{http.MethodGet, "/v1/contracts/" + contractID, nil},
			{http.MethodPut, "/v1/contracts/" + contractID, []byte(updatedSource)},
			{http.MethodDelete, "/v1/contracts/" + contractID, nil},
		} {
			resp := httpc.DoWithAuth(t, tc.method, tc.path, tc.body, "text/plain", "")
			assert.Equal(t, http.StatusUnauthorized, resp.StatusCode,
				"%s %s should require auth", tc.method, tc.path)
		}
	})
}

func requireContractFromBody(t *testing.T, resp *enginetest.TestResponse) testContractResponse {
	t.Helper()
	var result testContractResponse
	require.NoError(t, json.Unmarshal(resp.Body, &result),
		"failed to decode contract response; body: %s", resp.Body)
	require.NotEmpty(t, result.Contract.ID,
		"contract.id must not be empty; body: %s", resp.Body)
	return result
}

func requireContractList(t *testing.T, resp *enginetest.TestResponse) []testContract {
	t.Helper()
	body := enginetest.DecodeJSONBody(t, resp)

	if raw, ok := body["contracts"]; ok {
		if raw == nil {
			return []testContract{}
		}
		if l, ok := raw.([]interface{}); ok {
			return decodeContractList(t, l)
		}
	}
	if raw, ok := body["data"]; ok && raw != nil {
		if l, ok := raw.([]interface{}); ok {
			return decodeContractList(t, l)
		}
	}

	var rawList []interface{}
	err := json.Unmarshal(resp.Body, &rawList)
	require.NoError(t, err,
		"list response must have a 'contracts'/'data' key or be a bare array; body: %s", resp.Body)
	return decodeContractList(t, rawList)
}

func decodeContractList(t *testing.T, rawList []interface{}) []testContract {
	t.Helper()
	contracts := make([]testContract, 0, len(rawList))
	for _, item := range rawList {
		b, err := json.Marshal(item)
		require.NoError(t, err)
		var c testContract
		require.NoError(t, json.Unmarshal(b, &c))
		contracts = append(contracts, c)
	}
	return contracts
}

func findContractInList(list []testContract, id string) *testContract {
	for i := range list {
		if list[i].ID == id {
			return &list[i]
		}
	}
	return nil
}

func extractIDs(list []testContract) []string {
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

type contractContent struct {
	ContractName  string               `json:"ContractName"`
	Version       int                  `json:"Version"`
	Description   string               `json:"Description"`
	Parties       []string             `json:"Parties"`
	EntryPoints   []string             `json:"EntryPoints"`
	TerminalSteps []string             `json:"TerminalSteps"`
	Steps         []contractStep       `json:"Steps"`
	Transitions   []contractTransition `json:"Transitions"`
}

type contractStep struct {
	ID              string              `json:"ID"`
	Owner           string              `json:"Owner"`
	Type            string              `json:"Type"`
	Timeout         string              `json:"Timeout"`
	BusinessContext *contractBizContext `json:"BusinessContext"`
}

type contractBizContext struct {
	Required []string `json:"Required"`
	Optional []string `json:"Optional"`
}

type contractTransition struct {
	From       string   `json:"From"`
	To         []string `json:"To"`
	Timeout    string   `json:"Timeout"`
	MaxRetries int      `json:"MaxRetries"`
}

func requireParsedContent(t *testing.T, raw string) contractContent {
	t.Helper()
	var c contractContent
	require.NoError(t, json.Unmarshal([]byte(raw), &c),
		"contractVersion.content must be valid JSON; raw: %s", raw)
	return c
}

func findStep(steps []contractStep, id string) *contractStep {
	for i := range steps {
		if steps[i].ID == id {
			return &steps[i]
		}
	}
	return nil
}

func findTransition(transitions []contractTransition, from string) *contractTransition {
	for i := range transitions {
		if transitions[i].From == from {
			return &transitions[i]
		}
	}
	return nil
}
