# Threadify Harnest Extension

`threadify/` is a Harnest `Extension` which owns one Threadify SDK
connection per agent process. It exposes the official SDK types from
`harnest.extensions.threadify`, adds audited helpers for common mutations, and
turns Threadify subscriptions into tracked async callbacks.

The agent environment includes `threadify-sdk` 0.7.0. For a separate extension environment, run `python -m pip install threadify-agent/runtime/sdk/threadify_sdk-0.7.0-py3-none-any.whl` from the repository root. The managed helpers use `async with thread.step(...)` to send one report when the block exits.

```python
from harnest.extensions.threadify import ThreadifyDelivery, threadify


@threadify.on("step.success", "work_requested")
async def pick_up(delivery: ThreadifyDelivery) -> None:
    await delivery.record_step(
        "work_completed",
        context={"worker": "research-nanite"},
        role="researcher",
    )
```

Within an agent tool, use `threadify.thread(thread_key, options=None)`,
`threadify.record_step(...)`, or the typed invocation view returned by
`context.extensions("threadify")`. Use `.connection` only when the managed helpers
do not cover an SDK operation.

`THREADIFY_ENGINE_URL` (your Engine's base URL) and `THREADIFY_API_KEY` are
required. `THREADIFY_SERVICE_NAME` defaults to the root agent name. Optional
settings are `THREADIFY_SUBSCRIPTION_API_KEY` (dedicated key for subscription
connections), `THREADIFY_MAX_IN_FLIGHT`, `THREADIFY_CONNECT_TIMEOUT`, and
`THREADIFY_DEBUG`.

Use an application session or workflow ID as `thread_key`. Pass creation defaults such as `{"label": "Support session", "rulebook": "support:1", "refs": {"customer": "C-123"}}` on the first call. Later invocations call `await threadify.thread(thread_key)` to load the stored rulebook. Closed threads reject writes; use a new key for a new process.
