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

	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/pkg/ledger"
)

func TestPostQuantumThreadIntegrityAndTamperDetection(t *testing.T) {
	dir := standaloneDirectory(t)
	v := viper.New()
	v.SetConfigFile(filepath.Join(dir, "config.yaml"))
	require.NoError(t, v.ReadInConfig())

	base := fmt.Sprintf("http://127.0.0.1:%d", v.GetInt("server.port"))
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, v.GetString("postgres.url"))
	require.NoError(t, err)
	defer pool.Close()

	// 1. Verify public key discovery endpoint is publicly accessible and publishes an active hybrid PQ key.
	keysResp, err := http.Get(base + "/.well-known/threadify-keys.json")
	require.NoError(t, err)
	defer keysResp.Body.Close()
	require.Equal(t, http.StatusOK, keysResp.StatusCode)
	require.Contains(t, keysResp.Header.Get("Cache-Control"), "public")

	var keysDoc struct {
		Keys []ledger.PublicKey `json:"keys"`
	}
	require.NoError(t, json.NewDecoder(keysResp.Body).Decode(&keysDoc))
	require.NotEmpty(t, keysDoc.Keys)

	var activePub ledger.PublicKey
	for _, k := range keysDoc.Keys {
		if k.Status == "active" {
			activePub = k
			break
		}
	}
	require.NotEmpty(t, activePub.KeyID)
	require.Equal(t, ledger.SealAlgorithm, activePub.Algorithm)
	require.NotEmpty(t, activePub.Ed25519Pub)
	require.NotEmpty(t, activePub.MLDSA65Pub)

	// Bootstrap admin key for GraphQL & WebSocket operations.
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
		"name":        "pq-e2e-svc",
		"description": "PQ Integrity E2E",
		"role":        "standard_service",
	}, http.StatusCreated)
	acctID := acct["service_account"].(map[string]any)["id"].(string)
	_, err = pool.Exec(ctx, `
		INSERT INTO user_roles(principal_id, principal_type, role_name, assigned_by)
		VALUES($1, 'service_account', 'admin', $1) ON CONFLICT DO NOTHING`, acctID)
	require.NoError(t, err)
	cred := adminJSON("POST", "/v1/api-keys", map[string]any{
		"name":               "pq-e2e-key",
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

	ws, _, err := websocket.DefaultDialer.Dial(strings.Replace(base, "http://", "ws://", 1)+"/threads", nil)
	require.NoError(t, err)
	defer ws.Close()
	require.NoError(t, ws.WriteJSON(map[string]any{"action": "connect", "apiKey": apiKey, "serviceName": "pq-e2e"}))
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

	// 2. Create a thread and record 2 steps with structured context.
	started := sendWS(t, map[string]any{"action": "startThread", "label": "pq-integrity-test", "role": "owner"})
	require.Equal(t, "success", started["status"], "%v", started)
	threadID := started["threadId"].(string)
	require.NotEmpty(t, threadID)

	listIntegrity := func(t *testing.T) (string, bool) {
		t.Helper()
		data := gql(t, `query { threads(limit: 20) { threads { id lastHash hashChainVerified } } }`, nil)
		items := data["threads"].(map[string]any)["threads"].([]any)
		for _, item := range items {
			m := item.(map[string]any)
			if m["id"] == threadID {
				lh, _ := m["lastHash"].(string)
				ver, _ := m["hashChainVerified"].(bool)
				return lh, ver
			}
		}
		t.Fatalf("thread %s not found in threads list", threadID)
		return "", false
	}

	// Brand-new thread with 0 steps has empty lastHash and hashChainVerified=true.
	lh, ver := listIntegrity(t)
	require.Empty(t, lh)
	require.True(t, ver)

	now := time.Now().UTC()
	rec1 := sendWS(t, map[string]any{
		"action":          "recordThreadEvent",
		"threadId":        threadID,
		"stepName":        "authorize_payment",
		"idempotencyKey":  "auth-1",
		"status":          "success",
		"type":            "step_completed",
		"startedAt":       now.Format(time.RFC3339Nano),
		"finishedAt":      now.Add(10 * time.Millisecond).Format(time.RFC3339Nano),
		"context":         map[string]string{"amount": "100", "currency": `"USD"`},
	})
	require.Equal(t, "success", rec1["status"], "%v", rec1)

	rec2 := sendWS(t, map[string]any{
		"action":          "recordThreadEvent",
		"threadId":        threadID,
		"stepName":        "capture_payment",
		"idempotencyKey":  "cap-1",
		"status":          "success",
		"type":            "step_completed",
		"startedAt":       now.Add(20 * time.Millisecond).Format(time.RFC3339Nano),
		"finishedAt":      now.Add(30 * time.Millisecond).Format(time.RFC3339Nano),
		"context":         map[string]string{"amount": "100", "receipt": `"rcpt_123"`},
	})
	require.Equal(t, "success", rec2["status"], "%v", rec2)

	// Wait for archival of both step_recorded rows.
	require.Eventually(t, func() bool {
		var n int
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM thread_activities WHERE thread_id=$1 AND activity_type='step_recorded'`, threadID).Scan(&n))
		return n == 2
	}, 20*time.Second, 150*time.Millisecond)

	const verifyQuery = `
		query($id: String!) {
			verifyThreadIntegrity(threadId: $id) {
				verified
				signatureVerified
				algorithm
				keyId
				totalEvents
				sealedAt
				seal
				error
			}
		}`

	verifyChain := func(t *testing.T) map[string]any {
		t.Helper()
		return gql(t, verifyQuery, map[string]any{"id": threadID})["verifyThreadIntegrity"].(map[string]any)
	}

	assertOfflineSeal := func(t *testing.T, chain map[string]any, wantStatus string) {
		t.Helper()
		sealBytes, err := json.Marshal(chain["seal"])
		require.NoError(t, err)
		var seal ledger.Seal
		require.NoError(t, json.Unmarshal(sealBytes, &seal))
		require.Equal(t, activePub.KeyID, seal.KeyID)
		require.Equal(t, threadID, seal.Payload.ThreadID)
		require.Equal(t, 2, seal.Payload.EventCount)
		require.Equal(t, wantStatus, seal.Payload.Status)
		require.NoError(t, ledger.VerifySeal(&activePub, &seal))
	}

	// 3. Active thread verifies cleanly AND offline PQ verification succeeds.
	activeChain := verifyChain(t)
	require.Equal(t, true, activeChain["verified"], "%v", activeChain)
	require.Equal(t, true, activeChain["signatureVerified"])
	require.Equal(t, ledger.CombinedAlgorithm, activeChain["algorithm"])
	require.Equal(t, activePub.KeyID, activeChain["keyId"])
	require.EqualValues(t, 2, activeChain["totalEvents"])
	require.NotNil(t, activeChain["sealedAt"])
	require.Nil(t, activeChain["error"])
	assertOfflineSeal(t, activeChain, "active")
	lh, ver = listIntegrity(t)
	require.NotEmpty(t, lh)
	require.True(t, ver)

	// 4. Complete the thread -> seal is atomically updated to status="completed" and verifies offline.
	endReply := sendWS(t, map[string]any{
		"action":   "threadEnd",
		"threadId": threadID,
		"status":   "completed",
	})
	require.Equal(t, "success", endReply["status"], "%v", endReply)

	completedChain := verifyChain(t)
	require.Equal(t, true, completedChain["verified"], "%v", completedChain)
	require.Equal(t, true, completedChain["signatureVerified"])
	assertOfflineSeal(t, completedChain, "completed")
	lh, ver = listIntegrity(t)
	require.NotEmpty(t, lh)
	require.True(t, ver)

	// 5. Adversarial tamper test #1: modify step context JSON in thread_activities WITHOUT changing content_hash.
	var firstActID string
	var origPayload []byte
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT id, payload FROM thread_activities
		WHERE thread_id=$1 AND activity_type='step_recorded' AND payload->>'step_name'='authorize_payment'
		LIMIT 1`, threadID).Scan(&firstActID, &origPayload))

	_, err = pool.Exec(ctx, `
		UPDATE thread_activities
		SET payload = jsonb_set(payload, '{context}', '"{\"amount\":999999,\"currency\":\"USD\"}"')
		WHERE id = $1`, firstActID)
	require.NoError(t, err)

	tamperedCtx := verifyChain(t)
	require.Equal(t, false, tamperedCtx["verified"], "context tampering must fail chain verification")
	require.Contains(t, fmt.Sprint(tamperedCtx["error"]), "context tampering")

	stepCheck := gql(t, `query($t:String!,$s:String!,$k:String!){verifyStepIntegrity(threadId:$t,stepName:$s,idempotencyKey:$k){verified error}}`, map[string]any{
		"t": threadID, "s": "authorize_payment", "k": "auth-1",
	})["verifyStepIntegrity"].(map[string]any)
	require.Equal(t, false, stepCheck["verified"], "context tampering must fail single-step verification")

	// Restore payload -> verifies again.
	_, err = pool.Exec(ctx, `UPDATE thread_activities SET payload = $2 WHERE id = $1`, firstActID, origPayload)
	require.NoError(t, err)
	require.Equal(t, true, verifyChain(t)["verified"])

	// 6. Adversarial tamper test #2: modify step status in thread_activities.
	_, err = pool.Exec(ctx, `UPDATE thread_activities SET status = 'failed' WHERE id = $1`, firstActID)
	require.NoError(t, err)
	tamperedStepStatus := verifyChain(t)
	require.Equal(t, false, tamperedStepStatus["verified"], "step status tampering must fail verification")
	_, err = pool.Exec(ctx, `UPDATE thread_activities SET status = 'success' WHERE id = $1`, firstActID)
	require.NoError(t, err)
	require.Equal(t, true, verifyChain(t)["verified"])

	// 7. Adversarial tamper test #3: modify threads.status directly in Postgres.
	_, err = pool.Exec(ctx, `UPDATE threads SET status = 'failed' WHERE id = $1`, threadID)
	require.NoError(t, err)
	tamperedThreadStatus := verifyChain(t)
	require.Equal(t, false, tamperedThreadStatus["verified"], "thread status tampering must fail seal check")
	require.Equal(t, false, tamperedThreadStatus["signatureVerified"])
	_, ver = listIntegrity(t)
	require.False(t, ver)
	_, err = pool.Exec(ctx, `UPDATE threads SET status = 'completed' WHERE id = $1`, threadID)
	require.NoError(t, err)
	require.Equal(t, true, verifyChain(t)["verified"])
	lh, ver = listIntegrity(t)
	require.NotEmpty(t, lh)
	require.True(t, ver)

	// 8. Adversarial tamper test #4: rogue DB admin modifies step 1 context, recomputes the entire SHA3-256 chain
	// AND updates threads.last_hash, without possessing the hybrid PQ signing key.
	type actRow struct {
		id           string
		hash         string
		prevHash     string
		stepUUID     string
		stepName     string
		status       string
		actor        string
		actorService string
		contentHash  string
		payload      []byte
		recordedAt   time.Time
	}
	rows, err := pool.Query(ctx, `
		SELECT id, hash, COALESCE(prev_hash,''), COALESCE(payload->>'step_uuid',''), COALESCE(payload->>'step_name',''),
		       COALESCE(status,''), COALESCE(actor,''), COALESCE(actor_service,''), COALESCE(content_hash,''), payload, recorded_at
		FROM thread_activities
		WHERE thread_id=$1 AND activity_type='step_recorded'
		ORDER BY recorded_at ASC`, threadID)
	require.NoError(t, err)
	var origRows []actRow
	for rows.Next() {
		var r actRow
		require.NoError(t, rows.Scan(&r.id, &r.hash, &r.prevHash, &r.stepUUID, &r.stepName, &r.status, &r.actor, &r.actorService, &r.contentHash, &r.payload, &r.recordedAt))
		origRows = append(origRows, r)
	}
	rows.Close()
	require.Len(t, origRows, 2)

	var origThreadLastHash string
	require.NoError(t, pool.QueryRow(ctx, `SELECT last_hash FROM threads WHERE id=$1`, threadID).Scan(&origThreadLastHash))

	// Recompute forged SHA3-256 chain from genesis with modified amount=999999.
	forgedCtx := `{"amount":999999,"currency":"USD"}`
	forgedCHash := ledger.ContentHash(forgedCtx)
	forgedHash1 := ledger.StepHash(ledger.StepHashInput{
		PrevHash:     "",
		ThreadID:     threadID,
		StepUUID:     origRows[0].stepUUID,
		StepName:     origRows[0].stepName,
		Status:       origRows[0].status,
		Actor:        origRows[0].actor,
		ActorService: origRows[0].actorService,
		ContentHash:  forgedCHash,
		RecordedAt:   origRows[0].recordedAt,
	})
	forgedHash2 := ledger.StepHash(ledger.StepHashInput{
		PrevHash:     forgedHash1,
		ThreadID:     threadID,
		StepUUID:     origRows[1].stepUUID,
		StepName:     origRows[1].stepName,
		Status:       origRows[1].status,
		Actor:        origRows[1].actor,
		ActorService: origRows[1].actorService,
		ContentHash:  origRows[1].contentHash,
		RecordedAt:   origRows[1].recordedAt,
	})
	_, err = pool.Exec(ctx, `
		UPDATE thread_activities
		SET payload = jsonb_set(payload, '{context}', to_jsonb($2::text)), content_hash = $3, hash = $4
		WHERE id = $1`, origRows[0].id, forgedCtx, forgedCHash, forgedHash1)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE thread_activities SET prev_hash = $2, hash = $3 WHERE id = $1`, origRows[1].id, forgedHash1, forgedHash2)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE threads SET last_hash = $2 WHERE id = $1`, threadID, forgedHash2)
	require.NoError(t, err)

	forgedChain := verifyChain(t)
	require.Equal(t, false, forgedChain["verified"], "recomputed SHA3-256 chain without signing key MUST be rejected by hybrid PQ seal")
	require.Equal(t, false, forgedChain["signatureVerified"])

	// Restore chain & thread tip -> verifies again.
	for _, r := range origRows {
		_, err = pool.Exec(ctx, `UPDATE thread_activities SET payload=$2, content_hash=$3, prev_hash=$4, hash=$5 WHERE id=$1`,
			r.id, r.payload, r.contentHash, r.prevHash, r.hash)
		require.NoError(t, err)
	}
	_, err = pool.Exec(ctx, `UPDATE threads SET last_hash=$2 WHERE id=$1`, threadID, origThreadLastHash)
	require.NoError(t, err)
	require.Equal(t, true, verifyChain(t)["verified"])

	// 9. Adversarial tamper test #5: delete one step row from thread_activities.
	_, err = pool.Exec(ctx, `DELETE FROM thread_activities WHERE id = $1`, origRows[1].id)
	require.NoError(t, err)
	missingOne := verifyChain(t)
	require.Equal(t, false, missingOne["verified"], "deleting a single step must break verification")

	// 10. Adversarial tamper test #6: delete ALL step rows from thread_activities while leaving threads row intact.
	_, err = pool.Exec(ctx, `DELETE FROM thread_activities WHERE thread_id = $1`, threadID)
	require.NoError(t, err)
	missingAll := verifyChain(t)
	require.Equal(t, false, missingAll["verified"], "deleting all activity rows for a sealed thread must break verification")
	require.Contains(t, fmt.Sprint(missingAll["error"]), "Activity records missing")

	// 11. Whole-thread deletion remains supported via the management API.
	delBody, _ := json.Marshal(map[string]any{"ids": []string{threadID}})
	delReq, err := http.NewRequest("POST", base+"/v1/threads/delete", bytes.NewReader(delBody))
	require.NoError(t, err)
	delReq.Header.Set("Content-Type", "application/json")
	delReq.Header.Set("X-API-Key", apiKey)
	delResp, err := httpClient.Do(delReq)
	require.NoError(t, err)
	delRaw, _ := io.ReadAll(delResp.Body)
	delResp.Body.Close()
	require.Equal(t, http.StatusOK, delResp.StatusCode, string(delRaw))
}
