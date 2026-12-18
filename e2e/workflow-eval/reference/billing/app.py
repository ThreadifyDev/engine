"""Shared process-wide Threadify connection for billing-service."""

from __future__ import annotations

import os

from threadify import Connection, Threadify

from billing.steps import freeze_customer_account_step

RULEBOOK_NAME = "__RULEBOOK_NAME__"

_conn: Connection | None = None


def order_thread_options(order_id: str, customer_id: str) -> dict:
    return {
        "label": f"Order {order_id}",
        "rulebook": os.environ.get("THREADIFY_RULEBOOK", RULEBOOK_NAME),
        "refs": {"order_id": order_id, "customer_id": customer_id},
        "tags": ["billing"],
    }


async def startup() -> None:
    """Connect once at startup and register triggered steps."""
    global _conn
    if _conn is not None:
        return
    _conn = await Threadify.connect(
        os.environ["THREADIFY_ENGINE_URL"],
        os.environ["THREADIFY_API_KEY"],
        service_name="billing-service",
        steps=[freeze_customer_account_step],
    )


async def get_connection() -> Connection:
    """Return the shared process-wide Threadify connection."""
    if _conn is None:
        await startup()
    assert _conn is not None
    return _conn


async def shutdown() -> None:
    """Flush and close the shared Threadify connection."""
    global _conn
    if _conn is not None:
        conn = _conn
        _conn = None
        await conn.close()
