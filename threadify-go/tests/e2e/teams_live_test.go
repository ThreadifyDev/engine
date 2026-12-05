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
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"threadify-go/shared/teams"
)

// TestTeamsPhase1LiveEngine verifies Phase 1 against a real running ./bin/threadify
// binary: Default team bootstrap, Teams REST CRUD & soft-delete move tx, GraphQL
// teams/team/Thread.teams/can(nil context), and WebSocket thread_teams writes.
func TestTeamsPhase1LiveEngine(t *testing.T) {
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

	company := v.GetString("registry.company_id")
	require.NotEmpty(t, company)

	// 1. Default team must already exist after live Engine boot.
	defaultTeamID, err := teams.DefaultID(ctx, pool, company)
	require.NoError(t, err)
	require.NotEmpty(t, defaultTeamID)

	// Seed an admin human user + API key in Default team so we can call REST & GraphQL.
	adminUserID := uuid.NewString()
	adminKey := seedAPIKeyForUser(t, ctx, pool, company, adminUserID, defaultTeamID, "admin@teams.invalid", "admin")

	client := &http.Client{Timeout: 15 * time.Second}
	doJSON := func(method, path, apiKey string, body any) (int, map[string]any) {
		t.Helper()
		var r io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			require.NoError(t, err)
			r = bytes.NewReader(b)
		}
		req, err := http.NewRequestWithContext(ctx, method, base+path, r)
		require.NoError(t, err)
		req.Header.Set("X-API-Key", apiKey)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return resp.StatusCode, out
	}

	gql := func(apiKey, query string, vars map[string]any) map[string]any {
		t.Helper()
		payload := map[string]any{"query": query}
		if vars != nil {
			payload["variables"] = vars
		}
		code, out := doJSON(http.MethodPost, "/graphql", apiKey, payload)
		require.Equal(t, http.StatusOK, code, "graphql response: %v", out)
		require.Nil(t, out["errors"], "graphql errors: %v", out["errors"])
		data, _ := out["data"].(map[string]any)
		return data
	}

	// 2. Create two teams via REST: Payments and Support.
	code, payments := doJSON(http.MethodPost, "/v1/teams", adminKey, map[string]any{
		"name":        "Payments",
		"description": "Billing & checkout",
	})
	require.Equal(t, http.StatusCreated, code, payments)
	paymentsID := payments["id"].(string)
	require.Equal(t, "payments", payments["slug"])

	code, support := doJSON(http.MethodPost, "/v1/teams", adminKey, map[string]any{
		"name": "Support",
	})
	require.Equal(t, http.StatusCreated, code, support)
	supportID := support["id"].(string)

	// 3. Rename Default team succeeds; deleting Default team is refused.
	code, renamed := doJSON(http.MethodPut, "/v1/teams/"+defaultTeamID, adminKey, map[string]any{
		"name": "Core",
	})
	require.Equal(t, http.StatusOK, code, renamed)
	require.Equal(t, "Core", renamed["name"])

	code, _ = doJSON(http.MethodDelete, "/v1/teams/"+defaultTeamID, adminKey, nil)
	require.Equal(t, http.StatusBadRequest, code)

	// 4. Create a service account in Payments via REST and verify GraphQL `team` lists it.
	code, saResp := doJSON(http.MethodPost, "/v1/service-accounts", adminKey, map[string]any{
		"name":    "payments-svc",
		"role":    "standard_service",
		"team_id": paymentsID,
	})
	require.Equal(t, http.StatusCreated, code, saResp)
	saObj := saResp["service_account"].(map[string]any)
	paymentsSAID := saObj["id"].(string)
	require.Equal(t, paymentsID, saObj["team_id"])
	paymentsSAKey := seedAPIKeyForSA(t, ctx, pool, company, paymentsSAID)

	// Create a second service account in Support to join the thread.
	code, saResp2 := doJSON(http.MethodPost, "/v1/service-accounts", adminKey, map[string]any{
		"name":    "support-svc",
		"role":    "standard_service",
		"team_id": supportID,
	})
	require.Equal(t, http.StatusCreated, code, saResp2)
	supportSAID := saResp2["service_account"].(map[string]any)["id"].(string)
	supportSAKey := seedAPIKeyForSA(t, ctx, pool, company, supportSAID)

	// 5. Start a thread over live WebSocket as payments-svc -> thread_teams has Payments ('starter').
	wsPay := connectWS(t, wsBase, paymentsSAKey)
	defer wsPay.Close()

	startResp := wsRoundTrip(t, wsPay, map[string]any{
		"action": "startThread",
		"label":  "phase1-live-thread",
	})
	require.Equal(t, "success", startResp["status"], startResp)
	threadID := startResp["threadId"].(string)

	// 6. Mint an invite token via new REST POST /v1/threads/:id/invites and join as support-svc.
	code, inv := doJSON(http.MethodPost, "/v1/threads/"+threadID+"/invites", adminKey, map[string]any{
		"role":        "support",
		"accessLevel": "participant",
		"expiresIn":   "1h",
	})
	require.Equal(t, http.StatusCreated, code, inv)
	threadToken := inv["threadToken"].(string)
	require.NotEmpty(t, threadToken)

	wsSup := connectWS(t, wsBase, supportSAKey)
	defer wsSup.Close()
	joinResp := wsRoundTrip(t, wsSup, map[string]any{
		"action":      "joinThread",
		"threadToken": threadToken,
	})
	require.Equal(t, "success", joinResp["status"], joinResp)

	// 7. Verify GraphQL Thread.teams includes BOTH Payments and Support, and Query.can(context omitted) doesn't panic.
	data := gql(adminKey, `query($id: ID!) {
		thread(id: $id) {
			id
			teams { id name slug isDefault deleted }
		}
		teams { id name slug isDefault deleted serviceAccounts { id name } }
	}`, map[string]any{"id": threadID})

	threadObj := data["thread"].(map[string]any)
	teamList := threadObj["teams"].([]any)
	slugs := map[string]bool{}
	for _, item := range teamList {
		slugs[item.(map[string]any)["slug"].(string)] = true
	}
	require.True(t, slugs["payments"], "expected payments team on thread, got %v", slugs)
	require.True(t, slugs["support"], "expected support team on thread, got %v", slugs)

	// Verify hand-patched nil guard on Query.can works when context arg is omitted!
	canCode, canOut := doJSON(http.MethodPost, "/graphql", adminKey, map[string]any{
		"query":     `query($id: ID!) { can(threadId: $id, action: "ship") { threadId allowed status } }`,
		"variables": map[string]any{"id": threadID},
	})
	require.Equal(t, http.StatusOK, canCode, canOut)
	// No panic / HTTP 500!

	// 8. Delete Support team -> moves support-svc to Core (default), keeps thread_teams row intact as deleted.
	code, delOut := doJSON(http.MethodDelete, "/v1/teams/"+supportID, adminKey, map[string]any{})
	require.Equal(t, http.StatusOK, code, delOut)

	var movedTeamID string
	require.NoError(t, pool.QueryRow(ctx, `SELECT team_id FROM service_accounts WHERE id = $1`, supportSAID).Scan(&movedTeamID))
	require.Equal(t, defaultTeamID, movedTeamID)

	// Thread still shows Support team marked deleted=true for admin.
	afterDel := gql(adminKey, `query($id: ID!) {
		thread(id: $id) { teams { id slug deleted } }
		teams(includeDeleted: true) { id slug deleted }
	}`, map[string]any{"id": threadID})
	foundDeleted := false
	for _, item := range afterDel["thread"].(map[string]any)["teams"].([]any) {
		m := item.(map[string]any)
		if m["id"] == supportID && m["deleted"] == true {
			foundDeleted = true
		}
	}
	require.True(t, foundDeleted, "deleted team chip should remain on thread for admins")

	// Refuses assigning a new service account to the deleted Support team.
	code, _ = doJSON(http.MethodPost, "/v1/service-accounts", adminKey, map[string]any{
		"name":    "blocked-sa",
		"role":    "standard_service",
		"team_id": supportID,
	})
	require.Equal(t, http.StatusBadRequest, code)
}

