package workflow

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func BenchmarkWorkflowExecutionAndReplay(b *testing.B) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/partner/inventory/reserve" {
			_, _ = w.Write([]byte(`{"reservationId":"rsv_0001","warehouse":"us-east-1"}`))
			return
		}
		_, _ = w.Write([]byte(`{"trackingNumber":"TRK-0001","carrier":"ups-priority","reservationId":"rsv_0001"}`))
	}))
	defer srv.Close()

	transport := srv.Client().Transport.(*http.Transport).Clone()
	transport.MaxIdleConns = 100
	transport.MaxIdleConnsPerHost = 100
	transport.IdleConnTimeout = 60 * time.Second

	code := `const { workflow } = require("@threadify/workflows");
module.exports = workflow("fulfill_paid_order", {
  description: "Two-step HTTP workflow",
  async run(ctx) {
    const baseUrl = ctx.secret("PARTNER_BASE_URL");
    const rsv = await ctx.step("inventory_reserved", async () => {
      const res = await ctx.http(baseUrl + "/partner/inventory/reserve", {
        method: "POST",
        body: { orderId: ctx.input.orderId, sku: ctx.input.sku }
      });
      return res.data;
    }, {
      refs: (r) => ({ reservation_id: r.reservationId })
    });

    await ctx.step("shipment_dispatched", async () => {
      const res = await ctx.http(baseUrl + "/partner/shipping/dispatch", {
        method: "POST",
        body: { orderId: ctx.input.orderId, reservationId: rsv.reservationId }
      });
      return res.data;
    }, {
      refs: (r) => ({ tracking_number: r.trackingNumber })
    });
  }
});`

	wf, err := Compile(code, DefaultLimits)
	if err != nil {
		b.Fatal(err)
	}

	in := RunInput{
		RunID: "run-bench-1",
		Input: map[string]any{"orderId": "ord_1", "sku": "SKU-PRO"},
		Trigger: WorkflowTriggerContext{
			Rulebook:        "order_fulfillment",
			RulebookVersion: 1,
			Rule:            "validate_and_fulfill_payment",
			TriggerType:     "step",
			EventID:         "ev-1",
			StepName:        "payment_captured",
		},
		Thread: ThreadSnapshot{
			ID:       "th-1",
			Contract: "order_fulfillment",
			Status:   "active",
			Refs:     map[string]string{"order_id": "ord_1"},
		},
		HTTPConfig: HTTPConfig{Transport: transport},
	}

	ctx := context.Background()

	b.Run("two_step_live_http", func(b *testing.B) {
		deps := RunDeps{
			Secret: func(name string) (string, bool) {
				if name == "PARTNER_BASE_URL" {
					return srv.URL, true
				}
				return "", false
			},
			LoadStep: func(context.Context, int, string, string) (bool, json.RawMessage, error) {
				return false, nil, nil
			},
			SaveStep: func(context.Context, StepRecord) error { return nil },
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, runErr := wf.Run(ctx, in, deps); runErr != nil {
				b.Fatal(runErr)
			}
		}
	})

	b.Run("two_step_checkpoint_replay", func(b *testing.B) {
		rsvBytes := json.RawMessage(`{"reservationId":"rsv_0001","warehouse":"us-east-1"}`)
		shpBytes := json.RawMessage(`{"trackingNumber":"TRK-0001","carrier":"ups-priority","reservationId":"rsv_0001"}`)
		deps := RunDeps{
			Secret: func(string) (string, bool) { return srv.URL, true },
			LoadStep: func(_ context.Context, seq int, _ string, _ string) (bool, json.RawMessage, error) {
				if seq == 1 {
					return true, rsvBytes, nil
				}
				return true, shpBytes, nil
			},
			SaveStep: func(context.Context, StepRecord) error { return nil },
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, runErr := wf.Run(ctx, in, deps); runErr != nil {
				b.Fatal(runErr)
			}
		}
	})
}
