package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"threadify-go/shared/testutil/registryfixture"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

// TestEngineWorkflowAndContractE2E compiles (or reuses THREADIFY_E2E_BINARY)
// a Threadify Engine binary from this checkout, boots it against a disposable
// PostgreSQL database and local Registry fixture, mints an owner `tfcli_`
// credential, and runs `e2e/workflow-eval/run_e2e.py` (MCP 2026-07-28 protocol,
// 7 focused contract suites, live gRPC workflow, and unhappy paths).
func TestEngineWorkflowAndContractE2E(t *testing.T) {
	if os.Getenv("THREADIFY_E2E_RUN") != "1" && os.Getenv("THREADIFY_E2E_BINARY") == "" {
		t.Skip("set THREADIFY_E2E_RUN=1 (or THREADIFY_E2E_BINARY) to run Engine contract E2E")
	}

	pgBaseURL := firstNonEmptyEnv("THREADIFY_E2E_POSTGRES_URL", "THREADIFY_TEST_DATABASE_URL", "THREADIFY_SMOKE_POSTGRES_URL")
	if pgBaseURL == "" {
		pgBaseURL = localConfigPostgresURL()
	}
	if pgBaseURL == "" {
		t.Skip("set THREADIFY_E2E_POSTGRES_URL (or configure postgres.url in ~/.config/threadify/config.yaml)")
	}

	cliBin := resolveE2ECLIBinary(t)
	engineBin := resolveOrBuildE2EEngineBinary(t)

	runnerScript, err := filepath.Abs("../../../e2e/workflow-eval/run_e2e.py")
	require.NoError(t, err)
	repoRoot, err := filepath.Abs("../../..")
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	pgConnStr := createDisposableFusedDB(t, ctx, pgBaseURL)

	dir := t.TempDir()
	companyID := "7c31b26d-0f45-4c88-90b5-57a29c142001"
	registryServer := registryfixture.New(t, companyID)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	httpPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	base := "http://127.0.0.1:" + strconv.Itoa(httpPort)

	v := viper.New()
	v.SetConfigFile("../../config/config.selfhost.yaml")
	require.NoError(t, v.ReadInConfig())
	for k, val := range map[string]any{
		"registry.url":                     registryServer.URL,
		"license_key":                      registryfixture.License,
		"registry.company_id":              companyID,
		"server.host":                      "127.0.0.1",
		"server.port":                      httpPort,
		"server.public_url":                base,
		"postgres.url":                     pgConnStr,
		"runtime_mode":                     "combined",
		"nats.mode":                        "embedded",
		"nats.store_dir":                   filepath.Join(dir, "jetstream"),
		"jwks.url":                         "http://127.0.0.1:1/unused-jwks",
		"supabase.url":                     "",
		"rate_limit.ip_rate_limit_enabled": false,
	} {
		v.Set(k, val)
	}
	configPath := filepath.Join(dir, "config.yaml")
	require.NoError(t, v.WriteConfigAs(configPath))

	logFile, err := os.OpenFile(filepath.Join(dir, "engine.log"), os.O_CREATE|os.O_WRONLY, 0600)
	require.NoError(t, err)
	engineCmd := exec.Command(engineBin, "--config", configPath)
	engineCmd.Dir = dir
	engineCmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GO_ENV=production"}
	engineCmd.Stdout = logFile
	engineCmd.Stderr = logFile
	require.NoError(t, engineCmd.Start())
	done := make(chan error, 1)
	go func() { done <- engineCmd.Wait() }()
	t.Cleanup(func() {
		_ = engineCmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			_ = engineCmd.Process.Kill()
			<-done
		}
		_ = logFile.Close()
		if t.Failed() {
			rawLog, _ := os.ReadFile(filepath.Join(dir, "engine.log"))
			t.Logf("engine.log:\n%s", rawLog)
		}
	})

	probeClient := &http.Client{Timeout: 2 * time.Second}
	require.Eventually(t, func() bool {
		resp, reqErr := probeClient.Get(base + "/health")
		if reqErr != nil {
			return false
		}
		defer resp.Body.Close()
		var h map[string]string
		_ = json.NewDecoder(resp.Body).Decode(&h)
		return resp.StatusCode == http.StatusOK && h["nats"] == "ok" && h["persistence"] == "ok"
	}, 30*time.Second, 100*time.Millisecond, "engine did not become healthy")

	apiKey := bootstrapE2EAdminKey(t, ctx, base)

	mode := firstNonEmptyEnv("THREADIFY_E2E_MODE")
	if mode == "" {
		mode = "engine"
	}
	pyCmd := exec.CommandContext(ctx, "python3", runnerScript, "--mode", mode)
	pyCmd.Dir = repoRoot
	pyCmd.Env = append(
		os.Environ(),
		"E2E_ENGINE_URL="+base,
		"E2E_API_KEY="+apiKey,
		"E2E_POSTGRES_URL="+pgConnStr,
		"THREADIFY_CLI_BIN="+cliBin,
	)
	output, runErr := pyCmd.CombinedOutput()
	t.Logf("e2e-%s output:\n%s", mode, string(output))
	require.NoError(t, runErr, "e2e-%s suite failed", mode)
}

