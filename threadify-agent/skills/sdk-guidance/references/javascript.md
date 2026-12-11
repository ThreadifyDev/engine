# JavaScript / TypeScript SDK fallback

Bundled from `@threadify/sdk` and Threadify docs. Confirm exact signatures with
`get_developer_reference` when available.

```sh
npm install @threadify/sdk
```

## Server (`@threadify/sdk`)

```ts
import { Threadify } from '@threadify/sdk';

// One long-lived connection per process (Engine URL is required; no default).
const conn = await Threadify.connect(
  process.env.THREADIFY_ENGINE_URL!,
  process.env.THREADIFY_API_KEY!,
  'orders-service',
);
process.on('SIGTERM', () => conn.close({ timeout: 5000 }));

// Single-step stateless handler: atomic create-or-resume + step in 1 message.
await conn.record(`order:${order.id}`, 'order_received', {
  context: { amount: order.total, currency: order.currency },
  idempotencyKey: `order:${order.id}:received`,
  thread: {
    label: `Order ${order.id}`,
    rulebook: 'order_processing',
    refs: { order_id: order.id, customer_id: order.customerId },
  },
});

// Multi-step or rulebook-gated flow: can -> side effect -> report (+ waitFor).
const thread = await conn.thread(`order:${order.id}`, { role: 'billing' });
const grant = await thread.can('charge_card', { context: { amount: order.total }, timeout: 15_000 });
try {
  const charge = await chargeCard(order);
  await thread.step('charge_card')
    .idempotencyKey(`order:${order.id}:charge:${charge.id}`)
    .addContext({ amount: order.total, chargeId: charge.id })
    .success('Card charged', { waitFor: true, timeout: 15_000 });
} catch (err) {
  await grant.cancel().catch(() => {});
  await thread.step('charge_card').addContext({ amount: order.total }).failed(String(err));
  throw err;
}

// Wait for another service's validated step:
await thread.waitFor('funds_settled', { timeout: 30_000 });
```

## Browser (`@threadify/sdk/browser`)

Never ship an Engine API key to browsers. Mint a short-lived `tfb_*` grant on
your backend (`POST /v1/threads/:id/browser-grants`):

```ts
import { ThreadifyBrowser } from '@threadify/sdk/browser';

const conn = await ThreadifyBrowser.connect(ENGINE_URL, {
  serviceName: 'checkout-web',
  getAccessToken: () => fetch(`/api/threads/${threadId}/grant`, { method: 'POST' }).then(r => r.json()),
});
const thread = await conn.join(threadId, 'customer');
const capture = ThreadifyBrowser.autoCapture({ thread }); // only captures data-threadify-step elements
// On unmount: capture.stop(); await conn.close();
```

## Rules & Notes

- `threadKey` is scoped **per team** (`Default` keeps legacy derivation).
- Cross-team joins require a signed invite token: `thread.inviteParty({ role, accessLevel, expiresIn })` → `conn.join(invite.token)`. Direct `conn.join(threadId, role)` fails with `code: "invite_required"` across teams.
- Call `thread.complete()` on rulebook-free multi-step threads; rulebook-bound threads finish when their terminal step passes.
- OpenTelemetry is handled by the standalone `threadify-otel` binary (`threadify otel install`), not an in-SDK exporter. Set standard span attributes (`threadify.step_name`, `threadify.thread_key`, `threadify.thread_token`) on your OTel spans.