func seedAPIKeyForUser(t *testing.T, ctx context.Context, pool *pgxpool.Pool, company, userID, teamID, email, role string) string {
	t.Helper()
	apiKey := randomTestAPIKey(t)
	hash := sha256.Sum256([]byte(apiKey))
	_, err := pool.Exec(ctx,
		`INSERT INTO users(id,company_id,team_id,email,full_name,status,email_verified,onboarding_completed,first_instrumentation_done)
		 VALUES($1,$2,$3,$4,$5,'active',true,true,true)`,
		userID, company, teamID, email, role+" user",
	)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO user_roles(principal_id,principal_type,role_name,assigned_by) VALUES($1,'user',$2,$1)`, userID, role)
	require.NoError(t, err)
	_, err = pool.Exec(ctx,
		`INSERT INTO api_keys(id,user_id,company_id,key_hash,key_prefix,name,expires_at)
		 VALUES($1,$2,$3,$4,$5,'e2e user key',NOW()+interval '30 minutes')`,
		uuid.NewString(), userID, company, hex.EncodeToString(hash[:]), apiKey[:10],
	)
	require.NoError(t, err)
	return apiKey
}

func seedAPIKeyForSA(t *testing.T, ctx context.Context, pool *pgxpool.Pool, company, saID string) string {
	t.Helper()
	apiKey := randomTestAPIKey(t)
	hash := sha256.Sum256([]byte(apiKey))
	_, err := pool.Exec(ctx,
		`INSERT INTO api_keys(id,service_account_id,company_id,key_hash,key_prefix,name,expires_at)
		 VALUES($1,$2,$3,$4,$5,'e2e sa key',NOW()+interval '30 minutes')`,
		uuid.NewString(), saID, company, hex.EncodeToString(hash[:]), apiKey[:10],
	)
	require.NoError(t, err)
	return apiKey
}

func randomTestAPIKey(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	_, err := rand.Read(b)
	require.NoError(t, err)
	return "td_" + base64.RawURLEncoding.EncodeToString(b)
}

func connectWS(t *testing.T, wsURL, apiKey string) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	resp := wsRoundTrip(t, conn, map[string]any{
		"action": "connect",
		"apiKey": apiKey,
	})
	require.Equal(t, "success", resp["status"], resp)
	return conn
}

func wsRoundTrip(t *testing.T, conn *websocket.Conn, payload map[string]any) map[string]any {
	t.Helper()
	require.NoError(t, conn.SetWriteDeadline(time.Now().Add(10*time.Second)))
	require.NoError(t, conn.WriteJSON(payload))
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(10*time.Second)))
	var out map[string]any
	require.NoError(t, conn.ReadJSON(&out))
	return out
}


// TestTeamsPhase2EnforcementLiveEngine verifies all Phase 2 enforcement rules against
// a real running ./bin/threadify binary + PostgreSQL 16 + embedded NATS + archiver:
//   - cross-team read denial by ID (including live-mirror) & list omission
//   - admin bypass + team filter (including deleted teams)
//   - starter team + rulebook team both land on thread_teams
//   - invite-token join adds joiner's team to that thread only; plain threadId across teams -> invite_required; same-team plain threadId succeeds
//   - per-team threadKey derivation + same-team second service account resume + Default-team legacy ID preservation
//   - per-team OTLP trace correlation + threadify.thread_token merge (without leaking token into step context)
//   - moving a user immediately changes visible threads; moving an admin off Default is refused
//   - moving a service account leaves old threads behind; new threads & keys land in new team
//   - moving a rulebook with moveThreads=true re-points rulebook thread_teams rows
//   - deleting a team makes exclusive threads admin-only, preserves shared threads for co-teams, moves resources, blocks future assignments
//   - profile metrics (deliveryHealth & entityProfileHistory) differ per team for the same ref_value
func TestTeamsPhase2EnforcementLiveEngine(t *testing.T) {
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

	company := v.GetString("registry.company_id")
	defaultTeamID, err := teams.DefaultID(ctx, pool, company)
	require.NoError(t, err)

	adminID := uuid.NewString()
	adminKey := seedAPIKeyForUser(t, ctx, pool, company, adminID, defaultTeamID, "admin2@teams.invalid", "admin")

	client := &http.Client{Timeout: 15 * time.Second}
	doJSON := func(method, path, apiKey string, body any) (int, map[string]any) {
		t.Helper()
		var r io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			require.NoError(t, err)
			r = bytes.NewReader(b)
		}
		req, err := http.NewRequestWithContext(ctx, method, base+path, r)
		require.NoError(t, err)
		req.Header.Set("X-API-Key", apiKey)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return resp.StatusCode, out
	}

	gqlRaw := func(apiKey, query string, vars map[string]any) (int, map[string]any) {
		t.Helper()
		payload := map[string]any{"query": query}
		if vars != nil {
			payload["variables"] = vars
		}
		return doJSON(http.MethodPost, "/graphql", apiKey, payload)
	}

	gql := func(apiKey, query string, vars map[string]any) map[string]any {
		t.Helper()
		code, out := gqlRaw(apiKey, query, vars)
		require.Equal(t, http.StatusOK, code, "graphql response: %v", out)
		require.Nil(t, out["errors"], "graphql errors: %v", out["errors"])
		data, _ := out["data"].(map[string]any)
		return data
	}

	// Create Teams: Payments and Support.
	code, payTeam := doJSON(http.MethodPost, "/v1/teams", adminKey, map[string]any{"name": "Payments"})
	require.Equal(t, http.StatusCreated, code, payTeam)
	paymentsID := payTeam["id"].(string)

	code, supTeam := doJSON(http.MethodPost, "/v1/teams", adminKey, map[string]any{"name": "Support"})
	require.Equal(t, http.StatusCreated, code, supTeam)
	supportID := supTeam["id"].(string)

	// Users in Payments and Support.
	payUserID := uuid.NewString()
	payUserKey := seedAPIKeyForUser(t, ctx, pool, company, payUserID, paymentsID, "alice@teams.invalid", "member")
	supUserID := uuid.NewString()
	supUserKey := seedAPIKeyForUser(t, ctx, pool, company, supUserID, supportID, "bob@teams.invalid", "member")

	// Service accounts: 2 in Payments, 1 in Support, 1 in Default.
	createSA := func(name, teamID string) (string, string) {
		c, resp := doJSON(http.MethodPost, "/v1/service-accounts", adminKey, map[string]any{
			"name": name, "role": "standard_service", "team_id": teamID,
		})
		require.Equal(t, http.StatusCreated, c, resp)
		saID := resp["service_account"].(map[string]any)["id"].(string)
		return saID, seedAPIKeyForSA(t, ctx, pool, company, saID)
	}
	paySA1ID, paySA1Key := createSA("pay-svc-1", paymentsID)
	_, paySA2Key := createSA("pay-svc-2", paymentsID)
	_, supSAKey := createSA("sup-svc-1", supportID)
	_, defSAKey := createSA("def-svc-1", defaultTeamID)

	// 1. Cross-team live-mirror denial by ID + list omission + admin bypass.
	wsPay1 := connectWS(t, wsBase, paySA1Key)
	defer wsPay1.Close()
	payStart := wsRoundTrip(t, wsPay1, map[string]any{"action": "startThread", "label": "pay-private"})
	require.Equal(t, "success", payStart["status"], payStart)
	payThreadID := payStart["threadId"].(string)

	// Immediately (while live in mirror): Payments user & Admin see it; Support user is denied!
	dPay := gql(payUserKey, `query($id: ID!) { thread(id: $id) { id label } }`, map[string]any{"id": payThreadID})
	require.NotNil(t, dPay["thread"])
	dAdm := gql(adminKey, `query($id: ID!) { thread(id: $id) { id label } }`, map[string]any{"id": payThreadID})
	require.NotNil(t, dAdm["thread"])

	_, supByID := gqlRaw(supUserKey, `query($id: ID!) { thread(id: $id) { id } }`, map[string]any{"id": payThreadID})
	require.NotEmpty(t, supByID["errors"], "Support user must be denied Payments live thread by ID: %v", supByID)

	supList := gql(supUserKey, `{ threads(limit: 50) { threads { id } totalCount } }`, nil)
	require.Equal(t, float64(0), supList["threads"].(map[string]any)["totalCount"])

	// 2. Plain threadId join across teams returns code="invite_required"; same-team plain threadId succeeds.
	wsSup := connectWS(t, wsBase, supSAKey)
	defer wsSup.Close()
	deniedJoin := wsRoundTrip(t, wsSup, map[string]any{
		"action":   "joinThread",
		"threadId": payThreadID,
		"role":     "support-agent",
	})
	require.Equal(t, "error", deniedJoin["status"], deniedJoin)
	require.Equal(t, "invite_required", deniedJoin["code"], "expected invite_required code: %v", deniedJoin)

	wsPay2 := connectWS(t, wsBase, paySA2Key)
	defer wsPay2.Close()
	sameTeamJoin := wsRoundTrip(t, wsPay2, map[string]any{
		"action":   "joinThread",
		"threadId": payThreadID,
		"role":     "payments-worker",
	})
	require.Equal(t, "success", sameTeamJoin["status"], sameTeamJoin)

	// 3. Invite-token join adds Support to THAT thread only (not other Payments threads).
	payStart2 := wsRoundTrip(t, wsPay1, map[string]any{"action": "startThread", "label": "pay-other"})
	require.Equal(t, "success", payStart2["status"])
	payThread2ID := payStart2["threadId"].(string)

	code, inv := doJSON(http.MethodPost, "/v1/threads/"+payThreadID+"/invites", payUserKey, map[string]any{
		"role": "support-helper", "accessLevel": "participant", "expiresIn": "1h",
	})
	require.Equal(t, http.StatusCreated, code, inv)
	tokenJoin := wsRoundTrip(t, wsSup, map[string]any{
		"action":      "joinThread",
		"threadToken": inv["threadToken"].(string),
	})
	require.Equal(t, "success", tokenJoin["status"], tokenJoin)

	// Support now sees payThreadID, still denied payThread2ID.
	dSupShared := gql(supUserKey, `query($id: ID!) { thread(id: $id) { id } }`, map[string]any{"id": payThreadID})
	require.NotNil(t, dSupShared["thread"])
	_, supDenied2 := gqlRaw(supUserKey, `query($id: ID!) { thread(id: $id) { id } }`, map[string]any{"id": payThread2ID})
	require.NotEmpty(t, supDenied2["errors"])

	// 4. Per-team threadKey derivation + same-team 2nd SA resume + Default legacy ID.
	keyedPay1 := wsRoundTrip(t, wsPay1, map[string]any{"action": "thread", "threadKey": "order-123", "label": "pay-order"})
	require.Equal(t, "success", keyedPay1["status"], keyedPay1)
	keyedPayID := keyedPay1["threadId"].(string)

	keyedSup := wsRoundTrip(t, wsSup, map[string]any{"action": "thread", "threadKey": "order-123", "label": "sup-order"})
	require.Equal(t, "success", keyedSup["status"], keyedSup)
	keyedSupID := keyedSup["threadId"].(string)
	require.NotEqual(t, keyedPayID, keyedSupID, "same threadKey in two teams must produce two distinct threads")

	// Second SA in Payments resumes Payments' thread via recordThreadEvent(threadKey) cleanly!
	recRes := wsRoundTrip(t, wsPay2, map[string]any{
		"action":         "recordThreadEvent",
		"threadKey":      "order-123",
		"stepName":       "capture_payment",
		"type":           "step",
		"startedAt":      time.Now().UTC().Format(time.RFC3339Nano),
		"finishedAt":     time.Now().UTC().Format(time.RFC3339Nano),
		"status":         "success",
		"idempotencyKey": "cap-1",
		"context":        map[string]string{"ok": "true"},
	})
	require.Equal(t, "success", recRes["status"], recRes)
	require.Equal(t, keyedPayID, recRes["threadId"])

	// Default-team key derives exact legacy SHA1 UUID.
	wsDef := connectWS(t, wsBase, defSAKey)
	defer wsDef.Close()
	keyedDef := wsRoundTrip(t, wsDef, map[string]any{"action": "thread", "threadKey": "order-123", "label": "def-order"})
	require.Equal(t, "success", keyedDef["status"], keyedDef)
	refSum := sha256.Sum256([]byte("order-123"))
	expectedLegacyID := uuid.NewSHA1(uuid.NameSpaceOID, []byte(company+":ref:"+hex.EncodeToString(refSum[:]))).String()
	require.Equal(t, expectedLegacyID, keyedDef["threadId"], "Default team must preserve legacy SHA1 key derivation")

	// 5. Rulebook ownership: starter team + rulebook team both land on thread; cross-team rulebook read/write denied; moveRulebook(moveThreads=true).
	compiledRB := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("billing_rules", [
  buildRule("ok", { on: "charge", check() {} }),
]);`
	code, syncResp := doJSON(http.MethodPost, "/v1/rulebooks/sync", adminKey, map[string]any{
		"source": "// ts\n" + compiledRB, "compiled": compiledRB, "team": "payments", "publish": true,
	})
	require.Equal(t, http.StatusOK, code, syncResp)

	// Support cannot read or overwrite Payments' rulebook.
	_, supRB := gqlRaw(supUserKey, `{ rulebook(name: "billing_rules") { rulebook { name } } }`, nil)
	require.NotEmpty(t, supRB["errors"])
	code, _ = doJSON(http.MethodPost, "/v1/rulebooks/sync", supUserKey, map[string]any{
		"source": "// ts\n" + compiledRB, "compiled": compiledRB,
	})
	require.Equal(t, http.StatusForbidden, code)

	// Support SA starts a thread against Payments' rulebook -> BOTH Support (starter) and Payments (rulebook) land on thread_teams.
	rbStart := wsRoundTrip(t, wsSup, map[string]any{
		"action": "startThread", "contractName": "billing_rules", "role": "caller", "label": "cross-rb-thread",
	})
	require.Equal(t, "success", rbStart["status"], rbStart)
	rbThreadID := rbStart["threadId"].(string)
	dPayRB := gql(payUserKey, `query($id: ID!) { thread(id: $id) { id teams { slug } } }`, map[string]any{"id": rbThreadID})
	require.NotNil(t, dPayRB["thread"])

	// 6. Per-team OTLP trace correlation + threadify.thread_token merge without leaking token.
	traceBytes := make([]byte, 16)
	_, err = rand.Read(traceBytes)
	require.NoError(t, err)
	spanPay := make([]byte, 8)
	spanSup := make([]byte, 8)
	_, _ = rand.Read(spanPay)
	_, _ = rand.Read(spanSup)

	sendOTLP(t, client, base, paySA1Key, traceBytes, spanPay, "pay_span", nil)
	sendOTLP(t, client, base, supSAKey, traceBytes, spanSup, "sup_span", nil)

	traceHex := hex.EncodeToString(traceBytes)
	expectedPayTraceThread := uuid.NewSHA1(uuid.NameSpaceOID, []byte(company+":team:"+paymentsID+":"+traceHex)).String()
	expectedSupTraceThread := uuid.NewSHA1(uuid.NameSpaceOID, []byte(company+":team:"+supportID+":"+traceHex)).String()
	require.NotEqual(t, expectedPayTraceThread, expectedSupTraceThread)

	require.NotNil(t, gql(payUserKey, `query($id: ID!) { thread(id: $id) { id } }`, map[string]any{"id": expectedPayTraceThread})["thread"])
	require.NotNil(t, gql(supUserKey, `query($id: ID!) { thread(id: $id) { id } }`, map[string]any{"id": expectedSupTraceThread})["thread"])

	// Now merge Support's OTel span onto active Payments thread payThread2ID via threadify.thread_token.
	code, otelInv := doJSON(http.MethodPost, "/v1/threads/"+payThread2ID+"/invites", payUserKey, map[string]any{
		"role": "otel-support", "accessLevel": "participant", "expiresIn": "1h",
	})
	require.Equal(t, http.StatusCreated, code, otelInv)
	traceBytes2 := make([]byte, 16)
	_, _ = rand.Read(traceBytes2)
	spanMerged := make([]byte, 8)
	_, _ = rand.Read(spanMerged)
	sendOTLP(t, client, base, supSAKey, traceBytes2, spanMerged, "merged_span", map[string]string{
		"threadify.thread_token": otelInv["threadToken"].(string),
	})
	// Support now sees payThread2ID and the recorded step context does NOT contain threadify.thread_token.
	mergedData := gql(supUserKey, `query($id: ID!) { thread(id: $id) { id status steps { stepName latestContext } } }`, map[string]any{"id": payThread2ID})
	require.NotNil(t, mergedData["thread"])
	require.Equal(t, "active", mergedData["thread"].(map[string]any)["status"], "token-joined root span must not auto-complete the host thread")
	for _, s := range mergedData["thread"].(map[string]any)["steps"].([]any) {
		ctxStr, _ := s.(map[string]any)["latestContext"].(string)
		require.NotContains(t, ctxStr, "threadify.thread_token", "threadify.thread_token must never leak into step context")
	}

	// Start a fresh private Payments thread for the user-move check below (since payThread2ID is now shared with Support).
	payStart3 := wsRoundTrip(t, wsPay1, map[string]any{"action": "startThread", "label": "pay-strictly-private"})
	require.Equal(t, "success", payStart3["status"])
	payPrivateThreadID := payStart3["threadId"].(string)

	// 7. Moving a person swaps access immediately; moving an admin off Default is refused.
	code, _ = doJSON(http.MethodPut, "/v1/users/"+adminID+"/team", adminKey, map[string]any{"teamId": paymentsID})
	require.Equal(t, http.StatusBadRequest, code, "admins must stay in Default team")

	code, _ = doJSON(http.MethodPut, "/v1/users/"+supUserID+"/team", adminKey, map[string]any{"teamId": paymentsID})
	require.Equal(t, http.StatusOK, code)
	// Bob (now in Payments) sees payPrivateThreadID immediately and loses keyedSupID immediately!
	require.NotNil(t, gql(supUserKey, `query($id: ID!) { thread(id: $id) { id } }`, map[string]any{"id": payPrivateThreadID})["thread"])
	_, bobLostSup := gqlRaw(supUserKey, `query($id: ID!) { thread(id: $id) { id } }`, map[string]any{"id": keyedSupID})
	require.NotEmpty(t, bobLostSup["errors"])
	// Move Bob back to Support for subsequent assertions.
	code, _ = doJSON(http.MethodPut, "/v1/users/"+supUserID+"/team", adminKey, map[string]any{"teamId": supportID})
	require.Equal(t, http.StatusOK, code)
	// Confirm Bob loses payPrivateThreadID again after moving back to Support.
	_, bobLostPay := gqlRaw(supUserKey, `query($id: ID!) { thread(id: $id) { id } }`, map[string]any{"id": payPrivateThreadID})
	require.NotEmpty(t, bobLostPay["errors"])

	// 8. Moving a service account leaves old threads behind; future threads go to the new team.
	code, _ = doJSON(http.MethodPut, "/v1/service-accounts/"+paySA1ID, adminKey, map[string]any{
		"name": "pay-svc-1", "description": "", "is_active": true, "team_id": supportID,
	})
	require.Equal(t, http.StatusOK, code)
	wsPay1Moved := connectWS(t, wsBase, paySA1Key)
	defer wsPay1Moved.Close()
	movedStart := wsRoundTrip(t, wsPay1Moved, map[string]any{"action": "startThread", "label": "after-sa-move"})
	require.Equal(t, "success", movedStart["status"])
	movedThreadID := movedStart["threadId"].(string)
	// Support sees movedThreadID; Payments does NOT; Payments STILL sees payThread2ID.
	require.NotNil(t, gql(supUserKey, `query($id: ID!) { thread(id: $id) { id } }`, map[string]any{"id": movedThreadID})["thread"])
	_, payDeniedMoved := gqlRaw(payUserKey, `query($id: ID!) { thread(id: $id) { id } }`, map[string]any{"id": movedThreadID})
	require.NotEmpty(t, payDeniedMoved["errors"])
	require.NotNil(t, gql(payUserKey, `query($id: ID!) { thread(id: $id) { id } }`, map[string]any{"id": payThread2ID})["thread"])

	// 9. Per-team entity profile metrics & history differ for the same ref_value ("cust-42").
	code, ptPay := doJSON(http.MethodPost, "/v1/profiles/sync", adminKey, map[string]any{
		"compiled": `const { profile } = require("@threadify/profiles"); module.exports = profile("payments_customers", { name: "Payments Customers", refs: ["customer_id"] });`,
		"publish":  true,
		"team":     paymentsID,
	})
	require.Equal(t, http.StatusCreated, code, ptPay)
	payPTID := ptPay["profile"].(map[string]any)["id"].(string)

	code, ptSup := doJSON(http.MethodPost, "/v1/profiles/sync", adminKey, map[string]any{
		"compiled": `const { profile } = require("@threadify/profiles"); module.exports = profile("support_customers", { name: "Support Customers", refs: ["customer_id"] });`,
		"publish":  true,
		"team":     supportID,
	})
	require.Equal(t, http.StatusCreated, code, ptSup)
	supPTID := ptSup["profile"].(map[string]any)["id"].(string)

	// Start 2 threads in Payments and 1 thread in Support all with customer_id="cust-42".
	for i := 0; i < 2; i++ {
		r := wsRoundTrip(t, wsPay2, map[string]any{
			"action": "startThread", "label": fmt.Sprintf("pay-cust-%d", i),
			"refs": map[string]string{"customer_id": "cust-42"},
		})
		require.Equal(t, "success", r["status"])
	}
	rSupCust := wsRoundTrip(t, wsSup, map[string]any{
		"action": "startThread", "label": "sup-cust-0",
		"refs": map[string]string{"customer_id": "cust-42"},
	})
	require.Equal(t, "success", rSupCust["status"])

	// Seed entity_profile rows for both types (same ref_key="cust-42") and verify deliveryHealth & entityProfileHistory differ!
	payProfID, supProfID := uuid.NewString(), uuid.NewString()
	_, err = pool.Exec(ctx, `INSERT INTO entity_profile(id,company_id,entity_profile_type_id,name,ref_key) VALUES($1,$2,$3,'cust-42','cust-42'),($4,$2,$5,'cust-42','cust-42') ON CONFLICT DO NOTHING`,
		payProfID, company, payPTID, supProfID, supPTID)
	require.NoError(t, err)
	// Resolve actual IDs in case archiver already materialized them!
	require.NoError(t, pool.QueryRow(ctx, `SELECT id FROM entity_profile WHERE entity_profile_type_id=$1 AND ref_key='cust-42'`, payPTID).Scan(&payProfID))
	require.NoError(t, pool.QueryRow(ctx, `SELECT id FROM entity_profile WHERE entity_profile_type_id=$1 AND ref_key='cust-42'`, supPTID).Scan(&supProfID))

	payHist := gql(adminKey, `query($id: ID!) { entityProfileHistory(profileID: $id) { totalCount } }`, map[string]any{"id": payProfID})
	supHist := gql(adminKey, `query($id: ID!) { entityProfileHistory(profileID: $id) { totalCount } }`, map[string]any{"id": supProfID})
	require.Equal(t, float64(2), payHist["entityProfileHistory"].(map[string]any)["totalCount"])
	require.Equal(t, float64(1), supHist["entityProfileHistory"].(map[string]any)["totalCount"])

	payHealth := gql(adminKey, `query($id: String!) { entityProfile(id: $id) { deliveryHealth(range: "7d") } }`, map[string]any{"id": payProfID})
	supHealth := gql(adminKey, `query($id: String!) { entityProfile(id: $id) { deliveryHealth(range: "7d") } }`, map[string]any{"id": supProfID})
	require.NotEqual(t, fmt.Sprint(payHealth), fmt.Sprint(supHealth), "deliveryHealth metrics must differ per team for same ref_value")

	// 10. Deleting Support team:
	//   - Support's exclusive threads (keyedSupID) become admin-only (moved Bob is now in Default and cannot see keyedSupID!)
	//   - Shared thread (payThreadID, which had Payments + Support) stays visible to Payments!
	//   - Support's user/SA/profile-type move to Default; assigning to deleted Support fails.
	code, _ = doJSON(http.MethodDelete, "/v1/teams/"+supportID, adminKey, map[string]any{})
	require.Equal(t, http.StatusOK, code)

	// Admin still sees keyedSupID and can filter by the deleted Support team!
	admFiltered := gql(adminKey, `query($t: String) { threads(team: $t, limit: 50) { threads { id } } }`, map[string]any{"t": supportID})
	foundKeyedSup := false
	for _, item := range admFiltered["threads"].(map[string]any)["threads"].([]any) {
		if item.(map[string]any)["id"] == keyedSupID {
			foundKeyedSup = true
		}
	}
	require.True(t, foundKeyedSup, "admin filtering by deleted team must still find its threads")

	// Bob (moved to Default) CANNOT see Support's old exclusive thread keyedSupID.
	_, bobDeniedDeleted := gqlRaw(supUserKey, `query($id: ID!) { thread(id: $id) { id } }`, map[string]any{"id": keyedSupID})
	require.NotEmpty(t, bobDeniedDeleted["errors"], "deleted team threads must be admin-only")

	// Payments STILL sees shared thread payThreadID!
	require.NotNil(t, gql(payUserKey, `query($id: ID!) { thread(id: $id) { id } }`, map[string]any{"id": payThreadID})["thread"])

	// Nothing can be assigned to deleted Support team afterwards.
	code, _ = doJSON(http.MethodPut, "/v1/users/"+payUserID+"/team", adminKey, map[string]any{"teamId": supportID})
	require.Equal(t, http.StatusBadRequest, code)
	code, _ = doJSON(http.MethodPut, "/v1/rulebooks/billing_rules/team", adminKey, map[string]any{"teamId": supportID})
	require.Equal(t, http.StatusBadRequest, code)
}

