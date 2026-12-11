package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/pkg/ledger"
)

func TestRulebookAutoCloseAndMaxDuration(t *testing.T) {
	dir := standaloneDirectory(t)
	v := viper.New()
	v.SetConfigFile(filepath.Join(dir, "config.yaml"))
	require.NoError(t, v.ReadInConfig())

	base := fmt.Sprintf("http://127.0.0.1:%d", v.GetInt("server.port"))
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, v.GetString("postgres.url"))
	require.NoError(t, err)
	defer pool.Close()

	companyID := v.GetString("registry.company_id")
	require.NotEmpty(t, companyID)

	// Fetch active public key to verify PQ seals offline after auto-close.
	keysResp, err := http.Get(base + "/.well-known/threadify-keys.json")
	require.NoError(t, err)
	defer keysResp.Body.Close()
	require.Equal(t, http.StatusOK, keysResp.StatusCode)
	var keysDoc struct {
		Keys []ledger.PublicKey `json:"keys"`
	}
	require.NoError(t, json.NewDecoder(keysResp.Body).Decode(&keysDoc))
	var activePub ledger.PublicKey
	for _, k := range keysDoc.Keys {
		if k.Status == "active" {
			activePub = k
			break
		}
	}
	require.NotEmpty(t, activePub.KeyID)

	// Bootstrap admin API key.
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	adminClient := &http.Client{Jar: jar, Timeout: 15 * time.Second}
	exBody, _ := json.Marshal(map[string]string{"api_key": v.GetString("license_key")})
	exReq, err := http.NewRequest("POST", base+"/auth/api-key/exchange", bytes.NewReader(exBody))
	require.NoError(t, err)
	exReq.Header.Set("Origin", base)
	exReq.Header.Set("Content-Type", "application/json")
	exResp, err := adminClient.Do(exReq)
	require.NoError(t, err)
	exResp.Body.Close()
	require.Equal(t, http.StatusOK, exResp.StatusCode)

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

	acct := adminJSON("POST", "/v1/service-accounts", map[string]any{
		"name":        "autoclose-svc",
		"description": "AutoClose E2E",
		"role":        "standard_service",
	}, http.StatusCreated)
	acctID := acct["service_account"].(map[string]any)["id"].(string)
	_, err = pool.Exec(ctx, `
		INSERT INTO user_roles(principal_id, principal_type, role_name, assigned_by)
		VALUES($1, 'service_account', 'admin', $1) ON CONFLICT DO NOTHING`, acctID)
	require.NoError(t, err)
	cred := adminJSON("POST", "/v1/api-keys", map[string]any{
		"name":               "autoclose-key",
		"service_account_id": acctID,
	}, http.StatusCreated)
	apiKey := cred["key"].(string)

	httpClient := &http.Client{Timeout: 15 * time.Second}
	gql := func(t *testing.T, query string, vars map[string]any) map[string]any {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"query": query, "variables": vars})
		req, err := http.NewRequest("POST", base+"/graphql", bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", apiKey)
		resp, err := httpClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode, string(raw))
		var doc map[string]any
		require.NoError(t, json.Unmarshal(raw, &doc))
		require.Empty(t, doc["errors"], string(raw))
		return doc["data"].(map[string]any)
	}

	publishRulebook := func(t *testing.T, name, js string) {
		t.Helper()
		req, err := http.NewRequest("POST", base+"/v1/rulebooks", strings.NewReader(js))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "text/plain")
		req.Header.Set("X-API-Key", apiKey)
		resp, err := httpClient.Do(req)
		require.NoError(t, err)
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, string(raw))
		require.Eventually(t, func() bool {
			var n int
			require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM rulebooks c JOIN rulebook_versions cv ON cv.rulebook_id = c.id WHERE c.company_id=$1 AND c.name=$2`, companyID, name).Scan(&n))
			return n == 1
		}, 10*time.Second, 100*time.Millisecond)
	}

	ws, _, err := websocket.DefaultDialer.Dial(strings.Replace(base, "http://", "ws://", 1)+"/threads", nil)
	require.NoError(t, err)
	defer ws.Close()
	require.NoError(t, ws.WriteJSON(map[string]any{"action": "connect", "apiKey": apiKey, "serviceName": "autoclose-e2e"}))
	ws.SetReadDeadline(time.Now().Add(10 * time.Second))
	var connReply map[string]any
	require.NoError(t, ws.ReadJSON(&connReply))
	require.Equal(t, "success", connReply["status"])

	sendWS := func(t *testing.T, payload map[string]any) map[string]any {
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

	assertClosedAndPQVerified := func(t *testing.T, threadID string, wantSteps, wantViolations int) {
		t.Helper()
		require.Eventually(t, func() bool {
			var st string
			var hasClosedAt bool
			err := pool.QueryRow(ctx, `SELECT status, closed_at IS NOT NULL FROM threads WHERE id=$1`, threadID).Scan(&st, &hasClosedAt)
			return err == nil && st == "closed" && hasClosedAt
		}, 15*time.Second, 150*time.Millisecond, "thread %s should auto-close to status=closed", threadID)

		require.Eventually(t, func() bool {
			var steps, violations int
			require.NoError(t, pool.QueryRow(ctx, `SELECT
				count(*) FILTER (WHERE activity_type='step_recorded'),
				count(*) FILTER (WHERE activity_type='validation_result')
				FROM thread_activities WHERE thread_id=$1`, threadID).Scan(&steps, &violations))
			return steps == wantSteps && violations == wantViolations
		}, 15*time.Second, 150*time.Millisecond)

		wantEvents := wantSteps + wantViolations
		data := gql(t, `query($id:String!){verifyThreadIntegrity(threadId:$id){verified signatureVerified totalEvents seal error}}`, map[string]any{"id": threadID})
		chain := data["verifyThreadIntegrity"].(map[string]any)
		require.Equal(t, true, chain["verified"], "%v", chain)
		require.Equal(t, true, chain["signatureVerified"])
		require.EqualValues(t, wantEvents, chain["totalEvents"])

		sealBytes, err := json.Marshal(chain["seal"])
		require.NoError(t, err)
		var seal ledger.Seal
		require.NoError(t, json.Unmarshal(sealBytes, &seal))
		require.Equal(t, "closed", seal.Payload.Status)
		require.Equal(t, wantEvents, seal.Payload.EventCount)
		require.NoError(t, ledger.VerifySeal(&activePub, &seal))
	}

	// Rulebook with short maxDuration + step rule calling ctx.closeThread + after rule calling ctx.closeThread.
	rbName := "autoclose_rb_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	rbJS := fmt.Sprintf(`const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook(%q, [
  buildRule("close_on_finish", {
    on: "finish_now",
    check(ctx) {
      ctx.closeThread("Finished by rule");
    },
  }),
  buildRule("close_after_step_idle", {
    after: { step: "start_idle", wait: "500ms" },
    check(ctx) {
      if (!ctx.thread.has("resume_work")) {
        ctx.violate("No resume_work after 500ms");
        ctx.closeThread("Idle after start_idle");
      }
    },
  }),
], { maxDuration: "1500ms" });
`, rbName)
	publishRulebook(t, rbName, rbJS)

	// 1. Thread auto-closed by rulebook maxDuration ("1500ms").
	t.Run("maxDuration_auto_closes_and_seals_thread", func(t *testing.T) {
		started := sendWS(t, map[string]any{"action": "startThread", "label": "maxdur-test", "rulebookName": rbName, "role": "owner"})
		require.Equal(t, "success", started["status"], "%v", started)
		tid := started["threadId"].(string)

		now := time.Now().UTC()
		rec := sendWS(t, map[string]any{
			"action":         "recordThreadEvent",
			"threadId":       tid,
			"stepName":       "work",
			"idempotencyKey": "w-1",
			"status":         "success",
			"type":           "step_completed",
			"startedAt":      now.Format(time.RFC3339Nano),
			"finishedAt":     now.Add(10 * time.Millisecond).Format(time.RFC3339Nano),
			"context":        map[string]string{"step": `"one"`},
		})
		require.Equal(t, "success", rec["status"], "%v", rec)

		assertClosedAndPQVerified(t, tid, 1, 0)
	})

	// 2. Thread closed immediately by step rule calling ctx.closeThread(...).
	t.Run("step_rule_closeThread_closes_and_rejects_late_writes", func(t *testing.T) {
		started := sendWS(t, map[string]any{"action": "startThread", "label": "step-close-test", "rulebookName": rbName, "role": "owner"})
		require.Equal(t, "success", started["status"], "%v", started)
		tid := started["threadId"].(string)

		now := time.Now().UTC()
		rec := sendWS(t, map[string]any{
			"action":         "recordThreadEvent",
			"threadId":       tid,
			"stepName":       "finish_now",
			"idempotencyKey": "f-1",
			"status":         "success",
			"type":           "step_completed",
			"startedAt":      now.Format(time.RFC3339Nano),
			"finishedAt":     now.Add(10 * time.Millisecond).Format(time.RFC3339Nano),
			"context":        map[string]string{"done": "true"},
		})
		require.Equal(t, "success", rec["status"], "%v", rec)

		assertClosedAndPQVerified(t, tid, 1, 0)

		// Late write to the closed thread must be rejected.
		late := sendWS(t, map[string]any{
			"action":         "recordThreadEvent",
			"threadId":       tid,
			"stepName":       "after_close",
			"idempotencyKey": "late-1",
			"status":         "success",
			"type":           "step_completed",
			"startedAt":      now.Add(50 * time.Millisecond).Format(time.RFC3339Nano),
			"finishedAt":     now.Add(60 * time.Millisecond).Format(time.RFC3339Nano),
			"context":        map[string]string{"late": "true"},
		})
		require.Equal(t, "error", late["status"], "late step on closed thread must be rejected: %v", late)
	})

	// 3. Thread closed by `after` timer rule calling ctx.closeThread(...).
	t.Run("after_rule_closeThread_closes_and_seals_thread", func(t *testing.T) {
		started := sendWS(t, map[string]any{"action": "startThread", "label": "after-close-test", "rulebookName": rbName, "role": "owner"})
		require.Equal(t, "success", started["status"], "%v", started)
		tid := started["threadId"].(string)

		now := time.Now().UTC()
		rec := sendWS(t, map[string]any{
			"action":         "recordThreadEvent",
			"threadId":       tid,
			"stepName":       "start_idle",
			"idempotencyKey": "idle-1",
			"status":         "success",
			"type":           "step_completed",
			"startedAt":      now.Format(time.RFC3339Nano),
			"finishedAt":     now.Add(10 * time.Millisecond).Format(time.RFC3339Nano),
			"context":        map[string]string{"started": "true"},
		})
		require.Equal(t, "success", rec["status"], "%v", rec)

		assertClosedAndPQVerified(t, tid, 1, 1)
	})
}
