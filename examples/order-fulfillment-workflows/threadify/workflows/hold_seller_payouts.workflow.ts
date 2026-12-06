import { workflow } from "@threadify/workflows";

interface HoldResponse {
  holdId: string;
  sellerId: string;
  status: string;
}

interface AlertResponse {
  alertId: string;
  channel: string;
}

export default workflow("hold_seller_payouts", {
  description: "Pause seller payouts and alert finance when an unsettled refund occurs",
  async run(ctx) {
    const baseUrl = ctx.secret("PARTNER_BASE_URL") ?? "http://127.0.0.1:9090";
    const apiToken = ctx.secret("PARTNER_API_TOKEN") ?? "demo-secret-token";

    const hold = await ctx.step(
      "payout_held",
      async () => {
        const res = await ctx.http<HoldResponse>(`${baseUrl}/partner/billing/hold-payout`, {
          method: "POST",
          headers: { Authorization: `Bearer ${apiToken}` },
          body: {
            sellerId: ctx.input.sellerId,
            orderId: ctx.input.orderId,
            amount: ctx.input.amount,
            rule: ctx.trigger.rule,
          },
        });
        if (!res.ok || !res.data?.holdId) {
          throw new Error(`payout hold failed (${res.status})`);
        }
        return {
          holdId: res.data.holdId,
          sellerId: res.data.sellerId,
          status: res.data.status,
        };
      },
      {
        refs: (r) => ({ payout_hold_id: r.holdId }),
      }
    );

    await ctx.step("finance_notified", async () => {
      const res = await ctx.http<AlertResponse>(`${baseUrl}/partner/alerts/finance`, {
        method: "POST",
        headers: { Authorization: `Bearer ${apiToken}` },
        body: {
          holdId: hold.holdId,
          sellerId: hold.sellerId,
          orderId: ctx.input.orderId,
          threadId: ctx.thread.id,
        },
      });
      if (!res.ok || !res.data?.alertId) {
        throw new Error(`finance notification failed (${res.status})`);
      }
      return {
        alertId: res.data.alertId,
        holdId: hold.holdId,
        channel: res.data.channel,
      };
    });
  },
});
