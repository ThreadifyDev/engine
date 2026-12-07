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

Use the application's stable key to resume the same active thread within your
team (`thread_key` is scoped **per team**; the `Default` team keeps legacy
derivation, while non-default teams isolate keys per team). Use `can` (with
`context=...`) to ask before a side effect, and `wait_for` (with `step_id=...`
for one exact event) to wait until a step happened and was judged correct; wait
timeouts use seconds.

To join an existing thread across teams or organizations, mint a signed invite
token (`await thread.invite_party(InviteOptions(role=..., access_level=..., expires_in=...))`
or Dashboard **Invite a team / party**) and redeem it via
`await connection.join(token=invitation.token)`. Direct
`await connection.join(thread_id=..., role=...)` only works within the same team
and fails with `code: "invite_required"` across teams. For cross-team
OpenTelemetry spans, set `threadify.thread_token` (`threadify.thread_id` is
same-team only).

To report a single step when nothing else needs the thread handle, prefer
`await connection.record(thread_key, step_name, status=..., context=..., thread=...)`.
It creates or resumes the thread and records the step in one message, so a
process that exits mid-report can't leave a thread with no step.
`close(timeout=5.0)` waits for requests already sent.
