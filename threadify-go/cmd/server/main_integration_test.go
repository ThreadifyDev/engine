package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"threadify-go/shared/testutil/registryfixture"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/viper"
)

// This test uses only explicitly supplied disposable services, never developer defaults.
// Build bin/threadify-engine first and set THREADIFY_SMOKE_BINARY and THREADIFY_SMOKE_POSTGRES_URL to opt in.
func TestStandaloneBinaryPersistenceAndRestart(t *testing.T) { runStandalone(t, false) }
func TestTwoEnginesSharePostgres(t *testing.T) {
	runStandalone(t, true)
}
func runStandalone(t *testing.T, shared bool) {
	runStandaloneWorkload(t, shared, nil)
}

func runStandaloneWorkload(t *testing.T, shared bool, workload func(*testing.T, string, string, *pgxpool.Pool)) {
	binary, pgURL := os.Getenv("THREADIFY_SMOKE_BINARY"), os.Getenv("THREADIFY_SMOKE_POSTGRES_URL")
	if binary == "" || pgURL == "" {
		t.Skip("requires a built binary and explicitly supplied disposable PostgreSQL")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	company := "8bf9099d-2ff9-4d88-a2eb-acb114679909"
	registryURL := os.Getenv("THREADIFY_SMOKE_REGISTRY_URL")
	if registryURL == "" {
		registryURL = registryfixture.New(t, company).URL
	}
	work := t.TempDir()
	image, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(work, "threadify")
	if err := os.WriteFile(executable, image, 0700); err != nil {
		t.Fatal(err)
	}
	v := viper.New()
	v.SetConfigFile("../../config/config.selfhost.yaml")
	if err := v.ReadInConfig(); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	httpPort := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	for key, value := range map[string]any{
		"license_key": registryfixture.License, "registry.company_id": company,
		"server.host": "127.0.0.1", "server.port": httpPort, "postgres.url": pgURL,
		"jwks.url": "http://127.0.0.1:1/unused-jwks", "supabase.url": "",
		"archiver.streams.step_state_flush_interval_ms": 100,
	} {
		v.Set(key, value)
	}
	if shared {
		broker, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: filepath.Join(work, "shared-jetstream"), NoLog: true, NoSigs: true})
		if err != nil {
			t.Fatal(err)
		}
		go broker.Start()
		t.Cleanup(func() { broker.Shutdown(); broker.WaitForShutdown() })
		if !broker.ReadyForConnections(5 * time.Second) {
			t.Fatal("shared NATS not ready")
		}
		v.Set("nats.mode", "external")
		v.Set("nats.url", broker.ClientURL())
	}
	configPath := filepath.Join(work, "config.yaml")
	if err := v.WriteConfigAs(configPath); err != nil {
		t.Fatal(err)
	}
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", httpPort)
	client := &http.Client{Timeout: time.Second}
	launchDir := t.TempDir() // Launching elsewhere must not move persistent storage.
	start := func(configPath, baseURL string) func() {
		t.Helper()
		logs, err := os.CreateTemp(work, "engine-*.log")
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(executable, "--config", configPath)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GO_ENV=production", "THREADIFY_REGISTRY_URL=" + registryURL}
		cmd.Dir = launchDir
		cmd.Stdout = logs
		cmd.Stderr = logs
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait(); close(done) }()
		stopped := false
		t.Cleanup(func() {
			if !stopped {
				// Let the Engine shut down cleanly even when an assertion fails.
				_ = cmd.Process.Signal(syscall.SIGTERM)
				select {
				case <-done:
				case <-time.After(35 * time.Second):
					_ = cmd.Process.Kill()
					<-done
				}
			}
			logs.Close()
		})
		deadline := time.Now().Add(25 * time.Second)
		for {
			select {
			case err := <-done:
				data, _ := os.ReadFile(logs.Name())
				t.Fatalf("engine exited: %v\n%s", err, data)
			default:
			}
			response, err := client.Get(baseURL + "/health")
			if err == nil {
				var health map[string]any
				_ = json.NewDecoder(response.Body).Decode(&health)
				response.Body.Close()
				if response.StatusCode == 200 && health["persistence"] == "ok" && health["nats"] == "ok" {
					break
				}
			}
			if time.Now().After(deadline) {
				data, _ := os.ReadFile(logs.Name())
				t.Fatalf("engine not ready\n%s", data)
			}
			time.Sleep(50 * time.Millisecond)
		}
		healthCmd := exec.Command(executable, "--config", configPath, "--healthcheck")
		healthCmd.Env = cmd.Env
		healthCmd.Dir = work
		// Background persistence readiness can briefly transition during recovery;
		// require the CLI probe to become healthy within the same startup budget.
		probeDeadline := time.Now().Add(10 * time.Second)
		for {
			probe := exec.Command(executable, "--config", configPath, "--healthcheck")
			probe.Env = healthCmd.Env
			probe.Dir = healthCmd.Dir
			out, err := probe.CombinedOutput()
			if err == nil {
				break
			}
			if time.Now().After(probeDeadline) {
				data, _ := os.ReadFile(logs.Name())
				t.Fatalf("binary healthcheck: %v %s\n%s", err, out, data)
			}
			time.Sleep(100 * time.Millisecond)
		}
		return func() {
			t.Helper()
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case err := <-done:
				stopped = true
				if err != nil {
					data, _ := os.ReadFile(logs.Name())
					t.Fatalf("shutdown: %v\n%s", err, data)
				}
			case <-time.After(35 * time.Second):
				t.Fatal("shutdown did not complete")
			}
		}
	}
	stop := start(configPath, baseURL)
	// Omitted broker configuration stores data beside the installed executable.
	if _, err := os.Stat(filepath.Join(work, "data", "jetstream")); err != nil && !shared {
		t.Fatalf("binary-relative broker store missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(launchDir, "data")); !os.IsNotExist(err) {
		t.Fatalf("storage leaked into working directory: %v", err)
	}
	apiURL := baseURL
	var stopJoiner func()
	var joinPath, joinURL string
	if shared {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		joinPort := l.Addr().(*net.TCPAddr).Port
		l.Close()
		v.Set("server.port", joinPort)
		joinPath = filepath.Join(work, "join.yaml")
		joinURL = fmt.Sprintf("http://127.0.0.1:%d", joinPort)
		if err := v.WriteConfigAs(joinPath); err != nil {
			t.Fatal(err)
		}
		stopJoiner = start(joinPath, joinURL)
		apiURL = startSharedProxy(t, baseURL, joinURL)
	}
	fixtureTimeout := 150 * time.Second
	if os.Getenv("THREADIFY_HARNEST_TEST_PYTHON") != "" {
		fixtureTimeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), fixtureTimeout)
	defer cancel()
	pool, err := pgxpool.New(ctx, pgURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	account, keyID := uuid.NewString(), uuid.NewString()
	apiKey := "tf_" + uuid.NewString()
	hash := sha256.Sum256([]byte(apiKey))
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO companies(id,name) VALUES($1,'Standalone test') ON CONFLICT(id) DO NOTHING", []any{company}},
		{"INSERT INTO teams(id,company_id,name,slug,is_default) VALUES(gen_random_uuid()::text,$1,'Default','default',true) ON CONFLICT DO NOTHING", []any{company}},
		{"INSERT INTO service_accounts(id,company_id,team_id,name) VALUES($1,$2::varchar,(SELECT id FROM teams WHERE company_id=$2::varchar AND is_default=true LIMIT 1),'Test service')", []any{account, company}},
		{"INSERT INTO api_keys(id,service_account_id,company_id,key_hash,key_prefix,name) VALUES($1,$2,$3,$4,'tf_','Smoke key')", []any{keyID, account, company, hex.EncodeToString(hash[:])}},
		{"INSERT INTO user_roles(principal_id,principal_type,role_name,assigned_by) VALUES($1,'service_account','owner',$1)", []any{account}},
		{"INSERT INTO user_roles(principal_id,principal_type,role_name,assigned_by) VALUES($1,'service_account','admin',$1)", []any{account}},
	} {
		if _, err := pool.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	if workload != nil {
		workload(t, apiURL, apiKey, pool)
		if stopJoiner != nil {
			stopJoiner()
		}
		stop()
		return
	}
	// Opt-in workloads reuse the isolated binary/Registry fixture.
	output := os.Getenv("THREADIFY_PERF_OUTPUT")
	profileOutput := os.Getenv("THREADIFY_PROFILE_WORKLOAD_OUTPUT")
	if profileOutput != "" {
		output = profileOutput
	}
	if output != "" {
		script, err := sdkSmokeScript("performance-wait.mjs")
		if err != nil {
			t.Fatal(err)
		}
		sdkDir := filepath.Dir(filepath.Dir(script))
		if profileOutput != "" {
			script, err = filepath.Abs("../../scripts/entity-profile-workload.mjs")
			if err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("node", script, apiURL, apiKey, output)
		cmd.Env = append(os.Environ(), "THREADIFY_PROFILE_SDK="+sdkDir)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("SDK performance run: %v", err)
		}
		if stopJoiner != nil {
			stopJoiner()
		}
		stop()
		return
	}
	rpc := connectGRPCTestClient(t, apiURL, apiKey, "standalone-test")
	defer rpc.Close()
	_, watchErr := rpc.OpenWatch(t)
	var ids []string
	for i := 0; i < 5; i++ {
		response := rpc.MustSend(t, "startThread", map[string]any{"label": "standalone smoke", "role": "owner"}, "success")
		ids = append(ids, response["threadId"].(string))
	}
	// Admission commits usage to JetStream before acknowledging requests. SQL
	// reporting follows asynchronously, so wait for the projection to include
	// all input and output bytes sent over gRPC before taking the restart baseline.
	usageBefore := waitUsageMetric(t, ctx, pool, "threadify.input.bytes", rpc.SentBytes())
	outputBefore := waitUsageMetric(t, ctx, pool, "threadify.output.bytes", rpc.RecvBytes())
	t.Logf("gRPC bandwidth projected: input=%d bytes (sent %d), output=%d bytes (recv %d)", usageBefore, rpc.SentBytes(), outputBefore, rpc.RecvBytes())
	// Exercise HTTP reads after this check so their request/response bodies cannot
	// mask missing gRPC accounting.
	verifyReadsAreGraphQL(t, apiURL, apiKey)
	// The real-handler run must exercise the periodic signed heartbeat and usage
	// acknowledgement, not just the startup handshake. Fixture-only runs stay quick.
	if os.Getenv("THREADIFY_SMOKE_REGISTRY_URL") != "" {
		flushDeadline := time.Now().Add(80 * time.Second)
		for {
			var pending int64
			if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM threadify_registry_outbox").Scan(&pending); err != nil {
				t.Fatal(err)
			}
			if pending == 0 {
				break
			}
			if time.Now().After(flushDeadline) {
				t.Fatal("Registry did not acknowledge the signed usage outbox")
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	// Leave the authenticated gRPC session and active Watch stream open: shutdown
	// must close and drain them cleanly.
	if stopJoiner != nil {
		stopJoiner()
	}
	stop()
	assertWatchClosedOnShutdown(t, watchErr)
	stop = start(configPath, baseURL)
	if shared {
		stopJoiner = start(joinPath, joinURL)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		var count int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM threads WHERE id = ANY($1)", ids).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count == len(ids) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("persisted %d/%d accepted threads after restart", count, len(ids))
		}
		time.Sleep(100 * time.Millisecond)
	}
	usageAfter := readUsageMetric(t, ctx, pool, "threadify.input.bytes")
	if usageAfter < usageBefore {
		t.Fatal("restart reset input bandwidth accounting")
	}
	outputAfter := readUsageMetric(t, ctx, pool, "threadify.output.bytes")
	if outputAfter < outputBefore {
		t.Fatal("restart reset output bandwidth accounting")
	}
	response, err := client.Get(baseURL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatal("metrics unavailable")
	}
	if stopJoiner != nil {
		stopJoiner()
	}
	stop()
}

func startSharedProxy(t *testing.T, addresses ...string) string {
	t.Helper()
	rpcTransport := http.DefaultTransport.(*http.Transport).Clone()
	rpcTransport.Protocols = new(http.Protocols)
	rpcTransport.Protocols.SetUnencryptedHTTP2(true)
	httpTargets := make([]*httputil.ReverseProxy, 0, len(addresses))
	rpcTargets := make([]*httputil.ReverseProxy, 0, len(addresses))
	for _, address := range addresses {
		u, _ := url.Parse(address)
		httpTargets = append(httpTargets, httputil.NewSingleHostReverseProxy(u))
		rpcProxy := httputil.NewSingleHostReverseProxy(u)
		rpcProxy.Transport = rpcTransport
		rpcProxy.FlushInterval = -1
		rpcTargets = append(rpcTargets, rpcProxy)
	}
	var requests, rpcConns atomic.Uint64
	var mu sync.Mutex
	connTargets := map[string]int{}
	pickRPC := func(r *http.Request) *httputil.ReverseProxy {
		mu.Lock()
		defer mu.Unlock()
		idx, ok := connTargets[r.RemoteAddr]
		if !ok || strings.HasSuffix(r.URL.Path, "/Connect") {
			idx = int(rpcConns.Add(1) % uint64(len(rpcTargets)))
			connTargets[r.RemoteAddr] = idx
		}
		return rpcTargets[idx]
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/threadify.v1.ThreadifyService/") {
			pickRPC(r).ServeHTTP(w, r)
			return
		}
		httpTargets[requests.Add(1)%uint64(len(httpTargets))].ServeHTTP(w, r)
	}))
	server.Config.Protocols = new(http.Protocols)
	server.Config.Protocols.SetHTTP1(true)
	server.Config.Protocols.SetUnencryptedHTTP2(true)
	server.Start()
	t.Cleanup(func() {
		server.Close()
		rpcTransport.CloseIdleConnections()
	})
	return server.URL
}

