package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"threadify-go/shared/testutil/registryfixture"

	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/pkg/ledger"
	"github.com/threadify/engine/tests/internal/testenv"
)

func TestSampleOrderFulfillmentWorkflowsAndPerformance(t *testing.T) {
	engineBin := os.Getenv("THREADIFY_E2E_BINARY")
	cliBin := os.Getenv("THREADIFY_E2E_CLI_BINARY")
	if engineBin == "" || cliBin == "" {
		t.Skip("set THREADIFY_E2E_BINARY and THREADIFY_E2E_CLI_BINARY to run the sample workflow E2E + load test")
	}
	var err error
	engineBin, err = filepath.Abs(engineBin)
	require.NoError(t, err)
	cliBin, err = filepath.Abs(cliBin)
	require.NoError(t, err)

	// 1. Start the downstream Partner HTTP service (inventory, shipping, billing hold, finance alerts).
	const partnerToken = "perf-partner-secret-token"
	var reservations, shipments, payoutHolds, financeAlerts, missingIdemp atomic.Int64
	partnerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+partnerToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		if strings.TrimSpace(r.Header.Get("Idempotency-Key")) == "" {
			missingIdemp.Add(1)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/partner/inventory/reserve":
			n := reservations.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"reservationId": fmt.Sprintf("rsv_%06d", n),
				"warehouse":     "us-east-1",
			})
		case "/partner/shipping/dispatch":
			n := shipments.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"trackingNumber": fmt.Sprintf("TRK-%06d", n),
				"carrier":        "ups-priority",
				"reservationId":  body["reservationId"],
			})
		case "/partner/billing/hold-payout":
			n := payoutHolds.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"holdId":   fmt.Sprintf("hold_%06d", n),
				"sellerId": body["sellerId"],
				"status":   "paused",
			})
		case "/partner/alerts/finance":
			n := financeAlerts.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"alertId": fmt.Sprintf("alrt_%06d", n),
				"holdId":  body["holdId"],
				"channel": "#risk-holds",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer partnerSrv.Close()

	// 2. Start disposable PostgreSQL 16 + real Threadify Engine binary configured with workflow secrets.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pg, err := testenv.StartPostgresContainer(ctx)
	require.NoError(t, err)
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer ccancel()
		_ = pg.Terminate(cctx)
	})

	dir := t.TempDir()
	companyID := "8bf9099d-2ff9-4d88-a2eb-acb114679909"
	registryServer := registryfixture.New(t, companyID)

	v := viper.New()
	v.SetConfigFile("../../config/config.selfhost.yaml")
	require.NoError(t, v.ReadInConfig())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	httpPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	for k, val := range map[string]any{
		"registry.url":                    registryServer.URL,
		"license_key":                     registryfixture.License,
		"registry.company_id":             companyID,
		"server.host":                     "127.0.0.1",
		"server.port":                     httpPort,
		"postgres.url":                    pg.ConnectionString,
		"runtime_mode":                    "combined",
		"nats.mode":                       "embedded",
		"nats.store_dir":                  filepath.Join(dir, "jetstream"),
		"jwks.url":                        "http://127.0.0.1:1/unused-jwks",
		"supabase.url":                    "",
		"rate_limit.ip_rate_limit_enabled": false,
		"workflows.http.allow_private_networks": true,
		"workflows.secrets": map[string]string{
			"PARTNER_BASE_URL":  partnerSrv.URL,
			"PARTNER_API_TOKEN": partnerToken,
		},
	} {
		v.Set(k, val)
	}
	configPath := filepath.Join(dir, "config.yaml")
	require.NoError(t, v.WriteConfigAs(configPath))

	logFile, err := os.OpenFile(filepath.Join(dir, "engine.log"), os.O_CREATE|os.O_WRONLY, 0600)
	require.NoError(t, err)
	cmd := exec.Command(engineBin, "--config", configPath)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GO_ENV=production"}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	require.NoError(t, cmd.Start())
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
		_ = logFile.Close()
		if t.Failed() {
			rawLog, _ := os.ReadFile(filepath.Join(dir, "engine.log"))
			t.Logf("engine.log:\n%s", rawLog)
		}
	})

	base := "http://127.0.0.1:" + strconv.Itoa(httpPort)
	probeClient := &http.Client{Timeout: 2 * time.Second}
	require.Eventually(t, func() bool {
		resp, reqErr := probeClient.Get(base + "/health")
		if reqErr != nil {
			return false
		}
		defer resp.Body.Close()
		var h map[string]string
		_ = json.NewDecoder(resp.Body).Decode(&h)
		return resp.StatusCode == 200 && h["nats"] == "ok" && h["persistence"] == "ok"
	}, 30*time.Second, 100*time.Millisecond, "engine did not become healthy")

	pool, err := pgxpool.New(ctx, pg.ConnectionString)
	require.NoError(t, err)
	defer pool.Close()

	// Fetch active hybrid post-quantum key for seal verification.
	keysResp, err := http.Get(base + "/.well-known/threadify-keys.json")
	require.NoError(t, err)
	var keysDoc struct {
		Keys []ledger.PublicKey `json:"keys"`
	}
	require.NoError(t, json.NewDecoder(keysResp.Body).Decode(&keysDoc))
	_ = keysResp.Body.Close()
	var activePub ledger.PublicKey
	for _, k := range keysDoc.Keys {
		if k.Status == "active" {
			activePub = k
			break
		}
	}
	require.NotEmpty(t, activePub.KeyID)

	// Bootstrap admin service account & API key.
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	adminClient := &http.Client{Jar: jar, Timeout: 15 * time.Second}
	exBody, _ := json.Marshal(map[string]string{"api_key": registryfixture.License})
	exReq, _ := http.NewRequest("POST", base+"/auth/api-key/exchange", bytes.NewReader(exBody))
	exReq.Header.Set("Origin", base)
	exReq.Header.Set("Content-Type", "application/json")
	exResp, err := adminClient.Do(exReq)
	require.NoError(t, err)
	_ = exResp.Body.Close()
	require.Equal(t, http.StatusOK, exResp.StatusCode)

	adminPost := func(path string, payload any) map[string]any {
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest("POST", base+path, bytes.NewReader(b))
		req.Header.Set("Origin", base)
		req.Header.Set("Content-Type", "application/json")
		for _, ck := range jar.Cookies(req.URL) {
			if strings.Contains(ck.Name, "csrf") {
				req.Header.Set("X-Threadify-CSRF", ck.Value)
			}
		}
		resp, doErr := adminClient.Do(req)
		require.NoError(t, doErr)
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		require.Equal(t, http.StatusCreated, resp.StatusCode, string(raw))
		var out map[string]any
		require.NoError(t, json.Unmarshal(raw, &out))
		return out
	}

	acct := adminPost("/v1/service-accounts", map[string]any{
		"name": "order-perf-svc", "description": "Perf test", "role": "standard_service",
	})
	acctID := acct["service_account"].(map[string]any)["id"].(string)
	_, err = pool.Exec(ctx, `INSERT INTO user_roles(principal_id, principal_type, role_name, assigned_by) VALUES($1, 'service_account', 'admin', $1) ON CONFLICT DO NOTHING`, acctID)
	require.NoError(t, err)
	apiKey := adminPost("/v1/api-keys", map[string]any{"name": "perf-key", "service_account_id": acctID})["key"].(string)

	// 3. Copy our real sample service's rulebooks & workflows into a workspace and sync via `threadify-cli`!
	sampleSrc, err := filepath.Abs("../../../examples/order-fulfillment-workflows/threadify")
	require.NoError(t, err)
	workDir := filepath.Join(dir, "sample-workspace")
	require.NoError(t, copyDir(sampleSrc, filepath.Join(workDir, "threadify")))

	// Also add a baseline no-workflow rulebook so we can compare ingestion ACK latency directly.
	baselineRBPath := filepath.Join(workDir, "threadify", "rulebooks", "baseline_orders.rulebook.ts")
	require.NoError(t, os.WriteFile(baselineRBPath, []byte(`import { buildRule, rulebook } from "@threadify/rules";
export default rulebook("baseline_orders", [
  buildRule("validate_payment_only", {
    on: "payment_captured",
    check(ctx) {
      if (!(Number(ctx.step?.context.amount ?? 0) > 0)) {
        ctx.violate("Invalid amount");
      }
      ctx.closeThread("Done", { status: "completed" });
    },
  }),
]);
`), 0644))

	runCLI := func(args ...string) string {
		cctx, ccancel := context.WithTimeout(ctx, 30*time.Second)
		defer ccancel()
		c := exec.CommandContext(cctx, cliBin, append([]string{"--api-url", base}, args...)...)
		c.Dir = workDir
		c.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + workDir,
			"THREADIFY_CLI_CONFIG=" + filepath.Join(workDir, "cli.yaml"),
			"THREADIFY_API_KEY=" + apiKey,
		}
		var stdout, stderr bytes.Buffer
		c.Stdout = &stdout
		c.Stderr = &stderr
		runErr := c.Run()
		require.NoError(t, runErr, "CLI %v failed:\nstdout: %s\nstderr: %s", args, stdout.String(), stderr.String())
		return stdout.String()
	}

	runCLI("rule", "sync", "threadify/rulebooks", "--publish", "--yes")
	runCLI("workflow", "sync", "threadify/workflows", "--publish", "--yes")

	graphASCII := runCLI("workflow", "graph", "--contract", "order_fulfillment")
	t.Logf("\n=== Sample Service Topology (`threadify workflow graph --contract order_fulfillment`) ===\n%s", graphASCII)
	require.Contains(t, graphASCII, "fulfill_paid_order")
	require.Contains(t, graphASCII, "hold_seller_payouts")
	require.Contains(t, graphASCII, "inventory_reserved")
	require.Contains(t, graphASCII, "shipment_dispatched")
	require.Contains(t, graphASCII, "verify_shipment_and_complete")

	// 4. Helper to drive concurrent WebSocket workers against Threadify Engine.
	wsURL := strings.Replace(base, "http://", "ws://", 1) + "/threads"
	openWorkerWS := func(workerID int) *websocket.Conn {
		ws, _, dialErr := websocket.DefaultDialer.Dial(wsURL, nil)
		require.NoError(t, dialErr)
		require.NoError(t, ws.WriteJSON(map[string]any{
			"action":      "connect",
			"apiKey":      apiKey,
			"serviceName": fmt.Sprintf("checkout-svc-%d", workerID),
		}))
		_ = ws.SetReadDeadline(time.Now().Add(15 * time.Second))
		var reply map[string]any
		require.NoError(t, ws.ReadJSON(&reply))
		require.Equal(t, "success", reply["status"])
		return ws
	}

	wsRoundTrip := func(ws *websocket.Conn, payload map[string]any) (map[string]any, time.Duration, error) {
		start := time.Now()
		if err := ws.WriteJSON(payload); err != nil {
			return nil, 0, err
		}
		_ = ws.SetReadDeadline(time.Now().Add(20 * time.Second))
		for {
			var reply map[string]any
			if err := ws.ReadJSON(&reply); err != nil {
				return nil, 0, err
			}
			if reply["action"] == payload["action"] {
				return reply, time.Since(start), nil
			}
		}
	}

	// Stage A: Baseline ingestion latency (120 threads, rulebook WITHOUT workflow triggers)
	const workers = 16
	const baselineThreads = 120
	baselineIngestLat := make([]time.Duration, baselineThreads)
	{
		jobs := make(chan int, baselineThreads)
		for i := range baselineThreads {
			jobs <- i
		}
		close(jobs)
		var wg sync.WaitGroup
		for w := range workers {
			ws := openWorkerWS(w)
			wg.Add(1)
			go func(conn *websocket.Conn) {
				defer wg.Done()
				defer conn.Close()
				for idx := range jobs {
					started, _, sErr := wsRoundTrip(conn, map[string]any{
						"action":       "startThread",
						"label":        fmt.Sprintf("base-%d", idx),
						"contractName": "baseline_orders",
						"role":         "owner",
						"refs":         map[string]string{"order_id": fmt.Sprintf("base_ord_%d", idx)},
					})
					if sErr != nil {
						t.Errorf("baseline startThread: %v", sErr)
						return
					}
					tid := started["threadId"].(string)
					now := time.Now().UTC().Format(time.RFC3339Nano)
					_, dur, rErr := wsRoundTrip(conn, map[string]any{
						"action":         "recordThreadEvent",
						"threadId":       tid,
						"stepName":       "payment_captured",
						"idempotencyKey": fmt.Sprintf("pay-base-%d", idx),
						"status":         "success",
						"type":           "step_completed",
						"startedAt":      now,
						"finishedAt":     now,
						"context":        map[string]string{"amount": "99.50"},
					})
					if rErr != nil {
						t.Errorf("baseline recordThreadEvent: %v", rErr)
						return
					}
					baselineIngestLat[idx] = dur
				}
			}(ws)
		}
		wg.Wait()
	}

	// Wait for baseline queue to settle cleanly before Stage B.
	require.Eventually(t, func() bool {
		var doneCount int
		_ = pool.QueryRow(ctx, `SELECT count(*) FROM threads WHERE contract_name='baseline_orders' AND status='completed'`).Scan(&doneCount)
		return doneCount == baselineThreads
	}, 20*time.Second, 100*time.Millisecond)

	// Stage B: Full Load Test — 240 threads (180 happy-path paid orders + 60 unsettled-refund violations)
	// Each thread runs:
	//   1 ingested step -> Rulebook #1 -> ctx.triggerWorkflow (2 HTTP steps + refs + context) -> Rulebook #2 -> ctx.closeThread + Post-Quantum Seal!
	const happyThreads = 180
	const refundThreads = 60
	const totalWorkflowThreads = happyThreads + refundThreads

	wfIngestLat := make([]time.Duration, totalWorkflowThreads)
	submitAt := make([]time.Time, totalWorkflowThreads)
	threadIDs := make([]string, totalWorkflowThreads)

	loadStart := time.Now()
	{
		jobs := make(chan int, totalWorkflowThreads)
		for i := range totalWorkflowThreads {
			jobs <- i
		}
		close(jobs)
		var wg sync.WaitGroup
		for w := range workers {
			ws := openWorkerWS(100 + w)
			wg.Add(1)
			go func(conn *websocket.Conn) {
				defer wg.Done()
				defer conn.Close()
				for idx := range jobs {
					isHappy := idx < happyThreads
					refs := map[string]string{
						"order_id":    fmt.Sprintf("ord_%04d", idx),
						"customer_id": fmt.Sprintf("cust_%04d", idx%50),
						"seller_id":   fmt.Sprintf("seller_%04d", idx%20),
					}
					started, _, sErr := wsRoundTrip(conn, map[string]any{
						"action":       "startThread",
						"label":        fmt.Sprintf("order-%04d", idx),
						"contractName": "order_fulfillment",
						"role":         "owner",
						"refs":         refs,
					})
					if sErr != nil {
						t.Errorf("startThread %d: %v", idx, sErr)
						return
					}
					tid := started["threadId"].(string)
					threadIDs[idx] = tid

					stepName := "payment_captured"
					stepCtx := map[string]string{"amount": "149.00", "sku": `"SKU-PRO"`}
					if !isHappy {
						stepName = "refund_requested"
						stepCtx = map[string]string{"amount": "149.00"}
					}
					now := time.Now().UTC()
					submitAt[idx] = now
					_, dur, rErr := wsRoundTrip(conn, map[string]any{
						"action":         "recordThreadEvent",
						"threadId":       tid,
						"stepName":       stepName,
						"idempotencyKey": fmt.Sprintf("init-step-%d", idx),
						"status":         "success",
						"type":           "step_completed",
						"startedAt":      now.Format(time.RFC3339Nano),
						"finishedAt":     now.Format(time.RFC3339Nano),
						"context":        stepCtx,
					})
					if rErr != nil {
						t.Errorf("recordThreadEvent %d: %v", idx, rErr)
						return
					}
					wfIngestLat[idx] = dur
				}
			}(ws)
		}
		wg.Wait()
	}
	ingestWall := time.Since(loadStart)

	// Wait until all 240 workflow runs finish AND all 240 threads are closed/completed by the downstream rules!
	if !assertEventuallyBool(20*time.Second, 50*time.Millisecond, func() bool {
		var completedThreads int
		_ = pool.QueryRow(ctx, `
			SELECT count(*) FROM threads
			WHERE contract_name='order_fulfillment' AND status IN ('completed', 'closed')
		`).Scan(&completedThreads)
		return completedThreads == totalWorkflowThreads
	}) {
		var activeTh, compTh, closedTh, qRuns, runRuns, compRuns, failRuns int
		var sampleErr string
		_ = pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status='active'), count(*) FILTER (WHERE status='completed'), count(*) FILTER (WHERE status='closed') FROM threads WHERE contract_name='order_fulfillment'`).Scan(&activeTh, &compTh, &closedTh)
		_ = pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status='queued'), count(*) FILTER (WHERE status='running'), count(*) FILTER (WHERE status='completed'), count(*) FILTER (WHERE status='failed') FROM workflow_runs`).Scan(&qRuns, &runRuns, &compRuns, &failRuns)
		_ = pool.QueryRow(ctx, `SELECT COALESCE(error, '') FROM workflow_runs WHERE status='failed' LIMIT 1`).Scan(&sampleErr)
		t.Fatalf("threads did not settle: threads(active=%d completed=%d closed=%d) runs(queued=%d running=%d completed=%d failed=%d sampleErr=%q) partner(rsv=%d shp=%d hold=%d alert=%d)",
			activeTh, compTh, closedTh, qRuns, runRuns, compRuns, failRuns, sampleErr,
			reservations.Load(), shipments.Load(), payoutHolds.Load(), financeAlerts.Load())
	}
	totalE2EWall := time.Since(loadStart)

	// Verify workflow_runs status counts and compute per-thread end-to-end latency from DB timestamps!
	var completedRuns, failedRuns int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status='completed'), count(*) FILTER (WHERE status='failed') FROM workflow_runs`).Scan(&completedRuns, &failedRuns))
	require.Equal(t, 0, failedRuns, "expected zero failed workflow runs")
	require.Equal(t, totalWorkflowThreads, completedRuns)

	// Verify Partner HTTP service call counts & Idempotency-Key presence.
	require.EqualValues(t, happyThreads, reservations.Load())
	require.EqualValues(t, happyThreads, shipments.Load())
	require.EqualValues(t, refundThreads, payoutHolds.Load())
	require.EqualValues(t, refundThreads, financeAlerts.Load())
	require.EqualValues(t, 0, missingIdemp.Load(), "every workflow HTTP request must carry Idempotency-Key")

	// Measure per-thread E2E completion time (submitAt[i] -> threads.closed_at / completed_at).
	e2eLat := make([]time.Duration, 0, totalWorkflowThreads)
	rows, err := pool.Query(ctx, `SELECT id, COALESCE(closed_at, completed_at) FROM threads WHERE contract_name='order_fulfillment'`)
	require.NoError(t, err)
	closedMap := make(map[string]time.Time, totalWorkflowThreads)
	for rows.Next() {
		var id string
		var fin time.Time
		require.NoError(t, rows.Scan(&id, &fin))
		closedMap[id] = fin
	}
	rows.Close()
	for i, tid := range threadIDs {
		if fin, ok := closedMap[tid]; ok && fin.After(submitAt[i]) {
			e2eLat = append(e2eLat, fin.Sub(submitAt[i]))
		}
	}

	// Spot-check cryptographic SHA3-256 hash chain + Ed25519/ML-DSA-65 post-quantum seal & workflow refs on both paths!
	gqlClient := &http.Client{Timeout: 15 * time.Second}
	for _, sampleIdx := range []int{0, happyThreads - 1, happyThreads, totalWorkflowThreads - 1} {
		tid := threadIDs[sampleIdx]
		// Wait for async NATS archiver to flush all 3 steps (`payment_captured` + 2 workflow steps) into thread_activities.
		require.Eventually(t, func() bool {
			var stepEvents int
			_ = pool.QueryRow(ctx, `SELECT count(*) FROM thread_activities WHERE thread_id=$1 AND activity_type='step_recorded'`, tid).Scan(&stepEvents)
			return stepEvents == 3
		}, 15*time.Second, 100*time.Millisecond)

		qBody, _ := json.Marshal(map[string]any{
			"query":     `query($id:String!){verifyThreadIntegrity(threadId:$id){verified signatureVerified totalEvents seal error}}`,
			"variables": map[string]any{"id": tid},
		})
		req, _ := http.NewRequest("POST", base+"/graphql", bytes.NewReader(qBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", apiKey)
		resp, qErr := gqlClient.Do(req)
		require.NoError(t, qErr)
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		var doc map[string]any
		require.NoError(t, json.Unmarshal(raw, &doc))
		require.Empty(t, doc["errors"], string(raw))
		integ := doc["data"].(map[string]any)["verifyThreadIntegrity"].(map[string]any)
		require.Equal(t, true, integ["verified"], "hash chain broken on %s: %v", tid, integ)
		require.Equal(t, true, integ["signatureVerified"], "PQ signature invalid on %s", tid)

		sealBytes, _ := json.Marshal(integ["seal"])
		var seal ledger.Seal
		require.NoError(t, json.Unmarshal(sealBytes, &seal))
		require.NoError(t, ledger.VerifySeal(&activePub, &seal))

		// Verify refs extracted by workflow steps landed on thread_refs!
		var refCount int
		if sampleIdx < happyThreads {
			require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM thread_refs WHERE thread_id=$1 AND ref_key IN ('reservation_id', 'tracking_number')`, tid).Scan(&refCount))
			require.Equal(t, 2, refCount)
		} else {
			require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM thread_refs WHERE thread_id=$1 AND ref_key = 'payout_hold_id'`, tid).Scan(&refCount))
			require.Equal(t, 1, refCount)
		}
	}

	totalSteps := totalWorkflowThreads * 3 // 1 ingested + 2 workflow-recorded steps per thread
	totalHTTPCalls := totalWorkflowThreads * 2

	t.Logf("\n================================================================================"+
		"\n  THREADIFY SAMPLE SERVICE + WORKFLOWS PERFORMANCE REPORT"+
		"\n================================================================================"+
		"\n  Concurrency:                  %d WebSocket SDK workers"+
		"\n  Workload:                     %d threads (%d happy-path orders, %d violation holds)"+
		"\n  Total Ledger Steps Recorded:  %d steps (%d SDK + %d workflow steps)"+
		"\n  Total Outbound HTTP Calls:    %d partner API calls (0 failed, 0 missing Idempotency-Key)"+
		"\n  Post-Quantum Thread Seals:    %d threads auto-closed & sealed (Ed25519 + ML-DSA-65)"+
		"\n--------------------------------------------------------------------------------"+
		"\n  Ingestion ACK Latency (NO workflow):   p50=%s  p95=%s  p99=%s"+
		"\n  Ingestion ACK Latency (WITH workflow): p50=%s  p95=%s  p99=%s"+
		"\n  Full E2E Pipeline Latency (2 HTTP steps + 2 rules + PQ seal):"+
		"\n                                         p50=%s  p95=%s  p99=%s"+
		"\n--------------------------------------------------------------------------------"+
		"\n  Client Ingestion Throughput:  %.1f threads/sec (wall=%s)"+
		"\n  Full E2E System Throughput:   %.1f threads/sec | %.1f ledger steps/sec | %.1f HTTP calls/sec (wall=%s)"+
		"\n================================================================================",
		workers,
		totalWorkflowThreads, happyThreads, refundThreads,
		totalSteps, totalWorkflowThreads, totalHTTPCalls,
		totalHTTPCalls,
		totalWorkflowThreads,
		pct(baselineIngestLat, 50), pct(baselineIngestLat, 95), pct(baselineIngestLat, 99),
		pct(wfIngestLat, 50), pct(wfIngestLat, 95), pct(wfIngestLat, 99),
		pct(e2eLat, 50), pct(e2eLat, 95), pct(e2eLat, 99),
		float64(totalWorkflowThreads)/ingestWall.Seconds(), ingestWall.Round(time.Millisecond),
		float64(totalWorkflowThreads)/totalE2EWall.Seconds(),
		float64(totalSteps)/totalE2EWall.Seconds(),
		float64(totalHTTPCalls)/totalE2EWall.Seconds(),
		totalE2EWall.Round(time.Millisecond),
	)
}

func assertEventuallyBool(waitFor, tick time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(waitFor)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(tick)
	}
}

func pct(samples []time.Duration, p int) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	cp := append([]time.Duration(nil), samples...)
	slices.Sort(cp)
	idx := (len(cp)*p + 99) / 100
	if idx <= 0 {
		idx = 1
	}
	if idx > len(cp) {
		idx = len(cp)
	}
	return cp[idx-1].Round(10 * time.Microsecond)
}

func copyDir(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode())
	})
}
