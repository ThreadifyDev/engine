# JavaScript SDK fallback

Bundled from the Threadify SDK and documentation. Confirm exact signatures
with `get_developer_reference` when it is available.

```sh
npm install @threadify/sdk
```

```js
import { Threadify } from '@threadify/sdk';

// The Engine URL is required (Threadify is self-hosted; there is no default).
const connection = await Threadify.connect(
  'https://threadify.example.com',
  process.env.THREADIFY_API_KEY,
  'orders-service'
);
try {
  const thread = await connection.thread('order:ORD-123', {
    label: 'Order ORD-123',
    contract: 'order_processing',
    refs: { order_id: 'ORD-123' },
  });
  await thread.step('order_received')
    .addContext({ order_id: 'ORD-123' })
    .success('Order accepted');
} finally {
  await connection.close();
}
```

Use the application's stable key to resume the same active thread within your
team (`threadKey` is scoped **per team**; the `Default` team keeps legacy
derivation, while non-default teams isolate keys per team). The Engine URL
option derives WebSocket and GraphQL paths, including proxy prefixes.

To join an existing thread across teams or organizations, mint a signed invite
token (`thread.inviteParty({ role, accessLevel, expiresIn })` or Dashboard
**Invite a team / party**) and redeem it via `connection.join(invitation.token)`.
Direct `connection.join(threadId, role)` only works within the same team and
fails with `code: "invite_required"` across teams. For cross-team OpenTelemetry
spans, set `threadify.thread_token` (`threadify.thread_id` is same-team only).

To report a single step when nothing else needs the thread handle, prefer
`connection.record(threadKey, stepName, { status, context, thread })`. It
creates or resumes the thread and records the step in one message, so a process
that exits mid-report can't leave a thread with no step. `close()` waits up to
5 s (`close({ timeout })`) for requests already sent.