func waitUsageMetric(t *testing.T, ctx context.Context, pool *pgxpool.Pool, metric string, minBytes int64) int64 {
	t.Helper()
	if minBytes <= 0 {
		t.Fatalf("expected positive byte count for %s, got %d", metric, minBytes)
	}
	meteringCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var total int64
	for {
		err := pool.QueryRow(meteringCtx,
			"SELECT COALESCE(sum(count),0) FROM threadify_registry_usage WHERE bucket_seconds>1 AND metric=$1",
			metric).Scan(&total)
		if err != nil {
			t.Fatalf("read %s projection (last count %d, need at least %d): %v", metric, total, minBytes, err)
		}
		if total >= minBytes {
			return total
		}
		select {
		case <-meteringCtx.Done():
			t.Fatalf("%s projection did not catch up: got %d bytes, need at least %d", metric, total, minBytes)
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func readUsageMetric(t *testing.T, ctx context.Context, pool *pgxpool.Pool, metric string) int64 {
	t.Helper()
	var total int64
	if err := pool.QueryRow(ctx,
		"SELECT COALESCE(sum(count),0) FROM threadify_registry_usage WHERE bucket_seconds>1 AND metric=$1",
		metric).Scan(&total); err != nil {
		t.Fatalf("read %s: %v", metric, err)
	}
	return total
}

func assertWatchClosedOnShutdown(t *testing.T, watchErr <-chan error) {
	t.Helper()
	select {
	case err := <-watchErr:
		if err == nil {
			t.Fatal("expected gRPC Watch stream error on Engine shutdown")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("active gRPC Watch stream did not close on Engine shutdown")
	}
}
