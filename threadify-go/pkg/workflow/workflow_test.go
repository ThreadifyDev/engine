package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTypeDefinitionsIsolation(t *testing.T) {
	dts := TypeDefinitions()
	require.Contains(t, dts, `declare module "@threadify/workflows"`)
	require.Contains(t, dts, "WorkflowOptions")
	require.Contains(t, dts, "WorkflowContext")
	require.Contains(t, dts, "readonly input:")
	require.NotContains(t, dts, "allowedHosts")
	require.NotContains(t, dts, "declare global")
}

func TestCompileAndValidationErrors(t *testing.T) {
	tests := []struct {
		name string
		code string
		want string
	}{
		{
			name: "empty",
			code: "   ",
			want: "empty",
		},
		{
			name: "missing name",
			code: `const { workflow } = require("@threadify/workflows"); module.exports = workflow("", { run() {} });`,
			want: "non-empty name",
		},
		{
			name: "missing run",
			code: `const { workflow } = require("@threadify/workflows"); module.exports = workflow("wf1", {});`,
			want: "needs a run(ctx) function",
		},
		{
			name: "duplicate workflow name in file",
			code: `const { workflow } = require("@threadify/workflows");
workflow("dup", { run() {} });
module.exports = workflow("dup", { run() {} });`,
			want: "Duplicate workflow name",
		},
		{
			name: "forbidden import",
			code: `require("@threadify/sdk");`,
			want: `only import "@threadify/workflows"`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Compile(tc.code, DefaultLimits)
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.want)
		})
	}

	valid := `const { workflow } = require("@threadify/workflows");
module.exports = workflow("notify_order", {
  description: "Notify downstream",
  async run(ctx) {
    const r1 = await ctx.step("fetch_customer", async () => ({ id: "c1", orderId: ctx.input.orderId }));
    await ctx.step("send_webhook", async () => ({ sent: true, id: r1.id }));
  }
});`
	wf, err := Compile(valid, DefaultLimits)
	require.NoError(t, err)
	require.Equal(t, "notify_order", wf.Name)
	require.Equal(t, "Notify downstream", wf.Description)
	require.Equal(t, []string{"fetch_customer", "send_webhook"}, wf.DeclaredSteps)
}

func TestAsyncMultiStepHTTPInputAndReplayCheckpoint(t *testing.T) {
	var step1Hits atomic.Int32
	var step2Hits atomic.Int32
	var gotIdempKey string
	var gotSecret string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/customer":
			step1Hits.Add(1)
			gotIdempKey = r.Header.Get("Idempotency-Key")
			gotSecret = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"customerId":"cust_42","tier":"vip"}`))
		case "/notify":
			step2Hits.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"notified": body["customerId"],
				"tier":     body["tier"],
				"rule":     body["rule"],
			})
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	code := `const { workflow } = require("@threadify/workflows");
module.exports = workflow("vip_sync", {
  async run(ctx) {
    const cust = await ctx.step("lookup_customer", async () => {
      const token = ctx.secret("CRM_TOKEN");
      const res = await ctx.http("` + srv.URL + `/customer?id=" + encodeURIComponent(String(ctx.input.customerRef || "")), {
        headers: { Authorization: "Bearer " + token }
      });
      return res.data;
    }, {
      refs: (res) => ({ customer_id: res.customerId })
    });

    await ctx.step("notify_vip", async () => {
      const res = await ctx.http("` + srv.URL + `/notify", {
        method: "POST",
        body: { customerId: cust.customerId, tier: cust.tier, rule: ctx.trigger.rule }
      });
      return res.data;
    });
  }
});`

	wf, err := Compile(code, DefaultLimits)
	require.NoError(t, err)

	checkpoints := map[string]json.RawMessage{}
	var savedRecords []StepRecord

	deps := RunDeps{
		Secret: func(name string) (string, bool) {
			if name == "CRM_TOKEN" {
				return "sec_123", true
			}
			return "", false
		},
		LoadStep: func(_ context.Context, _ int, _ string, idempKey string) (bool, json.RawMessage, error) {
			raw, ok := checkpoints[idempKey]
			return ok, raw, nil
		},
		SaveStep: func(_ context.Context, rec StepRecord) error {
			checkpoints[rec.IdempotencyKey] = rec.Result
			savedRecords = append(savedRecords, rec)
			return nil
		},
	}

	in := RunInput{
		RunID:  "run-1",
		Input:  map[string]any{"customerRef": "c_99"},
		Thread: ThreadSnapshot{ID: "th-1", Contract: "orders", Status: "active"},
		Trigger: WorkflowTriggerContext{
			Rulebook:        "orders",
			RulebookVersion: 2,
			Rule:            "vip_rule",
			TriggerType:     "step",
			EventID:         "ev-1",
			StepName:        "order_paid",
		},
	}

	// Pre-seed step 1 checkpoint to verify replay skips step 1 HTTP call and passes output to step 2!
	checkpoints["wf:run-1:1:lookup_customer"] = json.RawMessage(`{"customerId":"cust_42","tier":"vip"}`)

	res, err := wf.Run(context.Background(), in, deps)
	require.NoError(t, err)
	require.Equal(t, int32(0), step1Hits.Load(), "step 1 HTTP must NOT be called when checkpointed")
	require.Equal(t, int32(1), step2Hits.Load(), "step 2 HTTP must execute once against loopback")
	require.Len(t, res.Steps, 2)
	require.True(t, res.Steps[0].Replayed)
	require.False(t, res.Steps[1].Replayed)
	require.Len(t, savedRecords, 1)
	require.Contains(t, string(savedRecords[0].Result), `"notified":"cust_42"`)
	require.Contains(t, string(savedRecords[0].Result), `"rule":"vip_rule"`)

	// Fresh run verifies Idempotency-Key and secret on step 1.
	checkpoints = map[string]json.RawMessage{}
	savedRecords = nil
	in.RunID = "run-2"
	res2, err := wf.Run(context.Background(), in, deps)
	require.NoError(t, err)
	require.Equal(t, int32(1), step1Hits.Load())
	require.Equal(t, int32(2), step2Hits.Load())
	require.Equal(t, "wf:run-2:1:lookup_customer", gotIdempKey)
	require.Equal(t, "Bearer sec_123", gotSecret)
	require.Equal(t, map[string]string{"customer_id": "cust_42"}, res2.ExtractedRefs)
}

func TestHTTPOutsideStepAndSchemeValidation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "ftp://example.com/file", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	// 1. ctx.http outside ctx.step fails
	outsideCode := `const { workflow } = require("@threadify/workflows");
