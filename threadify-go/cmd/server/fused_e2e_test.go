package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"threadify-go/shared/testutil/registryfixture"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/pkg/ledger"
)

func TestFusedIntegrationEndToEnd(t *testing.T) {
	engineBin := os.Getenv("THREADIFY_E2E_BINARY")
	cliBin := os.Getenv("THREADIFY_E2E_CLI_BINARY")
	pgBaseURL := firstNonEmptyEnv("THREADIFY_E2E_POSTGRES_URL", "THREADIFY_TEST_DATABASE_URL", "THREADIFY_SMOKE_POSTGRES_URL")
	if engineBin == "" || cliBin == "" || pgBaseURL == "" {
		t.Skip("set THREADIFY_E2E_BINARY, THREADIFY_E2E_CLI_BINARY, and THREADIFY_E2E_POSTGRES_URL to run the Fused integration E2E test")
	}
	var err error
	engineBin, err = filepath.Abs(engineBin)
	require.NoError(t, err)
	cliBin, err = filepath.Abs(cliBin)
	require.NoError(t, err)

	// 1. Start a mock Fused Engine supporting OAuth PKCE, GraphQL app/version discovery,
	//    one-time family token minting, OpenAPI 3.1 export, and `/v1/apps/{app_id}/executions`.
	const (
		famID       = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
		v1ID        = "11111111-1111-1111-1111-111111111111"
		v2ID        = "22222222-2222-2222-2222-222222222222"
		mgmtToken   = "foa_e2e_mgmt_secret_token"
		familyToken = "fsk_e2e_family_runtime_token_7777"
	)

	type recordedFusedExec struct {
		AppID          string         `json:"appId"`
		Operation      string         `json:"operation"`
		IdempotencyKey string         `json:"idempotencyKey"`
		Input          map[string]any `json:"input"`
		Selector       map[string]any `json:"selector"`
	}

	var mintedTokens atomic.Int32
	var execMu sync.Mutex
	var liveExecs []recordedFusedExec

	mockFused := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/oauth/token":
			_ = r.ParseForm()
			if strings.TrimSpace(r.FormValue("code_verifier")) == "" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_request","error_description":"missing PKCE code_verifier"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  mgmtToken,
				"refresh_token": "for_e2e_refresh_token",
				"token_type":    "Bearer",
				"expires_in":    3600,
				"scope":         "app.sdk.read app.sdk.tokens.manage",
			})

		case r.Method == http.MethodPost && r.URL.Path == "/engine/graphql":
			if r.Header.Get("Authorization") != "Bearer "+mgmtToken {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"errors":[{"message":"unauthorized"}]}`))
				return
			}
			var gqlReq struct {
				Query string `json:"query"`
			}
			_ = json.NewDecoder(r.Body).Decode(&gqlReq)
			if strings.Contains(gqlReq.Query, "appFamilies") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"appFamilies": map[string]any{
							"items": []map[string]any{{
								"app_family_id":     famID,
								"name":              "disputes-sdk",
								"kind":              "sdk",
								"version_count":     2,
								"latest_version":    "1.2.0",
								"latest_version_id": v2ID,
								"latest_status":     "active",
							}},
							"total": 1,
						},
					},
				})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"appVersions": []map[string]any{
							{"app_family_id": famID, "app_id": v2ID, "name": "disputes-sdk", "version": "1.2.0", "kind": "sdk", "status": "active", "created_at": "2026-12-06T00:00:00Z"},
							{"app_family_id": famID, "app_id": v1ID, "name": "disputes-sdk", "version": "1.1.0", "kind": "sdk", "status": "active", "created_at": "2026-12-05T00:00:00Z"},
						},
					},
				})
			}

		case r.Method == http.MethodPost && r.URL.Path == "/workspace/app-tokens":
			if r.Header.Get("Authorization") != "Bearer "+mgmtToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			mintedTokens.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":            "tok-e2e-1",
				"app_family_id": r.URL.Query().Get("app_family_id"),
				"name":          "threadify-default",
				"token":         familyToken,
			})

		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/openapi"):
			if r.Header.Get("Authorization") != "Bearer "+mgmtToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			ver := "1.1.0"
			ops := map[string]any{
				"stripe_create_refund": "#/components/schemas/StripeCreateRefundRequest",
			}
			if strings.Contains(r.URL.Path, v2ID) {
				ver = "1.2.0"
				ops["slack_post_alert"] = "#/components/schemas/SlackPostAlertRequest"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"openapi":             "3.1.0",
				"x-fused-app-name":    "disputes-sdk",
				"x-fused-app-version": ver,
				"paths": map[string]any{
					"/v1/apps/{app_id}/executions": map[string]any{
						"post": map[string]any{
							"requestBody": map[string]any{
								"content": map[string]any{
									"application/json": map[string]any{
										"schema": map[string]any{
											"discriminator": map[string]any{"mapping": ops},
										},
									},
								},
							},
						},
					},
				},
				"components": map[string]any{
					"schemas": map[string]any{
						"StripeCreateRefundRequest": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"input": map[string]any{
									"type":     "object",
									"required": []any{"amount"},
									"properties": map[string]any{
										"amount":   map[string]any{"type": "integer"},
										"chargeId": map[string]any{"type": "string"},
										"reason":   map[string]any{"type": "string"},
									},
								},
							},
						},
						"StripeCreateRefundResponse": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"results": map[string]any{
									"type": "array",
									"items": map[string]any{
										"type":     "object",
										"required": []any{"refundId"},
										"properties": map[string]any{
											"refundId": map[string]any{"type": "string"},
											"status":   map[string]any{"type": "string"},
										},
									},
								},
							},
						},
						"SlackPostAlertRequest": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"input": map[string]any{
									"type": "object",
									"properties": map[string]any{
										"channel":  map[string]any{"type": "string"},
										"refundId": map[string]any{"type": "string"},
									},
								},
							},
						},
						"SlackPostAlertResponse": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"results": map[string]any{
									"type": "array",
									"items": map[string]any{
										"type":     "object",
										"required": []any{"alertId"},
										"properties": map[string]any{
											"alertId": map[string]any{"type": "string"},
											"channel": map[string]any{"type": "string"},
										},
									},
								},
							},
						},
					},
				},
			})

		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/apps/") && strings.HasSuffix(r.URL.Path, "/executions"):
			if r.Header.Get("Authorization") != "Bearer "+familyToken {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"code":"unauthorized","message":"invalid execution token"}}`))
				return
			}
			appID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/apps/"), "/executions")
			var payload struct {
				Operation string         `json:"operation"`
				Input     map[string]any `json:"input"`
				Selector  map[string]any `json:"selector"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if payload.Operation == "__threadify_healthcheck__" {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"code":"operation_not_found","message":"unknown operation"}}`))
				return
			}
			execMu.Lock()
			liveExecs = append(liveExecs, recordedFusedExec{
				AppID:          appID,
				Operation:      payload.Operation,
				IdempotencyKey: r.Header.Get("Idempotency-Key"),
				Input:          payload.Input,
				Selector:       payload.Selector,
			})
			execMu.Unlock()

			switch payload.Operation {
			case "stripe_create_refund":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"app_id":      appID,
					"operation":   payload.Operation,
					"kind":        "physical",
					"status_code": 200,
					"results": []any{map[string]any{
						"refundId": "re_e2e_777",
						"status":   "succeeded",
					}},
				})
			case "slack_post_alert":
				if appID != v2ID {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":{"code":"operation_not_found","message":"slack_post_alert only exists on 1.2.0"}}`))
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"app_id":      appID,
					"operation":   payload.Operation,
					"kind":        "physical",
					"status_code": 200,
					"results": []any{map[string]any{
						"alertId": "alrt_e2e_888",
						"channel": payload.Input["channel"],
					}},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"code":"operation_not_found","message":"unknown operation"}}`))
			}

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockFused.Close()

	// 2. Create disposable PostgreSQL database + boot compiled Threadify Engine binary.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pgConnStr := createDisposableFusedDB(t, ctx, pgBaseURL)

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
		"registry.url":                     registryServer.URL,
		"license_key":                      registryfixture.License,
		"registry.company_id":              companyID,
		"server.host":                      "127.0.0.1",
		"server.port":                      httpPort,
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

	pool, err := pgxpool.New(ctx, pgConnStr)
	require.NoError(t, err)
	defer pool.Close()

	// Fetch active hybrid post-quantum key for cryptographic seal verification.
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

	// Bootstrap admin browser session + service account API key.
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

	doAdminReq := func(method, path string, payload any, expectedStatus int) ([]byte, map[string]any) {
		var bodyReader io.Reader
		if payload != nil {
			b, mErr := json.Marshal(payload)
			require.NoError(t, mErr)
			bodyReader = bytes.NewReader(b)
		}
		req, reqErr := http.NewRequest(method, base+path, bodyReader)
		require.NoError(t, reqErr)
		req.Header.Set("Origin", base)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for _, ck := range jar.Cookies(req.URL) {
			if strings.Contains(ck.Name, "csrf") {
				req.Header.Set("X-Threadify-CSRF", ck.Value)
			}
		}
		resp, doErr := adminClient.Do(req)
		require.NoError(t, doErr)
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		require.Equal(t, expectedStatus, resp.StatusCode, "%s %s failed: %s", method, path, string(raw))
		var out map[string]any
		require.NoError(t, json.Unmarshal(raw, &out))
		return raw, out
	}

	_, acct := doAdminReq("POST", "/v1/service-accounts", map[string]any{
		"name": "fused-e2e-svc", "description": "Fused E2E", "role": "standard_service",
	}, http.StatusCreated)
	acctID := acct["service_account"].(map[string]any)["id"].(string)
	_, err = pool.Exec(ctx, `INSERT INTO user_roles(principal_id, principal_type, role_name, assigned_by) VALUES($1, 'service_account', 'admin', $1) ON CONFLICT DO NOTHING`, acctID)
	require.NoError(t, err)
	_, keyOut := doAdminReq("POST", "/v1/api-keys", map[string]any{"name": "fused-e2e-key", "service_account_id": acctID}, http.StatusCreated)
	apiKey := keyOut["key"].(string)

	// 3. Connect Fused Engine via OAuth PKCE (`1.1.0`) -> Switch to `1.2.0` WITHOUT rotating execution token!
	exchange := func() map[string]any {
		t.Helper()
		_, startOut := doAdminReq("POST", "/v1/connectors/fused/oauth/start", map[string]any{
			"team":      "default",
			"engineUrl": mockFused.URL,
			"clientId":  "threadify-dashboard-client",
		}, http.StatusOK)
		authURL, err := url.Parse(startOut["authorizeUrl"].(string))
		require.NoError(t, err)
		require.Equal(t, "S256", authURL.Query().Get("code_challenge_method"))
		state := authURL.Query().Get("state")
		require.NotEmpty(t, state)

		_, exchangeOut := doAdminReq("POST", "/v1/connectors/fused/oauth/exchange", map[string]any{
			"code":  "auth_code_e2e",
			"state": state,
		}, http.StatusOK)
		apps := exchangeOut["apps"].([]any)
		require.Len(t, apps, 1)
		return exchangeOut["status"].(map[string]any)
	}
	exchangeStatus := exchange()
	webhookSecret, _ := exchangeStatus["generatedWebhookSecret"].(string)
	require.NotEmpty(t, webhookSecret, "one-time webhook secret should be returned on initial OAuth connection creation")

	require.Equal(t, true, exchangeStatus["hasWebhookSecret"])
	var encrypted string
	require.NoError(t, pool.QueryRow(ctx, `SELECT webhook_secret_ciphertext FROM fused_connections WHERE company_id=$1`, companyID).Scan(&encrypted))
	require.True(t, strings.HasPrefix(encrypted, "enc:v1:"))
	require.NotContains(t, encrypted, webhookSecret)
	// Reconnect before signing a delivery below with the original secret.
	reconnected := exchange()
	require.Equal(t, true, reconnected["hasWebhookSecret"])
	require.NotContains(t, reconnected, "generatedWebhookSecret")

	selectRaw, _ := doAdminReq("POST", "/v1/connectors/fused/select-app", map[string]any{
		"team":               "default",
		"appFamilyId":        famID,
		"appName":            "disputes-sdk",
		"activeVersionId":    v1ID,
		"activeVersionLabel": "1.1.0",
		"webhooksEnabled":    true,
	}, http.StatusOK)
	require.Equal(t, int32(1), mintedTokens.Load(), "execution token should be minted once on initial app selection")
	require.NotContains(t, string(selectRaw), familyToken, "execution token must never leak in API responses")
	require.NotContains(t, string(selectRaw), mgmtToken, "management OAuth token must never leak in API responses")
	require.NotContains(t, string(selectRaw), webhookSecret, "webhook secret must not be re-exposed after initial generation")

	// Status reads must never return the one-time secret or tokens.
	statusRaw, statusOut := doAdminReq("GET", "/v1/connectors/fused?team=default", nil, http.StatusOK)
	require.Equal(t, true, statusOut["connected"])
	require.Equal(t, v1ID, statusOut["activeVersionId"])
	require.Equal(t, "1.1.0", statusOut["activeVersionLabel"])
	require.Equal(t, true, statusOut["hasExecutionToken"])
	require.NotContains(t, string(statusRaw), familyToken)
	require.NotContains(t, string(statusRaw), mgmtToken)
	require.NotContains(t, string(statusRaw), webhookSecret)

	// Switch activeVersionId from 1.1.0 -> 1.2.0 in 1 click without re-entering or rotating the execution token!
	_, switchOut := doAdminReq("POST", "/v1/connectors/fused/switch-version", map[string]any{
		"team":               "default",
		"activeVersionId":    v2ID,
		"activeVersionLabel": "1.2.0",
	}, http.StatusOK)
	require.Equal(t, int32(1), mintedTokens.Load(), "switching versions within the same Fused App family must reuse the existing execution token")
	require.Equal(t, v2ID, switchOut["activeVersionId"])
	require.Equal(t, "1.2.0", switchOut["activeVersionLabel"])
	require.EqualValues(t, 2, switchOut["operationCount"])

	// Test Connection against live mock Fused Engine (`__threadify_healthcheck__` + OpenAPI check).
	_, testOut := doAdminReq("POST", "/v1/connectors/fused/test", map[string]any{"team": "default"}, http.StatusOK)
	require.Equal(t, true, testOut["ok"])

	// 4. Generate Fused operation types with the CLI, configure the mapping,
	//    dry-run test with `--mock-fused`, and publish the rulebook & job!
	workDir := filepath.Join(dir, "fused-workspace")
	require.NoError(t, os.MkdirAll(filepath.Join(workDir, "threadify", "rulebooks"), 0755))
	require.NoError(t, os.MkdirAll(filepath.Join(workDir, "threadify", "jobs"), 0755))

	runCLI := func(args ...string) string {
		cctx, ccancel := context.WithTimeout(ctx, 30*time.Second)
		defer ccancel()
		c := exec.CommandContext(cctx, cliBin, args...)
		c.Dir = workDir
		c.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + workDir,
			"THREADIFY_CLI_CONFIG=" + filepath.Join(workDir, "cli.yaml"),
			"THREADIFY_API_KEY=" + apiKey,
			"THREADIFY_API_URL=" + base,
		}
		var stdout, stderr bytes.Buffer
		c.Stdout = &stdout
		c.Stderr = &stderr
		runErr := c.Run()
		require.NoError(t, runErr, "CLI %v failed:\nstdout: %s\nstderr: %s", args, stdout.String(), stderr.String())
		return stdout.String()
	}

	runCLI("job", "init", "example", "--provider", "fused", "--dir", "starters")
	generatedDTSBytes, err := os.ReadFile(filepath.Join(workDir, ".threadify", "types", "fused-operations.d.ts"))
	require.NoError(t, err)
	generatedDTS := string(generatedDTSBytes)
	require.Contains(t, generatedDTS, `"stripe_create_refund"`)
	require.Contains(t, generatedDTS, `"slack_post_alert"`)

	doAdminReq("POST", "/v1/connectors/fused/mappings", map[string]any{
		"team": "default",
		"mappings": []map[string]any{{
			"name": "stripe-charge-disputed", "service": "stripe", "event": "charge.disputed",
			"rulebook": "dispute_resolution", "step": "dispute_received", "threadKeyPath": "data.object.id",
			"refs":    map[string]string{"charge_id": "data.object.charge", "customer_id": "data.object.customer"},
			"context": map[string]string{"amount": "data.object.amount", "reason": "data.object.reason"},
			"status":  "success",
		}},
	}, http.StatusOK)
	_, mappings := doAdminReq("GET", "/v1/connectors/fused/mappings?team=default", nil, http.StatusOK)
	require.Len(t, mappings["items"], 1)
	require.Equal(t, "stripe-charge-disputed", mappings["items"].([]any)[0].(map[string]any)["name"])

	// Write Rulebook (`dispute_resolution`) & Job (`resolve_dispute`).
	rulebookPath := filepath.Join(workDir, "threadify", "rulebooks", "dispute_resolution.rulebook.ts")
	require.NoError(t, os.WriteFile(rulebookPath, []byte(`import { buildRule, rulebook } from "@threadify/rules";

