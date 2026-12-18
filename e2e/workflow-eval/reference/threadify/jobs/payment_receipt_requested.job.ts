import { job, NonRetryableError } from "@threadify/jobs";

const RECEIPTS_URL = "__RECEIPTS_URL__";

export default job("__RECEIPT_JOB_NAME__", {
  description: "POST a payment receipt to the mock Stripe endpoint after a successful charge.",
  async run(ctx) {
    const orderId = String(ctx.input.order_id ?? ctx.thread.refs.order_id ?? "").trim();
    const customerId = String(ctx.input.customer_id ?? ctx.thread.refs.customer_id ?? "").trim();
    const amountCents = Number(ctx.input.amount_cents);
    const currency = String(ctx.input.currency ?? "").trim();

    if (!orderId || !customerId || !Number.isFinite(amountCents) || amountCents <= 0 || !currency) {
      throw new NonRetryableError("Missing or invalid receipt input");
    }

    return ctx.step("receipt_posted", async () => {
      const res = await ctx.http(RECEIPTS_URL, {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "Idempotency-Key": `receipt-${orderId}`,
        },
        body: {
          order_id: orderId,
          customer_id: customerId,
          amount_cents: amountCents,
          currency,
          thread_id: ctx.thread.id,
        },
      });
      if (!res.ok) {
        const msg = `Mock Stripe returned HTTP ${res.status}`;
        if (res.status >= 400 && res.status < 500 && res.status !== 429) {
          throw new NonRetryableError(msg);
        }
        throw new Error(msg);
      }
      return {
        order_id: orderId,
        customer_id: customerId,
        amount_cents: amountCents,
        currency,
        http_status: res.status,
      };
    });
  },
});