module.exports = workflow("outside_step", {
  async run(ctx) {
    await ctx.http("` + srv.URL + `");
  }
});`
	wfOut, err := Compile(outsideCode, DefaultLimits)
	require.NoError(t, err)
	_, err = wfOut.Run(context.Background(), RunInput{RunID: "r1"}, RunDeps{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "must only be called inside ctx.step")

	// 2. Non-http(s) scheme rejected
	badSchemeCode := `const { workflow } = require("@threadify/workflows");
module.exports = workflow("bad_scheme", {
  async run(ctx) {
    await ctx.step("call", () => ctx.http("file:///etc/passwd"));
  }
});`
	wfBad, err := Compile(badSchemeCode, DefaultLimits)
	require.NoError(t, err)
	_, err = wfBad.Run(context.Background(), RunInput{RunID: "r2"}, RunDeps{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "only http and https are allowed")

	// 3. Redirect to non-http(s) scheme rejected
	redirCode := `const { workflow } = require("@threadify/workflows");
module.exports = workflow("redir", {
  async run(ctx) {
    await ctx.step("call", () => ctx.http("` + srv.URL + `/redirect"));
  }
});`
	wfRedir, err := Compile(redirCode, DefaultLimits)
	require.NoError(t, err)
	_, err = wfRedir.Run(context.Background(), RunInput{RunID: "r4"}, RunDeps{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "only http and https are allowed")
}

func TestResponseSizeLimitAndTimeout(t *testing.T) {
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(make([]byte, MaxHTTPResponseBytes+100))
	}))
	defer bigSrv.Close()

	code := `const { workflow } = require("@threadify/workflows");
module.exports = workflow("big_body", {
  async run(ctx) {
    await ctx.step("call", () => ctx.http("` + bigSrv.URL + `"));
  }
});`
	wf, err := Compile(code, DefaultLimits)
	require.NoError(t, err)
	_, err = wf.Run(context.Background(), RunInput{RunID: "r5"}, RunDeps{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "exceeds")

	// JS infinite loop bounded by Run limit
	spinCode := `const { workflow } = require("@threadify/workflows");
module.exports = workflow("spin", {
  run() { while (true) {} }
});`
	wfSpin, err := Compile(spinCode, Limits{Load: 200 * time.Millisecond, Run: 50 * time.Millisecond, Memory: 16 << 20, Stack: 256 << 10})
	require.NoError(t, err)
	_, err = wfSpin.Run(context.Background(), RunInput{RunID: "r6"}, RunDeps{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "timed out")
}

func TestConcurrentPreWarmedPoolIsolationAndStackLimit(t *testing.T) {
	code := `const { workflow } = require("@threadify/workflows");