export default rulebook("dispute_resolution", [
  buildRule("handle_dispute_received", {
    on: "dispute_received",
    severity: "critical",
    check(ctx) {
      const amount = Number(ctx.step?.context.amount ?? 0);
      if (!(amount > 0)) {
        ctx.violate("Dispute amount must be positive");
        return;
      }
      ctx.triggerStep("resolve_dispute", {
        chargeId: ctx.thread.refs.charge_id ?? "",
        customerId: ctx.thread.refs.customer_id ?? "",
        amount,
      });
    },
  }),
  buildRule("verify_resolution_and_seal", {
    on: "dispute_alert_posted",
    severity: "major",
    check(ctx) {
      if (!ctx.thread.succeeded("refund_issued")) {
        ctx.violate("Dispute alert posted before refund_issued succeeded");
        return;
      }
      const alertId = String(ctx.step?.context.alertId ?? "");
      if (!alertId) {
        ctx.violate("Missing alertId on dispute_alert_posted");
        return;
      }
      ctx.closeThread("Dispute refunded and alerted via Fused", { status: "completed" });
    },
  }),
]);
`), 0644))

	jobPath := filepath.Join(workDir, "threadify", "jobs", "resolve_dispute.job.ts")
	require.NoError(t, os.WriteFile(jobPath, []byte(`import { job } from "@threadify/jobs";

