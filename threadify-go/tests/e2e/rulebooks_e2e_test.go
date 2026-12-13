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
	"threadify-go/shared/teams"
)

// TestCodeRulebooksEndToEnd exercises the full code rulebook lifecycle against a
// live local threadify-engine binary and the standalone threadify CLI binary:
// setup -> draft sync -> live guard -> status transitions -> imports & reach ->
// live WebSocket steps + waitFor -> Postgres archival -> pull & diff ->
// backtest with local import override & --fail-on -> reach confirmation -> 409 conflict.
func TestCodeRulebooksEndToEnd(t *testing.T) {
	cliBinary := os.Getenv("THREADIFY_E2E_CLI_BINARY")
	if cliBinary == "" {
		t.Skip("set THREADIFY_E2E_CLI_BINARY to test the threadify CLI against the live Engine")
	}
	cliBinary, err := filepath.Abs(cliBinary)
	require.NoError(t, err)
	_, err = os.Stat(cliBinary)
	require.NoError(t, err)

	dir := standaloneDirectory(t)
	v := viper.New()
	v.SetConfigFile(filepath.Join(dir, "config.yaml"))
	require.NoError(t, v.ReadInConfig())
	base := fmt.Sprintf("http://127.0.0.1:%d", v.GetInt("server.port"))
	wsBase := fmt.Sprintf("ws://127.0.0.1:%d/threads", v.GetInt("server.port"))

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, v.GetString("postgres.url"))
	require.NoError(t, err)
	defer pool.Close()

	// Seed company, service account, admin role, and temporary API key.
	company := v.GetString("registry.company_id")
	if company == "" {
		company = uuid.NewString()
	}
	account, keyID := uuid.NewString(), uuid.NewString()
	random := make([]byte, 32)
	_, err = rand.Read(random)
	require.NoError(t, err)
	apiKey := "td_" + base64.RawURLEncoding.EncodeToString(random)
	keyHash := sha256.Sum256([]byte(apiKey))

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, "INSERT INTO companies(id,name) VALUES($1,'Rulebook E2E') ON CONFLICT(id) DO NOTHING", company)
	require.NoError(t, err)
	defaultTeamID, err := teams.EnsureDefault(ctx, tx, company)
	require.NoError(t, err)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO service_accounts(id,company_id,team_id,name) VALUES($1,$2,$3,'Rulebook E2E SA')", []any{account, company, defaultTeamID}},
		{"INSERT INTO api_keys(id,service_account_id,company_id,key_hash,key_prefix,name,expires_at) VALUES($1,$2,$3,$4,$5,'Rulebook E2E Key',NOW()+interval '15 minutes')", []any{keyID, account, company, hex.EncodeToString(keyHash[:]), apiKey[:10]}},
		{"INSERT INTO user_roles(principal_id,principal_type,role_name,assigned_by) VALUES($1,'service_account','admin',$1),($1,'service_account','standard_service',$1)", []any{account}},
	} {
		_, err = tx.Exec(ctx, q.sql, q.args...)
		require.NoError(t, err)
	}
	require.NoError(t, tx.Commit(ctx))

	workDir := t.TempDir()
	cliConfig := filepath.Join(workDir, "cli.yaml")
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + workDir,
		"THREADIFY_CLI_CONFIG=" + cliConfig,
		"THREADIFY_API_KEY=" + apiKey,
		"THREADIFY_API_URL=" + base,
	}

	runCLI := func(cwd, stdin string, args ...string) (string, string, error) {
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cctx, cliBinary, args...)
		cmd.Dir = cwd
		cmd.Env = env
		cmd.Stdin = strings.NewReader(stdin)
		var out, errBuf bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &errBuf
		err := cmd.Run()
		return out.String(), errBuf.String(), err
	}

	httpClient := &http.Client{Timeout: 15 * time.Second}
	apiReq := func(method, path string, body any) (int, []byte) {
		var buf bytes.Buffer
		if body != nil {
			require.NoError(t, json.NewEncoder(&buf).Encode(body))
		}
		req, err := http.NewRequest(method, base+path, &buf)
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", apiKey)
		resp, err := httpClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, data
	}

	// 1. `threadify rule setup` downloads @threadify/rules types.
	out, stderr, err := runCLI(workDir, "", "rule", "setup")
	require.NoError(t, err, stderr)
	require.Contains(t, out, ".threadify/rules.d.ts")
	dtsBytes, err := os.ReadFile(filepath.Join(workDir, ".threadify/rules.d.ts"))
	require.NoError(t, err)
	require.Contains(t, string(dtsBytes), "RulebookOptions")

	// 2. Write local TypeScript rulebooks (payments, refunds importing payments, checkout pinned to payments@1).
	rbDir := filepath.Join(workDir, "threadify", "rulebooks")
	require.NoError(t, os.MkdirAll(rbDir, 0755))

	paymentsV1TS := `import { rulebook, buildRule } from "@threadify/rules";

export default rulebook("payments", [
  buildRule("positive amount", {
    on: "take_payment",
    severity: "critical",
    check({ step, violate }) {
      const amt: number = Number(step?.context.amount ?? 0);
      if (amt <= 0) violate("Payment amount must be positive");
    },
  }),
  buildRule("payment before shipping", {
    before: "ship_order",
    check({ thread, deny }) {
      if (!thread.succeeded("take_payment")) deny("Payment not completed yet");
    },
  }),
]);
`
	refundsTS := `import { rulebook, buildRule } from "@threadify/rules";

export default rulebook(
  "refunds",
  [
    buildRule("refund <= paid", {
      on: "issue_refund",
      severity: "critical",
      check({ thread, step, violate }) {
        const paid: number = Number(thread.step("take_payment")?.context.amount ?? 0);
        if (Number(step?.context.amount ?? 0) > paid) {
          violate("Refund exceeds paid amount");
        }
      },
    }),
    buildRule("receipt sent", {
      on: "$thread.*",
      severity: "minor",
      check({ thread, violate }) {
        if (!thread.has("send_receipt")) violate("No receipt was sent");
      },
    }),
  ],
  { imports: ["payments"] }
);
`
	checkoutTS := `import { rulebook } from "@threadify/rules";

export default rulebook("checkout", [], { imports: ["payments@1"] });
`
	paymentsPath := filepath.Join(rbDir, "payments.rulebook.ts")
	refundsPath := filepath.Join(rbDir, "refunds.rulebook.ts")
	checkoutPath := filepath.Join(rbDir, "checkout.rulebook.ts")
	require.NoError(t, os.WriteFile(paymentsPath, []byte(paymentsV1TS), 0644))
	require.NoError(t, os.WriteFile(refundsPath, []byte(refundsTS), 0644))
	require.NoError(t, os.WriteFile(checkoutPath, []byte(checkoutTS), 0644))

	// 3. `threadify rule sync` creates a Draft by default.
	out, stderr, err = runCLI(workDir, "", "rule", "sync", paymentsPath)
	require.NoError(t, err, stderr)
	require.Contains(t, out, "Uploaded payments v1 as a draft")

	// Connect WebSocket client and verify starting a live thread against draft-only `payments` is rejected.
	ws, _, err := websocket.DefaultDialer.Dial(wsBase, nil)
	require.NoError(t, err)
	defer ws.Close()
	wsSend := func(msg map[string]any) map[string]any {
		require.NoError(t, ws.WriteJSON(msg))
		for {
			var reply map[string]any
			require.NoError(t, ws.ReadJSON(&reply))
			if reply["action"] == msg["action"] || reply["action"] == "error" {
				return reply
			}
		}
	}
	connReply := wsSend(map[string]any{"action": "connect", "apiKey": apiKey, "serviceName": "e2e-svc", "subscribedEvents": []string{}})
	require.Equal(t, "success", connReply["status"], "%v", connReply)

	draftStart := wsSend(map[string]any{"action": "startThread", "label": "draft-check", "rulebookName": "payments", "role": "owner"})
	require.NotEqual(t, "success", draftStart["status"], "unpublished draft must not start live threads: %v", draftStart)
	require.Contains(t, fmt.Sprint(draftStart["message"]), "no live published version")

	// 4. Transition payments v1: draft -> testing -> live via Engine API.
	code, body := apiReq("POST", "/v1/rulebooks/payments/versions/1/status", map[string]string{"status": "testing"})
	require.Equal(t, 200, code, string(body))
	code, body = apiReq("POST", "/v1/rulebooks/payments/versions/1/status", map[string]string{"status": "live"})
	require.Equal(t, 200, code, string(body))

	// 5. Publish refunds (imports payments latest) and checkout (pinned payments@1).
	out, stderr, err = runCLI(workDir, "", "rule", "sync", refundsPath, "--publish", "--yes")
	require.NoError(t, err, stderr)
	require.Contains(t, out, "Published refunds v1 (live)")

	out, stderr, err = runCLI(workDir, "", "rule", "sync", checkoutPath, "--publish", "--yes")
	require.NoError(t, err, stderr)
	require.Contains(t, out, "Published checkout v1 (live)")

	// Verify GraphQL rulebookReach on payments reports 1 following latest (refunds) + 1 pinned (checkout@1).
	code, body = apiReq("POST", "/graphql", map[string]any{
		"query":     `query($name: String!) { rulebookReach(name: $name) { followingLatest { name } pinned { name } } }`,
		"variables": map[string]any{"name": "payments"},
	})
	require.Equal(t, 200, code, string(body))
	var reachResp struct {
		Data struct {
			RulebookReach struct {
				FollowingLatest []map[string]any `json:"followingLatest"`
				Pinned          []map[string]any `json:"pinned"`
			} `json:"rulebookReach"`
		} `json:"data"`
		Errors []map[string]any `json:"errors"`
	}
	require.NoError(t, json.Unmarshal(body, &reachResp))
	require.Empty(t, reachResp.Errors, string(body))
	require.Len(t, reachResp.Data.RulebookReach.FollowingLatest, 1)
	require.Equal(t, "refunds", reachResp.Data.RulebookReach.FollowingLatest[0]["name"])
	require.Len(t, reachResp.Data.RulebookReach.Pinned, 1)
	require.Equal(t, "checkout", reachResp.Data.RulebookReach.Pinned[0]["name"])

	// 6. Run live WebSocket threads under `refunds` (which composes `payments`):
	// Thread 1: waitFor ship_order DENIED by imported `payments` -> take_payment(150) -> waitFor ship_order ALLOWED -> issue_refund(100) -> complete (missing receipt).
	t1Reply := wsSend(map[string]any{
		"action": "startThread", "label": "order-1", "rulebookName": "refunds", "role": "owner",
		"refs": map[string]string{"tier": "enterprise", "order_id": "ORD-1"},
		"tags": []string{"checkout"},
	})
	require.Equal(t, "success", t1Reply["status"], "%v", t1Reply)
	t1ID := t1Reply["threadId"].(string)

	waitDenied := wsSend(map[string]any{"action": "can", "threadId": t1ID, "stepName": "ship_order", "invocationId": uuid.NewString(), "timeoutMs": 500})
	require.Equal(t, "denied", waitDenied["decision"], "imported payments rulebook must deny ship_order before payment: %v", waitDenied)

	nowISO := func() string { return time.Now().UTC().Format(time.RFC3339Nano) }
	rec1 := wsSend(map[string]any{
		"action": "recordThreadEvent", "threadId": t1ID, "stepName": "take_payment", "status": "success",
		"type": "managed", "actor": "owner", "startedAt": nowISO(), "finishedAt": nowISO(), "idempotencyKey": uuid.NewString(),
		"context": map[string]string{"amount": "150"},
	})
	require.Equal(t, "success", rec1["status"], "%v", rec1)

	// Wait briefly for async step validation + rule_steps append to complete before waitFor.
	shipInv := uuid.NewString()
	var lastWait map[string]any
	require.Eventually(t, func() bool {
		lastWait = wsSend(map[string]any{"action": "can", "threadId": t1ID, "stepName": "ship_order", "invocationId": shipInv, "timeoutMs": 500})
		return lastWait["decision"] == "allowed"
	}, 10*time.Second, 150*time.Millisecond, "ship_order should be allowed once take_payment succeeds; last reply: %v", lastWait)

	rec2 := wsSend(map[string]any{
		"action": "recordThreadEvent", "threadId": t1ID, "stepName": "issue_refund", "status": "success",
		"type": "managed", "actor": "owner", "startedAt": nowISO(), "finishedAt": nowISO(), "idempotencyKey": uuid.NewString(),
		"context": map[string]string{"amount": "100"},
	})
	require.Equal(t, "success", rec2["status"], "%v", rec2)
	end1 := wsSend(map[string]any{"action": "threadEnd", "threadId": t1ID, "status": "completed"})
	require.Equal(t, "success", end1["status"], "%v", end1)

	// Thread 2: take_payment(50) -> issue_refund(80) -> send_receipt -> complete.
	t2Reply := wsSend(map[string]any{
		"action": "startThread", "label": "order-2", "rulebookName": "refunds", "role": "owner",
		"refs": map[string]string{"tier": "enterprise", "order_id": "ORD-2"},
		"tags": []string{"checkout"},
	})
	require.Equal(t, "success", t2Reply["status"], "%v", t2Reply)
	t2ID := t2Reply["threadId"].(string)
	for _, ev := range []map[string]any{
		{"action": "recordThreadEvent", "threadId": t2ID, "stepName": "take_payment", "status": "success", "type": "managed", "actor": "owner", "startedAt": nowISO(), "finishedAt": nowISO(), "idempotencyKey": uuid.NewString(), "context": map[string]string{"amount": "50"}},
		{"action": "recordThreadEvent", "threadId": t2ID, "stepName": "issue_refund", "status": "success", "type": "managed", "actor": "owner", "startedAt": nowISO(), "finishedAt": nowISO(), "idempotencyKey": uuid.NewString(), "context": map[string]string{"amount": "80"}},
		{"action": "recordThreadEvent", "threadId": t2ID, "stepName": "send_receipt", "status": "success", "type": "managed", "actor": "owner", "startedAt": nowISO(), "finishedAt": nowISO(), "idempotencyKey": uuid.NewString(), "context": map[string]string{"channel": "email"}},
	} {
		r := wsSend(ev)
		require.Equal(t, "success", r["status"], "%v", r)
	}
	end2 := wsSend(map[string]any{"action": "threadEnd", "threadId": t2ID, "status": "completed"})
	require.Equal(t, "success", end2["status"], "%v", end2)
	_ = ws.Close()

	// Wait until Postgres archiver writes both threads and all 5 step_recorded activities.
	require.Eventually(t, func() bool {
		var threadsCount, stepsCount int
		_ = pool.QueryRow(ctx, "SELECT count(*) FROM threads WHERE id = ANY($1) AND status = 'completed'", []string{t1ID, t2ID}).Scan(&threadsCount)
		_ = pool.QueryRow(ctx, "SELECT count(*) FROM thread_activities WHERE thread_id = ANY($1) AND activity_type = 'step_recorded'", []string{t1ID, t2ID}).Scan(&stepsCount)
		return threadsCount == 2 && stepsCount == 5
	}, 20*time.Second, 200*time.Millisecond, "archived threads and step_recorded activities did not arrive in PostgreSQL")

	// 7. `threadify rule pull refunds` into a fresh workspace verifies TS source round-trip.
	pullDir := t.TempDir()
	out, stderr, err = runCLI(pullDir, "", "rule", "pull", "refunds")
	require.NoError(t, err, stderr)
	require.Contains(t, out, "Pulled refunds v1 (live)")
	pulledTS, err := os.ReadFile(filepath.Join(pullDir, "threadify", "rulebooks", "refunds.rulebook.ts"))
	require.NoError(t, err)
	require.Contains(t, string(pulledTS), `imports: ["payments"]`)

	// 8. Edit local payments.rulebook.ts to add `max amount` (> 100 violates), WITHOUT syncing.
	paymentsV2TS := strings.Replace(paymentsV1TS, "]);", `  buildRule("max amount", {
    on: "take_payment",
    severity: "major",
    check({ step, violate }) {
      if (Number(step?.context.amount ?? 0) > 100) violate("Amount exceeds 100");
    },
  }),
]);`, 1)
	require.NoError(t, os.WriteFile(paymentsPath, []byte(paymentsV2TS), 0644))

	// `threadify rule diff` shows the added rule and git-style diff.
	out, stderr, err = runCLI(workDir, "", "rule", "diff", paymentsPath)
	require.NoError(t, err, stderr)
	require.Contains(t, out, "Rules added:     max amount")
	require.Contains(t, out, "+  buildRule(\"max amount\"")

	// 9. `threadify rule test refunds.rulebook.ts` against real archived Postgres threads
	// automatically picks up the local unsynced `payments.rulebook.ts` override and trips `--fail-on`.
	out, _, err = runCLI(workDir, "", "rule", "test", refundsPath,
		"--rulebook", "refunds",
		"--ref", "tier=enterprise",
		"--step", "take_payment",
		"--tag", "checkout",
		"--since", "1h",
		"--fail-on", "new-violations>0",
	)
	require.Error(t, err, "expected --fail-on new-violations>0 to exit nonzero")
	require.Contains(t, out, "0 of 2 threads would pass, 2 would fail")
	require.Contains(t, out, "1 new, 0 resolved")
	require.Contains(t, out, "Using local imports: payments")
	require.Contains(t, out, "max amount")

	// 10. `threadify rule sync payments.rulebook.ts --publish` prompts with reach:
	// "n" cancels; "y" publishes v2 live.
	out, _, err = runCLI(workDir, "n\n", "rule", "sync", paymentsPath, "--publish")
	require.Error(t, err)
	require.Contains(t, out, "1 follow latest, 1 pinned")

	out, stderr, err = runCLI(workDir, "y\n", "rule", "sync", paymentsPath, "--publish")
	require.NoError(t, err, stderr)
	require.Contains(t, out, "Published payments v2 (live)")

	// 11. Stale lockfile conflict test: write baseVersion=1 into lockfile and try syncing v3 -> 409 Conflict with diff.
	lockPath := filepath.Join(workDir, ".threadify", "rulebooks.lock.json")
	lockBytes, err := os.ReadFile(lockPath)
	require.NoError(t, err)
	staleLock := strings.Replace(string(lockBytes), `"baseVersion": 2`, `"baseVersion": 1`, 1)
	require.NoError(t, os.WriteFile(lockPath, []byte(staleLock), 0644))
	require.NoError(t, os.WriteFile(paymentsPath, []byte(paymentsV2TS+"\n// stale edit\n"), 0644))

	out, stderr, err = runCLI(workDir, "", "rule", "sync", paymentsPath)
	require.Error(t, err, "stale baseVersion must be rejected with 409")
	require.Contains(t, stderr, "updated to v2")
	require.Contains(t, out, "+// stale edit")
}