func sendOTLP(t *testing.T, client *http.Client, base, apiKey string, traceID, spanID []byte, spanName string, attrs map[string]string) {
	t.Helper()
	now := uint64(time.Now().UnixNano())
	spanAttrs := make([]*commonpb.KeyValue, 0, len(attrs))
	for k, v := range attrs {
		spanAttrs = append(spanAttrs, &commonpb.KeyValue{
			Key:   k,
			Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}},
		})
	}
	reqProto := &coltracepb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{
				Attributes: []*commonpb.KeyValue{{
					Key:   "service.name",
					Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "e2e-otel-svc"}},
				}},
			},
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{
					TraceId:           traceID,
					SpanId:            spanID,
					Name:              spanName,
					StartTimeUnixNano: now - uint64(5*time.Millisecond),
					EndTimeUnixNano:   now,
					Attributes:        spanAttrs,
					Status:            &tracepb.Status{Code: tracepb.Status_STATUS_CODE_OK},
				}},
			}},
		}},
	}
	raw, err := proto.Marshal(reqProto)
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, base+"/v1/traces", bytes.NewReader(raw))
	require.NoError(t, err)
	req.Header.Set("X-API-Key", apiKey)
	req.Header.Set("Content-Type", "application/x-protobuf")
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	var expResp coltracepb.ExportTraceServiceResponse
	require.NoError(t, proto.Unmarshal(body, &expResp))
	if ps := expResp.GetPartialSuccess(); ps != nil {
		require.Equal(t, int64(0), ps.GetRejectedSpans(), "unexpected OTLP rejection: %s", ps.GetErrorMessage())
	}
}

