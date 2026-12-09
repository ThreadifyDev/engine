package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"threadify-go/shared/teams"
)

// Opt-in black-box checks against an already running standalone binary. Only
// identity and profile-type configuration are seeded; all contracts,
// threads, events, and entity profiles must be created through engine requests.
func TestStandaloneWorkflows(t *testing.T) {
	dir := standaloneDirectory(t)
	v := viper.New()
	v.SetConfigFile(filepath.Join(dir, "config.yaml"))
	require.NoError(t, v.ReadInConfig())
	require.Equal(t, "127.0.0.1", v.GetString("server.host"), "live checks require an explicitly local instance")
	base := fmt.Sprintf("http://127.0.0.1:%d", v.GetInt("server.port"))
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, v.GetString("postgres.url"))
	require.NoError(t, err)
	defer pool.Close()
	client := &http.Client{Timeout: 15 * time.Second}
	company, account, keyID := v.GetString("registry.company_id"), uuid.NewString(), uuid.NewString()
	if company == "" {
		company = uuid.NewString()
	}
	random := make([]byte, 32)
	_, err = rand.Read(random)
	require.NoError(t, err)
	key := "td_" + base64.RawURLEncoding.EncodeToString(random)
	hash := sha256.Sum256([]byte(key))
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, "INSERT INTO companies(id,name) VALUES($1,'Standalone E2E') ON CONFLICT(id) DO NOTHING", company)
	require.NoError(t, err)
	defaultTeamID, err := teams.EnsureDefault(ctx, tx, company)
	require.NoError(t, err)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO service_accounts(id,company_id,team_id,name) VALUES($1,$2,$3,'E2E fixture')", []any{account, company, defaultTeamID}},
		{"INSERT INTO api_keys(id,service_account_id,company_id,key_hash,key_prefix,name,expires_at) VALUES($1,$2,$3,$4,$5,'E2E temporary key',NOW()+interval '15 minutes')", []any{keyID, account, company, hex.EncodeToString(hash[:]), key[:10]}},
		{"INSERT INTO user_roles(principal_id,principal_type,role_name,assigned_by) VALUES($1,'service_account','admin',$1),($1,'service_account','standard_service',$1)", []any{account}},
	} {
		_, err = tx.Exec(ctx, q.sql, q.args...)
		require.NoError(t, err)
	}
	require.NoError(t, tx.Commit(ctx))
	defer func() {
		_, err := pool.Exec(ctx, "UPDATE api_keys SET is_active=false,revoked_at=NOW() WHERE id=$1", keyID)
		require.NoError(t, err)
	}()

	request := func(t *testing.T, method, path, contentType string, body []byte, auth bool) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, base+path, bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", contentType)
		if auth {
			req.Header.Set("X-API-Key", key)
		}
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, data
	}
	gql := func(t *testing.T, query string, variables map[string]any) map[string]any {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"query": query, "variables": variables})
		code, data := request(t, "POST", "/graphql", "application/json", body, true)
		require.Equal(t, 200, code, string(data))
		var result map[string]any
		require.NoError(t, json.Unmarshal(data, &result))
		require.Empty(t, result["errors"], string(data))
		return result["data"].(map[string]any)
	}
	poll := func(t *testing.T, sql string, want int, args ...any) {
		t.Helper()
		var count int
		require.Eventually(t, func() bool {
			err := pool.QueryRow(ctx, sql, args...).Scan(&count)
			require.NoError(t, err)
			return count == want
		}, 45*time.Second, 250*time.Millisecond, "SQL count expected %d, last %d", want, count)
	}
	connect := func(t *testing.T) *websocket.Conn {
		t.Helper()
		ws, _, err := websocket.DefaultDialer.Dial(strings.Replace(base, "http://", "ws://", 1)+"/threads", nil)
		require.NoError(t, err)
		t.Cleanup(func() { ws.Close() })
		require.NoError(t, ws.WriteJSON(map[string]any{"action": "connect", "apiKey": key, "serviceName": "e2e-client"}))
		ws.SetReadDeadline(time.Now().Add(10 * time.Second))
		var reply map[string]any
		require.NoError(t, ws.ReadJSON(&reply))
		require.Equal(t, "success", reply["status"], reply)
		return ws
	}
	send := func(t *testing.T, ws *websocket.Conn, payload map[string]any) map[string]any {
		t.Helper()
		require.NoError(t, ws.WriteJSON(payload))
		ws.SetReadDeadline(time.Now().Add(10 * time.Second))
		for {
			var reply map[string]any
			require.NoError(t, ws.ReadJSON(&reply))
			if reply["action"] == payload["action"] {
				return reply
			}
		}
	}
	evidence := map[string]any{"company_id": company, "base_url": base, "checks": map[string]bool{}}
	checks := evidence["checks"].(map[string]bool)

	t.Run("sdk_parity", func(t *testing.T) { testSDKParity(t, base, key, company, pool) })
	t.Run("management_cli", func(t *testing.T) { testManagementCLI(t, base, key, company, pool) })
	t.Run("health", func(t *testing.T) {
		code, data := request(t, "GET", "/health", "", nil, false)
		require.Equal(t, 200, code)
		var health map[string]string
		require.NoError(t, json.Unmarshal(data, &health))
		for _, k := range []string{"postgres", "nats", "persistence"} {
			require.Equal(t, "ok", health[k], k)
		}
		checks[t.Name()] = true
	})

	contractName := "e2e_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	contractSource := fmt.Sprintf(`const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook(%q, [
  buildRule("Complete after receive", {
    on: "completed",
    check({ thread, violate }) {
      if (!thread.succeeded("received")) violate("received must succeed first");
    },
  }),
]);
`, contractName)
	var contractID string
	contractCreated := t.Run("contract_creation", func(t *testing.T) {
		code, data := request(t, "POST", "/v1/contracts", "text/plain", []byte(contractSource), false)
		require.Equal(t, 401, code, string(data))
		code, data = request(t, "POST", "/v1/contracts", "text/plain", []byte(contractSource), true)
		require.Equal(t, 200, code, string(data))
		var result struct {
			Contract struct {
				ID string `json:"id"`
			} `json:"contract"`
		}
		require.NoError(t, json.Unmarshal(data, &result))
		contractID = result.Contract.ID
		require.NotEmpty(t, contractID)
		poll(t, "SELECT count(*) FROM contracts c JOIN contract_versions v ON v.contract_id=c.id WHERE c.id=$1 AND v.version=1", 1, contractID)
		read := gql(t, "query($id: ID!){ rulebook(id: $id) { rulebook { name } } }", map[string]any{"id": contractID})
		require.Equal(t, contractName, read["rulebook"].(map[string]any)["rulebook"].(map[string]any)["name"])
		evidence["contract_id"] = contractID
		testCompanyContractBrowserAccess(t, base, v.GetString("license_key"), contractID)
		code, data = request(t, "POST", "/v1/contracts", "text/plain", []byte(contractSource), true)
		require.Equal(t, 400, code, "duplicate contract: %s", data)
		code, data = request(t, "POST", "/v1/contracts", "text/plain", []byte("contract_name: [invalid"), true)
		require.Equal(t, 400, code, "invalid contract: %s", data)
		checks[t.Name()] = true
	})

	t.Run("contract_thread_and_entity_profile", func(t *testing.T) {
		if !contractCreated {
			t.Skip("contract creation failed")
		}
		profileType, ref := uuid.NewString(), "customer_"+uuid.NewString()
		// Repeated runs share a licensed company, so each run needs its own type and ref key.
		slug := "e2e_customers_" + strings.ReplaceAll(profileType, "-", "")
		refName := "customer_" + strings.ReplaceAll(profileType, "-", "")
		_, err := pool.Exec(ctx, "INSERT INTO entity_profile_type(id,company_id,team_id,name,type,slug) VALUES($1,$2,$3,$4,ARRAY[$5::text],$6)", profileType, company, defaultTeamID, "E2E Customers "+profileType[:8], refName, slug)
		require.NoError(t, err)
		// Omitted descriptions are SQL NULL; all UI-facing reads must support them.
		types := gql(t, `{entityProfileTypes{id description}}`, nil)["entityProfileTypes"].([]any)
		var createdType map[string]any
		for _, item := range types {
			candidate := item.(map[string]any)
			if candidate["id"] == profileType {
				createdType = candidate
				break
			}
		}
		require.NotNil(t, createdType)
		require.Equal(t, "", createdType["description"])
		ws := connect(t)
		reply := send(t, ws, map[string]any{"action": "startThread", "contractName": contractName, "role": "worker", "refs": map[string]string{refName: ref}, "label": "Contract and profile verification"})
		require.Equal(t, "success", reply["status"], reply)
		id := reply["threadId"].(string)
		for _, step := range []string{"received", "completed"} {
			reply = send(t, ws, map[string]any{"action": "recordThreadEvent", "threadId": id, "stepName": step, "status": "success", "type": "managed", "actor": "worker", "startedAt": time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano), "finishedAt": time.Now().UTC().Format(time.RFC3339Nano), "context": map[string]string{"source": "e2e"}})
			require.Equal(t, "success", reply["status"], reply)
			// Contract validation completes asynchronously after the receipt.
			poll(t, "SELECT count(*) FROM thread_step_states WHERE thread_id=$1 AND step_name=$2 AND status='success'", 1, id, step)
		}
		poll(t, "SELECT count(*) FROM thread_step_states WHERE thread_id=$1 AND status='success'", 2, id)
		poll(t, "SELECT count(*) FROM threads WHERE id=$1 AND contract_name=$2 AND contract_version=1", 1, id, contractName)
		poll(t, "SELECT count(*) FROM entity_profile WHERE company_id=$1 AND entity_profile_type_id=$2 AND ref_key=$3", 1, company, profileType, ref)
		result := gql(t, `query($id: ID!){thread(id:$id){id contractName contractVersion steps{stepName status}}}`, map[string]any{"id": id})
		thread := result["thread"].(map[string]any)
		require.Equal(t, contractName, thread["contractName"])
		require.Len(t, thread["steps"], 2)
		result = gql(t, `query($ref:String!,$type:String!){entityProfile(refKey:$ref,type:$type){id refKey companyId profileType{id description}}}`, map[string]any{"ref": ref, "type": slug})
		profile, ok := result["entityProfile"].(map[string]any)
		require.True(t, ok, "%v", result)
		require.Equal(t, ref, profile["refKey"])
		require.Equal(t, company, profile["companyId"])
		require.Equal(t, "", profile["profileType"].(map[string]any)["description"])
		listed := gql(t, `query($type:String!){entityProfilesByType(type:$type){totalCount profileType{id description} items{id}}}`, map[string]any{"type": slug})["entityProfilesByType"].(map[string]any)
		require.EqualValues(t, 1, listed["totalCount"])
		require.Equal(t, "", listed["profileType"].(map[string]any)["description"])

		// A second thread referencing the same entity updates the existing profile.
		reply = send(t, ws, map[string]any{"action": "startThread", "role": "owner", "refs": map[string]string{refName: ref}, "label": "Repeated entity reference"})
		require.Equal(t, "success", reply["status"], reply)
		poll(t, "SELECT count(*) FROM thread_refs WHERE thread_id=$1 AND ref_key=$3 AND ref_value=$2", 1, reply["threadId"], ref, refName)
		poll(t, "SELECT count(*) FROM entity_profile WHERE company_id=$1 AND entity_profile_type_id=$2 AND ref_key=$3", 1, company, profileType, ref)
		reply = send(t, ws, map[string]any{"action": "threadEnd", "threadId": id, "status": "completed"})
		require.Equal(t, "success", reply["status"], reply)
		poll(t, "SELECT count(*) FROM threads WHERE id=$1 AND status='completed'", 1, id)
		evidence["contract_thread_id"] = id
		evidence["entity_profile_id"] = profile["id"]
		checks[t.Name()] = true
	})

	t.Run("thread_key_sdk", func(t *testing.T) {
		code, data := request(t, "POST", "/v1/contracts", "text/plain", []byte(contractSource), true)
		if code != 200 {
			require.Equal(t, 400, code, string(data))
			require.NotEmpty(t, contractID)
		}
		result := testThreadKeySDK(t, base, key, contractName)
		poll(t, "SELECT count(*) FROM threads WHERE id=$1 AND status='completed'", 1, result["threadId"])
		poll(t, "SELECT count(*) FROM threads WHERE id=$1 AND contract_name=$2 AND contract_version=1", 1, result["contractThreadId"], contractName)
	})

	data, err := json.MarshalIndent(evidence, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "workflow-verification.json"), append(data, '\n'), 0600))
	t.Log(string(data))
}