export default job("resolve_dispute", {
  description: "Issue refund and post Slack dispute alert through the team's Fused App",
  async run(ctx) {
    const refund = await ctx.step(
      "refund_issued",
      async () => {
        const res = await ctx.fused(
          "stripe_create_refund",
          {
            chargeId: String(ctx.input.chargeId ?? ""),
            amount: Number(ctx.input.amount ?? 0),
            reason: "duplicate",
          },
          {
            selector: {
              endUserRef: String(ctx.input.customerId ?? ""),
              environment: "production",
            },
          }
        );
        if (!res.ok || !res.data?.refundId) {
          throw new Error("stripe_create_refund failed");
        }
        return {
          refundId: res.data.refundId,
          status: res.data.status,
        };
      },
      {
        refs: (r) => ({ refund_id: r.refundId }),
      }
    );

    await ctx.step(
      "dispute_alert_posted",
      async () => {
        const res = await ctx.fused("slack_post_alert", {
          channel: "#disputes",
          refundId: refund.refundId,
        });
        if (!res.ok || !res.data?.alertId) {
          throw new Error("slack_post_alert failed");
        }
        return {
          alertId: res.data.alertId,
          refundId: refund.refundId,
        };
      },
      {
        refs: (r) => ({ alert_id: r.alertId }),
      }
    );
  },
});
`), 0644))

	// Dry-run test with `--mock-fused` (must make zero live Fused calls!).
	mockFile := filepath.Join(workDir, "fused-mocks.json")
	require.NoError(t, os.WriteFile(mockFile, []byte(`{
  "stripe_create_refund": { "status": 200, "data": { "refundId": "re_mock_1", "status": "succeeded" } },
  "slack_post_alert": { "status": 200, "data": { "alertId": "alrt_mock_1", "channel": "#disputes" } }
}`), 0644))
	dryRunOut := runCLI(
		"job", "test", jobPath,
		"--input", `{"chargeId":"ch_dry","customerId":"cus_dry","amount":1500}`,
		"--mock-fused", mockFile, "--json",
	)
	var dry struct {
		Calls []struct {
			Operation string `json:"operation"`
			Mocked    bool   `json:"mocked"`
		} `json:"fusedCalls"`
	}
	require.NoError(t, json.Unmarshal([]byte(dryRunOut), &dry))
	require.Len(t, dry.Calls, 2)
	require.Equal(t, "stripe_create_refund", dry.Calls[0].Operation)
	require.Equal(t, "slack_post_alert", dry.Calls[1].Operation)
	require.True(t, dry.Calls[0].Mocked && dry.Calls[1].Mocked)
	execMu.Lock()
	require.Empty(t, liveExecs, "dry-run job test must not hit live Fused Engine")
	execMu.Unlock()

	// Sync & publish rulebook + job.
	runCLI("rule", "sync", "threadify/rulebooks", "--publish", "--yes")
	runCLI("job", "sync", "threadify/jobs", "--publish", "--yes")

	// Verify `jobFlowGraph` surfaces both inbound Fused mappings and outbound `fused_operation` nodes!
	gqlClient := &http.Client{Timeout: 15 * time.Second}
	queryGraphQL := func(query string, vars map[string]any) map[string]any {
		qBody, _ := json.Marshal(map[string]any{"query": query, "variables": vars})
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
		return doc["data"].(map[string]any)
	}

	connector := queryGraphQL(`{ fusedConnector(team:"default") }`, nil)
	connectorJSON, err := json.Marshal(connector)
	require.NoError(t, err)
	require.Contains(t, string(connectorJSON), `"activeVersionLabel":"1.2.0"`)
	for _, secret := range []string{familyToken, mgmtToken, webhookSecret} {
		require.NotContains(t, string(connectorJSON), secret)
	}
	fgData := queryGraphQL(`query($c:String){jobFlowGraph(rulebook:$c){nodes{id kind label} edges{from to kind}}}`, map[string]any{
		"c": "dispute_resolution",
	})
	fgRaw, _ := json.Marshal(fgData["jobFlowGraph"])
	require.Contains(t, string(fgRaw), "fused:stripe_create_refund")
	require.Contains(t, string(fgRaw), "fused:slack_post_alert")
	require.Contains(t, string(fgRaw), "fused:stripe.charge.disputed")
	require.Contains(t, string(fgRaw), "calls_fused")

	// 5. Send signed inbound Fused webhook event -> verify deduplication -> verify rulebook triggers job ->
	//    verify `ctx.fused(...)` calls v1.2.0 with Bearer token & Idempotency-Key -> verify downstream step & PQ seal!
	webhookPayload := []byte(`{
  "id": "evt_dispute_9001",
  "service": "stripe",
  "event": "charge.disputed",
  "data": {
    "object": {
      "id": "dp_9001",
      "charge": "ch_9001",
      "customer": "cus_9001",
      "amount": 4200,
      "reason": "duplicate"
    }
  }
}`)
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	mac.Write(webhookPayload)
	sigHeader := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	sendSignedWebhook := func(deliveryID string) map[string]any {
		req, _ := http.NewRequest("POST", base+"/v1/webhooks/fused/default", bytes.NewReader(webhookPayload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Fused-Signature", sigHeader)
		req.Header.Set("X-Fused-Delivery-ID", deliveryID)
		resp, wErr := gqlClient.Do(req)
		require.NoError(t, wErr)
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, string(raw))
		var out map[string]any
		require.NoError(t, json.Unmarshal(raw, &out))
		return out
	}

	firstIngest := sendSignedWebhook("deliv_e2e_9001")
	require.Equal(t, false, firstIngest["duplicate"])
	require.EqualValues(t, 1, firstIngest["matchedMappings"])
	tids := firstIngest["threadIds"].([]any)
	require.Len(t, tids, 1)
	threadID := tids[0].(string)

	// Replay the exact same delivery ID: must be deduplicated without recording a second step!
	replayIngest := sendSignedWebhook("deliv_e2e_9001")
	require.Equal(t, true, replayIngest["duplicate"])

	// Wait for the thread to settle to `completed` after job runs & downstream rule closes it.
	if !assertEventuallyBool(20*time.Second, 50*time.Millisecond, func() bool {
		var status string
		_ = pool.QueryRow(ctx, `SELECT status FROM threads WHERE id=$1`, threadID).Scan(&status)
		return status == "completed"
	}) {
		var thStatus, wfStatus, wfErr string
		_ = pool.QueryRow(ctx, `SELECT status FROM threads WHERE id=$1`, threadID).Scan(&thStatus)
		_ = pool.QueryRow(ctx, `SELECT status, COALESCE(error, '') FROM job_runs LIMIT 1`).Scan(&wfStatus, &wfErr)
		t.Fatalf("thread %s did not complete: threadStatus=%q jobStatus=%q jobError=%q", threadID, thStatus, wfStatus, wfErr)
	}

	var completedRuns, failedRuns int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status='completed'), count(*) FILTER (WHERE status='failed') FROM job_runs`).Scan(&completedRuns, &failedRuns))
	require.Equal(t, 1, completedRuns)
	require.Equal(t, 0, failedRuns)

	// Verify mock Fused Engine received both operations against v2ID (`1.2.0`) with deterministic `Idempotency-Key`s.
	execMu.Lock()
	capturedExecs := append([]recordedFusedExec(nil), liveExecs...)
	execMu.Unlock()
	require.Len(t, capturedExecs, 2)

	require.Equal(t, v2ID, capturedExecs[0].AppID)
	require.Equal(t, "stripe_create_refund", capturedExecs[0].Operation)
	require.True(t, strings.HasPrefix(capturedExecs[0].IdempotencyKey, "wf:") && strings.HasSuffix(capturedExecs[0].IdempotencyKey, ":refund_issued"),
		"unexpected Idempotency-Key %q", capturedExecs[0].IdempotencyKey)
	require.Equal(t, "cus_9001", capturedExecs[0].Selector["end_user_ref"])
	require.Equal(t, "production", capturedExecs[0].Selector["environment"])

	require.Equal(t, v2ID, capturedExecs[1].AppID)
	require.Equal(t, "slack_post_alert", capturedExecs[1].Operation)
	require.True(t, strings.HasPrefix(capturedExecs[1].IdempotencyKey, "wf:") && strings.HasSuffix(capturedExecs[1].IdempotencyKey, ":dispute_alert_posted"),
		"unexpected Idempotency-Key %q", capturedExecs[1].IdempotencyKey)
	require.Equal(t, "re_e2e_777", capturedExecs[1].Input["refundId"])

	// Wait for all 3 ledger steps (`dispute_received`, `refund_issued`, `dispute_alert_posted`) and 4 refs to flush via archiver.
	require.Eventually(t, func() bool {
		var stepEvents, refCount int
		_ = pool.QueryRow(ctx, `SELECT count(*) FROM thread_activities WHERE thread_id=$1 AND activity_type='step_recorded'`, threadID).Scan(&stepEvents)
		_ = pool.QueryRow(ctx, `SELECT count(*) FROM thread_refs WHERE thread_id=$1 AND ref_key IN ('charge_id', 'customer_id', 'refund_id', 'alert_id')`, threadID).Scan(&refCount)
		return stepEvents == 3 && refCount == 4
	}, 15*time.Second, 100*time.Millisecond)

	// Verify cryptographic SHA3-256 hash chain + hybrid Ed25519/ML-DSA-65 post-quantum seal!
	integData := queryGraphQL(`query($id:String!){verifyThreadIntegrity(threadId:$id){verified signatureVerified totalEvents seal error}}`, map[string]any{
		"id": threadID,
	})
	integ := integData["verifyThreadIntegrity"].(map[string]any)
	require.Equal(t, true, integ["verified"], "hash chain broken on %s: %v", threadID, integ)
	require.Equal(t, true, integ["signatureVerified"], "PQ signature invalid on %s", threadID)

	sealBytes, _ := json.Marshal(integ["seal"])
	var seal ledger.Seal
	require.NoError(t, json.Unmarshal(sealBytes, &seal))
	require.NoError(t, ledger.VerifySeal(&activePub, &seal))
}

func firstNonEmptyEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func createDisposableFusedDB(t *testing.T, ctx context.Context, baseURL string) string {
	t.Helper()
	parsed, err := url.Parse(baseURL)
	require.NoError(t, err)
	adminURL := *parsed
	adminURL.Path = "/postgres"

	adminPool, err := pgxpool.New(ctx, adminURL.String())
	require.NoError(t, err)
	defer adminPool.Close()

	dbName := fmt.Sprintf("threadify_fused_e2e_%d", time.Now().UnixNano())
	_, err = adminPool.Exec(ctx, "CREATE DATABASE "+dbName)
	require.NoError(t, err)
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer ccancel()
		p, pErr := pgxpool.New(cctx, adminURL.String())
		if pErr != nil {
			return
		}
		defer p.Close()
		_, _ = p.Exec(cctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname=$1 AND pid <> pg_backend_pid()", dbName)
		_, _ = p.Exec(cctx, "DROP DATABASE IF EXISTS "+dbName)
	})

	targetURL := *parsed
	targetURL.Path = "/" + dbName
	return targetURL.String()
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
