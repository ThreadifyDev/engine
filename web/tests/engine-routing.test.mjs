import assert from 'node:assert/strict';
import test from 'node:test';
import { build } from 'esbuild';
import { fileURLToPath } from 'node:url';

// Bundle the real browser clients; importing them must also be safe during SSR.
const output = await build({
  stdin: {
    contents: "export { api } from './app/lib/api'; export { graphqlClient as graphql } from './app/lib/graphql';",
    resolveDir: fileURLToPath(new URL('..', import.meta.url)),
  },
  bundle: true, write: false, format: 'esm', platform: 'node',
});
const { api, graphql } = await import(`data:text/javascript;base64,${Buffer.from(output.outputFiles[0].text).toString('base64')}`);

// Exercise the outgoing requests, including YAML and cookie-session transport.
test('all dashboard clients use Engine management routes even with an old Web API override', async () => {
  const originalFetch = globalThis.fetch;
  const originalWindow = globalThis.window;
  const originalStorage = globalThis.localStorage;
  const originalDocument = globalThis.document;
  const calls = [];
  globalThis.window = { __ENV__: { API_URL: 'http://localhost:3001/', ENGINE_URL: 'http://127.0.0.1:8083/' } };
  globalThis.localStorage = { getItem: () => 'legacy-token', removeItem() {} };
  globalThis.document = { cookie: 'threadify_csrf_dev=csrf-proof' };
  globalThis.fetch = async (url, options) => {
    calls.push({ url, ...options });
    if (!url.endsWith('/graphql')) return Response.json({ ok: true });
    const { query } = JSON.parse(options.body);
    if (query.includes('rulebooks(')) return Response.json({ data: { rulebooks: { items: [], totalCount: 0 } } });
    if (query.includes('rulebookVersions(')) {
      return Response.json({ data: { rulebookVersions: { rulebook: { id: 'c1', name: 'support', latestVersion: 1 }, versions: [], reach: { followingLatest: [], pinned: [] } } } });
    }
    return Response.json({ data: { thread: { id: 'thread-1' } } });
  };
  try {
    await graphql.getThread('thread-1');
    // Rulebook reads are GraphQL, the same queries the CLI uses.
    await graphql.getRulebooks({ search: 'support' });
    await graphql.getRulebookVersions({ name: 'support' });
    await api.getUserProfile();
    await api.listServiceAccounts();
    await api.listEngineUsers();
    await api.inviteEngineUser({ email: 'member@example.test', full_name: 'Member', role: 'member' });
    await api.updateEngineUser('user-1', { status: 'suspended' });
    await api.getEngineSettings();
    await api.saveEnginePublicURL('https://threadify.example.test');
    await api.resetEnginePublicURL();
    await api.saveEngineThreadRetention(30);
    assert.deepEqual(calls.map(call => call.url), [
      'http://127.0.0.1:8083/graphql',
      'http://127.0.0.1:8083/graphql',
      'http://127.0.0.1:8083/graphql',
      'http://127.0.0.1:8083/v1/user/profile',
      'http://127.0.0.1:8083/v1/service-accounts',
      'http://127.0.0.1:8083/v1/users',
      'http://127.0.0.1:8083/v1/users',
      'http://127.0.0.1:8083/v1/users/user-1',
      'http://127.0.0.1:8083/v1/engine/settings',
      'http://127.0.0.1:8083/v1/engine/settings',
      'http://127.0.0.1:8083/v1/engine/settings',
      'http://127.0.0.1:8083/v1/engine/settings/retention',
    ]);
    for (const call of calls) {
      assert.equal(call.headers.Authorization, undefined);
      assert.equal(call.headers['X-Threadify-CSRF'], 'csrf-proof');
      assert.equal(call.credentials, 'include');
    }
    assert.equal(calls[6].method, 'POST');
    assert.deepEqual(JSON.parse(calls[6].body), { email: 'member@example.test', full_name: 'Member', role: 'member' });
    assert.equal(calls[7].method, 'PATCH');
    assert.deepEqual(JSON.parse(calls[7].body), { status: 'suspended' });
    assert.equal(calls[9].method, 'PUT');
    assert.deepEqual(JSON.parse(calls[9].body), { public_url: 'https://threadify.example.test' });
    assert.equal(calls[10].method, 'DELETE');
    assert.equal(calls[11].method, 'PUT');
    assert.deepEqual(JSON.parse(calls[11].body), { thread_retention_days: 30 });
    // Changing runtime configuration must affect existing client instances.
    window.__ENV__.ENGINE_URL = 'https://engine.example.test';
    await api.getUserProfile();
    assert.equal(calls.at(-1).url, 'https://engine.example.test/v1/user/profile');
    await graphql.getRulebooks();
    assert.equal(calls.at(-1).url, 'https://engine.example.test/graphql');
  } finally {
    globalThis.fetch = originalFetch;
    globalThis.window = originalWindow;
    globalThis.localStorage = originalStorage;
    globalThis.document = originalDocument;
  }
});


test('embedded dashboard uses its serving origin for GraphQL, REST and cookie authentication', async () => {
  const saved = {fetch: globalThis.fetch, window: globalThis.window, document: globalThis.document, localStorage: globalThis.localStorage};
  const calls = [];
  globalThis.window = {location: {origin: 'https://threadify.example.test'}};
  globalThis.document = {cookie: 'threadify_csrf=proof'};
  globalThis.localStorage = {getItem() {return null;}, setItem() {}, removeItem() {}};
  globalThis.fetch = async (url, options) => {
    calls.push({url, ...options});
    return Response.json(url.endsWith('/graphql') ? {data: {thread: {id: 'thread-1'}}} : {authenticated: true, user: {id: 'owner'}});
  };
  try {
    await graphql.getThread('thread-1');
    await api.getEngineSettings();
    await api.getUserProfile();
    await api.exchangeAPIKey('test-key');
    assert.deepEqual(calls.map(c => c.url), [
      'https://threadify.example.test/graphql',
      'https://threadify.example.test/v1/engine/settings',
      'https://threadify.example.test/v1/user/profile',
      'https://threadify.example.test/auth/api-key/exchange',
      'https://threadify.example.test/auth/session',
    ]);
    for (const call of calls) {
      assert.equal(call.credentials, 'include');
      assert.equal(call.headers.Authorization, undefined);
    }
  } finally {Object.assign(globalThis, saved);}
});
