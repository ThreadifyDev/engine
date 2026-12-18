"""Charge a customer's payment method for an order."""

from threadify import ThreadifyError, WaitOptions

from billing.app import get_connection, order_thread_options

CHARGED_ORDERS: list[dict] = []


async def charge_payment(
    order_id: str, customer_id: str, amount_cents: int, currency: str = "USD"
) -> dict:
    """Charge a customer for an order after Threadify allows it."""
    if amount_cents <= 0:
        raise ValueError("Payment amount must be positive")
    conn = await get_connection()
    thread = await conn.thread(
        f"order:{order_id}",
        order_thread_options(order_id, customer_id),
    )
    grant = await thread.can(
        "charge_payment",
        WaitOptions(timeout=10),
        context={"amount_cents": amount_cents, "currency": currency},
    )
    if grant is not None and getattr(grant, "decision", "allowed") != "allowed":
        raise ThreadifyError(
            "THREADIFY_PERMISSION_DENIED",
            getattr(grant, "message", "") or "Payment not allowed by Threadify",
            decision=grant,
        )
    async with thread.step("charge_payment", wait_for=True, timeout=10) as ctx:
        ctx.add_context({"amount_cents": amount_cents, "currency": currency})
        record = {
            "status": "charged",
            "order_id": order_id,
            "customer_id": customer_id,
            "amount_cents": amount_cents,
            "currency": currency,
            "charge_id": f"chg_{order_id}",
        }
        CHARGED_ORDERS.append(record)
        ctx.add_context({"charge_id": record["charge_id"], "status": record["status"]})
        return record
