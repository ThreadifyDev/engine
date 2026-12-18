import { rulebook, buildRule } from "@threadify/rules";

const MAX_CHARGE_CENTS = 50_000;
const MAX_REFUND_CENTS = 50_000;

export default rulebook("__RULEBOOK_NAME__", [
  buildRule("Guard charge_payment amount and currency", {
    description: "Block charges over $500 or without a currency before execution.",
    before: "charge_payment",
    severity: "critical",
    check({ step, deny }) {
      const currency = String(step?.context.currency ?? "").trim();
      if (!currency) {
        deny("currency is required before charging payment");
        return;
      }
      const amountCents = Number(step?.context.amount_cents);
      if (!Number.isFinite(amountCents) || amountCents <= 0) {
        deny("amount_cents must be a positive number");
        return;
      }
      if (amountCents > MAX_CHARGE_CENTS) {
        deny(`Charge of ${amountCents} cents exceeds the ${MAX_CHARGE_CENTS} cent limit`);
      }
    },
  }),
  buildRule("Send receipt after successful charge", {
    description: "Trigger the hosted receipt job once charge_payment succeeds.",
    on: "charge_payment",
    severity: "major",
    check({ thread, step, violate, triggerStep }) {
      if (!step || step.status !== "success") return;
      if (thread.succeeded("receipt_posted")) return;

      const orderId = String(thread.refs.order_id ?? "").trim();
      const customerId = String(thread.refs.customer_id ?? "").trim();
      const amountCents = Number(step.context.amount_cents);
      const currency = String(step.context.currency ?? "").trim();
      if (!orderId || !customerId || !Number.isFinite(amountCents) || amountCents <= 0 || !currency) {
        violate("Payment succeeded with incomplete receipt context");
        return;
      }
      triggerStep("__RECEIPT_JOB_NAME__", {
        order_id: orderId,
        customer_id: customerId,
        amount_cents: amountCents,
        currency,
      });
    },
  }),
  buildRule("Alert when receipt job fails", {
    description: "Record a violation if the hosted receipt job exhausts retries.",
    on: "$job.failed",
    severity: "major",
    check({ job, violate }) {
      if (!job || job.name !== "__RECEIPT_JOB_NAME__") return;
      violate(`Receipt job failed: ${job.error ?? "unknown error"}`);
    },
  }),
  buildRule("Freeze account when over-limit refund fails", {
    description: "Trigger the internal ledger freeze step when an over-limit refund fails.",
    on: "refund_order",
    severity: "critical",
    check({ thread, step, violate, triggerStep }) {
      if (!step || step.status !== "failed") return;
      const amountCents = Number(step.context.amount_cents);
      if (!Number.isFinite(amountCents) || amountCents <= MAX_REFUND_CENTS) return;
      if (thread.succeeded("__FREEZE_STEP_NAME__")) return;

      const orderId = String(thread.refs.order_id ?? "").trim();
      const customerId = String(thread.refs.customer_id ?? "").trim();
      if (!customerId) {
        violate("Over-limit refund failed without customer_id ref");
        return;
      }
      triggerStep("__FREEZE_STEP_NAME__", {
        customer_id: customerId,
        order_id: orderId,
        amount_cents: amountCents,
        reason: String(step.context.reason ?? "Over-limit refund failed"),
      });
    },
  }),
  buildRule("Alert when account freeze fails", {
    description: "Record a critical violation if freezing the account fails after retries.",
    on: "$job.failed",
    severity: "critical",
    check({ job, violate }) {
      if (!job || job.name !== "__FREEZE_STEP_NAME__") return;
      violate(`Account freeze failed: ${job.error ?? "unknown error"}`);
    },
  }),
]);
