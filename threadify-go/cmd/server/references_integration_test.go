package main

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// prepareCrossStepSmoke records real successful history before restart and
// verifies that persisted references still reject mismatches afterward.
func prepareCrossStepSmoke(t *testing.T, baseURL, apiKey string, pool *pgxpool.Pool, request func(string, string, string, int) map[string]any) func() {
	t.Helper()
	rulebookName := fmt.Sprintf("reference_smoke_%d", time.Now().UnixNano())
	source := fmt.Sprintf(`const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook(%q, [
  buildRule("Confirm delivery", {
    on: "delivery_confirmed", severity: "critical",
    check({ thread, step, violate, closeThread }) {
      const shipment = thread.stepsNamed("order_shipped").filter(s => s.status === "success").at(-1);
      const tracking = shipment?.context.tracking_number;
      if (!tracking || tracking !== step.context.tracking_number) return violate("Tracking number mismatch");
      closeThread("Delivered", { status: "completed" });
    },
  }),
]);`, rulebookName)
	request("POST", "/v1/rulebooks", source, 200)
	connect := func() *grpcTestClient {
		t.Helper()
		return connectGRPCTestClient(t, baseURL, apiKey, "reference-smoke")
	}
	rpc := connect()
	defer rpc.Close()
	start := func() string {
		return rpc.MustSend(t, "startThread", map[string]any{"rulebookName": rulebookName + ":1", "role": "carrier"}, "success")["threadId"].(string)
	}
	a, b, c := start(), start(), start()
	record := func(thread, key, status string, content map[string]string) {
		rpc.MustSend(t, "recordThreadEvent", map[string]any{"threadId": thread, "stepName": "order_shipped", "status": status, "startedAt": "2000-01-01T00:00:00Z", "finishedAt": "2000-01-01T00:00:00Z", "idempotencyKey": key, "context": content}, "success")
	}
	waitContent := func(thread string, want map[string]string) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for {
			var raw string
			err := pool.QueryRow(context.Background(), "SELECT context::text FROM thread_successful_contexts WHERE thread_id=$1 AND step_name='order_shipped'", thread).Scan(&raw)
			var content map[string]string
			if err == nil {
				err = json.Unmarshal([]byte(raw), &content)
			}
			wantJSON, _ := json.Marshal(want)
			gotJSON, _ := json.Marshal(content)
			if err == nil && string(gotJSON) == string(wantJSON) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("successful context did not persist for %s: got %s err %v", thread, raw, err)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	record(a, "a1", "success", map[string]string{"tracking_number": "OLD"})
	waitContent(a, map[string]string{"tracking_number": "OLD"})
	record(a, "a2", "success", map[string]string{"tracking_number": "NEW"})
	waitContent(a, map[string]string{"tracking_number": "NEW"})
	record(a, "a3", "failed", map[string]string{"tracking_number": "FAILED"})
	record(b, "b1", "success", map[string]string{"tracking_number": "OTHER"})
	waitContent(b, map[string]string{"tracking_number": "OTHER"})
	record(c, "c1", "success", map[string]string{"tracking_number": "OLDER"})
	waitContent(c, map[string]string{"tracking_number": "OLDER"})
	record(c, "c2", "success", map[string]string{})
	waitContent(c, map[string]string{})
	return func() {
		t.Helper()
		rpc := connect()
		defer rpc.Close()
		// Rejoin existing threads after reconnect before exercising their write permissions.
		for _, thread := range []string{a, b, c} {
			rpc.MustSend(t, "joinThread", map[string]any{"threadId": thread, "role": "carrier"}, "success")
		}
		for i, tc := range []struct{ thread, value, want string }{
			{a, "OLD", "violated"}, {a, "FAILED", "violated"}, {a, "OTHER", "violated"},
			{c, "OLDER", "violated"}, {a, "NEW", "passed"}, {b, "OTHER", "passed"},
		} {
			now := time.Now().UTC().Format(time.RFC3339Nano)
			result := rpc.MustSend(t, "recordThreadEvent", map[string]any{
				"threadId": tc.thread, "stepName": "delivery_confirmed", "status": "success",
				"startedAt": now, "finishedAt": now, "idempotencyKey": fmt.Sprintf("delivery-%d", i),
				"context": map[string]string{"tracking_number": tc.value}, "waitFor": true,
			}, "success")
			validation, _ := result["validation"].(map[string]any)
			if validation["decision"] != tc.want {
				t.Fatalf("delivery %d: wanted %s, got %v", i, tc.want, result)
			}
		}
	}
}