let moduleRuns = 0;
module.exports = workflow("pool_wf", {
  async run(ctx) {
    moduleRuns++;
    if (moduleRuns !== 1 || globalThis.__leakedWfFlag) {
      throw new Error("state leaked across workflow runs: " + moduleRuns);
    }
    globalThis.__leakedWfFlag = true;
    if (ctx.input.recurse) {
      function deep(n) { return deep(n + 1) + 1; }
      deep(0);
    }
    await ctx.step("echo_worker", () => ({ worker: ctx.input.worker }));
  }
});`
	wf, err := Compile(code, DefaultLimits)
	require.NoError(t, err)
	time.Sleep(15 * time.Millisecond)

	var wg sync.WaitGroup
	errCh := make(chan error, 24)
	for g := range 24 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for iter := range 8 {
				recurse := iter == 7
				res, runErr := wf.Run(context.Background(), RunInput{
					RunID: fmt.Sprintf("run-%d-%d", worker, iter),
					Input: map[string]any{"worker": worker, "recurse": recurse},
				}, RunDeps{})
				if recurse {
					if runErr == nil {
						errCh <- fmt.Errorf("expected stack overflow error on worker %d", worker)
						return
					}
					continue
				}
				if runErr != nil {
					errCh <- runErr
					return
				}
				if len(res.Steps) != 1 {
					errCh <- fmt.Errorf("expected 1 step, got %d", len(res.Steps))
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		require.NoError(t, e)
	}
}

func TestCtxFusedPhysicalUnifiedDryRunAndStepGuard(t *testing.T) {
	var receivedRequests []struct {
		Path           string
		Auth           string
		IdempotencyKey string
		Body           map[string]any
	}
	var mu sync.Mutex
	fusedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		receivedRequests = append(receivedRequests, struct {
			Path           string
			Auth           string
			IdempotencyKey string
			Body           map[string]any
		}{
			Path:           r.URL.Path,
			Auth:           r.Header.Get("Authorization"),
			IdempotencyKey: r.Header.Get("Idempotency-Key"),
			Body:           body,
		})
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch body["operation"] {
		case "stripe.createRefund":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"app_id":      "11111111-1111-1111-1111-111111111111",
				"operation":   "stripe.createRefund",
				"kind":        "physical",
				"status_code": 201,
				"results":     []any{map[string]any{"refundId": "re_999", "amount": 4200}},
			})
		case "research.createTicket":
			// Unified Operation with root output (no wrapper)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issueKey": "SUP-77",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{"code": "operation_not_found", "message": "unknown op"},
			})
		}
	}))
	defer fusedSrv.Close()

	// 1. Guard: ctx.fused() outside ctx.step() must fail immediately.
	badCode := `const { workflow } = require("@threadify/workflows");
module.exports = workflow("bad_fused", {
  async run(ctx) {
    await ctx.fused("stripe.createRefund", { amount: 100 });
  }
});`
	wfBad, err := Compile(badCode, DefaultLimits)
	require.NoError(t, err)
	require.Equal(t, []string{"stripe.createRefund"}, wfBad.DeclaredFusedOps)
	_, err = wfBad.Run(context.Background(), RunInput{RunID: "r-bad"}, RunDeps{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "ctx.fused() must only be called inside ctx.step(...)")

	// 2. Live execution: physical envelope unwrap + Unified payload + multi-call idempotency keys.
	goodCode := `const { workflow } = require("@threadify/workflows");