func resolveOrBuildE2EEngineBinary(t *testing.T) string {
	t.Helper()
	if prebuilt := strings.TrimSpace(os.Getenv("THREADIFY_E2E_BINARY")); prebuilt != "" {
		abs, err := filepath.Abs(prebuilt)
		require.NoError(t, err)
		return abs
	}

	// Ensure go:embed placeholders exist in fresh checkouts where agent assets were not staged.
	assetsDir, err := filepath.Abs("../../internal/agentbundle/assets")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(assetsDir, 0755))
	ensurePlaceholder := func(name, content string) {
		p := filepath.Join(assetsDir, name)
		if _, statErr := os.Stat(p); os.IsNotExist(statErr) {
			require.NoError(t, os.WriteFile(p, []byte(content), 0644))
			t.Cleanup(func() { _ = os.Remove(p) })
		}
	}
	ensurePlaceholder("runtimes.json", "{}\n")
	ensurePlaceholder("agent-"+runtime.GOOS+"-"+runtime.GOARCH+".tar.gz", "")

	outBin := filepath.Join(t.TempDir(), "threadify-engine")
	buildCmd := exec.Command("go", "build", "-o", outBin, ".")
	buildOut, buildErr := buildCmd.CombinedOutput()
	require.NoError(t, buildErr, "go build threadify-engine failed:\n%s", string(buildOut))
	return outBin
}

func resolveE2ECLIBinary(t *testing.T) string {
	t.Helper()
	if envCLI := firstNonEmptyEnv("THREADIFY_E2E_CLI_BINARY", "THREADIFY_CLI_BIN"); envCLI != "" {
		abs, err := filepath.Abs(envCLI)
		require.NoError(t, err)
		return abs
	}
	if home, err := os.UserHomeDir(); err == nil {
		cand := filepath.Join(home, ".local", "bin", "threadify")
		if _, statErr := os.Stat(cand); statErr == nil {
			return cand
		}
	}
	found, err := exec.LookPath("threadify")
	require.NoError(t, err, "set THREADIFY_E2E_CLI_BINARY or install `threadify` on PATH")
	return found
}

func localConfigPostgresURL() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(home, ".config", "threadify", "config.yaml"))
	if err != nil {
		return ""
	}
	re := regexp.MustCompile(`(?m)postgres:\s*\n(?:\s+.*\n)*?\s+url:\s*["']?([^"'\n]+)`)
	m := re.FindSubmatch(raw)
	if len(m) < 2 {
		return ""
	}
	return strings.TrimSpace(string(m[1]))
}

func bootstrapE2EAdminKey(t *testing.T, ctx context.Context, base string) string {
	t.Helper()

	buf := make([]byte, 32)
	_, err := rand.Read(buf)
	require.NoError(t, err)
	rawCred := "tfcli_" + base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(rawCred))
	credHash := hex.EncodeToString(sum[:])

	cliClient := &http.Client{Timeout: 15 * time.Second}
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	client := &http.Client{Jar: jar, Timeout: 15 * time.Second}

	// 1. Start CLI enrollment (cookie-less CLI client).
	startBody, _ := json.Marshal(map[string]string{"credential_hash": credHash})
	startReq, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/auth/cli/start", bytes.NewReader(startBody))
	require.NoError(t, err)
	startReq.Header.Set("Content-Type", "application/json")
	startResp, err := cliClient.Do(startReq)
	require.NoError(t, err)
	startRaw, _ := io.ReadAll(startResp.Body)
	_ = startResp.Body.Close()
	require.Equal(t, http.StatusCreated, startResp.StatusCode, "POST /auth/cli/start failed: %s", string(startRaw))
	var enrollment struct {
		ID   string `json:"transaction_id"`
		Poll string `json:"poll_token"`
		URL  string `json:"verification_url"`
	}
	require.NoError(t, json.Unmarshal(startRaw, &enrollment))
	verURL, err := url.Parse(enrollment.URL)
	require.NoError(t, err)
	frag, err := url.ParseQuery(verURL.Fragment)
	require.NoError(t, err)

	// 2. Establish owner browser session via license exchange.
	exBody, _ := json.Marshal(map[string]string{"api_key": registryfixture.License})
	exReq, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/auth/api-key/exchange", bytes.NewReader(exBody))
	require.NoError(t, err)
	exReq.Header.Set("Origin", base)
	exReq.Header.Set("Content-Type", "application/json")
	exResp, err := client.Do(exReq)
	require.NoError(t, err)
	_ = exResp.Body.Close()
	require.Equal(t, http.StatusOK, exResp.StatusCode)

	// 3. Approve CLI credential from owner browser session.
	approveBody, _ := json.Marshal(map[string]string{
		"transaction_id": enrollment.ID,
		"browser_token":  frag.Get("browser_token"),
	})
	approveReq, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/auth/cli/approve", bytes.NewReader(approveBody))
	require.NoError(t, err)
	approveReq.Header.Set("Origin", base)
	approveReq.Header.Set("Content-Type", "application/json")
	for _, ck := range jar.Cookies(approveReq.URL) {
		if strings.Contains(ck.Name, "csrf") {
			approveReq.Header.Set("X-Threadify-CSRF", ck.Value)
		}
	}
	approveResp, err := client.Do(approveReq)
	require.NoError(t, err)
	approveRaw, _ := io.ReadAll(approveResp.Body)
	_ = approveResp.Body.Close()
	require.Equal(t, http.StatusOK, approveResp.StatusCode, "POST /auth/cli/approve failed: %s", string(approveRaw))

	// 4. Poll to confirm enrollment completed (cookie-less CLI client).
	pollBody, _ := json.Marshal(map[string]string{"transaction_id": enrollment.ID, "poll_token": enrollment.Poll})
	pollReq, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/auth/cli/poll", bytes.NewReader(pollBody))
	require.NoError(t, err)
	pollReq.Header.Set("Content-Type", "application/json")
	pollResp, err := cliClient.Do(pollReq)
	require.NoError(t, err)
	pollRaw, _ := io.ReadAll(pollResp.Body)
	_ = pollResp.Body.Close()
	require.Equal(t, http.StatusOK, pollResp.StatusCode, "POST /auth/cli/poll failed: %s", string(pollRaw))

	return rawCred
}
