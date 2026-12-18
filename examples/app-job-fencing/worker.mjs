// A trigger-only SDK step used by TestStandaloneAppJobFencing.
// The harness controls the paused shipping step through stdin.
import { createInterface } from 'node:readline';
import { pathToFileURL } from 'node:url';
import { resolve } from 'node:path';

const sdk = process.env.THREADIFY_SMOKE_SDK_DIR || resolve(import.meta.dirname, '../../threadify-sdk');
const { Threadify, triggeredStep } = await import(pathToFileURL(resolve(sdk, 'src/index.js')));
const [url, version, stepName] = process.argv.slice(2);
const emit = (event, data = {}) => console.log(JSON.stringify({ event, version, ...data }));
let unblock;
const barrier = new Promise(resolve => { unblock = resolve; });
const input = createInterface({ input: process.stdin });
input.on('line', line => { if (line === 'continue') unblock(); });

const staleNotified = new Set();
const fulfill = triggeredStep(stepName, {
  version,
  timeout: '2m',
  async run(ctx) {
    const reservation = await ctx.step('inventory_reserved', () => {
      emit('reserve_called', { runId: ctx.run.id });
      return { reservationId: 'res-1', orderId: ctx.input.orderId };
    });
    emit('reservation_loaded', { runId: ctx.run.id, reservation });
    try {
      const shipment = await ctx.step('shipment_dispatched', async () => {
        if (version === '1') {
          emit('blocked', { runId: ctx.run.id });
          await barrier;
        }
        emit('ship_called', { runId: ctx.run.id });
        return { tracking: version === '1' ? 'STALE' : 'TRK-2', reservationId: reservation.reservationId };
      });
      return shipment;
    } catch (err) {
      if (err?.response?.code === 'lease_lost' && !staleNotified.has(ctx.run.id)) {
        staleNotified.add(ctx.run.id);
        emit('stale_rejected', { runId: ctx.run.id });
      }
      throw err;
    }
  },
});
const conn = await Threadify.connect(url, process.env.THREADIFY_TEST_API_KEY, 'fencing-test-app', {
  steps: [fulfill], stepConcurrency: 1,
});
// Observe the SDK's gRPC RpcTransport adapter so the test harness waits until the
// Engine acknowledges JobComplete (and catches any post-callback lease_lost).
const rpc = conn.rpc;
rpc?.on?.('message', raw => {
  const msg = JSON.parse(raw.toString());
  if (msg.action === 'job_step_save' && msg.code === 'lease_lost' && !staleNotified.has(msg.runId)) {
    staleNotified.add(msg.runId);
    emit('stale_rejected', { runId: msg.runId });
  }
  if (msg.action === 'job_complete' && msg.status === 'success') emit('completed', { runId: msg.runId });
});
emit('ready');
process.on('SIGTERM', async () => {
  await conn.close({ timeout: 100 });
  input.close();
  process.exit(0);
});
