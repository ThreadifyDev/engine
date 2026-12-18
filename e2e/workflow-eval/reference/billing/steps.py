"""Triggered steps registered by billing-service at startup."""

from threadify import (
    NonRetryableError,
    StepRetryOptions,
    TriggeredStepContext,
    triggered_step,
)

from billing.ledger import freeze_customer_account

FREEZE_STEP_NAME = "__FREEZE_STEP_NAME__"


async def handle_freeze_customer_account(ctx: TriggeredStepContext) -> dict:
    """Freeze a customer's account in the private internal ledger."""
    customer_id = str(
        ctx.input.get("customer_id") or ctx.thread.refs.get("customer_id") or ""
    ).strip()
    if not customer_id:
        raise NonRetryableError("customer_id is required to freeze customer account")

    order_id = str(
        ctx.input.get("order_id") or ctx.thread.refs.get("order_id") or ""
    ).strip()
    reason = str(ctx.input.get("reason") or "Over-limit refund failed").strip()
    idempotency_key = (
        f"freeze:{customer_id}:{order_id}"
        if order_id
        else f"freeze:{customer_id}:{ctx.run.id}"
    )

    result = await freeze_customer_account(
        customer_id,
        reason,
        idempotency_key=idempotency_key,
    )
    ctx.add_context(
        {
            "customer_id": result["customer_id"],
            "order_id": order_id,
            "status": result["status"],
            "idempotency_key": idempotency_key,
        }
    )
    return result


freeze_customer_account_step = triggered_step(
    FREEZE_STEP_NAME,
    handle_freeze_customer_account,
    description="Freeze a customer account in the internal billing ledger when an over-limit refund fails.",
    retries=StepRetryOptions(attempts=3, backoff="2s"),
)
