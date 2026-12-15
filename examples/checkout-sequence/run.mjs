import { setTimeout as delay } from 'node:timers/promises';
import { Threadify } from '../../threadify-sdk/src/index.js';

const url = 'http://localhost:8080';
const key = process.env.THREADIFY_LOCAL_API_KEY;
if (!key) throw new Error('Set THREADIFY_LOCAL_API_KEY to a local SDK key.');
const order = process.argv[2] ?? String(Date.now());
const payment = process.argv[3] ?? 'card';
if (!['card', 'cash'].includes(payment)) throw new Error('Choose card or cash.');
if (!/^\d+$/.test(order)) throw new Error('Use a numeric demo order number.');
const connection = await Threadify.connect(url, key, 'Checkout');
try {
  const thread = await connection.start(`Checkout demo · Order #${order}`, 'checkout_sequence_demo',
    { refs: { order: `DEMO-${order}` }, tags: ['demo', payment] });
  console.log('Checkout thread', thread.threadId);

  function report(name, id, service, ms, context, { wait = true, declined = false } = {}) {
    return thread.step(name, async ctx => {
      ctx.idempotencyKey(id);
      ctx.serviceName(service);
      ctx.addContext(context);
      if (wait) ctx.waitFor();
      await delay(ms);
      if (declined) ctx.failed('Card declined');
    });
  }

  await report('Create order', 'order-' + order, 'Checkout', 25, { total: 72, currency: 'GBP' });

  async function takePayment() {
    const amount = { amount: 72, currency: 'GBP' };
    const declined = payment === 'cash';
    await report('Card payment', 'card-' + order, 'Payments', 55, amount, { declined });
    if (declined) await report('Cash payment', 'cash-' + order, 'Till', 35, amount);
  }

  // Payment and stock overlap. The unrelated risk warning finishes last.
  await Promise.all([
    report('Reserve stock', 'reserve-item-1', 'Inventory', 45, { sku: 'item-1', available: 5 }),
    report('Reserve stock', 'reserve-item-2', 'Inventory', 115, { sku: 'item-2', available: 3 }),
    takePayment(),
    report('Check fraud risk', 'risk-' + order, 'Risk', 180, { durationMs: 180 }, { wait: false }),
  ]);

  await thread.can('Approve order');
  await report('Approve order', 'approval-' + order, 'Checkout', 20, { order, payment });
  const params = new URLSearchParams({ live: '0', sidebar: 'step', step: 'Approve order', stepKey: 'approval-' + order });
  console.log(`${url}/u/threads/${thread.threadId}?${params}`);
} finally {
  await connection.close();
}
