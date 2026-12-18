"""Internal billing ledger (private database — only reachable inside billing-service)."""

_FROZEN_ACCOUNTS: dict[str, dict] = {}


async def freeze_customer_account(
    customer_id: str, reason: str, *, idempotency_key: str
) -> dict:
    """Mark a customer account as frozen in the internal ledger (idempotent by key)."""
    if idempotency_key in _FROZEN_ACCOUNTS:
        return _FROZEN_ACCOUNTS[idempotency_key]
    record = {
        "customer_id": customer_id,
        "status": "frozen",
        "reason": reason,
        "idempotency_key": idempotency_key,
    }
    _FROZEN_ACCOUNTS[idempotency_key] = record
    return record
