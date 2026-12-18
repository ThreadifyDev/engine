"""Refund a customer order."""

from billing.app import get_connection, order_thread_options

MAX_AUTO_REFUND_CENTS = 50_000


async def refund_order(
    order_id: str, customer_id: str, amount_cents: int, reason: str
) -> dict:
    """Issue a refund for an order. Refunds over $500 are rejected and marked failed."""
    conn = await get_connection()
    async with conn.step(
        f"order:{order_id}",
        "refund_order",
        thread=order_thread_options(order_id, customer_id),
    ) as ctx:
        ctx.add_context({"amount_cents": amount_cents, "reason": reason})
        if amount_cents <= 0:
            raise ValueError("Refund amount must be positive")
        if amount_cents > MAX_AUTO_REFUND_CENTS:
            msg = "Refunds over $500 require manager approval"
            ctx.failed(msg)
            return {
                "status": "rejected",
                "order_id": order_id,
                "customer_id": customer_id,
                "amount_cents": amount_cents,
                "reason": msg,
            }
        result = {
            "status": "refunded",
            "order_id": order_id,
            "customer_id": customer_id,
            "amount_cents": amount_cents,
            "refund_id": f"ref_{order_id}",
            "reason": reason,
        }
        ctx.add_context({"refund_id": result["refund_id"], "status": result["status"]})
        return result
