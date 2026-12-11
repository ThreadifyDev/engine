# Python SDK fallback

Bundled from `threadify-sdk` and Threadify docs. Confirm exact signatures with
`get_developer_reference` when available.

```sh
pip install threadify-sdk
```

```python
import os
from threadify import InviteOptions, RecordThreadOptions, Threadify, WaitOptions

# One long-lived connection per process (Engine URL is required; no default).
conn = await Threadify.connect(
    os.environ["THREADIFY_ENGINE_URL"],
    os.environ["THREADIFY_API_KEY"],
    service_name="orders-service",
)
try:
    # Single-step stateless handler: atomic create-or-resume + step in 1 message.
    await conn.record(
        f"order:{order.id}",
        "order_received",
        context={"amount": order.total, "currency": order.currency},
        idempotency_key=f"order:{order.id}:received",
        thread=RecordThreadOptions(
            label=f"Order {order.id}",
            rulebook="order_processing",
            refs={"order_id": order.id, "customer_id": order.customer_id},
        ),
    )

    # Multi-step or rulebook-gated flow (timeouts are in seconds).
    thread = await conn.thread(f"order:{order.id}", {"role": "billing"})
    grant = await thread.can("charge_card", WaitOptions(timeout=15.0), context={"amount": order.total})
    try:
        charge = await charge_card(order)
        await (
            thread.step("charge_card")
            .idempotency_key(f"order:{order.id}:charge:{charge.id}")
            .add_context({"amount": order.total, "charge_id": charge.id})
            .success("Card charged", wait_for=True, timeout=15.0)
        )
    except Exception as exc:
        await grant.cancel()
        await thread.step("charge_card").add_context({"amount": order.total}).failed(str(exc))
        raise

    # Wait for another service's validated step (optional step_id=... for one event).
    await thread.wait_for("funds_settled", WaitOptions(timeout=30.0))
finally:
    await conn.close(timeout=5.0)
```

## Rules & Notes

- `thread_key` is scoped **per team** (`Default` keeps legacy derivation).
- Cross-team joins require a signed invite token:
  `inv = await thread.invite_party(InviteOptions(role="partner", access_level="participant", expires_in="1h"))`
  → `await conn.join(token=inv.token)`. Direct `await conn.join(thread_id=..., role=...)`
  fails with `code="invite_required"` across teams.
- Call `await thread.complete()` on rulebook-free multi-step threads; rulebook-bound
  threads finish when their terminal step passes.
- OpenTelemetry is handled by the standalone `threadify-otel` binary
  (`threadify otel install`), not an in-SDK exporter. Set standard span
  attributes (`threadify.step_name`, `threadify.thread_key`,
  `threadify.thread_token`) on your OTel spans.
