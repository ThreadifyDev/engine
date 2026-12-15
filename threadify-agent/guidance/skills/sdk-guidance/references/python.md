# Python

Install `threadify-sdk`. Enter `async with application_connection() as conn:`
once around the application's work. Pass `conn` to each workflow.

```python
import os
from contextlib import asynccontextmanager
from threadify import Threadify

@asynccontextmanager
async def application_connection():
    conn = await Threadify.connect(
        os.environ["THREADIFY_ENGINE_URL"],
        os.environ["THREADIFY_API_KEY"],
        service_name="orders-service",
    )
    try:
        yield conn
    finally:
        await conn.close()

async def process_order(conn, order):
    thread = await conn.thread(f"order:{order.id}")
    return await fulfill_order(thread, order)

async def fulfill_order(thread, order):
    async with thread.step("reserve_stock"):
        await reserve_stock(order)
    async with thread.step("ship_order"):
        return await ship_order(order)
```

If the caller already has a thread, call `await fulfill_order(thread, order)`.
To get a handle from a same-team Threadify ID, use `await conn.join(thread_id=thread_id)`.

Use `async with thread.step("charge_card") as ctx:` for optional details,
such as `ctx.add_context({"amount": amount})` or `ctx.failed("Card declined")`.
For a gated step, bind the rulebook with `await conn.thread(key, {"rulebook": "orders"})`
and call `await thread.can("charge_card", context={"amount": amount})` before charging.
`wait_for=True` on the step requests validation. `await thread.wait_for("funds_settled")`
waits for another step. Timeouts use seconds.

## One action with only an order ID

```python
async def send_order_receipt(conn, order_id):
    async with conn.step(f"order:{order_id}", "send_receipt"):
        return await send_receipt(order_id)
```

For an internal ID use `async with conn.step({"thread_id": thread_id}, "send_receipt"):`.

## Trigger-only steps

Import `step` from `threadify`. Define this before connecting and add
`steps=[send_receipt]` to the shared `Threadify.connect`.

```python
@step("send_receipt", trigger_only=True)
async def send_receipt(ctx):
    await email_receipt(ctx.input["orderId"], idempotency_key=ctx.run.id)
```
