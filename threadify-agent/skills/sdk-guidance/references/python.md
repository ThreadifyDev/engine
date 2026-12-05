# Python SDK fallback

Bundled from the Threadify Python SDK and documentation. Confirm exact
signatures with `get_developer_reference` when it is available.

```sh
pip install threadify-sdk
```

```python
import os
from threadify import Threadify

# The Engine URL is required (Threadify is self-hosted; there is no default).
connection = await Threadify.connect(
    "https://threadify.example.com",
    os.environ["THREADIFY_API_KEY"],
    service_name="orders-service",
)
try:
    thread = await connection.thread("order:ORD-123", {
        "label": "Order ORD-123",
        "contract": "order_processing",
        "refs": {"order_id": "ORD-123"},
    })
    await thread.step("order_received").add_context({
        "order_id": "ORD-123",
    }).success("Order accepted")
finally:
    await connection.close()
```

Use the application's stable key to resume the same active thread. Python SDK
0.3 and later adds `wait_for` and `wait_for_validation`; wait timeouts use seconds.

To report a single step when nothing else needs the thread handle, prefer
`await connection.record(thread_key, step_name, status=..., context=..., thread=...)`.
It creates or resumes the thread and records the step in one message, so a
process that exits mid-report can't leave a thread with no step.
`close(timeout=5.0)` waits for requests already sent.