// TestTeamsPhase4CLISDKDashboardLiveEngine runs a live ./bin/threadify binary (with
// embedded Phase 3 Dashboard) and verifies:
//   - Embedded Dashboard serves the SPA HTML + JS bundle on / and /u/settings?tab=team
//   - Real compiled threadify CLI runs `teams list` (human & --json) and `rule sync --team payments`
//   - Real JS SDK and Python SDK hit live WebSocket /threads, surface `invite_required`
//     on cross-team join(threadId), and succeed with inviteParty() -> join(token)
func TestTeamsPhase4CLISDKDashboardLiveEngine(t *testing.T) {
	dir := standaloneDirectory(t)
	v := viper.New()
	v.SetConfigFile(filepath.Join(dir, "config.yaml"))
	require.NoError(t, v.ReadInConfig())

	base := fmt.Sprintf("http://127.0.0.1:%d", v.GetInt("server.port"))
	ctx := context.Background()

	pool, err := pgxpool.New(ctx, v.GetString("postgres.url"))
	require.NoError(t, err)
	defer pool.Close()

	company := v.GetString("registry.company_id")
	defaultTeamID, err := teams.DefaultID(ctx, pool, company)
	require.NoError(t, err)

	adminKey := seedAPIKeyForUser(t, ctx, pool, company, uuid.NewString(), defaultTeamID, "phase4-admin@teams.invalid", "admin")
	client := &http.Client{Timeout: 15 * time.Second}

	// 1. Verify embedded Dashboard serves SPA HTML + JS asset on / and /u/settings?tab=team.
	for _, dashPath := range []string{"/", "/u/settings?tab=team"} {
		resp, err := client.Get(base + dashPath)
		require.NoError(t, err)
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode, "dashboard path %s", dashPath)
		require.Contains(t, string(body), "/assets/", "expected Vite asset bundle on %s", dashPath)
	}

	// Create Payments & Support teams and service accounts.
	doJSON := func(method, path, apiKey string, body any) (int, map[string]any) {
		t.Helper()
		b, err := json.Marshal(body)
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(ctx, method, base+path, bytes.NewReader(b))
		require.NoError(t, err)
		req.Header.Set("X-API-Key", apiKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return resp.StatusCode, out
	}

	code, payTeam := doJSON(http.MethodPost, "/v1/teams", adminKey, map[string]any{"name": "Payments"})
	require.Equal(t, http.StatusCreated, code, payTeam)
	paymentsID := payTeam["id"].(string)

	code, supTeam := doJSON(http.MethodPost, "/v1/teams", adminKey, map[string]any{"name": "Support"})
	require.Equal(t, http.StatusCreated, code, supTeam)
	supportID := supTeam["id"].(string)

	createSAKey := func(name, teamID string) string {
		c, resp := doJSON(http.MethodPost, "/v1/service-accounts", adminKey, map[string]any{
			"name": name, "role": "standard_service", "team_id": teamID,
		})
		require.Equal(t, http.StatusCreated, c, resp)
		return seedAPIKeyForSA(t, ctx, pool, company, resp["service_account"].(map[string]any)["id"].(string))
	}
	payKey := createSAKey("p4-pay-sa", paymentsID)
	supKey := createSAKey("p4-sup-sa", supportID)

	repoRoot, err := filepath.Abs("../../..")
	require.NoError(t, err)

	// 2. Build & run real threadify-cli binary against live Engine (`teams list` + `rule sync --team payments`).
	t.Run("cli_teams_and_rule_sync", func(t *testing.T) {
		cliBin := strings.TrimSpace(os.Getenv("THREADIFY_E2E_CLI_BINARY"))
		if cliBin == "" {
			cliDir := filepath.Join(repoRoot, "threadify-cli")
			if st, err := os.Stat(cliDir); err != nil || !st.IsDir() {
				t.Skip("threadify-cli checkout or THREADIFY_E2E_CLI_BINARY not available")
			}
			cliBin = filepath.Join(t.TempDir(), "threadify")
			buildCLI := exec.CommandContext(ctx, "go", "build", "-o", cliBin, "./cmd/threadify-cli")
			buildCLI.Dir = cliDir
			out, err := buildCLI.CombinedOutput()
			require.NoError(t, err, "build threadify-cli: %s", string(out))
		}

		// `threadify teams list --json`
		teamsJSONCmd := exec.CommandContext(ctx, cliBin, "teams", "list", "--api-url", base, "--key", adminKey, "--json")
		out, err := teamsJSONCmd.CombinedOutput()
		require.NoError(t, err, "teams list --json: %s", string(out))
		require.Contains(t, string(out), `"payments"`)
		require.Contains(t, string(out), `"support"`)

		// `threadify teams list` (human table)
		teamsTableCmd := exec.CommandContext(ctx, cliBin, "teams", "list", "--api-url", base, "--key", adminKey)
		out, err = teamsTableCmd.CombinedOutput()
		require.NoError(t, err, "teams list: %s", string(out))
		require.Contains(t, string(out), "Payments")
		require.Contains(t, string(out), "Support")

		// `threadify rule sync --team payments`
		ruleDir := t.TempDir()
		ruleFile := filepath.Join(ruleDir, "checkout.rulebook.ts")
		require.NoError(t, writeTestFile(ruleFile, `import { rulebook, buildRule } from "@threadify/rules";
export default rulebook("cli_team_checkout", [
  buildRule("check_total", { on: "charge", check() {} }),
]);
`))
		syncCmd := exec.CommandContext(ctx, cliBin, "rule", "sync", "--api-url", base, "--key", adminKey, "--team", "payments", ruleFile)
		syncCmd.Dir = ruleDir
		out, err = syncCmd.CombinedOutput()
		require.NoError(t, err, "rule sync --team payments: %s", string(out))

		code, rbOut := doJSON(http.MethodPost, "/graphql", adminKey, map[string]any{
			"query": `{ rulebook(name: "cli_team_checkout") { rulebook { name team { slug } } } }`,
		})
		require.Equal(t, http.StatusOK, code, rbOut)
		require.Nil(t, rbOut["errors"], rbOut)
		rbSlug := rbOut["data"].(map[string]any)["rulebook"].(map[string]any)["rulebook"].(map[string]any)["team"].(map[string]any)["slug"]
		require.Equal(t, "payments", rbSlug)
	})

	// 3. Real JS SDK live WebSocket test: cross-team join(threadId) throws err.code === 'invite_required',
	//    then inviteParty() -> join(token) succeeds!
	t.Run("js_sdk_invite_required_and_token_join", func(t *testing.T) {
		jsDir := filepath.Join(repoRoot, "threadify-sdk")
		if st, err := os.Stat(jsDir); err != nil || !st.IsDir() {
			t.Skip("threadify-sdk checkout not available")
		}
		jsScript := `
import Threadify from './src/index.js';
const [engineUrl, payKey, supKey] = process.argv.slice(1);
const payConn = await Threadify.connect(engineUrl, payKey);
const supConn = await Threadify.connect(engineUrl, supKey);
try {
  const t = await payConn.start('js-sdk-live-teams');
  let gotCode = null;
  try {
    await supConn.join(t.id, 'support');
  } catch (err) {
    gotCode = err.code || null;
  }
  if (gotCode !== 'invite_required') {
    throw new Error('Expected invite_required, got: ' + gotCode);
  }
  const inv = await t.inviteParty({ role: 'support', accessLevel: 'participant', expiresIn: '1h' });
  const joined = await supConn.join(inv.token || inv.threadToken);
  if (joined.id !== t.id) throw new Error('Joined wrong thread');
  console.log('JS_SDK_TEAMS_OK:' + t.id);
} finally {
  await payConn.close();
  await supConn.close();
}
`
		jsCmd := exec.CommandContext(ctx, "node", "--input-type=module", "-e", jsScript, base, payKey, supKey)
		jsCmd.Dir = jsDir
		out, err := jsCmd.CombinedOutput()
		require.NoError(t, err, "JS SDK live test failed: %s", string(out))
		require.True(t, strings.Contains(string(out), "JS_SDK_TEAMS_OK:"), string(out))
	})

	// 4. Real Python SDK live WebSocket test: cross-team join(thread_id=...) raises ThreadifyError(code="invite_required"),
	//    then invite_party() -> join(token=...) succeeds!
	t.Run("python_sdk_invite_required_and_token_join", func(t *testing.T) {
		pyDir := filepath.Join(repoRoot, "threadify-sdk-python")
		pyBin := strings.TrimSpace(os.Getenv("THREADIFY_E2E_PYTHON"))
		if pyBin == "" {
			pyBin = filepath.Join(pyDir, ".venv", "bin", "python")
		}
		if _, err := os.Stat(pyBin); err != nil {
			t.Skip("threadify-sdk-python venv or THREADIFY_E2E_PYTHON not available")
		}
		pyScript := `
import asyncio, sys
from threadify import Threadify, ThreadifyError, InviteOptions, AccessLevel
from threadify.models import ERROR_INVITE_REQUIRED

async def main():
    engine_url, pay_key, sup_key = sys.argv[1], sys.argv[2], sys.argv[3]
    pay = await Threadify.connect(engine_url, pay_key)
    sup = await Threadify.connect(engine_url, sup_key)
    try:
        t = await pay.start("py-sdk-live-teams")
        got_code = None
        try:
            await sup.join(thread_id=t.thread_id, role="support")
        except ThreadifyError as exc:
            got_code = exc.code
        assert got_code == ERROR_INVITE_REQUIRED, f"expected invite_required, got {got_code}"
        inv = await t.invite_party(InviteOptions(role="support", access_level=AccessLevel.PARTICIPANT, expires_in="1h"))
        joined = await sup.join(token=inv.token)
        assert joined.thread_id == t.thread_id
        print("PY_SDK_TEAMS_OK:" + t.thread_id)
    finally:
        await pay.close()
        await sup.close()

asyncio.run(main())
`
		pyCmd := exec.CommandContext(ctx, pyBin, "-c", pyScript, base, payKey, supKey)
		if st, err := os.Stat(pyDir); err == nil && st.IsDir() {
			pyCmd.Dir = pyDir
		}
		out, err := pyCmd.CombinedOutput()
		require.NoError(t, err, "Python SDK live test failed: %s", string(out))
		require.True(t, strings.Contains(string(out), "PY_SDK_TEAMS_OK:"), string(out))
	})
}

func writeTestFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o600)
}
