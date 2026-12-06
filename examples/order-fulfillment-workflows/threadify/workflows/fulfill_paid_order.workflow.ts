import { workflow } from "@threadify/workflows";

interface ReservationResult {
  reservationId: string;
  warehouse: string;
}

interface ShipmentResult {
  trackingNumber: string;
  carrier: string;
  reservationId: string;
}

export default workflow("fulfill_paid_order", {
  description: "Reserve warehouse inventory and dispatch shipment for a paid order",
  async run(ctx) {
    const baseUrl = ctx.secret("PARTNER_BASE_URL") ?? "http://127.0.0.1:9090";
    const apiToken = ctx.secret("PARTNER_API_TOKEN") ?? "demo-secret-token";

    const reservation = await ctx.step(
      "inventory_reserved",
      async () => {
        const res = await ctx.http<ReservationResult>(`${baseUrl}/partner/inventory/reserve`, {
          method: "POST",
          headers: { Authorization: `Bearer ${apiToken}` },
          body: {
            orderId: ctx.input.orderId,
            sku: ctx.input.sku,
          },
        });
        if (!res.ok || !res.data?.reservationId) {
          throw new Error(`inventory reservation failed (${res.status})`);
        }
        return {
          reservationId: res.data.reservationId,
          warehouse: res.data.warehouse,
        };
      },
      {
        refs: (r) => ({ reservation_id: r.reservationId }),
      }
    );

    await ctx.step(
      "shipment_dispatched",
      async () => {
        const res = await ctx.http<ShipmentResult>(`${baseUrl}/partner/shipping/dispatch`, {
          method: "POST",
          headers: { Authorization: `Bearer ${apiToken}` },
          body: {
            orderId: ctx.input.orderId,
            customerId: ctx.input.customerId,
            reservationId: reservation.reservationId,
          },
        });
        if (!res.ok || !res.data?.trackingNumber) {
          throw new Error(`shipment dispatch failed (${res.status})`);
        }
        return {
          trackingNumber: res.data.trackingNumber,
          carrier: res.data.carrier,
          reservationId: reservation.reservationId,
        };
      },
      {
        refs: (r) => ({ tracking_number: r.trackingNumber }),
      }
    );
  },
});
