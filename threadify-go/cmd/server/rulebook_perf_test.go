package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/spf13/viper"

	"threadify-go/shared/testutil/registryfixture"
)

type perfPercentiles struct {
	Count int     `json:"count"`
	MinMs float64 `json:"min_ms"`
	P50Ms float64 `json:"p50_ms"`
	P95Ms float64 `json:"p95_ms"`
	P99Ms float64 `json:"p99_ms"`
	MaxMs float64 `json:"max_ms"`
	AvgMs float64 `json:"avg_ms"`
}

type perfSweepResult struct {
	Concurrency    int             `json:"concurrency"`
	Workflows      int             `json:"workflows"`
	DurationSec    float64         `json:"duration_sec"`
	WorkflowsPerS  float64         `json:"workflows_per_sec"`
	OpsPerSec      float64         `json:"ops_per_sec"`
	Errors         int             `json:"errors"`
	StartThread    perfPercentiles `json:"start_thread"`
	WaitDenied     perfPercentiles `json:"wait_denied"`
	RecordStep     perfPercentiles `json:"record_step"`
	WaitAllowed    perfPercentiles `json:"wait_allowed"`
	ThreadEnd      perfPercentiles `json:"thread_end"`
	FullWorkflow   perfPercentiles `json:"full_workflow"`
}

type perfLongThreadResult struct {
	TotalSteps int             `json:"total_steps"`
	Steps1To50 perfPercentiles `json:"steps_1_to_50"`
	Steps51To150 perfPercentiles `json:"steps_51_to_150"`
	Steps151To200 perfPercentiles `json:"steps_151_to_200"`
}

type perfPingPongResult struct {
	Iterations         int             `json:"iterations"`
	CrossInstanceWake  perfPercentiles `json:"cross_instance_step_to_wait_allowed"`
	CrossRecordStep    perfPercentiles `json:"cross_instance_record_step"`
	FullPingPong       perfPercentiles `json:"full_ping_pong"`
	Errors             int             `json:"errors"`
}

type perfFailoverResult struct {
	Passed             bool    `json:"passed"`
	EngineShutdownMs   float64 `json:"engine_a_shutdown_ms"`
	EngineBResumeMs    float64 `json:"engine_b_resume_ms"`
}

type perfReport struct {
	Timestamp     string               `json:"timestamp"`
	Backend       string               `json:"backend"`
	GoVersion     string               `json:"go_version"`
	OSArch        string               `json:"os_arch"`
	NumCPU        int                  `json:"num_cpu"`
	SingleEngine  struct {
		Sweeps         []perfSweepResult    `json:"sweeps"`
		LongThread     perfLongThreadResult `json:"long_thread"`
		NoContractC32  *perfSweepResult     `json:"no_contract_c32,omitempty"`
	} `json:"single_engine"`
	TwoEngine struct {
		PingPong       perfPingPongResult `json:"ping_pong"`
		Concurrent32   perfSweepResult    `json:"concurrent_32"`
		MidThreadFail  perfFailoverResult `json:"mid_thread_failover"`
	} `json:"two_engine_multi_instance"`
}

func summarizeMs(samples []float64) perfPercentiles {
	if len(samples) == 0 {
		return perfPercentiles{}
	}
	cp := append([]float64(nil), samples...)
	sort.Float64s(cp)
	sum := 0.0
	for _, v := range cp {
		sum += v
	}
	pct := func(p float64) float64 {
		idx := int(math.Ceil(p*float64(len(cp)))) - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= len(cp) {
			idx = len(cp) - 1
		}
		return round3(cp[idx])
	}
	return perfPercentiles{
		Count: len(cp),
		MinMs: round3(cp[0]),
		P50Ms: pct(0.50),
		P95Ms: pct(0.95),
		P99Ms: pct(0.99),
		MaxMs: round3(cp[len(cp)-1]),
		AvgMs: round3(sum / float64(len(cp))),
	}
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

type perfWS struct {
	conn *websocket.Conn
}

func dialPerfWS(t testing.TB, baseURL, apiKey, svcName string) *perfWS {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(baseURL, "http") + "/threads"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial %s: %v", wsURL, err)
	}
	p := &perfWS{conn: conn}
	resp, err := p.send("connect", map[string]any{
		"apiKey":           apiKey,
		"serviceName":      svcName,
		"subscribedEvents": []string{},
	})
	if err != nil || resp["status"] != "success" {
		conn.Close()
		t.Fatalf("connect %s failed: err=%v resp=%v", baseURL, err, resp)
	}
	return p
}

