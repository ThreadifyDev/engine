package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/spf13/viper"
	collecttracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"

	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/internal/retention"
	"threadify-go/shared/ingestion"
	"threadify-go/shared/testutil/registryfixture"
)

// TestPostgresMultiEngineParity exercises every live-state responsibility
// against 2 live threadify-engine processes backed solely by PostgreSQL.
// Opt in via THREADIFY_PG_PARITY=1 (invoked by scripts/test-postgres-parity.sh).
func TestPostgresMultiEngineParity(t *testing.T) {
	if os.Getenv("THREADIFY_PG_PARITY") == "" {
		t.Skip("run scripts/test-postgres-parity.sh to execute this parity suite")
	}
	binary := os.Getenv("THREADIFY_SMOKE_BINARY")
	pgURL := os.Getenv("THREADIFY_SMOKE_POSTGRES_URL")
	if binary == "" || pgURL == "" {
		t.Fatal("THREADIFY_SMOKE_BINARY and THREADIFY_SMOKE_POSTGRES_URL are required")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}

	company := "8bf9099d-2ff9-4d88-a2eb-acb114679909"
	registryURL := registryfixture.New(t, company).URL
	work := t.TempDir()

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

	startEngine := func(name string) string {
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
			"jwt.secret":                                    "parity-jwt-secret-key-32-bytes-min",
			"jwt.issuer":                                    "threadify-parity",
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
		t.Cleanup(func() {
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(15 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
			logFile.Close()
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
		return baseURL
	}

	engineA := startEngine("parity-a")
	engineB := startEngine("parity-b")

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, pgURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	if _, err := pool.Exec(ctx, "INSERT INTO companies(id,name) VALUES($1,'Parity Co') ON CONFLICT(id) DO NOTHING", company); err != nil {
		t.Fatal(err)
	}
	createAPIKey := func(label string) (accountID, apiKey string) {
		accountID = uuid.NewString()
		keyID := uuid.NewString()
		apiKey = "tf_parity_" + uuid.NewString()
		sum := sha256.Sum256([]byte(apiKey))
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{"INSERT INTO teams(id,company_id,name,slug,is_default) VALUES(gen_random_uuid()::text,$1,'Default','default',true) ON CONFLICT DO NOTHING", []any{company}},
			{"INSERT INTO service_accounts(id,company_id,team_id,name) VALUES($1,$2::varchar,(SELECT id FROM teams WHERE company_id=$2::varchar AND is_default=true LIMIT 1),$3)", []any{accountID, company, label}},
			{"INSERT INTO api_keys(id,service_account_id,company_id,key_hash,key_prefix) VALUES($1,$2,$3,$4,'tf_par')", []any{keyID, accountID, company, hex.EncodeToString(sum[:])}},
			{"INSERT INTO user_roles(principal_id,principal_type,role_name,assigned_by) VALUES($1,'service_account','owner',$1)", []any{accountID}},
			{"INSERT INTO user_roles(principal_id,principal_type,role_name,assigned_by) VALUES($1,'service_account','admin',$1)", []any{accountID}},
		} {
			if _, err := pool.Exec(ctx, q.sql, q.args...); err != nil {
				t.Fatal(err)
			}
		}
		return accountID, apiKey
	}

	_, ownerKey := createAPIKey("Owner SA")
	_, carrierKey := createAPIKey("Carrier SA")
	_, intruderKey := createAPIKey("Intruder SA")

	// Publish rulebook testing step prerequisites AND ref-based `before` rules.
	parityJS := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("parity_flow", [
  buildRule("payment positive", {
    on: "take_payment",
    severity: "critical",
    check({ step, violate }) {
      if (Number(step.context.amount) <= 0) violate("Amount must be positive");
    },
  }),
  buildRule("ship requires payment", {
    before: "ship_order",
    check({ thread, deny }) {
      if (!thread.succeeded("take_payment")) deny("Payment required");
    },
  }),
  buildRule("expedite requires high priority ref", {
    before: "expedite",
    check({ thread, deny }) {
      if ((thread.refs || {}).priority !== "high") deny("Priority ref must be high");
    },
  }),
]);`
	syncBody, _ := json.Marshal(map[string]any{"source": parityJS, "compiled": parityJS, "publish": true})
	syncReq, _ := http.NewRequest("POST", engineA+"/v1/rulebooks/sync", bytes.NewReader(syncBody))
	syncReq.Header.Set("Content-Type", "application/json")
	syncReq.Header.Set("X-API-Key", ownerKey)
	syncResp, err := http.DefaultClient.Do(syncReq)
	if err != nil || syncResp.StatusCode != 200 {
		var body []byte
		if syncResp != nil {
			body, _ = io.ReadAll(syncResp.Body)
			syncResp.Body.Close()
		}
		t.Fatalf("sync parity_flow failed: err=%v resp=%s", err, body)
	}
	syncResp.Body.Close()

	var retainedThreadID string

	// 1. Bound invocationId lifecycle, competing claim race, cancel, and waitFor(stepId) across Engine A <-> B.
	t.Run("BoundInvocationAndCancel", func(t *testing.T) {
		wsA := dialPerfWS(t, engineA, ownerKey, "inv-a")
		defer wsA.Close()
		wsB := dialPerfWS(t, engineB, ownerKey, "inv-b")
		defer wsB.Close()

		st, err := wsA.send("startThread", map[string]any{"label": "bound-inv", "contractName": "parity_flow", "role": "merchant"})
		if err != nil || st["status"] != "success" {
			t.Fatalf("startThread: %v %v", err, st)
		}
		tid := st["threadId"].(string)
		retainedThreadID = tid

		now := time.Now().UTC().Format(time.RFC3339Nano)
		rec, err := wsA.send("recordThreadEvent", map[string]any{
			"threadId": tid, "stepName": "take_payment", "status": "success",
			"type": "managed", "actor": "merchant", "startedAt": now, "finishedAt": now,
			"idempotencyKey": uuid.NewString(), "context": map[string]string{"amount": "250"},
		})
		if err != nil || rec["status"] != "success" {
			t.Fatalf("record take_payment: %v %v", err, rec)
		}
		paymentStepID := rec["stepId"].(string)

		// Poll waitFor(stepId) on Engine B until validation finishes with "passed".
		deadline := time.Now().Add(5 * time.Second)
		for {
			res, err := wsB.send("waitFor", map[string]any{
				"threadId": tid, "stepName": "take_payment", "stepId": paymentStepID, "timeoutMs": 500,
			})
			if err != nil {
				t.Fatalf("waitFor stepId: %v", err)
			}
			if res["decision"] == "passed" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("waitFor stepId never passed; last=%v", res)
			}
			time.Sleep(10 * time.Millisecond)
		}

		// Claim inv1 on Engine A.
		inv1 := uuid.NewString()
		w1, err := wsA.send("can", map[string]any{
			"threadId": tid, "stepName": "ship_order", "invocationId": inv1, "timeoutMs": 500,
		})
		if err != nil || w1["decision"] != "allowed" {
			t.Fatalf("claim inv1 on A: %v %v", err, w1)
		}

		// Idempotent re-claim of inv1 on Engine B -> allowed.
		w1b, err := wsB.send("can", map[string]any{
			"threadId": tid, "stepName": "ship_order", "invocationId": inv1, "timeoutMs": 500,
		})
		if err != nil || w1b["decision"] != "allowed" {
			t.Fatalf("idempotent re-claim inv1 on B: %v %v", err, w1b)
		}

		// Competing claim inv2 while inv1 is outstanding must NOT be allowed (times out while pending).
		inv2 := uuid.NewString()
		w2Blocked, err := wsB.send("can", map[string]any{
			"threadId": tid, "stepName": "ship_order", "invocationId": inv2, "timeoutMs": 150,
		})
		if err != nil || w2Blocked["decision"] == "allowed" {
			t.Fatalf("expected inv2 blocked while inv1 active, got err=%v resp=%v", err, w2Blocked)
		}

		// Cancel inv1 on Engine B -> must free the slot for inv2 on Engine A!
		wCancel, err := wsB.send("can", map[string]any{
			"threadId": tid, "stepName": "ship_order", "invocationId": inv1, "cancel": true, "timeoutMs": 500,
		})
		if err != nil || wCancel["decision"] != "cancelled" {
			t.Fatalf("cancel inv1 on B: %v %v", err, wCancel)
		}

		// Now inv2 succeeds on Engine A!
		w2, err := wsA.send("can", map[string]any{
			"threadId": tid, "stepName": "ship_order", "invocationId": inv2, "timeoutMs": 500,
		})
		if err != nil || w2["decision"] != "allowed" {
			t.Fatalf("claim inv2 after cancel: %v %v", err, w2)
		}

		// Record ship_order bound to inv2 on Engine B.
		now = time.Now().UTC().Format(time.RFC3339Nano)
		rShip, err := wsB.send("recordThreadEvent", map[string]any{
			"threadId": tid, "stepName": "ship_order", "status": "success",
			"type": "managed", "actor": "merchant", "startedAt": now, "finishedAt": now,
			"invocationId": inv2, "idempotencyKey": uuid.NewString(),
			"context": map[string]string{"tracking": "TRK-1"},
		})
		if err != nil || rShip["status"] != "success" {
			t.Fatalf("bound record ship_order: %v %v", err, rShip)
		}

		// Reusing bound/consumed inv2 on a second step must fail!
		rReuse, err := wsA.send("recordThreadEvent", map[string]any{
			"threadId": tid, "stepName": "ship_order", "status": "success",
			"type": "managed", "actor": "merchant", "startedAt": now, "finishedAt": now,
			"invocationId": inv2, "idempotencyKey": uuid.NewString(),
			"context": map[string]string{"tracking": "TRK-2"},
		})
		if err != nil || rReuse["status"] != "error" {
			t.Fatalf("expected error reusing bound inv2, got err=%v resp=%v", err, rReuse)
		}

		// Wait for ship_order validation to finish before ending thread.
		shipStepID := rShip["stepId"].(string)
		deadline = time.Now().Add(5 * time.Second)
		for {
			res, err := wsA.send("waitFor", map[string]any{
				"threadId": tid, "stepName": "ship_order", "stepId": shipStepID, "timeoutMs": 500,
			})
			if err == nil && res["decision"] == "passed" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("ship_order waitFor stepId never passed; last=%v", res)
			}
			time.Sleep(10 * time.Millisecond)
		}

		if te, err := wsA.send("threadEnd", map[string]any{"threadId": tid, "status": "completed"}); err != nil || te["status"] != "success" {
			t.Fatalf("threadEnd: %v %v", err, te)
		}
	})

	// 2. Multi-party inviteParty + joinThread + unique role enforcement across Engine A <-> B.
	// 1b. Looking-back waitFor: waits on the latest report of a step from another
	// Engine/connection, and only passes once it succeeded and every rule passed.
	t.Run("LookBackWaitFor", func(t *testing.T) {
		wsA := dialPerfWS(t, engineA, ownerKey, "look-a")
		defer wsA.Close()
		wsB := dialPerfWS(t, engineB, ownerKey, "look-b")
		defer wsB.Close()

		st, err := wsA.send("startThread", map[string]any{"label": "look-back", "contractName": "parity_flow", "role": "merchant"})
		if err != nil || st["status"] != "success" {
			t.Fatalf("startThread: %v %v", err, st)
		}
		tid := st["threadId"].(string)

		notYet, err := wsB.send("waitFor", map[string]any{"threadId": tid, "stepName": "take_payment"})
		if err != nil || notYet["decision"] != "pending" {
			t.Fatalf("waitFor before the step happened should be pending: %v %v", err, notYet)
		}
		if _, ok := notYet["invocationId"]; ok {
			t.Fatalf("waitFor must not hand out a grant: %v", notYet)
		}

		record := func(status, amount string) {
			t.Helper()
			now := time.Now().UTC().Format(time.RFC3339Nano)
			rec, err := wsA.send("recordThreadEvent", map[string]any{
				"threadId": tid, "stepName": "take_payment", "status": status,
				"type": "managed", "actor": "merchant", "startedAt": now, "finishedAt": now,
				"idempotencyKey": uuid.NewString(), "context": map[string]string{"amount": amount},
			})
			if err != nil || rec["status"] != "success" {
				t.Fatalf("record take_payment %s: %v %v", status, err, rec)
			}
		}
		latest := func(want string) map[string]any {
			t.Helper()
			deadline := time.Now().Add(5 * time.Second)
			for {
				res, err := wsB.send("waitFor", map[string]any{"threadId": tid, "stepName": "take_payment"})
				if err != nil {
					t.Fatalf("waitFor: %v", err)
				}
				if res["decision"] == want {
					return res
				}
				if res["decision"] != "pending" || time.Now().After(deadline) {
					t.Fatalf("waitFor latest take_payment: want %s, got %v", want, res)
				}
				time.Sleep(10 * time.Millisecond)
			}
		}

		// A blocked wait on Engine B wakes when Engine A records the step. The
		// step was reported as failed, so it isn't correct even though rules passed.
		blocked := make(chan map[string]any, 1)
		go func() {
			res, err := wsB.send("waitFor", map[string]any{
				"threadId": tid, "stepName": "take_payment", "await": true, "timeoutMs": 5000, "requestId": "look-blocked",
			})
			if err != nil {
				res = map[string]any{"error": err.Error()}
			}
			blocked <- res
		}()
		time.Sleep(100 * time.Millisecond)
		record("failed", "10")
		select {
		case res := <-blocked:
			if res["decision"] != "failed" || res["stepId"] == "" {
				t.Fatalf("blocked waitFor on a failed step: %v", res)
			}
		case <-time.After(8 * time.Second):
			t.Fatal("blocked waitFor never woke")
		}

		record("success", "10")
		passed := latest("passed")
		if passed["action"] != "waitFor" {
			t.Fatalf("waitFor reply action: %v", passed)
		}

		// The latest report decides: a later report that breaks a rule is not correct.
		record("success", "-5")
		latest("violated")
	})

	t.Run("MultiPartyJoinAndRoleConflict", func(t *testing.T) {
		wsOwner := dialPerfWS(t, engineA, ownerKey, "owner-svc")
		defer wsOwner.Close()
		wsCarrier := dialPerfWS(t, engineB, carrierKey, "carrier-svc")
		defer wsCarrier.Close()
		wsIntruder := dialPerfWS(t, engineA, intruderKey, "intruder-svc")
		defer wsIntruder.Close()

		st, err := wsOwner.send("startThread", map[string]any{"label": "multi-party", "contractName": "parity_flow", "role": "merchant"})
		if err != nil || st["status"] != "success" {
			t.Fatalf("startThread: %v %v", err, st)
		}
		tid := st["threadId"].(string)

		inv, err := wsOwner.send("inviteParty", map[string]any{
			"role": "carrier", "accessLevel": "participant", "expiresIn": "1h",
		})
		if err != nil || inv["status"] != "success" || inv["threadToken"] == "" {
			t.Fatalf("inviteParty: %v %v", err, inv)
		}
		token := inv["threadToken"].(string)

		// Carrier joins via token on Engine B.
		joined, err := wsCarrier.send("joinThread", map[string]any{"threadToken": token})
		if err != nil || joined["status"] != "success" {
			t.Fatalf("joinThread carrier on B: %v %v", err, joined)
		}

		// Intruder tries to steal the same "carrier" role on Engine A -> rejected!
		conflict, err := wsIntruder.send("joinThread", map[string]any{"threadToken": token})
		if err != nil || conflict["status"] != "error" {
			t.Fatalf("expected role conflict error for intruder, got err=%v resp=%v", err, conflict)
		}

		// Carrier can now record a step on Engine B.
		now := time.Now().UTC().Format(time.RFC3339Nano)
		rec, err := wsCarrier.send("recordThreadEvent", map[string]any{
			"threadId": tid, "stepName": "take_payment", "status": "success",
			"type": "managed", "actor": "carrier", "startedAt": now, "finishedAt": now,
			"idempotencyKey": uuid.NewString(), "context": map[string]string{"amount": "99"},
		})
		if err != nil || rec["status"] != "success" {
			t.Fatalf("carrier record step on B: %v %v", err, rec)
		}
		_, _ = wsOwner.send("threadEnd", map[string]any{"threadId": tid, "status": "completed"})
	})

	// 3. Standalone addRefs on Engine A immediately invalidates ThreadMirror on Engine B.
	t.Run("AddRefsAndCrossInstanceVisibility", func(t *testing.T) {
		wsA := dialPerfWS(t, engineA, ownerKey, "refs-a")
		defer wsA.Close()
		wsB := dialPerfWS(t, engineB, ownerKey, "refs-b")
		defer wsB.Close()

		st, err := wsA.send("startThread", map[string]any{
			"label": "refs-test", "contractName": "parity_flow", "role": "merchant",
			"refs": map[string]string{"orderId": "ord-42"},
		})
		if err != nil || st["status"] != "success" {
			t.Fatalf("startThread: %v %v", err, st)
		}
		tid := st["threadId"].(string)

		// Engine B checks expedite -> denied because priority != high (caches mirror on B).
		wd, err := wsB.send("can", map[string]any{
			"threadId": tid, "stepName": "expedite", "invocationId": uuid.NewString(), "timeoutMs": 500,
		})
		if err != nil || wd["decision"] != "denied" {
			t.Fatalf("expected denied before addRefs, got err=%v resp=%v", err, wd)
		}

		// Engine A adds priority=high ref (fires tagged pg_notify).
		ar, err := wsA.send("addRefs", map[string]any{
			"threadId": tid, "refs": map[string]string{"priority": "high"},
		})
		if err != nil || ar["status"] != "success" {
			t.Fatalf("addRefs on A: %v %v", err, ar)
		}

		// Engine B must see the new ref and allow expedite!
		if _, err := wsB.waitForAllowed(tid, "expedite"); err != nil {
			t.Fatalf("expected expedite allowed on B after addRefs on A: %v", err)
		}
		_, _ = wsA.send("threadEnd", map[string]any{"threadId": tid, "status": "completed"})
	})

	// 4. Duplicate idempotency key rejection (same & cross-instance) + terminal thread guard.
	t.Run("DuplicateIdempotencyAndTerminalGuard", func(t *testing.T) {
		wsA := dialPerfWS(t, engineA, ownerKey, "idem-a")
		defer wsA.Close()
		wsB := dialPerfWS(t, engineB, ownerKey, "idem-b")
		defer wsB.Close()

		st, err := wsA.send("startThread", map[string]any{"label": "idem-term", "contractName": "parity_flow", "role": "merchant"})
		if err != nil || st["status"] != "success" {
			t.Fatalf("startThread: %v %v", err, st)
		}
		tid := st["threadId"].(string)

		fixedKey := "idem-fixed-" + uuid.NewString()
		now := time.Now().UTC().Format(time.RFC3339Nano)
		r1, err := wsA.send("recordThreadEvent", map[string]any{
			"threadId": tid, "stepName": "take_payment", "status": "success",
			"type": "managed", "actor": "merchant", "startedAt": now, "finishedAt": now,
			"idempotencyKey": fixedKey, "context": map[string]string{"amount": "10"},
		})
		if err != nil || r1["status"] != "success" {
			t.Fatalf("first step: %v %v", err, r1)
		}

		// Wait briefly for commit so thread_live_step_states has the key for Engine B too.
		time.Sleep(50 * time.Millisecond)

		// Duplicate on Engine A.
		dupA, err := wsA.send("recordThreadEvent", map[string]any{
			"threadId": tid, "stepName": "take_payment", "status": "success",
			"type": "managed", "actor": "merchant", "startedAt": now, "finishedAt": now,
			"idempotencyKey": fixedKey, "context": map[string]string{"amount": "10"},
		})
		if err != nil || dupA["status"] != "error" || dupA["isDuplicate"] != true {
			t.Fatalf("expected duplicate on A, got err=%v resp=%v", err, dupA)
		}

		// Duplicate on Engine B.
		dupB, err := wsB.send("recordThreadEvent", map[string]any{
			"threadId": tid, "stepName": "take_payment", "status": "success",
			"type": "managed", "actor": "merchant", "startedAt": now, "finishedAt": now,
			"idempotencyKey": fixedKey, "context": map[string]string{"amount": "10"},
		})
		if err != nil || dupB["status"] != "error" || dupB["isDuplicate"] != true {
			t.Fatalf("expected duplicate on B, got err=%v resp=%v", err, dupB)
		}

		// End thread on Engine A -> Engine B must reject both new steps AND second threadEnd.
		if te, err := wsA.send("threadEnd", map[string]any{"threadId": tid, "status": "completed"}); err != nil || te["status"] != "success" {
			t.Fatalf("threadEnd on A: %v %v", err, te)
		}
		time.Sleep(50 * time.Millisecond)

		afterEnd, err := wsB.send("recordThreadEvent", map[string]any{
			"threadId": tid, "stepName": "take_payment", "status": "success",
			"type": "managed", "actor": "merchant", "startedAt": now, "finishedAt": now,
			"idempotencyKey": uuid.NewString(), "context": map[string]string{"amount": "20"},
		})
		if err != nil || afterEnd["status"] != "error" {
			t.Fatalf("expected error adding step to terminal thread on B, got err=%v resp=%v", err, afterEnd)
		}

		secondEnd, err := wsB.send("threadEnd", map[string]any{"threadId": tid, "status": "completed"})
		if err != nil || secondEnd["status"] != "error" {
			t.Fatalf("expected error on duplicate threadEnd on B, got err=%v resp=%v", err, secondEnd)
		}
	})

	// 5. OTLP /v1/traces cross-instance correlation + LiveIngestionRules.
	t.Run("OTelTraceCorrelationAndAuxStores", func(t *testing.T) {
		traceID := []byte{0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff, 0x01}
		span1 := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x01}
		span2 := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x02}

		postTrace := func(baseURL string, spanID, parentSpanID []byte, spanName string) {
			nowNano := uint64(time.Now().UnixNano())
			pb := &collecttracepb.ExportTraceServiceRequest{
				ResourceSpans: []*tracepb.ResourceSpans{{
					Resource: &resourcepb.Resource{
						Attributes: []*commonpb.KeyValue{{
							Key:   "service.name",
							Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "checkout-svc"}},
						}},
					},
					ScopeSpans: []*tracepb.ScopeSpans{{
						Spans: []*tracepb.Span{{
							TraceId:           traceID,
							SpanId:            spanID,
							ParentSpanId:      parentSpanID,
							Name:              spanName,
							StartTimeUnixNano: nowNano - uint64(5*time.Millisecond),
							EndTimeUnixNano:   nowNano,
							Status:            &tracepb.Status{Code: tracepb.Status_STATUS_CODE_OK},
						}},
					}},
				}},
			}
			body, err := proto.Marshal(pb)
			if err != nil {
				t.Fatal(err)
			}
			req, _ := http.NewRequest("POST", baseURL+"/v1/traces", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/x-protobuf")
			req.Header.Set("X-API-Key", ownerKey)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("POST /v1/traces to %s: %v", baseURL, err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != 200 {
				b, _ := io.ReadAll(resp.Body)
				t.Fatalf("POST /v1/traces to %s returned %d: %s", baseURL, resp.StatusCode, b)
			}
		}

		// Nothing is captured until the team ticks it: tick both operations for the
		// owner key's team (the default team) through the shared Postgres store, so
		// both Engines load the same policy.
		var ownerTeamID string
		if err := pool.QueryRow(ctx, `SELECT id FROM teams WHERE company_id = $1 AND is_default = true`, company).Scan(&ownerTeamID); err != nil {
			t.Fatalf("load owner team: %v", err)
		}
		opsStore := postgres.NewLiveOTelOperations(pool)
		if _, err := opsStore.SaveConfig(ctx, company, ownerTeamID, "", []ingestion.OperationRule{
			{Service: "checkout-svc", Operation: "checkout.charge", Ticked: true},
			{Service: "checkout-svc", Operation: "checkout.root", Ticked: true},
		}, ingestion.AdvancedPatterns{}); err != nil {
			t.Fatalf("tick checkout operations: %v", err)
		}

		// Child span1 on Engine A creates correlated thread (non-root so trace stays open);
		// root span2 on Engine B correlates to the SAME thread and completes it; duplicate span2 dedupes.
		postTrace(engineA, span1, span2, "checkout.charge")
		postTrace(engineB, span2, nil, "checkout.root")
		postTrace(engineA, span2, nil, "checkout.root")

		traceHex := hex.EncodeToString(traceID)
		var correlatedThreadID string
		if err := pool.QueryRow(ctx, `
			SELECT thread_id FROM otel_trace_correlations
			WHERE company_id = $1 AND trace_id = $2`, company, traceHex,
		).Scan(&correlatedThreadID); err != nil || correlatedThreadID == "" {
			t.Fatalf("expected correlated OTLP thread in postgres, err=%v id=%q", err, correlatedThreadID)
		}
		var spanDoneCount int
		if err := pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM otel_span_states
			WHERE company_id = $1 AND trace_id = $2 AND state = 'done'`, company, traceHex,
		).Scan(&spanDoneCount); err != nil || spanDoneCount != 2 {
			t.Fatalf("expected 2 completed spans in otel_span_states, got count=%d err=%v", spanDoneCount, err)
		}

		// Unticked operations are only tallied: an unticked span on another trace
		// creates no thread, and both operations above were counted.
		otherTrace := []byte{0x21, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff, 0x02}
		saved := traceID
		traceID = otherTrace
		postTrace(engineB, []byte{0x09, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x01}, nil, "checkout.health")
		traceID = saved
		var untickedThreads int
		if err := pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM otel_trace_correlations
			WHERE company_id = $1 AND trace_id = $2`, company, hex.EncodeToString(otherTrace),
		).Scan(&untickedThreads); err != nil || untickedThreads != 0 {
			t.Fatalf("unticked operation must not create a thread, got %d err=%v", untickedThreads, err)
		}
		teamTallies, err := opsStore.LoadTallies(ctx, company, ownerTeamID, 24)
		if err != nil {
			t.Fatalf("load owner team tallies: %v", err)
		}
		seenOps := map[string]bool{}
		for _, obs := range teamTallies {
			seenOps[obs.Operation] = true
		}
		for _, op := range []string{"checkout.charge", "checkout.root", "checkout.health"} {
			if !seenOps[op] {
				t.Fatalf("expected %s in team tallies, got %+v", op, teamTallies)
			}
		}

		// Verify LiveOTelOperations per-team CAS + RecordTallies/LoadTallies.
		ing := postgres.NewLiveOTelOperations(pool)
		c0, err := ing.LoadConfig(ctx, company, "default")
		if err != nil || c0.Revision != "" || len(c0.Rows) != 0 {
			t.Fatalf("initial otel operations config load: %v %+v", err, c0)
		}
		c1, err := ing.SaveConfig(ctx, company, "default", "", []ingestion.OperationRule{{
			Service: "checkout", Operation: "POST /orders", Ticked: true, StepName: "order_placed", ThreadKeyAttribute: "order.id",
		}}, ingestion.AdvancedPatterns{Include: []string{"checkout.*"}, Exclude: []string{"health.*"}})
		if err != nil || c1.Revision == "" {
			t.Fatalf("save otel operations config: %v %+v", err, c1)
		}
		if _, err := ing.SaveConfig(ctx, company, "default", "stale-rev", nil, ingestion.AdvancedPatterns{}); !errors.Is(err, ingestion.ErrConflict) {
			t.Fatalf("expected ingestion.ErrConflict on stale revision, got %v", err)
		}
		if err := ing.RecordTallies(ctx, company, "default", []ingestion.TallyDelta{{
			Service: "checkout", Operation: "POST /orders", SpanCount: 10, TraceCount: 8,
			AttributeCounts: map[string]int64{"order.id": 9}, LastSeenAt: time.Now().UTC(),
		}}); err != nil {
			t.Fatalf("record otel operation tallies: %v", err)
		}
		tallies, err := ing.LoadTallies(ctx, company, "default", 24)
		if err != nil || len(tallies) == 0 {
			t.Fatalf("reload otel operation tallies: %+v err=%v", tallies, err)
		}
	})

	// 6. GraphQL live reads on Engine B for thread created & completed on Engine A.
	t.Run("GraphQLLiveReadsAndPermissions", func(t *testing.T) {
		// Wait briefly for archiver flush so GraphQL thread + steps are readable.
		time.Sleep(250 * time.Millisecond)
		gqlBody, _ := json.Marshal(map[string]any{
			"query": `query($id: ID!) { thread(id: $id) { id status contractName steps { stepName status } } }`,
			"variables": map[string]any{
				"id": retainedThreadID,
			},
		})
		req, _ := http.NewRequest("POST", engineB+"/graphql", bytes.NewReader(gqlBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", ownerKey)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /graphql: %v", err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("POST /graphql status=%d body=%s", resp.StatusCode, raw)
		}
		var out struct {
			Data struct {
				Thread *struct {
					ID           string `json:"id"`
					Status       string `json:"status"`
					ContractName string `json:"contractName"`
					Steps        []struct {
						StepName string `json:"stepName"`
						Status   string `json:"status"`
					} `json:"steps"`
				} `json:"thread"`
			} `json:"data"`
			Errors []any `json:"errors"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode graphql: %v body=%s", err, raw)
		}
		if len(out.Errors) > 0 || out.Data.Thread == nil {
			t.Fatalf("graphql error or nil thread: %s", raw)
		}
		if out.Data.Thread.ID != retainedThreadID || out.Data.Thread.Status != "completed" || out.Data.Thread.ContractName != "parity_flow" {
			t.Fatalf("unexpected graphql thread: %+v", out.Data.Thread)
		}
	})

	// 7. Retention cleaner sweep with cache == nil cascades all live-state tables cleanly.
	t.Run("RetentionCleanerCascadeSweep", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `UPDATE companies SET thread_retention_days = 1 WHERE id = $1`, company); err != nil {
			t.Fatal(err)
		}
		oldTS := time.Now().UTC().Add(-48 * time.Hour)
		if _, err := pool.Exec(ctx, `
			UPDATE threads SET terminal_archived_at = $2, updated_at = $2
			WHERE id = $1`, retainedThreadID, oldTS,
		); err != nil {
			t.Fatal(err)
		}

		cleaner := retention.NewCleaner(pool, company, zap.NewNop())
		deleted, err := cleaner.Sweep(ctx, time.Now().UTC())
		if err != nil || deleted < 1 {
			t.Fatalf("retention sweep failed: deleted=%d err=%v", deleted, err)
		}

		for _, tbl := range []string{
			"threads",
			"thread_live_steps",
			"thread_live_step_states",
			"thread_step_grants",
			"thread_step_validations",
			"thread_role_assignments",
			"thread_access",
			"thread_refs",
		} {
			col := "thread_id"
			if tbl == "threads" {
				col = "id"
			}
			var cnt int
			if err := pool.QueryRow(ctx, fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE %s = $1", tbl, col), retainedThreadID).Scan(&cnt); err != nil {
				t.Fatalf("count %s: %v", tbl, err)
			}
			if cnt != 0 {
				t.Fatalf("expected 0 cascaded rows in %s for deleted thread %s, got %d", tbl, retainedThreadID, cnt)
			}
		}
	})
}
