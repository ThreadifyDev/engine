import http from 'node:http';
import { randomUUID } from 'node:crypto';
import { pathToFileURL } from 'node:url';
import { Threadify } from '@threadify/sdk';

function classifySdkError(error) {
  const rpcCode = error.response?.code || error.code;
  const message = String(error.message || '');
  if (rpcCode === 'RESOURCE_EXHAUSTED' || error.code === 'THREADIFY_ALLOWANCE_EXCEEDED') {
    return {
      status: 429,
      code: 'THREADIFY_ALLOWANCE_EXCEEDED',
      ...(rpcCode === 'RESOURCE_EXHAUSTED' ? { grpcCode: rpcCode, outcome: 'not_acknowledged' } : {}),
    };
  }
  if (error.code === 'THREADIFY_LICENSE_UNAVAILABLE' || (rpcCode === 'PERMISSION_DENIED' && /license unavailable/i.test(message))) {
    return {
      status: 503,
      code: 'THREADIFY_LICENSE_UNAVAILABLE',
      ...(rpcCode === 'PERMISSION_DENIED' ? { grpcCode: rpcCode } : {}),
      outcome: 'not_acknowledged',
    };
  }
  if (error.code === 'THREADIFY_ACCOUNTING_UNAVAILABLE' || (rpcCode === 'UNAVAILABLE' && /accounting unavailable/i.test(message))) {
    return {
      status: 503,
      code: 'THREADIFY_ACCOUNTING_UNAVAILABLE',
      ...(rpcCode === 'UNAVAILABLE' ? { grpcCode: rpcCode } : {}),
      outcome: 'not_acknowledged',
    };
  }
  const status = Number.isInteger(error.status) && error.status >= 400 && error.status <= 599 ? error.status : 502;
  const unacked = error.code === 'THREADIFY_CONNECTION_CLOSED' || ['UNAVAILABLE', 'THREADIFY_RPC_ERROR'].includes(rpcCode);
  return {
    status,
    code: error.code || 'SDK_OPERATION_FAILED',
    ...(error.response?.code ? { grpcCode: error.response.code } : {}),
    ...(unacked ? { outcome: 'not_acknowledged' } : {}),
  };
}

/** A loopback demonstration server using only public SDK operations for Engine data. */
export function createDemoServer(config) {
  const threads = new Map();
  let connection;
  let connecting;
  // Recovery creates a connection for the next explicit operation; mutations are never replayed.
  async function connected() {
    if (connection?.isConnected) return connection;
    if (!connecting) connecting = Threadify.connect(config.engineUrl, config.apiKey, config.serviceName || 'license-sdk-demo')
      .then(value => (connection = value)).finally(() => { connecting = undefined; });
    return connecting;
  }
  async function body(req) {
    let raw = '';
    for await (const chunk of req) {
      raw += chunk;
      if (Buffer.byteLength(raw) > 2 * 1024 * 1024) throw Object.assign(new Error('Demo request exceeds 2 MiB transport limit'), {status: 413});
    }
    try { return raw ? JSON.parse(raw) : {}; }
    catch { throw Object.assign(new Error('Invalid JSON body'), {status: 400}); }
  }
  const server = http.createServer(async (req, res) => {
    res.setHeader('Content-Type', 'application/json');
    try {
      const path = new URL(req.url, 'http://localhost').pathname;
      if (req.method === 'GET' && path === '/health') {
        res.end(JSON.stringify({status: 'ok', sdkConnected: !!connection?.isConnected}));
        return;
      }
      let result;
      if (req.method === 'POST' && path === '/threads') {
        const input = await body(req);
        const thread = await (await connected()).thread(input.threadKey ?? randomUUID(), {label: input.label || 'Node SDK demonstration', refs: input.refs || {}, ...(input.rulebook ? {rulebook: input.rulebook} : {})});
        threads.set(thread.id, thread);
        res.statusCode = 201;
        result = {threadId: thread.id, threadKey: thread.threadKey};
      } else {
        const match = path.match(/^\/threads\/([^/]+)(?:\/(steps|complete|refs))?$/);
        if (!match) throw Object.assign(new Error('Route not found'), {status: 404});
        const [, id, action] = match;
        if (req.method === 'GET' && !action) {
          // GraphQL reads remain available through the SDK even after its gRPC transport closed.
          const archived = await (connection || await connected()).getThread(id);
          if (!archived) throw Object.assign(new Error('Thread not yet archived'), {status: 404});
          const steps = await archived.steps();
          result = {threadId: archived.id, status: archived.status, refs: archived.refs, steps: steps.map(s => ({stepName: s.stepName, status: s.status, idempotencyKey: s.idempotencyKey}))};
        } else if (req.method === 'POST' && action) {
          const previous = threads.get(id);
          if (!previous) throw Object.assign(new Error('Thread was not created by this demo process'), {status: 404});
          const input = await body(req);
          const client = await connected();
          if (action === 'steps') {
            const scope = await client.step({ threadId: id }, input.name || 'processed', ctx => {
              ctx.addContext(input.context || {});
              if (input.idempotencyKey) ctx.idempotencyKey(input.idempotencyKey);
              ctx.success(input.message || 'Processed by the Node SDK server');
              return ctx;
            });
            result = scope.result;
          } else {
            const thread = await client.thread(previous.threadKey);
            threads.set(id, thread);
            result = action === 'refs'
              ? await thread.addRefs(input.refs || {})
              : await thread.complete(input.reason || 'Completed by the Node SDK server');
          }
        } else throw Object.assign(new Error('Method not allowed'), {status: 405});
      }
      res.end(JSON.stringify(result));
    } catch (error) {
      const { status, code, grpcCode, outcome } = classifySdkError(error);
      res.statusCode = status;
      res.end(JSON.stringify({
        error: error.message,
        code,
        ...(grpcCode ? { grpcCode } : {}),
        ...(outcome ? { outcome } : {}),
      }));
    }
  });
  return {server, async close() { if (connection) await connection.close(); await new Promise(resolve => server.close(resolve)); }};
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  for (const name of ['THREADIFY_ENGINE_URL', 'THREADIFY_API_KEY']) {
    if (!process.env[name]) throw new Error(`${name} is required`);
  }
  const demo = createDemoServer({engineUrl: process.env.THREADIFY_ENGINE_URL, apiKey: process.env.THREADIFY_API_KEY});
  demo.server.listen(Number(process.env.PORT || 3107), '127.0.0.1', () => console.log(`Node SDK server listening at http://127.0.0.1:${demo.server.address().port}`));
  process.once('SIGTERM', () => demo.close().then(() => process.exit(0)));
  process.once('SIGINT', () => demo.close().then(() => process.exit(0)));
}
