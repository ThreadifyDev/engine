import { buildRule, rulebook } from "@threadify/rules";

export default rulebook("order_fulfillment", [
  buildRule("validate_and_fulfill_payment", {
    description: "Verify captured payment amount and kick off async inventory + shipping fulfillment",
    on: "payment_captured",
    severity: "critical",
    check(ctx) {
      const amount = Number(ctx.step?.context.amount ?? 0);
      if (!(amount > 0)) {
        ctx.violate("Captured payment must have a positive amount", {
          evidence: { amount },
        });
        return;
      }
      ctx.triggerWorkflow("fulfill_paid_order", {
        orderId: ctx.thread.refs.order_id ?? "",
        customerId: ctx.thread.refs.customer_id ?? "",
        sku: String(ctx.step?.context.sku ?? "SKU-DEFAULT"),
        amount,
      });
    },
  }),

  buildRule("verify_shipment_and_complete", {
    description: "Judge the workflow's shipment_dispatched step and complete the thread",
    on: "shipment_dispatched",
    severity: "major",
    check(ctx) {
      if (!ctx.thread.succeeded("inventory_reserved")) {
        ctx.violate("Shipment dispatched without a preceding inventory reservation");
        return;
      }
      const tracking = String(ctx.step?.context.trackingNumber ?? "");
      if (!tracking) {
        ctx.violate("shipment_dispatched step is missing trackingNumber in context");
        return;
      }
      ctx.closeThread("Order fulfilled and shipped", { status: "completed" });
    },
  }),

  buildRule("refund_before_settlement", {
    description: "Catch refunds issued before settlement and trigger seller payout hold workflow",
    on: "refund_requested",
    severity: "major",
    check(ctx) {
      if (!ctx.thread.succeeded("funds_settled")) {
        ctx.violate("Refund requested before funds settled", {
          evidence: {
            sellerId: ctx.thread.refs.seller_id ?? "",
            orderId: ctx.thread.refs.order_id ?? "",
          },
        });
        ctx.triggerWorkflow("hold_seller_payouts", {
          sellerId: ctx.thread.refs.seller_id ?? "",
          orderId: ctx.thread.refs.order_id ?? "",
          amount: Number(ctx.step?.context.amount ?? 0),
        });
      }
    },
  }),

  buildRule("audit_payout_hold_completion", {
    description: "Verify payout_held succeeded with holdId before closing remediated refund thread",
    on: "finance_notified",
    severity: "major",
    check(ctx) {
      const holdStep = ctx.thread.step("payout_held");
      if (!holdStep || holdStep.status !== "success" || !holdStep.context.holdId) {
        ctx.violate("Finance notified without a valid payout_held record");
        return;
      }
      ctx.closeThread("Payouts paused pending finance review", { status: "closed" });
    },
  }),
]);
