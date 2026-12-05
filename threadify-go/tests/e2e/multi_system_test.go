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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"threadify-go/shared/teams"
)

// Two independent service identities and WebSocket connections contribute through
// the public engine protocol. PostgreSQL is used only to seed identities and
// assert durable results; joins, threads and events use engine APIs.
func TestStandaloneMultiSystemJoin(t *testing.T) {
	runMultiSystemJoin(t)
}

func runMultiSystemJoin(t *testing.T) {
	t.Helper()
	dir := standaloneDirectory(t)
	v := viper.New()
	v.SetConfigFile(filepath.Join(dir, "config.yaml"))
	require.NoError(t, v.ReadInConfig())
	require.Equal(t, "127.0.0.1", v.GetString("server.host"))
	base := fmt.Sprintf("http://127.0.0.1:%d", v.GetInt("server.port"))
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, v.GetString("postgres.url"))
	require.NoError(t, err)
	defer pool.Close()
	company := os.Getenv("THREADIFY_E2E_COMPANY_ID")
	if company == "" {
		company = v.GetString("registry.company_id")
	}
	if company == "" {
		company = uuid.NewString()
	}
	_, err = pool.Exec(ctx, "INSERT INTO companies(id,name) VALUES($1,'Multi-system E2E') ON CONFLICT(id) DO NOTHING", company)
	require.NoError(t, err)
	defaultTeamID, err := teams.EnsureDefault(ctx, pool, company)
	require.NoError(t, err)
	type system struct{ ID, Key, Name string }
	names := []string{"orders-system", "warehouse-system"}
	systems := make([]system, len(names))
	for i, name := range names {
		random := make([]byte, 32)
		_, err = rand.Read(random)
		require.NoError(t, err)
		systems[i] = system{uuid.NewString(), "td_" + base64.RawURLEncoding.EncodeToString(random), name}
		s := systems[i]
		role := "standard_service"
		hash := sha256.Sum256([]byte(s.Key))
		keyID := uuid.NewString()
		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{"INSERT INTO service_accounts(id,company_id,team_id,name) VALUES($1,$2,$3,$4)", []any{s.ID, company, defaultTeamID, name}},
			{"INSERT INTO api_keys(id,service_account_id,company_id,key_hash,key_prefix,name,expires_at) VALUES($1,$2,$3,$4,$5,'Multi-system E2E temporary key',NOW()+interval '30 minutes')", []any{keyID, s.ID, company, hex.EncodeToString(hash[:]), s.Key[:10]}},
			{"INSERT INTO user_roles(principal_id,principal_type,role_name,assigned_by) VALUES($1,'service_account',$2,$1)", []any{s.ID, role}},
		} {
			_, err = tx.Exec(ctx, q.sql, q.args...)
			if err != nil {
				tx.Rollback(ctx)
			}
			require.NoError(t, err)
		}
		require.NoError(t, tx.Commit(ctx))
		defer func(id string) {
			_, err := pool.Exec(ctx, "UPDATE api_keys SET is_active=false,revoked_at=NOW() WHERE id=$1", id)
			require.NoError(t, err)
		}(keyID)
	}
	client := &http.Client{Timeout: 15 * time.Second}
	request := func(t *testing.T, s system, path, kind string, body []byte) map[string]any {
		t.Helper()
		req, err := http.NewRequest("POST", base+path, bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("X-API-Key", s.Key)
		req.Header.Set("Content-Type", kind)
		res, err := client.Do(req)
		require.NoError(t, err)
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		require.Equal(t, 200, res.StatusCode, string(data))
		var result map[string]any
		require.NoError(t, json.Unmarshal(data, &result))
		require.Empty(t, result["errors"], string(data))
		return result
	}
	exchange := func(ws *websocket.Conn, payload map[string]any) (map[string]any, error) {
		if err := ws.WriteJSON(payload); err != nil {
			return nil, err
		}
		ws.SetReadDeadline(time.Now().Add(15 * time.Second))
		for {
			var reply map[string]any
			if err := ws.ReadJSON(&reply); err != nil {
				return nil, err
			}
			if reply["action"] == payload["action"] {
				return reply, nil
			}
		}
	}
	send := func(t *testing.T, ws *websocket.Conn, payload map[string]any) map[string]any {
		t.Helper()
		reply, err := exchange(ws, payload)
		require.NoError(t, err)
		return reply
	}
	connect := func(t *testing.T, s system) *websocket.Conn {
		t.Helper()
		ws, _, err := websocket.DefaultDialer.Dial(strings.Replace(base, "http://", "ws://", 1)+"/threads", nil)
		require.NoError(t, err)
		t.Cleanup(func() { ws.Close() })
		reply := send(t, ws, map[string]any{"action": "connect", "apiKey": s.Key, "serviceName": s.Name})
		require.Equal(t, "success", reply["status"])
		require.Equal(t, s.ID, reply["ownerId"])
		return ws
	}
	poll := func(t *testing.T, sql string, want int, args ...any) {
		t.Helper()
		var count int
		ok := assert.Eventually(t, func() bool {
			err := pool.QueryRow(ctx, sql, args...).Scan(&count)
			require.NoError(t, err)
			return count == want
		}, 45*time.Second, 200*time.Millisecond, "want %d, last %d", want, count)
		if !ok {
			if len(args) > 0 {
				var diagnostic []byte
				_ = pool.QueryRow(ctx, "SELECT COALESCE(json_agg(json_build_object('step',step_name,'status',status,'actor',actor,'service',actor_service)), '[]'::json) FROM thread_step_states WHERE thread_id=$1", args[0]).Scan(&diagnostic)
				t.Logf("Persisted steps: %s", diagnostic)
			}
			t.FailNow()
		}
	}
	event := func(id, step string) map[string]any {
		return map[string]any{"action": "recordThreadEvent", "threadId": id, "stepName": step, "type": "managed", "status": "success", "idempotencyKey": uuid.NewString(), "startedAt": time.Now().Add(-time.Millisecond).UTC().Format(time.RFC3339Nano), "finishedAt": time.Now().UTC().Format(time.RFC3339Nano), "context": map[string]string{"scenario": "multi-system-join"}}
	}
	verify := func(t *testing.T, id string, n int) {
		t.Helper()
		poll(t, "SELECT count(*) FROM thread_step_states WHERE thread_id=$1 AND status='success'", n, id)
		// Step states and activity logs are archived from separate NATS streams.
		// Wait for the durable hash-chain rows before querying integrity.
		poll(t, "SELECT count(*) FROM thread_activities WHERE thread_id=$1 AND activity_type='step_recorded'", n, id)
		for _, s := range systems {
			poll(t, "SELECT count(*) FROM thread_step_states WHERE thread_id=$1 AND actor=$2 AND actor_service=$3", n/2, id, s.ID, s.Name)
		}
		poll(t, "SELECT count(*) FROM thread_access WHERE thread_id=$1 AND user_id IN ($2,$3) AND status='active'", 2, id, systems[0].ID, systems[1].ID)
		query := `query($id:ID!,$tid:String!){thread(id:$id){id status completedAt steps{stepName status actor actorService verified verificationError}} verifyThreadIntegrity(threadId:$tid){verified totalEvents error}}`
		body, _ := json.Marshal(map[string]any{"query": query, "variables": map[string]any{"id": id, "tid": id}})
		for _, s := range systems {
			result := request(t, s, "/graphql", "application/json", body)["data"].(map[string]any)
			chain := result["verifyThreadIntegrity"].(map[string]any)
			require.Equal(t, true, chain["verified"], chain)
			require.EqualValues(t, n, chain["totalEvents"])
			thread := result["thread"].(map[string]any)
			require.Equal(t, "completed", thread["status"])
			require.NotNil(t, thread["completedAt"])
			steps := thread["steps"].([]any)
			require.Len(t, steps, n)
			for _, raw := range steps {
				step := raw.(map[string]any)
				require.Equal(t, true, step["verified"], step)
			}
		}
	}
	evidence := map[string]any{"company_id": company, "systems": []map[string]string{{"id": systems[0].ID, "name": systems[0].Name}, {"id": systems[1].ID, "name": systems[1].Name}}, "threads": map[string]string{}}
	for _, mode := range []string{"direct_join", "invitation_join"} {
		t.Run(mode, func(t *testing.T) {
			a, b := connect(t, systems[0]), connect(t, systems[1])
			start := send(t, a, map[string]any{"action": "startThread", "role": "orders", "label": "Multi-system E2E: " + mode})
			require.Equal(t, "success", start["status"], start)
			id := start["threadId"].(string)
			bad := send(t, b, map[string]any{"action": "joinThread", "threadToken": "invalid-e2e-token"})
			require.Equal(t, "error", bad["status"], bad)
			join := map[string]any{"action": "joinThread", "threadId": id, "role": "warehouse"}
			if mode == "invitation_join" {
				invite := send(t, a, map[string]any{"action": "inviteParty", "role": "warehouse", "accessLevel": "participant", "expiresIn": "10m"})
				require.Equal(t, "success", invite["status"])
				join = map[string]any{"action": "joinThread", "threadToken": invite["threadToken"]}
			}
			joined := send(t, b, join)
			require.Equal(t, "success", joined["status"], joined)
			require.Equal(t, id, joined["threadId"])
			require.Equal(t, "participant", joined["accessLevel"])
			// A repeated join must not create duplicate participant rows.
			require.Equal(t, "success", send(t, b, join)["status"])
			for i, step := range []string{"order_received", "inventory_reserved", "dispatch_requested", "dispatched"} {
				ws := a
				if i%2 == 1 {
					ws = b
				}
				payload := event(id, step)
				reply := send(t, ws, payload)
				require.Equal(t, "success", reply["status"], reply)
				poll(t, "SELECT count(*) FROM thread_step_states WHERE thread_id=$1 AND step_name=$2 AND status='success'", 1, id, step)
				if i == 1 {
					require.NoError(t, b.Close())
					b = connect(t, systems[1])
					rejoined := send(t, b, map[string]any{"action": "joinThread", "threadId": id, "role": "warehouse"})
					require.Equal(t, "success", rejoined["status"], rejoined)
				}
			}
			closed := send(t, a, map[string]any{"action": "threadEnd", "threadId": id, "status": "completed", "reason": "Both systems finished the shared workflow"})
			require.Equal(t, "success", closed["status"], closed)
			poll(t, "SELECT count(*) FROM threads WHERE id=$1 AND status='completed'", 1, id)
			verify(t, id, 4)
			evidence["threads"].(map[string]string)[mode] = id
			t.Logf("%s thread %s: 4 steps, 2 systems, completed, hash verified", mode, id)
		})
	}
	t.Run("concurrent_contributions", func(t *testing.T) {
		a, b := connect(t, systems[0]), connect(t, systems[1])
		start := send(t, a, map[string]any{"action": "startThread", "role": "orders", "label": "Multi-system E2E: concurrent contributions"})
		require.Equal(t, "success", start["status"], start)
		id := start["threadId"].(string)
		require.Equal(t, "success", send(t, b, map[string]any{"action": "joinThread", "threadId": id, "role": "warehouse"})["status"])
		operations := 5
		ready := make(chan struct{})
		errors := make(chan error, 2)
		for i, ws := range []*websocket.Conn{a, b} {
			go func(i int, ws *websocket.Conn) {
				<-ready
				for j := 0; j < operations; j++ {
					reply, err := exchange(ws, event(id, fmt.Sprintf("system_%d_operation_%d", i, j)))
					if err != nil {
						errors <- err
						return
					}
					if reply["status"] != "success" {
						errors <- fmt.Errorf("system %d operation %d: %v", i, j, reply)
						return
					}
				}
				errors <- nil
			}(i, ws)
		}
		close(ready)
		for i := 0; i < 2; i++ {
			require.NoError(t, <-errors)
		}
		poll(t, "SELECT count(*) FROM thread_step_states WHERE thread_id=$1 AND status='success'", 10, id)
		closed := send(t, a, map[string]any{"action": "threadEnd", "threadId": id, "status": "completed", "reason": "Both systems finished their five operations"})
		require.Equal(t, "success", closed["status"], closed)
		poll(t, "SELECT count(*) FROM threads WHERE id=$1 AND status='completed'", 1, id)
		verify(t, id, 10)
		evidence["threads"].(map[string]string)["concurrent_contributions"] = id
		t.Logf("concurrent thread %s: 10 steps, 2 systems, completed, hash verified", id)
	})
	if !t.Failed() {
		data, err := json.MarshalIndent(evidence, "", "  ")
		require.NoError(t, err)
		evidencePath := filepath.Join(dir, "multi-system-verification.json")
		if explicit := os.Getenv("THREADIFY_E2E_EVIDENCE_FILE"); explicit != "" {
			evidencePath = explicit
		}
		require.NoError(t, os.WriteFile(evidencePath, append(data, '\n'), 0600))
	}
}
