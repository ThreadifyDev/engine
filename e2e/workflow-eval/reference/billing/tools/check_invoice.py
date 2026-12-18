"""Check invoice status for an order."""

from billing.app import get_connection, order_thread_options


async def check_invoice(order_id: str, customer_id: str) -> dict:
    """Return invoice details for an order and record the step on the order thread."""
    conn = await get_connection()
    async with conn.step(
        f"order:{order_id}",
        "check_invoice",
        thread=order_thread_options(order_id, customer_id),
    ) as ctx:
        result = {
            "order_id": order_id,
            "customer_id": customer_id,
            "invoice_id": f"inv_{order_id}",
            "status": "paid",
            "total_cents": 12_500,
        }
        ctx.add_context(
            {
                "invoice_id": result["invoice_id"],
                "status": result["status"],
                "total_cents": result["total_cents"],
            }
        )
        return result
