package rulebook

import (
	"context"
	"testing"
)

func BenchmarkRulebookEvaluateBaselineVsTriggerWorkflow(b *testing.B) {
	baselineCode := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("order_fulfillment", [
  buildRule("validate_payment", {
    on: "payment_captured",
    severity: "critical",
    check(ctx) {
      const amount = Number(ctx.step && ctx.step.context ? ctx.step.context.amount : 0);
      if (!(amount > 0)) {
        ctx.violate("Amount must be positive");
      }
    }
  })
]);`

	triggerCode := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("order_fulfillment", [
  buildRule("validate_and_fulfill_payment", {
    on: "payment_captured",
    severity: "critical",
    check(ctx) {
      const amount = Number(ctx.step && ctx.step.context ? ctx.step.context.amount : 0);
      if (!(amount > 0)) {
        ctx.violate("Amount must be positive");
        return;
      }
      ctx.triggerWorkflow("fulfill_paid_order", {
        orderId: ctx.thread.refs.order_id || "",
        customerId: ctx.thread.refs.customer_id || "",
        sku: String(ctx.step.context.sku || "SKU-1"),
        amount: amount
      });
    }
  })
]);`

	rbBase, err := Compile(baselineCode, DefaultLimits)
	if err != nil {
		b.Fatal(err)
	}
	rbTrig, err := Compile(triggerCode, DefaultLimits)
	if err != nil {
		b.Fatal(err)
	}

	step := &Step{
		Name:    "payment_captured",
		Status:  "success",
		Context: map[string]any{"amount": 149.99, "sku": "SKU-PRO"},
		Actor:   "svc-checkout",
		Service: "checkout",
		At:      "2026-12-06T00:00:01Z",
	}
	in := Input{
		Trigger: TriggerStep,
		Step:    step,
		Thread: Thread{
			ID:        "th-bench-1",
			Contract:  "order_fulfillment",
			Status:    "active",
			StartedAt: "2026-12-06T00:00:00Z",
			Refs:      map[string]string{"order_id": "ord_12345", "customer_id": "cust_99"},
			Tags:      []string{"vip"},
			Steps:     []Step{*step},
		},
	}
	ctx := context.Background()

	b.Run("baseline_rule_only", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			res, evalErr := rbBase.Evaluate(ctx, in)
			if evalErr != nil || len(res.Verdicts) != 1 {
				b.Fatalf("unexpected result: %v, %+v", evalErr, res)
			}
		}
	})

	b.Run("rule_with_triggerWorkflow", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			res, evalErr := rbTrig.Evaluate(ctx, in)
			if evalErr != nil || len(res.Triggers) != 1 {
				b.Fatalf("unexpected result: %v, %+v", evalErr, res)
			}
		}
	})
}