module.exports = workflow("refund_and_ticket", {
  async run(ctx) {
    // comment ctx.fused("ignored.in.comment")
    const refund = await ctx.step("issue_refund", async () => {
      const r1 = await ctx.fused("stripe.createRefund", { chargeId: ctx.input.chargeId }, {
        selector: { endUserRef: "cust-42", authType: "oauth" },
        pagination: { maxPages: 2 }
      });
      if (!r1.ok || r1.status !== 201 || r1.kind !== "physical") {
        throw new Error("unexpected physical response: " + JSON.stringify(r1));
      }
      const r2 = await ctx.fused("research.createTicket", { summary: "Refunded " + r1.data.refundId }, {
        targets: ["jira_projects", "jira"],
        selectors: { jira: { endUserRef: "cust-42" } },
        targetPagination: { jira_projects: { maxPages: 3 } }
      });
      if (!r2.ok || r2.data.issueKey !== "SUP-77") {
        throw new Error("unexpected unified response: " + JSON.stringify(r2));
      }
      return { refundId: r1.data.refundId, issueKey: r2.data.issueKey };
    }, {
      refs: (res) => ({ refund_id: res.refundId, issue_key: res.issueKey })
    });
  }
});`
	wfGood, err := Compile(goodCode, DefaultLimits)
	require.NoError(t, err)
	require.Equal(t, []string{"issue_refund"}, wfGood.DeclaredSteps)
	require.Equal(t, []string{"stripe.createRefund", "research.createTicket"}, wfGood.DeclaredFusedOps)

	// 2a. Dry-run without mocks never hits live Fused server.
	drySimRes, err := wfGood.Run(context.Background(), RunInput{
		RunID:  "r-dry-sim",
		Input:  map[string]any{"chargeId": "ch_1"},
		DryRun: true,
		MockFused: map[string]MockFusedResponse{
			"stripe.createRefund":   {Status: 201, Kind: "physical", Data: map[string]any{"refundId": "re_mock", "amount": 100}},
			"research.createTicket": {Status: 200, Kind: "unified", Data: map[string]any{"issueKey": "SUP-77"}},
		},
	}, RunDeps{})
	require.NoError(t, err)
	require.Empty(t, receivedRequests)
	require.Len(t, drySimRes.FusedCalls, 2)
	require.True(t, drySimRes.FusedCalls[0].Mocked)
	require.Equal(t, "re_mock", drySimRes.ExtractedRefs["refund_id"])

	// 2b. Live execution against mock Fused HTTP server.
	liveRes, err := wfGood.Run(context.Background(), RunInput{
		RunID: "r-live-1",
		Input: map[string]any{"chargeId": "ch_live"},
	}, RunDeps{
		ResolveFused: func(context.Context) (FusedTargetConfig, error) {
			return FusedTargetConfig{
				EngineURL:       fusedSrv.URL,
				ActiveVersionID: "11111111-1111-1111-1111-111111111111",
				ExecutionToken:  "fsk_secret_token",
			}, nil
		},
	})
	require.NoError(t, err)
	require.Equal(t, "re_999", liveRes.ExtractedRefs["refund_id"])
	require.Equal(t, "SUP-77", liveRes.ExtractedRefs["issue_key"])
	require.Len(t, receivedRequests, 2)

	require.Equal(t, "/v1/apps/11111111-1111-1111-1111-111111111111/executions", receivedRequests[0].Path)
	require.Equal(t, "Bearer fsk_secret_token", receivedRequests[0].Auth)
	require.Equal(t, "wf:r-live-1:1:issue_refund", receivedRequests[0].IdempotencyKey)
	require.Equal(t, map[string]any{
		"end_user_ref": "cust-42",
		"auth_type":    "oauth",
	}, receivedRequests[0].Body["selector"])
	require.Equal(t, map[string]any{"max_pages": float64(2)}, receivedRequests[0].Body["pagination"])

	require.Equal(t, "wf:r-live-1:1:issue_refund:1", receivedRequests[1].IdempotencyKey)
	require.Equal(t, []any{"jira_projects", "jira"}, receivedRequests[1].Body["targets"])
	require.Equal(t, map[string]any{
		"jira": map[string]any{"end_user_ref": "cust-42"},
	}, receivedRequests[1].Body["selectors"])
	require.Equal(t, map[string]any{
		"jira_projects": map[string]any{"max_pages": float64(3)},
	}, receivedRequests[1].Body["target_pagination"])
}

func TestWorkflowRejectsReservedRefPrefixes(t *testing.T) {
	for _, refKey := range []string{"threadify.thread_key", "Threadify.internal", "linkedThread:parent", "linkedthread:child"} {
		t.Run(refKey, func(t *testing.T) {
			wf, err := Compile(`
const { workflow } = require("@threadify/workflows");
module.exports.default = workflow("reserved_ref_bad", {
  async run(ctx) {
    await ctx.step("s1", async () => ({ id: "123" }), {
      refs: () => ({ "`+refKey+`": "spoofed" }),
    });
  },
});
`, DefaultLimits)
			require.NoError(t, err)

			_, err = wf.Run(context.Background(), RunInput{
				RunID: "r-reserved",
			}, RunDeps{})
			require.Error(t, err)
			require.Contains(t, err.Error(), "cannot set reserved ref")
		})
	}
}


