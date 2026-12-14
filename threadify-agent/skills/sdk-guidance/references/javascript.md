# JavaScript and TypeScript

Install `@threadify/sdk`. Create the connection in the app's startup module.
Register `await conn.close()` in the application's shutdown hook.

```js
import { Threadify } from '@threadify/sdk';

const { THREADIFY_ENGINE_URL, THREADIFY_API_KEY } = process.env;
if (!THREADIFY_ENGINE_URL || !THREADIFY_API_KEY) throw new Error('Missing Threadify configuration');
const conn = await Threadify.connect(THREADIFY_ENGINE_URL, THREADIFY_API_KEY, 'orders-service');

async function processOrder(order) {
  const thread = await conn.thread(`order:${order.id}`);
  return fulfillOrder(thread, order);
}

async function fulfillOrder(thread, order) {
  await thread.step('reserve_stock', () => reserveStock(order));
  return thread.step('ship_order', () => shipOrder(order));
}
```

If the caller already has a thread, call `fulfillOrder(thread, order)` directly.
To get a handle from a same-team Threadify ID, use `await conn.join(threadId)`.

For a business decline, use `ctx.failed('Card declined')` inside the callback.
Use `ctx.addContext({ amount })` for rule inputs. For a gated step, bind the
rulebook at creation with `conn.thread(key, { rulebook: 'orders' })` and
`await thread.can('charge_card', { context: { amount } })` before charging.
`ctx.waitFor()` requests validation on exit. `await thread.waitFor('funds_settled')`
waits for another step. Timeouts use milliseconds.

## One action with only an order ID

```js
async function sendOrderReceipt(orderId) {
  return conn.step(`order:${orderId}`, 'send_receipt', () => sendReceipt(orderId));
}
```

For an internal ID use `await conn.step({ threadId }, 'send_receipt', send)`,
where `send` is the callback.

## Trigger-only steps on the server

Import `step` from `@threadify/sdk`. Define this before connecting and add
`{ steps: [receipt] }` as the fourth argument to the shared `Threadify.connect`.

```js
const receipt = step('send_receipt', async ctx => {
  await emailReceipt(ctx.input.orderId, { idempotencyKey: ctx.run.id });
}, { triggerOnly: true });
```

## Browser

Use `@threadify/sdk/browser` with a short-lived grant. The backend authorizes
the order and posts to `/v1/browser-tokens` with its service key, exact `origin`,
`thread_keys: [orderKey]` and `actions: ['startThread', 'recordThreadEvent']`.
Return only `{ token, expires_at }` to the page.

```js
import { ThreadifyBrowser } from '@threadify/sdk/browser';

const conn = await ThreadifyBrowser.connect(engineUrl, {
  getAccessToken: async () => {
    const res = await fetch(`/api/orders/${orderId}/threadify-grant`, { method: 'POST' });
    if (!res.ok) throw new Error('Could not obtain a browser grant');
    return res.json();
  },
});

async function onCheckout() {
  return conn.step(`order:${orderId}`, 'order_placed', () => placeOrder(orderId));
}
```

Share the connection within the authorized session. If you also need to capture
marked UI interactions, open the thread once and reuse it for `thread.step` and
`ThreadifyBrowser.autoCapture({ thread })`. Stop capture and close the connection
on teardown.
