package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

func TestThreadDeleteAndEnd(t *testing.T) {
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

	companyID := v.GetString("registry.company_id")
	require.NotEmpty(t, companyID)

	// Bootstrap admin browser session via license exchange so service accounts & keys use real management paths.
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	adminClient := &http.Client{Jar: jar, Timeout: 15 * time.Second}
	exBody, err := json.Marshal(map[string]string{"api_key": v.GetString("license_key")})
	require.NoError(t, err)
	exReq, err := http.NewRequest("POST", base+"/auth/api-key/exchange", bytes.NewReader(exBody))
	require.NoError(t, err)
	exReq.Header.Set("Origin", base)
	exReq.Header.Set("Content-Type", "application/json")
	exResp, err := adminClient.Do(exReq)
	require.NoError(t, err)
	exResp.Body.Close()
	require.Equal(t, 200, exResp.StatusCode)

	adminJSON := func(method, path string, payload any, want int) map[string]any {
		t.Helper()
		b, err := json.Marshal(payload)
		require.NoError(t, err)
		req, err := http.NewRequest(method, base+path, bytes.NewReader(b))
		require.NoError(t, err)
		req.Header.Set("Origin", base)
		req.Header.Set("Content-Type", "application/json")
		for _, ck := range jar.Cookies(req.URL) {
			if strings.Contains(ck.Name, "csrf") {
				req.Header.Set("X-Threadify-CSRF", ck.Value)
			}
		}
		resp, err := adminClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, want, resp.StatusCode, "%s %s: %s", method, path, raw)
		var out map[string]any
		require.NoError(t, json.Unmarshal(raw, &out))
		return out
	}

	seedServiceKey := func(name string, roles ...string) string {
		t.Helper()
		acct := adminJSON("POST", "/v1/service-accounts", map[string]any{
			"name":        name,
			"description": "Delete E2E " + name,
			"role":        roles[0],
		}, 201)
		acctID := acct["service_account"].(map[string]any)["id"].(string)
		for _, extra := range roles[1:] {
			_, err := pool.Exec(ctx, `
				INSERT INTO user_roles(principal_id, principal_type, role_name, assigned_by)
				VALUES($1, 'service_account', $2, $1) ON CONFLICT DO NOTHING`, acctID, extra)
			require.NoError(t, err)
		}
		cred := adminJSON("POST", "/v1/api-keys", map[string]any{
			"name":               name + "-key",
			"service_account_id": acctID,
		}, 201)
		return cred["key"].(string)
	}

	adminKey := seedServiceKey("admin-key", "standard_service", "admin")
	stdKey := seedServiceKey("standard-key", "standard_service")
	cleanerKey := seedServiceKey("cleaner-key", "standard_service", "thread_cleaner")
	comboKey := seedServiceKey("combo-key", "standard_service", "thread_cleaner", "thread_operator")
	managerKey := seedServiceKey("manager-key", "standard_service", "thread_manager")

	httpClient := &http.Client{Timeout: 15 * time.Second}
	doJSON := func(t *testing.T, method, path, apiKey string, payload any) (int, map[string]any, []byte) {
		t.Helper()
		var body []byte
		if payload != nil {
			var err error
			body, err = json.Marshal(payload)
			require.NoError(t, err)
		}
		req, err := http.NewRequest(method, base+path, bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		if apiKey != "" {
			req.Header.Set("X-API-Key", apiKey)
		}
		resp, err := httpClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		var decoded map[string]any
		_ = json.Unmarshal(raw, &decoded)
		return resp.StatusCode, decoded, raw
	}

	gql := func(t *testing.T, apiKey, query string, vars map[string]any) map[string]any {
		t.Helper()
		code, doc, raw := doJSON(t, "POST", "/graphql", apiKey, map[string]any{"query": query, "variables": vars})
		require.Equal(t, 200, code, string(raw))
		require.Empty(t, doc["errors"], string(raw))
		return doc["data"].(map[string]any)
	}

	pollCount := func(t *testing.T, sql string, want int, args ...any) {
		t.Helper()
		var count int
		require.Eventually(t, func() bool {
			err := pool.QueryRow(ctx, sql, args...).Scan(&count)
			require.NoError(t, err)
			return count == want
		}, 20*time.Second, 150*time.Millisecond, "SQL %q expected %d, got %d", sql, want, count)
	}
	pollAtLeast := func(t *testing.T, sql string, minWant int, args ...any) {
		t.Helper()
		var count int
		require.Eventually(t, func() bool {
			err := pool.QueryRow(ctx, sql, args...).Scan(&count)
			require.NoError(t, err)
			return count >= minWant
		}, 20*time.Second, 150*time.Millisecond, "SQL %q expected >= %d, got %d", sql, minWant, count)
	}

	connectWS := func(t *testing.T, apiKey string) *websocket.Conn {
		t.Helper()
		ws, _, err := websocket.DefaultDialer.Dial(strings.Replace(base, "http://", "ws://", 1)+"/threads", nil)
		require.NoError(t, err)
		t.Cleanup(func() { ws.Close() })
		require.NoError(t, ws.WriteJSON(map[string]any{"action": "connect", "apiKey": apiKey, "serviceName": "e2e-delete"}))
		ws.SetReadDeadline(time.Now().Add(10 * time.Second))
		var reply map[string]any
		require.NoError(t, ws.ReadJSON(&reply))
		require.Equal(t, "success", reply["status"], "%v", reply)
		return ws
	}

	sendWS := func(t *testing.T, ws *websocket.Conn, payload map[string]any) map[string]any {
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

	// Publish a contract with a $thread.cancelled rule that always violates when normal EndThread cancels.
	contractName := "del_rb_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	contractJS := fmt.Sprintf(`const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook(%q, [
  buildRule("flag cancel", {
    on: "$thread.cancelled",
    severity: "critical",
    check({ violate }) {
      violate("cancelled rule fired");
    },
  }),
]);
`, contractName)
	req, err := http.NewRequest("POST", base+"/v1/contracts", strings.NewReader(contractJS))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("X-API-Key", adminKey)
	cResp, err := httpClient.Do(req)
	require.NoError(t, err)
	cBody, err := io.ReadAll(cResp.Body)
	cResp.Body.Close()
	require.NoError(t, err)
	require.Equal(t, 200, cResp.StatusCode, string(cBody))
	pollCount(t, `SELECT count(*) FROM contracts c JOIN contract_versions cv ON cv.contract_id = c.id WHERE c.company_id=$1 AND c.name=$2`, 1, companyID, contractName)

	// Create entity profile type + exclusive and shared entity profiles.
	code, ptDoc, ptRaw := doJSON(t, "POST", "/v1/profiles/sync", adminKey, map[string]any{
		"compiled": `const { profile } = require("@threadify/profiles"); module.exports = profile("customers", { name: "Customers", description: "Delete E2E profile type", refs: ["customer_id"] });`,
		"publish":  true,
	})
	require.Contains(t, []int{200, 201}, code, string(ptRaw))
	profileTypeID := ptDoc["profile"].(map[string]any)["id"].(string)

	for _, refVal := range []string{"cust-orphan", "cust-shared"} {
		pCode, _, pRaw := doJSON(t, "PUT", "/v1/entity-profiles", adminKey, map[string]any{
			"type_id":   profileTypeID,
			"ref_value": refVal,
			"name":      refVal,
		})
		require.Contains(t, []int{200, 201}, pCode, string(pRaw))
	}

	ws := connectWS(t, adminKey)
	nowISO := func() string { return time.Now().UTC().Format(time.RFC3339Nano) }

	createThread := func(label string, tags []string, refs map[string]string, finishStatus string) string {
		reply := sendWS(t, ws, map[string]any{
			"action":       "startThread",
			"label":        label,
			"contractName": contractName,
			"role":         "owner",
			"tags":         tags,
			"refs":         refs,
		})
		require.Equal(t, "success", reply["status"], "%v", reply)
		tid := reply["threadId"].(string)

		stepReply := sendWS(t, ws, map[string]any{
			"action":         "recordThreadEvent",
			"threadId":       tid,
			"stepName":       "work",
			"status":         "success",
			"type":           "managed",
			"actor":          "owner",
			"idempotencyKey": uuid.NewString(),
			"startedAt":      nowISO(),
			"finishedAt":     nowISO(),
			"context":        map[string]string{"k": "v"},
		})
		require.Equal(t, "success", stepReply["status"], "%v", stepReply)
		pollCount(t, `SELECT count(*) FROM thread_step_states WHERE thread_id=$1`, 1, tid)
		if finishStatus != "" {
			endReply := sendWS(t, ws, map[string]any{"action": "threadEnd", "threadId": tid, "status": finishStatus})
			require.Equal(t, "success", endReply["status"], "%v", endReply)
			pollCount(t, `SELECT count(*) FROM threads WHERE id=$1 AND status=$2`, 1, tid, finishStatus)
		} else {
			pollCount(t, `SELECT count(*) FROM threads WHERE id=$1 AND status='active'`, 1, tid)
		}
		pollAtLeast(t, `SELECT count(*) FROM thread_activities WHERE thread_id=$1`, 1, tid)
		return tid
	}

	tDone1 := createThread("done-1", []string{"purge", "batch-a"}, map[string]string{"customer_id": "cust-orphan", "env": "staging"}, "completed")
	tDone2 := createThread("done-2", []string{"purge", "batch-a"}, map[string]string{"customer_id": "cust-shared", "env": "staging"}, "completed")
	tKeep := createThread("keep-1", []string{"keep"}, map[string]string{"customer_id": "cust-shared", "env": "prod"}, "completed")
	tActiveSkip := createThread("active-skip", []string{"purge", "batch-a"}, map[string]string{"customer_id": "cust-shared", "env": "staging"}, "")

	// Seed otel_trace_correlations and otel_span_states rows for tDone1.
	traceID := strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err = pool.Exec(ctx, `
		INSERT INTO otel_trace_correlations(company_id, trace_id, thread_id, completed, expires_at)
		VALUES($1, $2, $3, true, NOW() + interval '1 day')`,
		companyID, traceID, tDone1,
	)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO otel_span_states(company_id, trace_id, span_id, state, expires_at)
		VALUES($1, $2, 'span-1', 'recorded', NOW() + interval '1 day')`,
		companyID, traceID,
	)
	require.NoError(t, err)

	// 1. Permission matrix: standard_service is forbidden on delete & end.
	t.Run("rbac_permissions_matrix", func(t *testing.T) {
		code, _, raw := doJSON(t, "POST", "/v1/threads/delete", stdKey, map[string]any{"ids": []string{tDone1}, "dryRun": true})
		require.Equal(t, 403, code, string(raw))

		code, _, raw = doJSON(t, "POST", "/v1/threads/"+tActiveSkip+"/end", stdKey, map[string]any{})
		require.Equal(t, 403, code, string(raw))

		// thread_cleaner can dry-run finished threads, but not includeRunning or end.
		code, preview, raw := doJSON(t, "POST", "/v1/threads/delete", cleanerKey, map[string]any{
			"filter": map[string]any{
				"contractName": contractName,
				"tags":         []string{"purge", "batch-a"},
			},
			"dryRun": true,
		})
		require.Equal(t, 200, code, string(raw))
		require.EqualValues(t, 3, preview["matched"])
		require.EqualValues(t, 0, preview["deleted"])
		require.EqualValues(t, 1, preview["skippedRunning"])
		require.EqualValues(t, 2, preview["remaining"])

		code, _, raw = doJSON(t, "POST", "/v1/threads/delete", cleanerKey, map[string]any{
			"ids": []string{tActiveSkip}, "includeRunning": true, "dryRun": true,
		})
		require.Equal(t, 403, code, string(raw))
		require.Contains(t, string(raw), "thread.delete.running")

		code, _, raw = doJSON(t, "POST", "/v1/threads/"+tActiveSkip+"/end", cleanerKey, map[string]any{})
		require.Equal(t, 403, code, string(raw))
		require.Contains(t, string(raw), "thread.end")

		// Multi-role cleaner + operator gets thread.end, still lacks thread.delete.running.
		code, _, raw = doJSON(t, "POST", "/v1/threads/delete", comboKey, map[string]any{
			"ids": []string{tActiveSkip}, "includeRunning": true, "dryRun": true,
		})
		require.Equal(t, 403, code, string(raw))
	})

	// 2. GraphQL threads filter matches refKey / refValue / refs just like bulk delete.
	t.Run("graphql_filter_parity", func(t *testing.T) {
		data := gql(t, adminKey, `
			query($contract: String, $tags: [String!], $refs: JSON, $refKey: String, $refValue: String) {
				threads(contractName: $contract, tags: $tags, refs: $refs, refKey: $refKey, refValue: $refValue) {
					totalCount
					threads { id }
				}
			}`, map[string]any{
			"contract": contractName,
			"tags":     []string{"purge"},
			"refs":     map[string]string{"env": "staging"},
			"refKey":   "customer_id",
			"refValue": "orphan",
		})
		conn := data["threads"].(map[string]any)
		require.EqualValues(t, 1, conn["totalCount"])
		items := conn["threads"].([]any)
		require.Len(t, items, 1)
		require.Equal(t, tDone1, items[0].(map[string]any)["id"])
	})

	// 3. Delete finished threads by filter: skips running, removes all child resources + OTel + orphaned profile.
	t.Run("filter_delete_and_full_cleanup", func(t *testing.T) {
		code, res, raw := doJSON(t, "POST", "/v1/threads/delete", cleanerKey, map[string]any{
			"filter": map[string]any{
				"contractName": contractName,
				"tags":         []string{"purge"},
				"refs":         map[string]string{"env": "staging"},
			},
			"includeRunning": false,
			"dryRun":         false,
		})
		require.Equal(t, 200, code, string(raw))
		require.EqualValues(t, 3, res["matched"])
		require.EqualValues(t, 2, res["deleted"])
		require.EqualValues(t, 0, res["deletedRunning"])
		require.EqualValues(t, 1, res["skippedRunning"])
		require.EqualValues(t, 0, res["remaining"])

		// tDone1 and tDone2 completely gone from threads & child tables.
		for _, delID := range []string{tDone1, tDone2} {
			for table, col := range map[string]string{
				"threads":             "id",
				"thread_activities":   "thread_id",
				"thread_refs":         "thread_id",
				"thread_tags":         "thread_id",
				"thread_access":       "thread_id",
				"thread_step_states":  "thread_id",
				"thread_validations":  "thread_id",
				"thread_notifications": "thread_id",
				"step_substeps":       "thread_id",
			} {
				var cnt int
				require.NoError(t, pool.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE "+col+"=$1", delID).Scan(&cnt))
				require.Zero(t, cnt, "table %s still has rows for %s", table, delID)
			}
			var reason, deletedBy string
			var wasRunning bool
			require.NoError(t, pool.QueryRow(ctx, `
				SELECT reason, COALESCE(deleted_by, ''), was_running
				FROM thread_retention_tombstones WHERE thread_id=$1 AND company_id=$2`, delID, companyID).
				Scan(&reason, &deletedBy, &wasRunning))
			require.Equal(t, "manual", reason)
			require.NotEmpty(t, deletedBy)
			require.False(t, wasRunning)
		}

		// OTel trace correlation & span states cleaned up.
		var otelCnt int
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM otel_trace_correlations WHERE company_id=$1 AND trace_id=$2`, companyID, traceID).Scan(&otelCnt))
		require.Zero(t, otelCnt)
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM otel_span_states WHERE company_id=$1 AND trace_id=$2`, companyID, traceID).Scan(&otelCnt))
		require.Zero(t, otelCnt)

		// Orphaned entity profile deleted; shared entity profile retained; tKeep & tActiveSkip intact.
		var orphanCnt, sharedCnt int
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM entity_profile WHERE company_id=$1 AND ref_key='cust-orphan'`, companyID).Scan(&orphanCnt))
		require.Zero(t, orphanCnt)
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM entity_profile WHERE company_id=$1 AND ref_key='cust-shared'`, companyID).Scan(&sharedCnt))
		require.Equal(t, 1, sharedCnt)

		var keepCnt int
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM threads WHERE id=ANY($1::text[])`, []string{tKeep, tActiveSkip}).Scan(&keepCnt))
		require.Equal(t, 2, keepCnt)

		// verifyThreadIntegrity on deleted thread returns thread_deleted metadata; surviving thread still passes.
		vData := gql(t, adminKey, `query($id: String!) { verifyThreadIntegrity(threadId: $id) { verified lastVerifiedAt error } }`, map[string]any{"id": tDone1})
		status := vData["verifyThreadIntegrity"].(map[string]any)
		require.Equal(t, false, status["verified"])
		require.Contains(t, status["error"], "thread_deleted")
		require.Contains(t, status["error"], "manual")

		vKeep := gql(t, adminKey, `query($id: String!) { verifyThreadIntegrity(threadId: $id) { verified error } }`, map[string]any{"id": tKeep})
		require.Equal(t, true, vKeep["verifyThreadIntegrity"].(map[string]any)["verified"])
	})

	// 4. Deleting a running thread: wakes pending waitFor, sends cancel notice, skips $thread.cancelled, rejects late writes.
	t.Run("delete_running_thread_and_waitfor_wakeup", func(t *testing.T) {
		// Claim step grant with inv1 so inv2 waitFor blocks in AwaitWaitFor.
		inv1 := uuid.NewString()
		w1 := sendWS(t, ws, map[string]any{
			"action": "waitFor", "threadId": tActiveSkip, "stepName": "guarded", "invocationId": inv1, "timeoutMs": 5000,
		})
		require.Equal(t, "allowed", w1["decision"], "%v", w1)

		subWS := connectWS(t, adminKey)
		// Subscribe on subWS so cancellation notifications reach this session.
		joinReply := sendWS(t, subWS, map[string]any{"action": "joinThread", "threadId": tActiveSkip, "role": "participant"})
		require.Equal(t, "success", joinReply["status"], "%v", joinReply)
		subReply := sendWS(t, subWS, map[string]any{
			"action":     "subscribe",
			"stepName":   "global",
			"eventTypes": []string{"step.cancelled"},
		})
		require.Equal(t, "success", subReply["status"], "%v", subReply)

		waitErrCh := make(chan map[string]any, 1)
		wsWait := connectWS(t, adminKey)
		go func() {
			inv2 := uuid.NewString()
			_ = wsWait.WriteJSON(map[string]any{
				"action":       "waitFor",
				"threadId":     tActiveSkip,
				"stepName":     "guarded",
				"invocationId": inv2,
				"await":        true,
				"requestId":    uuid.NewString(),
				"timeoutMs":    15000,
			})
			for {
				var msg map[string]any
				if err := wsWait.ReadJSON(&msg); err != nil {
					waitErrCh <- map[string]any{"readError": err.Error()}
					return
				}
				if msg["action"] == "waitFor" {
					waitErrCh <- msg
					return
				}
			}
		}()

		// Give AwaitWaitFor a moment to enter wait watch.
		time.Sleep(250 * time.Millisecond)

		startDel := time.Now()
		code, res, raw := doJSON(t, "POST", "/v1/threads/delete", managerKey, map[string]any{
			"ids":            []string{tActiveSkip},
			"includeRunning": true,
			"dryRun":         false,
		})
		require.Equal(t, 200, code, string(raw))
		require.EqualValues(t, 1, res["deleted"])
		require.EqualValues(t, 1, res["deletedRunning"])

		select {
		case waitRes := <-waitErrCh:
			require.Less(t, time.Since(startDel), 5*time.Second, "waitFor should unblock promptly on delete")
			require.Equal(t, "denied", waitRes["decision"], "%v", waitRes)
			require.Contains(t, waitRes["message"], "thread_deleted")
		case <-time.After(6 * time.Second):
			t.Fatal("timed out waiting for waitFor to unblock on running thread deletion")
		}

		// Check cancellation notification arrived on subWS.
		gotCancelNotice := false
		subWS.SetReadDeadline(time.Now().Add(3 * time.Second))
		for !gotCancelNotice {
			var evt map[string]any
			if err := subWS.ReadJSON(&evt); err != nil {
				break
			}
			if typ, _ := evt["type"].(string); strings.Contains(typ, "cancel") || strings.Contains(fmt.Sprint(evt), "deleted by") {
				gotCancelNotice = true
			}
		}
		require.True(t, gotCancelNotice, "expected cancellation notification on subscriber WS")

		// Tombstone records was_running = true; no $thread.cancelled violation rows stored.
		var wasRunning bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT was_running FROM thread_retention_tombstones WHERE thread_id=$1`, tActiveSkip).Scan(&wasRunning))
		require.True(t, wasRunning)
		var violCnt int
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM thread_validations WHERE thread_id=$1`, tActiveSkip).Scan(&violCnt))
		require.Zero(t, violCnt)

		// Subsequent step record or waitFor or join on deleted ID reports thread_deleted.
		lateStep := sendWS(t, ws, map[string]any{
			"action": "recordThreadEvent", "threadId": tActiveSkip, "stepName": "late", "status": "success",
			"type": "managed", "actor": "owner", "startedAt": nowISO(), "finishedAt": nowISO(),
			"context": map[string]string{"k": "late"},
		})
		require.Equal(t, "error", lateStep["status"], "%v", lateStep)
		require.Contains(t, lateStep["message"], "thread_deleted")

		lateJoin := sendWS(t, ws, map[string]any{"action": "joinThread", "threadId": tActiveSkip, "role": "participant"})
		require.Equal(t, "error", lateJoin["status"], "%v", lateJoin)
		require.Contains(t, lateJoin["message"], "thread_deleted")
	})

	// 5. threadKey reuse clears prior tombstone so fresh thread & archiver writes succeed cleanly.
	t.Run("threadkey_reusable_after_hard_delete", func(t *testing.T) {
		key := "reusable-order-" + uuid.NewString()
		first := sendWS(t, ws, map[string]any{
			"action": "thread", "threadKey": key, "label": "First Keyed", "contractName": contractName, "role": "owner",
		})
		require.Equal(t, "success", first["status"], "%v", first)
		threadID := first["threadId"].(string)
		pollCount(t, `SELECT count(*) FROM threads WHERE id=$1`, 1, threadID)

		// Hard delete it while active.
		code, res, raw := doJSON(t, "POST", "/v1/threads/delete", managerKey, map[string]any{
			"ids": []string{threadID}, "includeRunning": true, "dryRun": false,
		})
		require.Equal(t, 200, code, string(raw))
		require.EqualValues(t, 1, res["deleted"])
		pollCount(t, `SELECT count(*) FROM thread_retention_tombstones WHERE thread_id=$1`, 1, threadID)
		pollCount(t, `SELECT count(*) FROM threads WHERE id=$1`, 0, threadID)

		// Reuse the same threadKey! Must clear tombstone and persist steps cleanly.
		reused := sendWS(t, ws, map[string]any{
			"action": "thread", "threadKey": key, "label": "Reused Keyed", "contractName": contractName, "role": "owner",
		})
		require.Equal(t, "success", reused["status"], "%v", reused)
		require.Equal(t, threadID, reused["threadId"])
		pollCount(t, `SELECT count(*) FROM thread_retention_tombstones WHERE thread_id=$1`, 0, threadID)
		pollCount(t, `SELECT count(*) FROM threads WHERE id=$1 AND status='active'`, 1, threadID)

		rec := sendWS(t, ws, map[string]any{
			"action": "recordThreadEvent", "threadId": threadID, "stepName": "reused_step", "status": "success",
			"type": "managed", "actor": "owner", "startedAt": nowISO(), "finishedAt": nowISO(),
			"context": map[string]string{"k": "reused"},
		})
		require.Equal(t, "success", rec["status"], "%v", rec)
		pollCount(t, `SELECT count(*) FROM thread_step_states WHERE thread_id=$1 AND step_name='reused_step'`, 1, threadID)
		pollAtLeast(t, `SELECT count(*) FROM thread_activities WHERE thread_id=$1`, 1, threadID)
	})

	// 6. POST /v1/threads/:id/end management endpoint.
	t.Run("end_thread_management_api", func(t *testing.T) {
		tEnd1 := createThread("end-1", nil, nil, "")
		tEnd2 := createThread("end-2", nil, nil, "")

		// Cancel by default.
		code, doc, raw := doJSON(t, "POST", "/v1/threads/"+tEnd1+"/end", comboKey, map[string]any{"reason": "stuck job"})
		require.Equal(t, 200, code, string(raw))
		require.Equal(t, "cancelled", doc["status"])
		pollCount(t, `SELECT count(*) FROM threads WHERE id=$1 AND status='cancelled'`, 1, tEnd1)

		// Ending again -> 409 Conflict.
		code, _, raw = doJSON(t, "POST", "/v1/threads/"+tEnd1+"/end", comboKey, map[string]any{})
		require.Equal(t, 409, code, string(raw))

		// Complete explicitly.
		code, doc, raw = doJSON(t, "POST", "/v1/threads/"+tEnd2+"/end", comboKey, map[string]any{"status": "completed"})
		require.Equal(t, 200, code, string(raw))
		require.Equal(t, "completed", doc["status"])
		pollCount(t, `SELECT count(*) FROM threads WHERE id=$1 AND status='completed'`, 1, tEnd2)

		// Invalid status -> 400; missing ID -> 404.
		code, _, raw = doJSON(t, "POST", "/v1/threads/"+tEnd2+"/end", comboKey, map[string]any{"status": "bogus"})
		require.Equal(t, 400, code, string(raw))

		code, _, raw = doJSON(t, "POST", "/v1/threads/non-existent-id/end", comboKey, map[string]any{})
		require.Equal(t, 404, code, string(raw))
	})

	// 7. Live CLI integration for threads delete & threads close (runs when THREADIFY_E2E_CLI_BINARY is set).
	t.Run("cli_threads_delete_and_close", func(t *testing.T) {
		cliBin := os.Getenv("THREADIFY_E2E_CLI_BINARY")
		if cliBin == "" {
			t.Skip("set THREADIFY_E2E_CLI_BINARY to run live CLI thread delete tests")
		}
		tmp := t.TempDir()
		runCLI := func(apiKey string, args ...string) ([]byte, error) {
			full := append(args, "--api-url", base)
			cmd := exec.CommandContext(ctx, cliBin, full...)
			cmd.Env = []string{
				"PATH=" + os.Getenv("PATH"),
				"THREADIFY_CLI_CONFIG=" + filepath.Join(tmp, "cli.yaml"),
				"THREADIFY_API_KEY=" + apiKey,
			}
			out, err := cmd.CombinedOutput()
			return out, err
		}

		tCliClose := createThread("cli-close", []string{"cli-test"}, nil, "")
		tCliDel := createThread("cli-del", []string{"cli-del"}, map[string]string{"batch": "cli-99"}, "completed")

		out, err := runCLI(comboKey, "threads", "close", "--id", tCliClose, "--status", "cancelled", "--reason", "cli manual close")
		require.NoError(t, err, string(out))
		require.Contains(t, string(out), "cancelled")
		pollCount(t, `SELECT count(*) FROM threads WHERE id=$1 AND status='cancelled'`, 1, tCliClose)

		out, err = runCLI(managerKey, "threads", "delete", "--tag", "cli-del", "--ref", "batch=cli-99", "--dry-run")
		require.NoError(t, err, string(out))
		require.Contains(t, string(out), `"matched": 1`)
		pollCount(t, `SELECT count(*) FROM threads WHERE id=$1`, 1, tCliDel)

		out, err = runCLI(managerKey, "threads", "delete", "--id", tCliDel, "--yes")
		require.NoError(t, err, string(out))
		require.Contains(t, string(out), `"deleted": 1`)
		pollCount(t, `SELECT count(*) FROM threads WHERE id=$1`, 0, tCliDel)
	})

	// 8. Team isolation & filter.team parity + dryRun running count.
	t.Run("team_isolation_and_filter_team", func(t *testing.T) {
		tDefaultKeep := createThread("default-keep", []string{"team-test"}, nil, "completed")
		tDefaultActive := createThread("default-active", []string{"team-test"}, nil, "")

		code, teamB, raw := doJSON(t, "POST", "/v1/teams", adminKey, map[string]any{"name": "Team Beta", "slug": "team-beta"})
		require.Equal(t, 201, code, string(raw))
		teamBID := teamB["id"].(string)

		acct := adminJSON("POST", "/v1/service-accounts", map[string]any{
			"name":    "beta-manager",
			"role":    "thread_manager",
			"team_id": teamBID,
		}, 201)
		betaAcctID := acct["service_account"].(map[string]any)["id"].(string)
		_, err := pool.Exec(ctx, `
			INSERT INTO user_roles(principal_id, principal_type, role_name, assigned_by)
			VALUES($1, 'service_account', 'standard_service', $1) ON CONFLICT DO NOTHING`, betaAcctID)
		require.NoError(t, err)
		cred := adminJSON("POST", "/v1/api-keys", map[string]any{
			"name":               "beta-manager-key",
			"service_account_id": betaAcctID,
		}, 201)
		betaKey := cred["key"].(string)

		wsBeta := connectWS(t, betaKey)
		r1 := sendWS(t, wsBeta, map[string]any{"action": "startThread", "label": "beta-done", "role": "owner", "tags": []string{"team-test"}})
		require.Equal(t, "success", r1["status"], "%v", r1)
		betaDoneID := r1["threadId"].(string)
		endBeta := sendWS(t, wsBeta, map[string]any{"action": "threadEnd", "threadId": betaDoneID, "status": "completed"})
		require.Equal(t, "success", endBeta["status"], "%v", endBeta)
		pollCount(t, `SELECT count(*) FROM threads WHERE id=$1 AND status='completed'`, 1, betaDoneID)

		r2 := sendWS(t, wsBeta, map[string]any{"action": "startThread", "label": "beta-active", "role": "owner", "tags": []string{"team-test"}})
		require.Equal(t, "success", r2["status"], "%v", r2)
		betaActiveID := r2["threadId"].(string)
		pollCount(t, `SELECT count(*) FROM threads WHERE id=$1 AND status='active'`, 1, betaActiveID)

		// Team Beta manager cannot see/delete Default team threads or end Default team active threads.
		code, crossDel, raw := doJSON(t, "POST", "/v1/threads/delete", betaKey, map[string]any{
			"ids": []string{tDefaultKeep, tDefaultActive}, "includeRunning": true, "dryRun": false,
		})
		require.Equal(t, 200, code, string(raw))
		require.EqualValues(t, 0, crossDel["matched"])
		require.EqualValues(t, 0, crossDel["deleted"])

		code, _, raw = doJSON(t, "POST", "/v1/threads/"+tDefaultActive+"/end", betaKey, map[string]any{})
		require.Equal(t, 404, code, string(raw))

		// Team Beta dry-run with includeRunning:true reports exact running count.
		code, betaPreview, raw := doJSON(t, "POST", "/v1/threads/delete", betaKey, map[string]any{
			"filter": map[string]any{"tags": []string{"team-test"}}, "includeRunning": true, "dryRun": true,
		})
		require.Equal(t, 200, code, string(raw))
		require.EqualValues(t, 2, betaPreview["matched"])
		require.EqualValues(t, 1, betaPreview["running"])
		require.EqualValues(t, 2, betaPreview["remaining"])

		// Team Beta manager CAN end its own active thread.
		code, _, raw = doJSON(t, "POST", "/v1/threads/"+betaActiveID+"/end", betaKey, map[string]any{"reason": "beta stop"})
		require.Equal(t, 200, code, string(raw))
		pollCount(t, `SELECT count(*) FROM threads WHERE id=$1 AND status='cancelled'`, 1, betaActiveID)

		// Admin can target Team Beta via filter.team without touching Default team threads.
		code, admDel, raw := doJSON(t, "POST", "/v1/threads/delete", adminKey, map[string]any{
			"filter": map[string]any{"team": "team-beta", "tags": []string{"team-test"}}, "dryRun": false,
		})
		require.Equal(t, 200, code, string(raw))
		require.EqualValues(t, 2, admDel["deleted"])
		pollCount(t, `SELECT count(*) FROM threads WHERE id=ANY($1::text[])`, 0, []string{betaDoneID, betaActiveID})
		pollCount(t, `SELECT count(*) FROM threads WHERE id=ANY($1::text[])`, 2, []string{tDefaultKeep, tDefaultActive})
	})
}
