import { rulebook, buildRule, threadify } from "@threadify/rules";

export default rulebook("checkout_sequence_demo", [
  buildRule("Positive order total", {
    on: "Create order",
    check({ step, violate }) {
      if (Number(step?.context.total) <= 0) violate("Order total must be positive.");
    },
  }),
  buildRule("Order exists", {
    on: ["Card payment", "Cash payment", "Reserve stock"],
    check(ctx) {
      if (!ctx.require.succeeded("Create order")) ctx.violate("Create the order first.");
    },
  }),
  buildRule("Item is available", {
    on: "Reserve stock",
    check({ step, violate }) {
      if (Number(step?.context.available) < 1) violate("No units available.");
    },
  }),
  buildRule("Risk check within 150 ms", {
    on: "Check fraud risk",
    severity: "warning",
    check(ctx) {
      if (!ctx.require.has("Create order")) return ctx.violate("Order report missing.");
      const ms = Number(ctx.step?.context.durationMs);
      if (ms > 150) ctx.violate(`Risk check took ${ms} ms, exceeding the 150 ms target.`);
    },
  }),
  buildRule("Approval needs stock and a card or cash payment", {
    before: "Approve order",
    on: "Approve order",
    check({ require, trigger, thread, deny, violate, next }) {
      const stockReserved = require.succeeded("Reserve stock");
      const ready = stockReserved &&
        (require.succeeded("Card payment") || require.succeeded("Cash payment"));

      if (!ready) {
        const message = "Reserve stock and complete a card or cash payment before approval.";
        if (trigger === "before") deny(message);
        else violate(message);
        return;
      }

      if (trigger === "step" && thread.succeeded("Card payment")) {
        next("Capture payment", {
          mode: threadify.STRICT,
          reason: "Capture the authorized payment before booking a courier.",
        });
      }
    },
  }),
  buildRule("Capture matches authorization", {
    on: "Capture payment",
    check(ctx) {
      if (!ctx.require.succeeded("Card payment")) ctx.violate("The card must be authorized before capture.");
    },
  }),
]);
