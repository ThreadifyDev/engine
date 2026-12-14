import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { pathToFileURL } from 'node:url';

const root = process.env.THREADIFY_TEST_ROOT;
const { Threadify } = await import(pathToFileURL(root + '/threadify-sdk/src/index.js'));
const { request } = await import(pathToFileURL(root + '/threadify-sdk/src/Wait.js'));
const base = process.env.THREADIFY_ENGINE_URL;
const key = process.env.THREADIFY_TEST_API_KEY;
const transport = process.env.THREADIFY_TEST_TRANSPORT;
const suffix = randomUUID().replaceAll('-', '_');
const connections = [];
const checks = [];
const delay = ms => new Promise(resolve => setTimeout(resolve, ms));
const rpc = (connection, action, fields = {}) => request(connection, { action, ...fields }, { timeout: 15000 });
const connect = async (token = key, name = 'parity') => {
  const connection = await Threadify.connect(base, token, name, { transport });
  connections.push(connection);
  return connection;
};
async function gql(query, variables = {}) {
  const response = await fetch(base + '/graphql', {
    method: 'POST', headers: { 'Content-Type': 'application/json', 'X-API-Key': key },
    body: JSON.stringify({ query, variables }),
  });
  const result = await response.json();
  assert.equal(response.status, 200, JSON.stringify(result));
  assert.ok(!result.errors?.length, JSON.stringify(result.errors));
  return result.data;
}
async function until(read, predicate, label) {
  const deadline = Date.now() + 12000;
  let value;
  do {
    value = await read();
    if (predicate(value)) return value;
    await delay(50);
  } while (Date.now() < deadline);
  assert.fail(`${label}: ${JSON.stringify(value)}`);
}
function inbox(connection, { rawJobs = false } = {}) {
  const messages = [];
  if (rawJobs) {
    // This fixture registers jobs through raw RPCs and drives the lease itself.
    // Letting the SDK worker also handle the run would reject the unknown job.
    connection._jobRunner.handleJobRun = run => messages.push(run);
  } else {
    connection.ws.on('message', data => {
      const value = JSON.parse(data.toString());
      if (value.action === 'notification') messages.push(value);
    });
  }
  return {
    messages,
    async next(predicate, label) {
      return until(() => {
        const index = messages.findIndex(predicate);
        return index < 0 ? null : messages.splice(index, 1)[0];
      }, Boolean, label);
    },
  };
}
const rejects = (promise, code) => assert.rejects(promise, error => {
  assert.equal(error.code === 'THREADIFY_REQUEST_FAILED' ? error.response?.code : error.code, code);
  return true;
});
async function publish(name, rules) {
  const source = `const {rulebook,buildRule}=require('@threadify/rules'); module.exports=rulebook(${JSON.stringify(name)},[${rules}]);`;
  const response = await fetch(base + '/v1/rulebooks/sync', {
    method: 'POST', headers: { 'Content-Type': 'application/json', 'X-API-Key': key },
    body: JSON.stringify({ source, compiled: source, publish: true }),
  });
  assert.equal(response.status, 200, await response.text());
}
async function run(name, fn) {
  await fn(); checks.push(name); console.log(`PASS ${transport}: ${name}`);
}
try {
  const writer = await connect();
  const peer = await connect(process.env.THREADIFY_TEST_PEER_KEY, 'parity-peer');
  const cross = await connect(process.env.THREADIFY_TEST_CROSS_KEY, 'parity-cross');
  const listener = await connect(key, 'parity-listener');
  const notifications = inbox(listener);
  const rulebook = 'parity_' + suffix;
  await publish(rulebook, `buildRule('accept',{on:'received',check(){}}),
    buildRule('reject',{on:'rejected',check(ctx){ctx.violate('rejected by parity rule')}}),
    buildRule('guard',{before:'guarded',check(ctx){if(Number(ctx.step.context.amount)<=0)ctx.deny('positive amount required')}})`);
  let thread;
  await run('connect, heartbeat, keyed creation and concurrent resume', async () => {
    await rpc(writer, 'heartbeat');
    const threadKey = 'parity:' + suffix;
    thread = await writer.thread(threadKey, { label: 'Parity', rulebook: rulebook + ':1', refs: { original: 'yes' }, tags: ['parity'] });
    const resumed = await Promise.all(Array.from({ length: 6 }, () => writer.thread(threadKey)));
    assert.ok(resumed.every(value => value.threadId === thread.threadId));
    assert.equal(thread.refs.original, 'yes');
  });
  await run('invitations and same-team/cross-team joins', async () => {
    assert.equal((await peer.join(thread.threadId, 'peer')).threadId, thread.threadId);
    await rejects(cross.join(thread.threadId), 'invite_required');
    const invite = await thread.inviteParty({ role: 'partner', accessLevel: 'participant', expiresIn: '5m' });
    assert.ok(invite.token);
    assert.equal((await cross.join(invite.token)).threadId, thread.threadId);
    assert.equal((await cross.join(invite.token)).threadId, thread.threadId);
    await assert.rejects(rpc(cross, 'joinThread', { threadToken: 'invalid.invite.token' }));
  });
  await run('can allow/deny/cancel; validation pass/violate/fail; wait timeout/cancel', async () => {
    await rejects(thread.can('guarded', { context: { amount: 0 } }), 'THREADIFY_PERMISSION_DENIED');
    const grant = await thread.can('guarded', { context: { amount: 1 } });
    assert.equal(grant.decision, 'allowed');
    assert.equal((await grant.cancel()).decision, 'cancelled');
    const { result } = await thread.step('received', ctx => {
      ctx.addContext({ source: transport });
      ctx.waitFor();
      return ctx;
    });
    assert.equal((await thread.waitFor('received', { stepId: result.stepId })).decision, 'passed');
    await rejects(thread.step('rejected', ctx => ctx.waitFor()), 'THREADIFY_VALIDATION_VIOLATED');
    await thread.step('failed_step', ctx => ctx.failed('expected failure'));
    await rejects(thread.waitFor('failed_step'), 'THREADIFY_STEP_FAILED');
    await rejects(thread.waitFor('missing', { timeout: 150 }), 'THREADIFY_WAIT_TIMEOUT');
    const abort = new AbortController();
    const pending = thread.waitFor('missing', { timeout: 5000, signal: abort.signal });
    setTimeout(() => abort.abort(), 30);
    await rejects(pending, 'THREADIFY_WAIT_CANCELLED');
    await thread.addRefs({ after_cancel: 'yes' });
  });
  await run('keyed record, dynamic metadata/substeps, idempotency and persistence', async () => {
    const threadKey = 'record:' + suffix;
    const event = { threadKey, stepName: 'rich', idempotencyKey: 'rich-once', status: 'success',
      startedAt: new Date().toISOString(), finishedAt: new Date().toISOString(),
      context: { text: 'hello', number: '42' }, refs: { order: '42' },
      threadify_metadata: { nested: { number: 42, bool: false, nil: null }, list: [1, 'two'] },
      subSteps: [{ name: 'child', status: 'success', payload: { number: 42, bool: false, nil: null }, recordedAt: new Date().toISOString() }],
      thread: { label: 'Recorded', refs: { origin: 'record' }, tags: ['atomic'] } };
    const first = await rpc(writer, 'recordThreadEvent', event);
    assert.ok(first.threadId && first.stepId);
    let duplicate;
    try { duplicate = await rpc(writer, 'recordThreadEvent', event); }
    catch (error) { duplicate = error.response; }
    assert.equal(duplicate.isDuplicate, true);
    await assert.rejects(rpc(writer, 'recordThreadEvent', { ...event, threadId: first.threadId }));
    const query = `query($id:ID!){thread(id:$id){id label refs tags steps{stepName latestStepID latestContext history{status context metadata} subSteps{name status payload recordedAt}}}}`;
    const data = await until(async () => (await gql(query, { id: first.threadId })).thread,
      value => value?.steps?.find(step => step.stepName === 'rich')?.subSteps?.length, 'persisted rich event');
    const step = data.steps.find(step => step.stepName === 'rich');
    assert.equal(step.latestStepID, first.stepId);
    const payload = JSON.parse(step.subSteps[0].payload);
    assert.deepEqual(payload, { number: 42, bool: false, nil: null });
    assert.ok(step.history.some(item => JSON.stringify(item.metadata).includes('nested')));
    assert.equal(data.label, 'Recorded');
    const { result: atomic } = await writer.step('public-record:' + suffix, 'created', async ctx => {
      ctx.thread({ label: 'Public record' });
      ctx.addContext({ amount: 7 });
      await ctx.step('checked', child => child.success('Checked'));
      return ctx;
    });
    assert.ok(atomic.threadId && atomic.stepId);
    const { result: byID } = await writer.step({ threadId: atomic.threadId }, 'confirmed', ctx => ctx);
    assert.equal(byID.threadId, atomic.threadId);
    const created = await until(async () => (await gql(query, { id: atomic.threadId })).thread,
      value => value?.steps?.length === 2 && value.steps.find(s => s.stepName === 'created')?.subSteps?.length, 'scoped steps');
    const child = created.steps.find(s => s.stepName === 'created').subSteps[0];
    assert.equal(child.name, 'checked');
    assert.equal(JSON.parse(child.payload).message, 'Checked');
  });
  await run('step/global notification subscriptions, ACK and unsubscribe', async () => {
    const ack = message => rpc(listener, 'ack_notification', { ack_token: message.ackToken,
      notification_id: message.notification.notificationId, thread_id: message.notification.threadId, processed: true });
    await rpc(listener, 'subscribe', { stepName: 'notified', eventTypes: ['step.success'] });
    const { result: first } = await thread.step('notified', ctx => { ctx.idempotencyKey(randomUUID()); return ctx; });
    const message = await notifications.next(value => value.notification?.stepId === first.stepId, 'step notification');
    assert.equal(message.notification.notificationType, 'step.success');
    await ack(message);
    await rpc(listener, 'unsubscribe', { stepName: 'notified' });
    const { result: second } = await thread.step('notified', ctx => { ctx.idempotencyKey(randomUUID()); return ctx; });
    await thread.waitFor('notified', { stepId: second.stepId });
    await delay(300);
    assert.ok(!notifications.messages.some(value => value.notification?.stepId === second.stepId));
    await rpc(listener, 'subscribe', { stepName: 'global', eventTypes: ['step.success'] });
    const { result: global } = await thread.step('global_notified', ctx => ctx);
    await ack(await notifications.next(value => value.notification?.stepId === global.stepId, 'global notification'));
    await rpc(listener, 'unsubscribe', { stepName: 'global' });
  });
  await run('legacy start, add refs, link, complete and cancel', async () => {
    const legacy = await writer.start('Legacy parity');
    await legacy.addRefs({ legacy: 'yes' });
    await legacy.linkThread(thread.threadId, 'parent');
    await legacy.complete('done');
    await assert.rejects(legacy.step('too_late', () => {}));
    const cancelled = await writer.thread('cancel:' + suffix);
    await cancelled.cancel('test');
    await assert.rejects(writer.thread('cancel:' + suffix));
  });
  await run('app jobs registration, heartbeat, checkpoints, lease fencing, retry/release/completion/failure', async () => {
    let worker = await connect(key, 'worker_' + suffix);
    let jobs = inbox(worker, { rawJobs: true });
    const jobName = 'parity_job_' + suffix;
    const specs = { concurrency: 1, jobs: [{ name: jobName, version: '1', retryAttempts: 3, retryBackoffMs: 10,
      inputSchema: { type: 'object', properties: { mode: { type: 'string' } }, required: ['mode'] } }] };
    await rpc(worker, 'register_jobs', specs);
    const otherWorker = await connect(key, 'other_' + suffix);
    await rejects(rpc(otherWorker, 'register_jobs', { ...specs, jobs: [{ ...specs.jobs[0], inputSchema: { type: 'string' } }] }), 'job_name_conflict');
    const modes = ['complete', 'fail', 'release', 'retry', 'disconnect'];
    const jobBook = 'job_book_' + suffix;
    await publish(jobBook, modes.map(mode => `buildRule(${JSON.stringify(mode)},{on:${JSON.stringify(mode)},check(ctx){ctx.triggerStep(${JSON.stringify(jobName)},{mode:${JSON.stringify(mode)}})}})`).join(','));
    const jobThread = await writer.thread('jobs:' + suffix, { rulebook: jobBook + ':1' });
    const jobState = async id => (await gql(`query($id:String!){jobRuns(threadId:$id){id kind status output maxAttempts workerService workerVersion attemptCount steps{seq stepName output}}}`, { id: jobThread.threadId })).jobRuns.find(run => run.id === id);
    for (const mode of modes) {
      await jobThread.step(mode, ctx => ctx.waitFor());
      let run = await jobs.next(value => value.input?.mode === mode, 'job run ' + mode);
      const initial = run;
      let lease = { runId: run.runId, leaseToken: run.leaseToken };
      await rejects(rpc(worker, 'job_heartbeat', { ...lease, leaseToken: randomUUID() }), 'lease_lost');
      await rpc(worker, 'job_heartbeat', lease);
      const step = { ...lease, seq: 1, stepName: 'checkpoint' };
      assert.equal((await rpc(worker, 'job_step_load', step)).hit, false);
      const result = { number: 42, bool: false, nil: null, list: [1, 'two'] };
      await rpc(worker, 'job_step_save', { ...step, result, context: { mode }, refs: { run: mode }, privateKeys: [], hasCustomContext: true });
      assert.deepEqual((await rpc(worker, 'job_step_load', step)).result, result);
      if (mode === 'fail') {
        await rpc(worker, 'job_fail', { ...lease, error: 'expected terminal failure', retryable: false });
        await until(() => jobState(run.runId), value => value?.status === 'failed', 'failed job');
        continue;
      }
      if (mode === 'release' || mode === 'retry' || mode === 'disconnect') {
        if (mode === 'release') await rpc(worker, 'job_release', { ...lease, reason: 'test release' });
        if (mode === 'retry') await rpc(worker, 'job_fail', { ...lease, error: 'retry me' });
        if (mode === 'disconnect') {
          await worker.close();
          worker = await connect(key, 'worker_' + suffix);
          jobs = inbox(worker, { rawJobs: true });
          await rpc(worker, 'register_jobs', specs);
        }
        run = await jobs.next(value => value.runId === initial.runId, 'job redelivery ' + mode);
        assert.notEqual(run.leaseToken, initial.leaseToken);
        if (mode === 'retry') assert.ok(run.attempt > initial.attempt);
        await rejects(rpc(worker, 'job_complete', { ...lease, result: {} }), 'lease_lost');
        lease = { runId: run.runId, leaseToken: run.leaseToken };
        assert.deepEqual((await rpc(worker, 'job_step_load', { ...step, ...lease })).result, result);
      }
      await rpc(worker, 'job_complete', { ...lease, result });
      const stored = await until(() => jobState(run.runId), value => value?.status === 'completed', 'completed job');
      assert.deepEqual(stored.output, result);
      assert.equal(stored.kind, 'app');
      assert.equal(stored.maxAttempts, 3);
      assert.equal(stored.workerService, 'worker_' + suffix);
      assert.equal(stored.workerVersion, '1');
      assert.equal(stored.steps[0].stepName, 'checkpoint');
    }
  });
  console.log(JSON.stringify({ transport, checks }));
} finally {
  await Promise.allSettled(connections.map(connection => connection.close()));
}