func (p *perfWS) Close() { _ = p.conn.Close() }

func (p *perfWS) send(action string, payload map[string]any) (map[string]any, error) {
	payload["action"] = action
	if err := p.conn.WriteJSON(payload); err != nil {
		return nil, err
	}
	_ = p.conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	for {
		var resp map[string]any
		if err := p.conn.ReadJSON(&resp); err != nil {
			return nil, err
		}
		if resp["action"] == action || resp["action"] == "error" {
			return resp, nil
		}
	}
}

func (p *perfWS) waitForAllowed(threadID, stepName string) (time.Duration, error) {
	start := time.Now()
	invID := uuid.NewString()
	deadline := start.Add(10 * time.Second)
	for {
		resp, err := p.send("waitFor", map[string]any{
			"threadId":     threadID,
			"stepName":     stepName,
			"invocationId": invID,
			"timeoutMs":    500,
		})
		if err != nil {
			return 0, err
		}
		if resp["decision"] == "allowed" {
			return time.Since(start), nil
		}
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("waitFor %s timed out; last=%v", stepName, resp)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestRulebookBenchmark runs reproducible 1-engine and 2-engine multi-instance
// benchmarks using code rulebooks against PostgreSQL + ThreadMirror + NATS.
// Opt in via THREADIFY_RULEBOOK_PERF_OUTPUT (invoked by scripts/performance-rulebooks.sh).
func TestRulebookBenchmark(t *testing.T) {
	outputPath := os.Getenv("THREADIFY_RULEBOOK_PERF_OUTPUT")
	binary := os.Getenv("THREADIFY_SMOKE_BINARY")
	pgURL := os.Getenv("THREADIFY_SMOKE_POSTGRES_URL")
	if outputPath == "" || binary == "" || pgURL == "" {
		t.Skip("run scripts/performance-rulebooks.sh to execute this benchmark")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}

	company := "8bf9099d-2ff9-4d88-a2eb-acb114679909"
	registryURL := registryfixture.New(t, company).URL
	work := t.TempDir()

	// Shared NATS JetStream so both 1-engine and 2-engine runs use realistic broker persistence.
	broker, err := natsserver.NewServer(&natsserver.Options{
		Host:      "127.0.0.1",
		Port:      -1,
		JetStream: true,
		StoreDir:  filepath.Join(work, "shared-jetstream"),
		NoLog:     true,
		NoSigs:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	go broker.Start()
	t.Cleanup(func() { broker.Shutdown(); broker.WaitForShutdown() })
	if !broker.ReadyForConnections(5 * time.Second) {
		t.Fatal("shared NATS not ready")
	}

	startEngine := func(name string) (string, func() (time.Duration, error)) {
		t.Helper()
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := l.Addr().(*net.TCPAddr).Port
		l.Close()

		v := viper.New()
		v.SetConfigFile("../../config/config.selfhost.yaml")
		if err := v.ReadInConfig(); err != nil {
			t.Fatal(err)
		}
		for k, val := range map[string]any{
			"license_key":                                   registryfixture.License,
			"registry.company_id":                           company,
			"server.host":                                   "127.0.0.1",
			"server.port":                                   port,
			"postgres.url":                                  pgURL,
			"nats.mode":                                     "external",
			"nats.url":                                      broker.ClientURL(),
			"jwks.url":                                      "http://127.0.0.1:1/unused-jwks",
			"supabase.url":                                  "",
			"rate_limit.ip_rate_limit_enabled":              false,
			"logging.level":                                 "warn",
			"archiver.streams.step_state_flush_interval_ms": 100,
		} {
			v.Set(k, val)
		}
		cfgPath := filepath.Join(work, name+".yaml")
		if err := v.WriteConfigAs(cfgPath); err != nil {
			t.Fatal(err)
		}
		logFile, err := os.Create(filepath.Join(work, name+".log"))
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(binary, "--config", cfgPath)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GO_ENV=production", "THREADIFY_REGISTRY_URL=" + registryURL}
		cmd.Dir = work
		cmd.Stdout = logFile
		cmd.Stderr = logFile
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait(); close(done) }()
		stopped := false
		stopFn := func() (time.Duration, error) {
			if stopped {
				return 0, nil
			}
			stopped = true
			t0 := time.Now()
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case err := <-done:
				logFile.Close()
				return time.Since(t0), err
			case <-time.After(30 * time.Second):
				_ = cmd.Process.Kill()
				<-done
				logFile.Close()
				return time.Since(t0), fmt.Errorf("engine %s did not exit within 30s", name)
			}
		}
		t.Cleanup(func() {
			_, _ = stopFn()
			if t.Failed() {
				if data, err := os.ReadFile(filepath.Join(work, name+".log")); err == nil {
					t.Logf("=== %s logs ===\n%s", name, data)
				}
			}
		})

		baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
		hc := &http.Client{Timeout: time.Second}
		deadline := time.Now().Add(30 * time.Second)
		for {
			resp, err := hc.Get(baseURL + "/health")
			if err == nil {
				var h map[string]any
				_ = json.NewDecoder(resp.Body).Decode(&h)
				resp.Body.Close()
				if resp.StatusCode == 200 && h["postgres"] == "ok" && h["persistence"] == "ok" && h["nats"] == "ok" {
					break
				}
			}
			if time.Now().After(deadline) {
				data, _ := os.ReadFile(filepath.Join(work, name+".log"))
				t.Fatalf("engine %s not ready:\n%s", name, data)
			}
			time.Sleep(50 * time.Millisecond)
		}
		return baseURL, stopFn
	}

	// Start Engine A first to run migrations and seed auth.
	engineAURL, stopA := startEngine("engine-a")

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, pgURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	account, keyID := uuid.NewString(), uuid.NewString()
	apiKey := "tf_perf_" + uuid.NewString()
	hash := sha256.Sum256([]byte(apiKey))
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO companies(id,name) VALUES($1,'Perf Benchmark') ON CONFLICT(id) DO NOTHING", []any{company}},
		{"INSERT INTO teams(id,company_id,name,slug,is_default) VALUES(gen_random_uuid()::text,$1,'Default','default',true) ON CONFLICT DO NOTHING", []any{company}},
		{"INSERT INTO service_accounts(id,company_id,team_id,name) VALUES($1,$2::varchar,(SELECT id FROM teams WHERE company_id=$2::varchar AND is_default=true LIMIT 1),'Perf SA')", []any{account, company}},
		{"INSERT INTO api_keys(id,service_account_id,company_id,key_hash,key_prefix) VALUES($1,$2,$3,$4,'tf_perf')", []any{keyID, account, company, hex.EncodeToString(hash[:])}},
		{"INSERT INTO user_roles(principal_id,principal_type,role_name,assigned_by) VALUES($1,'service_account','owner',$1)", []any{account}},
		{"INSERT INTO user_roles(principal_id,principal_type,role_name,assigned_by) VALUES($1,'service_account','admin',$1)", []any{account}},
	} {
		if _, err := pool.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}

	// Publish code rulebooks: `payments` + `refunds` (importing `payments`).
	paymentsJS := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("payments", [
  buildRule("positive amount", {
    on: "take_payment",
    severity: "critical",
    check({ step, violate }) {
      if (Number(step.context.amount) <= 0) violate("Amount must be positive");
    },
  }),
  buildRule("payment before shipping", {
    before: "ship_order",
    check({ thread, deny }) {
      if (!thread.succeeded("take_payment")) deny("Payment not completed yet");
    },
  }),
]);`
	refundsJS := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("refunds", [
  buildRule("refund <= paid", {
    on: "issue_refund",
    severity: "critical",
    check({ thread, step, violate }) {
      const paid = Number(thread.step("take_payment")?.context.amount ?? 0);
      if (Number(step.context.amount) > paid) violate("Refund exceeds paid");
    },
  }),
  buildRule("receipt checked", {
    on: "$thread.*",
    severity: "minor",
    check({ thread, violate }) {
      if (!thread.has("take_payment")) violate("No payment");
    },
  }),
], { imports: ["payments"] });`

	syncRulebook := func(compiled string) {
		body, _ := json.Marshal(map[string]any{"source": compiled, "compiled": compiled, "publish": true})
		req, _ := http.NewRequest("POST", engineAURL+"/v1/rulebooks/sync", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", apiKey)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("sync rulebook failed (%d): %s", resp.StatusCode, data)
		}
	}
	syncRulebook(paymentsJS)
	syncRulebook(refundsJS)

	runSweep := func(urls []string, concurrency, totalWorkflows int) perfSweepResult {
		var mu sync.Mutex
		var startS, denyS, stepS, allowS, endS, fullS []float64
		var errCount atomic.Int64
		var completed atomic.Int64

		// Warm up connections.
		conns := make([][]*perfWS, concurrency)
		for w := 0; w < concurrency; w++ {
			conns[w] = make([]*perfWS, len(urls))
			for uIdx, u := range urls {
				conns[w][uIdx] = dialPerfWS(t, u, apiKey, fmt.Sprintf("bench-w%d-e%d", w, uIdx))
			}
		}
		defer func() {
			for _, group := range conns {
				for _, c := range group {
					c.Close()
				}
			}
		}()

		jobs := make(chan int, totalWorkflows)
		for i := 0; i < totalWorkflows; i++ {
			jobs <- i
		}
		close(jobs)

		sweepStart := time.Now()
		var wg sync.WaitGroup
		for w := 0; w < concurrency; w++ {
			wg.Add(1)
			go func(workerID int) {
				defer wg.Done()
				wsList := conns[workerID]
				pick := func(stepIdx int) *perfWS { return wsList[(workerID+stepIdx)%len(wsList)] }

				var lStart, lDeny, lStep, lAllow, lEnd, lFull []float64
				for range jobs {
					wfStart := time.Now()
					t0 := time.Now()
					st, err := pick(0).send("startThread", map[string]any{
						"label":        "perf",
						"contractName": "refunds",
						"role":         "owner",
						"refs":         map[string]string{"tier": "enterprise"},
					})
					if err != nil || st["status"] != "success" {
						errCount.Add(1)
						continue
					}
					lStart = append(lStart, float64(time.Since(t0).Microseconds())/1000.0)
					tid := st["threadId"].(string)

					// 1. waitFor ship_order -> denied by imported `payments`
					t0 = time.Now()
					wd, err := pick(1).send("waitFor", map[string]any{
						"threadId":     tid,
						"stepName":     "ship_order",
						"invocationId": uuid.NewString(),
						"timeoutMs":    500,
					})
					if err != nil || wd["decision"] != "denied" {
						errCount.Add(1)
						continue
					}
					lDeny = append(lDeny, float64(time.Since(t0).Microseconds())/1000.0)

					// 2. recordThreadEvent take_payment
					now := time.Now().UTC().Format(time.RFC3339Nano)
					t0 = time.Now()
					r1, err := pick(0).send("recordThreadEvent", map[string]any{
						"threadId": tid, "stepName": "take_payment", "status": "success",
						"type": "managed", "actor": "owner", "startedAt": now, "finishedAt": now,
						"idempotencyKey": uuid.NewString(),
						"context":        map[string]string{"amount": "100"},
					})
					if err != nil || r1["status"] != "success" {
						errCount.Add(1)
						continue
					}
					lStep = append(lStep, float64(time.Since(t0).Microseconds())/1000.0)

					// 3. waitFor ship_order -> allowed (on alternate Engine when 2 engines!)
					waDur, err := pick(1).waitForAllowed(tid, "ship_order")
					if err != nil {
						errCount.Add(1)
						continue
					}
					lAllow = append(lAllow, float64(waDur.Microseconds())/1000.0)

					// 4. recordThreadEvent issue_refund
					now = time.Now().UTC().Format(time.RFC3339Nano)
					t0 = time.Now()
					r2, err := pick(1).send("recordThreadEvent", map[string]any{
						"threadId": tid, "stepName": "issue_refund", "status": "success",
						"type": "managed", "actor": "owner", "startedAt": now, "finishedAt": now,
						"idempotencyKey": uuid.NewString(),
						"context":        map[string]string{"amount": "50"},
					})
					if err != nil || r2["status"] != "success" {
						errCount.Add(1)
						continue
					}
					lStep = append(lStep, float64(time.Since(t0).Microseconds())/1000.0)

					// 5. threadEnd
					t0 = time.Now()
					te, err := pick(0).send("threadEnd", map[string]any{
						"threadId": tid, "status": "completed",
					})
					if err != nil || te["status"] != "success" {
						errCount.Add(1)
						continue
					}
					lEnd = append(lEnd, float64(time.Since(t0).Microseconds())/1000.0)
					lFull = append(lFull, float64(time.Since(wfStart).Microseconds())/1000.0)
					completed.Add(1)
				}
				mu.Lock()
				startS = append(startS, lStart...)
				denyS = append(denyS, lDeny...)
				stepS = append(stepS, lStep...)
				allowS = append(allowS, lAllow...)
				endS = append(endS, lEnd...)
				fullS = append(fullS, lFull...)
				mu.Unlock()
			}(w)
		}
		wg.Wait()
		dur := time.Since(sweepStart).Seconds()
		wfCount := int(completed.Load())
		totalOps := len(startS) + len(denyS) + len(stepS) + len(allowS) + len(endS)
		return perfSweepResult{
			Concurrency:   concurrency,
			Workflows:     wfCount,
			DurationSec:   round3(dur),
			WorkflowsPerS: round3(float64(wfCount) / dur),
			OpsPerSec:     round3(float64(totalOps) / dur),
			Errors:        int(errCount.Load()),
			StartThread:   summarizeMs(startS),
			WaitDenied:    summarizeMs(denyS),
			RecordStep:    summarizeMs(stepS),
			WaitAllowed:   summarizeMs(allowS),
			ThreadEnd:     summarizeMs(endS),
			FullWorkflow:  summarizeMs(fullS),
		}
	}

	backendLabel := "postgres+mirror+nats"
	report := perfReport{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Backend:   backendLabel,
		GoVersion: runtime.Version(),
		OSArch:    runtime.GOOS + "/" + runtime.GOARCH,
		NumCPU:    runtime.NumCPU(),
	}

	// --- SUITE A: Single-Engine Baseline ---
	t.Logf("=== Suite A: 1-Engine Baseline (%s) ===", backendLabel)
	for _, cfg := range []struct{ c, n int }{{1, 48}, {8, 96}, {32, 192}} {
		res := runSweep([]string{engineAURL}, cfg.c, cfg.n)
		report.SingleEngine.Sweeps = append(report.SingleEngine.Sweeps, res)
		t.Logf("1-Engine c=%d: %.1f wf/s (%.1f ops/s) | waitAllowed p50=%.2fms p95=%.2fms p99=%.2fms | step p50=%.2fms p95=%.2fms | errs=%d",
			cfg.c, res.WorkflowsPerS, res.OpsPerSec, res.WaitAllowed.P50Ms, res.WaitAllowed.P95Ms, res.WaitAllowed.P99Ms, res.RecordStep.P50Ms, res.RecordStep.P95Ms, res.Errors)
	}

	// Long thread (200 steps on 1 thread)
	{
		ws := dialPerfWS(t, engineAURL, apiKey, "long-thread")
		st, err := ws.send("startThread", map[string]any{"label": "long-200", "contractName": "refunds", "role": "owner"})
		if err != nil || st["status"] != "success" {
			t.Fatalf("long thread start failed: %v %v", err, st)
		}
		tid := st["threadId"].(string)
		var b1, b2, b3 []float64
		for i := 1; i <= 200; i++ {
			stepName := "take_payment"
			amt := "100"
			if i > 1 && i%2 == 0 {
				stepName = "issue_refund"
				amt = "10"
			}
			now := time.Now().UTC().Format(time.RFC3339Nano)
			t0 := time.Now()
			r, err := ws.send("recordThreadEvent", map[string]any{
				"threadId": tid, "stepName": stepName, "status": "success",
				"type": "managed", "actor": "owner", "startedAt": now, "finishedAt": now,
				"idempotencyKey": uuid.NewString(),
				"context":        map[string]string{"amount": amt},
			})
			if err != nil || r["status"] != "success" {
				t.Fatalf("long thread step %d failed: %v %v", i, err, r)
			}
			ms := float64(time.Since(t0).Microseconds()) / 1000.0
			switch {
			case i <= 50:
				b1 = append(b1, ms)
			case i <= 150:
				b2 = append(b2, ms)
			default:
				b3 = append(b3, ms)
			}
		}
		_, _ = ws.send("threadEnd", map[string]any{"threadId": tid, "status": "completed"})
		ws.Close()
		report.SingleEngine.LongThread = perfLongThreadResult{
			TotalSteps:    200,
			Steps1To50:    summarizeMs(b1),
			Steps51To150:  summarizeMs(b2),
			Steps151To200: summarizeMs(b3),
		}
		t.Logf("1-Engine LongThread (200 steps): 1..50 p50=%.2fms p95=%.2fms | 151..200 p50=%.2fms p95=%.2fms",
			report.SingleEngine.LongThread.Steps1To50.P50Ms, report.SingleEngine.LongThread.Steps1To50.P95Ms,
			report.SingleEngine.LongThread.Steps151To200.P50Ms, report.SingleEngine.LongThread.Steps151To200.P95Ms)
	}

	// No-contract thread sweep (c=32, 192 workflows x [startThread + 3 steps + threadEnd]):
	// measures the zero-read / no-wait-barrier fast path for threads without a rulebook.
	{
		const concurrency, totalWorkflows = 32, 192
		var mu sync.Mutex
		var startS, stepS, endS, fullS []float64
		var errCount, completed atomic.Int64
		conns := make([]*perfWS, concurrency)
		for w := 0; w < concurrency; w++ {
			conns[w] = dialPerfWS(t, engineAURL, apiKey, fmt.Sprintf("nocontract-w%d", w))
		}
		jobs := make(chan int, totalWorkflows)
		for i := 0; i < totalWorkflows; i++ {
			jobs <- i
		}
		close(jobs)
		sweepStart := time.Now()
		var wg sync.WaitGroup
		for w := 0; w < concurrency; w++ {
			wg.Add(1)
			go func(ws *perfWS) {
				defer wg.Done()
				var lStart, lStep, lEnd, lFull []float64
				for range jobs {
					wfStart := time.Now()
					t0 := time.Now()
					st, err := ws.send("startThread", map[string]any{"label": "no-contract"})
					if err != nil || st["status"] != "success" {
						errCount.Add(1)
						continue
					}
					lStart = append(lStart, float64(time.Since(t0).Microseconds())/1000.0)
					tid := st["threadId"].(string)
					failed := false
					for sIdx := 0; sIdx < 3; sIdx++ {
						now := time.Now().UTC().Format(time.RFC3339Nano)
						t0 = time.Now()
						r, err := ws.send("recordThreadEvent", map[string]any{
							"threadId": tid, "stepName": fmt.Sprintf("event_%d", sIdx), "status": "success",
							"type": "managed", "actor": "owner", "startedAt": now, "finishedAt": now,
							"idempotencyKey": uuid.NewString(),
							"context":        map[string]string{"idx": fmt.Sprintf("%d", sIdx)},
						})
						if err != nil || r["status"] != "success" {
							errCount.Add(1)
							failed = true
							break
						}
						lStep = append(lStep, float64(time.Since(t0).Microseconds())/1000.0)
					}
					if failed {
						continue
					}
					t0 = time.Now()
					te, err := ws.send("threadEnd", map[string]any{"threadId": tid, "status": "completed"})
					if err != nil || te["status"] != "success" {
						errCount.Add(1)
						continue
					}
					lEnd = append(lEnd, float64(time.Since(t0).Microseconds())/1000.0)
					lFull = append(lFull, float64(time.Since(wfStart).Microseconds())/1000.0)
					completed.Add(1)
				}
				mu.Lock()
				startS = append(startS, lStart...)
				stepS = append(stepS, lStep...)
				endS = append(endS, lEnd...)
				fullS = append(fullS, lFull...)
				mu.Unlock()
			}(conns[w])
		}
		wg.Wait()
		for _, c := range conns {
			c.Close()
		}
		dur := time.Since(sweepStart).Seconds()
		wfCount := int(completed.Load())
		totalOps := len(startS) + len(stepS) + len(endS)
		nc := perfSweepResult{
			Concurrency:   concurrency,
			Workflows:     wfCount,
			DurationSec:   round3(dur),
			WorkflowsPerS: round3(float64(wfCount) / dur),
			OpsPerSec:     round3(float64(totalOps) / dur),
			Errors:        int(errCount.Load()),
			StartThread:   summarizeMs(startS),
			RecordStep:    summarizeMs(stepS),
			ThreadEnd:     summarizeMs(endS),
			FullWorkflow:  summarizeMs(fullS),
		}
		report.SingleEngine.NoContractC32 = &nc
		t.Logf("1-Engine NoContract c=32: %.1f wf/s (%.1f ops/s) | start p50=%.2fms | step p50=%.2fms p95=%.2fms | end p50=%.2fms | errs=%d",
			nc.WorkflowsPerS, nc.OpsPerSec, nc.StartThread.P50Ms, nc.RecordStep.P50Ms, nc.RecordStep.P95Ms, nc.ThreadEnd.P50Ms, nc.Errors)
	}

	// --- SUITE B: 2-Engine Multi-Instance Benchmark ---
	t.Logf("=== Suite B: 2-Engine Multi-Instance (%s) ===", backendLabel)
	engineBURL, _ := startEngine("engine-b")

	// B1. Same-thread cross-instance ping-pong (50 iterations)
	{
		wsA := dialPerfWS(t, engineAURL, apiKey, "ping-a")
		wsB := dialPerfWS(t, engineBURL, apiKey, "ping-b")
		var wakeS, recS, fullS []float64
		errs := 0
		for i := 0; i < 50; i++ {
			tFull := time.Now()
			st, err := wsA.send("startThread", map[string]any{"label": "ping-pong", "contractName": "refunds", "role": "owner"})
			if err != nil || st["status"] != "success" {
				errs++
				continue
			}
			tid := st["threadId"].(string)

			now := time.Now().UTC().Format(time.RFC3339Nano)
			tStep := time.Now()
			r1, err := wsA.send("recordThreadEvent", map[string]any{
				"threadId": tid, "stepName": "take_payment", "status": "success",
				"type": "managed", "actor": "owner", "startedAt": now, "finishedAt": now,
				"idempotencyKey": uuid.NewString(),
				"context":        map[string]string{"amount": "100"},
			})
			if err != nil || r1["status"] != "success" {
				errs++
				continue
			}
			recS = append(recS, float64(time.Since(tStep).Microseconds())/1000.0)

			// Immediately ask Engine B for waitFor("ship_order") -> must see Engine A's step via shared PostgreSQL!
			waDur, err := wsB.waitForAllowed(tid, "ship_order")
			if err != nil {
				errs++
				continue
			}
			wakeS = append(wakeS, float64(waDur.Microseconds())/1000.0)

			now = time.Now().UTC().Format(time.RFC3339Nano)
			tStep = time.Now()
			r2, err := wsB.send("recordThreadEvent", map[string]any{
				"threadId": tid, "stepName": "issue_refund", "status": "success",
				"type": "managed", "actor": "owner", "startedAt": now, "finishedAt": now,
				"idempotencyKey": uuid.NewString(),
				"context":        map[string]string{"amount": "40"},
			})
			if err != nil || r2["status"] != "success" {
				errs++
				continue
			}
			recS = append(recS, float64(time.Since(tStep).Microseconds())/1000.0)

			_, _ = wsA.send("threadEnd", map[string]any{"threadId": tid, "status": "completed"})
			fullS = append(fullS, float64(time.Since(tFull).Microseconds())/1000.0)
		}
		wsA.Close()
		wsB.Close()
		report.TwoEngine.PingPong = perfPingPongResult{
			Iterations:        50,
			CrossInstanceWake: summarizeMs(wakeS),
			CrossRecordStep:   summarizeMs(recS),
			FullPingPong:      summarizeMs(fullS),
			Errors:            errs,
		}
		t.Logf("2-Engine PingPong (50x): A->B wake p50=%.2fms p95=%.2fms p99=%.2fms max=%.2fms | errs=%d",
			report.TwoEngine.PingPong.CrossInstanceWake.P50Ms, report.TwoEngine.PingPong.CrossInstanceWake.P95Ms,
			report.TwoEngine.PingPong.CrossInstanceWake.P99Ms, report.TwoEngine.PingPong.CrossInstanceWake.MaxMs, errs)
	}

	// B2. 32 concurrent threads alternating every operation across Engine A and Engine B
	res2 := runSweep([]string{engineAURL, engineBURL}, 32, 192)
	report.TwoEngine.Concurrent32 = res2
	t.Logf("2-Engine c=32: %.1f wf/s (%.1f ops/s) | waitAllowed p50=%.2fms p95=%.2fms p99=%.2fms | step p50=%.2fms p95=%.2fms | errs=%d",
		res2.WorkflowsPerS, res2.OpsPerSec, res2.WaitAllowed.P50Ms, res2.WaitAllowed.P95Ms, res2.WaitAllowed.P99Ms, res2.RecordStep.P50Ms, res2.RecordStep.P95Ms, res2.Errors)

	// B3. Mid-thread failover: start & record take_payment on Engine A -> SIGTERM Engine A -> finish on Engine B
	{
		wsA := dialPerfWS(t, engineAURL, apiKey, "failover-a")
		st, err := wsA.send("startThread", map[string]any{"label": "failover", "contractName": "refunds", "role": "owner"})
		if err != nil || st["status"] != "success" {
			t.Fatalf("failover start: %v %v", err, st)
		}
		tid := st["threadId"].(string)
		now := time.Now().UTC().Format(time.RFC3339Nano)
		r1, err := wsA.send("recordThreadEvent", map[string]any{
			"threadId": tid, "stepName": "take_payment", "status": "success",
			"type": "managed", "actor": "owner", "startedAt": now, "finishedAt": now,
			"idempotencyKey": uuid.NewString(),
			"context":        map[string]string{"amount": "100"},
		})
		if err != nil || r1["status"] != "success" {
			t.Fatalf("failover step1: %v %v", err, r1)
		}
		wsA.Close()

		// Wait briefly for step validation on Engine A before shutting it down cleanly.
		time.Sleep(200 * time.Millisecond)
		shutDur, shutErr := stopA()
		if shutErr != nil {
			t.Fatalf("engine A shutdown error: %v", shutErr)
		}

		tResume := time.Now()
		wsB := dialPerfWS(t, engineBURL, apiKey, "failover-b")
		if _, err := wsB.waitForAllowed(tid, "ship_order"); err != nil {
			t.Fatalf("failover waitFor on Engine B failed: %v", err)
		}
		now = time.Now().UTC().Format(time.RFC3339Nano)
		r2, err := wsB.send("recordThreadEvent", map[string]any{
			"threadId": tid, "stepName": "issue_refund", "status": "success",
			"type": "managed", "actor": "owner", "startedAt": now, "finishedAt": now,
			"idempotencyKey": uuid.NewString(),
			"context":        map[string]string{"amount": "25"},
		})
		if err != nil || r2["status"] != "success" {
			t.Fatalf("failover step2 on Engine B failed: %v %v", err, r2)
		}
		te, err := wsB.send("threadEnd", map[string]any{"threadId": tid, "status": "completed"})
		if err != nil || te["status"] != "success" {
			t.Fatalf("failover threadEnd on Engine B failed: %v %v", err, te)
		}
		resumeDur := time.Since(tResume)
		wsB.Close()

		report.TwoEngine.MidThreadFail = perfFailoverResult{
			Passed:           true,
			EngineShutdownMs: round3(float64(shutDur.Microseconds()) / 1000.0),
			EngineBResumeMs:  round3(float64(resumeDur.Microseconds()) / 1000.0),
		}
		t.Logf("2-Engine Failover: PASSED (Engine A shutdown=%.1fms, Engine B resume+complete=%.1fms)",
			report.TwoEngine.MidThreadFail.EngineShutdownMs, report.TwoEngine.MidThreadFail.EngineBResumeMs)
	}

	if err := os.MkdirAll(filepath.Dir(outputPath), 0755); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outputPath, append(encoded, '\n'), 0644); err != nil {
		t.Fatal(err)
	}
	t.Logf("Wrote benchmark report to %s", outputPath)
}
