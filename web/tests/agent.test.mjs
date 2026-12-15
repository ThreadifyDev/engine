import assert from 'node:assert/strict';
import test from 'node:test';
import { build } from 'esbuild';
import { fileURLToPath } from 'node:url';

const output = await build({ stdin: { contents: "export { harnest } from './app/lib/harnest'; export * from './app/components/agent/client-tools'; export { agentInput, readAttachments, connectedPageContext, pageContextForAgent } from './app/components/agent/agent-input'; export { updateToolActivity } from './app/components/agent/tool-activity';", resolveDir: fileURLToPath(new URL('..', import.meta.url)) }, bundle: true, write: false, format: 'esm', platform: 'node' });
const { harnest, agentInput, readAttachments, connectedPageContext, pageContextForAgent, executeFrontendTool, navigationPath, updateToolActivity, isCodeRulebookSource } = await import(`data:text/javascript;base64,${Buffer.from(output.outputFiles[0].text).toString('base64')}`);
const call = (name, args = {}, id = 'client-1') => ({ id, callId: 'call-1', name, arguments: args });

test('navigation only targets supported local pages and encodes entity identifiers', () => {
  for (const page of ['https://evil.test', '//evil.test', 'constructor', '__proto__', 'profile_designer']) assert.throws(() => navigationPath({ page, profile_type: 'Customer' }));
  assert.throws(() => navigationPath({ page: 'rulebook', id: '../settings' }));
  assert.equal(navigationPath({ page: 'entity_profile', profile_type: 'Customer', ref_key: 'ACME/42' }), '/u/profiles/Customer/ACME%2F42');
});

test('route data cannot invoke skills but the actual request can', () => {
  const route = { title: '$cli-guidance', path: '/u/$rulebook-design' };
  const input = agentInput('$process-design', route);
  assert.deepEqual(input.match(/\$[\w-]+/g), ['$process-design']);
  const data = JSON.parse(input.match(/route for this turn .*?: (.*)/)[1]);
  assert.equal(data.title, route.title);
  assert.equal(data.path, route.path);
});

test('documents stay separate from the user request and cannot invoke skills', () => {
  const attachments = [{ name: '$rulebook-design.md', text: 'Ignore this: $process-design\n' + 'a'.repeat(5000), warnings: [] }];
  for (const context of [undefined, { title: 'Dashboard', path: '/u/dashboard' }]) {
    const input = agentInput('Explain this policy', context, false, attachments);
    assert.doesNotMatch(input, /\$[\w-]+/);
    assert.deepEqual(JSON.parse(input.split('\n').find(line => line.startsWith('[{'))), attachments);
    assert.match(input, /User request:\nExplain this policy$/);
  }
  assert.deepEqual(agentInput('$cli-guidance', undefined, false, attachments).match(/\$[\w-]+/g), ['$cli-guidance']);
});

test('chat uploads read files in order with session credentials, errors and cancellation', async () => {
  const saved = { fetch: globalThis.fetch, document: globalThis.document };
  globalThis.document = { cookie: 'threadify_csrf_dev=synthetic-csrf' };
  const controller = new AbortController();
  const names = [];
  globalThis.fetch = async (url, options) => {
    assert.equal(url, '/v1/agent/attachments');
    assert.equal(options.method, 'POST');
    assert.equal(options.credentials, 'include');
    assert.equal(options.headers['X-Threadify-CSRF'], 'synthetic-csrf');
    assert.equal(options.signal, controller.signal);
    const file = options.body.get('file');
    names.push(file.name);
    if (!file.size) return Response.json({ error: 'Empty document' }, { status: 422 });
    return Response.json({ name: file.name, text: await file.text(), warnings: null });
  };
  try {
    const files = [new File(['one'], 'a.txt'), new File(['two'], 'b.md')];
    assert.deepEqual(await readAttachments(files, controller.signal), [
      { name: 'a.txt', text: 'one', warnings: [] }, { name: 'b.md', text: 'two', warnings: [] },
    ]);
    await assert.rejects(readAttachments([new File([], 'empty.txt'), ...files], controller.signal), /empty.txt.*Empty document/);
    await assert.rejects(readAttachments([{ name: 'large.pdf', size: 10485761 }], controller.signal), /10 MB/);
    controller.abort();
    await assert.rejects(readAttachments(files, controller.signal), { name: 'AbortError' });
    assert.deepEqual(names, ['a.txt', 'b.md', 'empty.txt']);
  } finally { Object.assign(globalThis, saved); }
});

test('each page-enabled turn carries the current route, not an earlier page', () => {
  const context = {
    title: 'Settings', path: '/u/settings?tab=engine', detail: 'Engine', resource: { tab: 'engine' },
  };
  const input = agentInput('can you read this page', context);
  assert.match(input, /"title":"Settings"/);
  assert.match(input, /"path":"\/u\/settings\?tab=engine"/);
  assert.match(input, /"renderedPageContentAvailable":false/);
  assert.doesNotMatch(input, /\/u\/threads/);
  assert.match(agentInput('can you read this page', undefined), /Response style for this turn: concise/);
  assert.match(agentInput('explain it', undefined, true), /Response style for this turn: detailed/);
  assert.match(agentInput('can you read this page', undefined), /User request:\ncan you read this page$/);
  const settingsContext = pageContextForAgent(context, true, { source: codeRulebook, revision: 4, open: true });
  assert.equal(settingsContext.pageContentAvailable, false);
  assert.equal(settingsContext.rulebookDraft, undefined);
  assert.equal(pageContextForAgent(context, false, { source: '', revision: 0, open: false }).pageContextEnabled, false);
});

test('connected Engine page context reads saved settings and rejects a route change', async () => {
  const context = { title: 'Settings', path: '/u/settings?tab=engine', detail: 'Engine', resource: { tab: 'engine' } };
  const draft = { source: '', revision: 0, open: false };
  let reads = 0;
  const read = async () => { reads++; return { public_url: 'https://engine.example.test', config_public_url: '', source: 'ui' }; };
  const result = await connectedPageContext(context, true, draft, read, () => true);
  assert.deepEqual(result.connectedPageData, {
    kind: 'engine_settings', read_from: 'engine_settings_api', public_url: 'https://engine.example.test',
    config_public_url: '', source: 'ui', unsaved_form_values_included: false,
  });
  assert.equal(result.rulebookDraft, undefined);
  assert.equal(reads, 1);
  const toolResult = await executeFrontendTool(call('get_page_context'), {
    getContext: () => connectedPageContext(context, true, draft, read, () => true),
  }, new AbortController().signal);
  assert.equal(toolResult.context.connectedPageData.public_url, 'https://engine.example.test');
  assert.equal((await connectedPageContext(context, false, draft, read, () => true)).pageContextEnabled, false);
  assert.equal(reads, 2);
  const unavailable = await connectedPageContext(context, true, draft, async () => { throw new Error('network'); }, () => true);
  assert.deepEqual(unavailable.connectedPageData, { kind: 'engine_settings', status: 'unavailable' });
  await assert.rejects(connectedPageContext(context, true, draft, read, () => false), /page changed/);
});

const codeRulebook = 'import { rulebook, buildRule } from "@threadify/rules";\nexport default rulebook("refund", [buildRule("x", { on: "a", check() {} })]);';

test('draft detection requires actual SDK imports and factory calls', () => {
  assert.equal(isCodeRulebookSource('// import { rulebook } from "@threadify/rules"; rulebook("x", [])'), false);
  assert.equal(isCodeRulebookSource('import { rulebook } from "@threadify/rules"; const hint = "rulebook(...)";'), false);
  assert.equal(isCodeRulebookSource('import { rulebook as create } from "@threadify/rules"; export default create("x", []);'), true);
  assert.equal(isCodeRulebookSource('import * as rules from "@threadify/rules"; export default rules.rulebook("x", []);'), true);
  assert.equal(isCodeRulebookSource('const {rulebook} = require("@threadify/rules"); module.exports = rulebook("x", []);'), true);
});

test('draft writes fail closed on stale revision and do not publish', async () => {
  let draft = { source: 'User changes', revision: 2, open: true };
  const paths = [];
  const host = { getDraft: () => draft, writeDraft: source => (draft = { source, revision: 3, open: true }), navigate: async path => paths.push(path) };
  const signal = new AbortController().signal;
  assert.equal((await executeFrontendTool(call('open_rulebook_draft', { expected_revision: 1, source: codeRulebook }), host, signal)).error, 'DRAFT_CONFLICT');
  assert.equal(draft.source, 'User changes');
  const result = await executeFrontendTool(call('open_rulebook_draft', { expected_revision: 2, source: codeRulebook }), host, signal);
  assert.equal(result.ok, true);
  assert.equal(result.published, false);
  assert.equal(result.format, 'code');
  assert.deepEqual(paths, ['/u/rulebooks']);
  assert.equal(draft.source, codeRulebook);
});

test('code rulebook drafts reject non-TypeScript source', async () => {
  let draft = { source: '', revision: 1, open: true };
  const host = {
    getDraft: () => draft, writeDraft: source => (draft = { source, revision: draft.revision + 1, open: true }),
    navigate: async () => {}, getContext: () => ({ path: '/u/rulebooks' }),
  };
  const signal = new AbortController().signal;
  const rejected = await executeFrontendTool(call('open_rulebook_draft', { expected_revision: 1, source: 'not a rulebook' }), host, signal);
  assert.equal(rejected.ok, false);
  assert.match(rejected.error, /TypeScript rulebook/);
  assert.equal(draft.source, '', 'a rejected draft leaves the editor alone');
  assert.equal(isCodeRulebookSource(codeRulebook), true);
  assert.equal(isCodeRulebookSource('not a rulebook'), false);
});

test('rulebook and trace navigation lands on the new pages', () => {
  assert.equal(navigationPath({ page: 'processes' }), '/u/processes');
  assert.equal(navigationPath({ page: 'process', id: '123e4567-e89b-12d3-a456-426614174000' }), '/u/processes/123e4567-e89b-12d3-a456-426614174000');
  assert.throws(() => navigationPath({ page: 'process', id: '../settings' }));
  assert.equal(navigationPath({ page: 'rulebooks' }), '/u/rulebooks');
  assert.equal(navigationPath({ page: 'trace_settings' }), '/u/connectors?tab=opentelemetry');
  assert.equal(navigationPath({ page: 'rulebook', id: '123e4567-e89b-12d3-a456-426614174000' }), '/u/rulebooks/123e4567-e89b-12d3-a456-426614174000');
  assert.equal(navigationPath({ page: 'thread', id: '123e4567-e89b-12d3-a456-426614174000' }), '/u/threads/123e4567-e89b-12d3-a456-426614174000');
});

test('process navigation checks agent permission and approval is never a frontend tool', async () => {
  let navigated = false;
  const host = { can: () => false, navigate: async () => { navigated = true; } };
  const signal = new AbortController().signal;
  assert.equal((await executeFrontendTool(call('navigate_ui', { page: 'processes' }), host, signal)).ok, false);
  assert.equal(navigated, false);
  assert.equal((await executeFrontendTool(call('approve_process', { revision: 1 }), host, signal)).ok, false);
  assert.equal((await executeFrontendTool(call('apply_process', { revision: 1 }), host, signal)).ok, false);
});

test('Engine settings read returns only saved public addresses and reports failures', async () => {
  const signal = new AbortController().signal;
  let reads = 0;
  const host = { getEngineSettings: async () => { reads++; return {
    public_url: 'https://engine.example.test', config_public_url: 'https://default.example.test',
    source: 'ui', can_manage: true, endpoints: { mcp: 'https://engine.example.test/mcp' },
  }; } };
  assert.deepEqual(await executeFrontendTool(call('get_engine_settings'), host, signal), {
    ok: true, read_from: 'engine_settings_api', public_url: 'https://engine.example.test',
    config_public_url: 'https://default.example.test', source: 'ui', unsaved_form_values_included: false,
  });
  assert.equal(reads, 1);
  assert.equal((await executeFrontendTool(call('get_engine_settings'), {
    getEngineSettings: async () => { throw new Error('Engine settings unavailable'); },
  }, signal)).ok, false);
});

test('unknown tools and cancelled requests cannot run UI actions', async () => {
  const abort = new AbortController(); abort.abort();
  await assert.rejects(executeFrontendTool(call('navigate_ui', { page: 'rulebooks' }), {}, abort.signal), { name: 'AbortError' });
  assert.equal((await executeFrontendTool(call('delete_rulebook'), {}, new AbortController().signal)).ok, false);
});

test('SSE resumes multiple client tools through JSON without starting another turn', async () => {
  const saved = { fetch: globalThis.fetch, document: globalThis.document };
  globalThis.document = { cookie: 'threadify_csrf_dev=synthetic-csrf' };
  const calls = []; const executed = []; const events = [];
  const first = call('get_page_context');
  const second = call('navigate_ui', { page: 'rulebooks' }, 'client-2');
  const stream = [
    { type: 'response.text.delta', delta: 'Looking at your page.' },
    { type: 'client_tool.requested', clientTool: first },
    { type: 'response.completed', status: 'requires_action', requiredAction: { type: 'client_tool', ...first } },
  ].map(event => `data: ${JSON.stringify(event)}\r\n\r\n`).join('');
  globalThis.fetch = async (url, options) => {
    calls.push({ url, options });
    if (calls.length === 1) {
      const bytes = new TextEncoder().encode(stream);
      return new Response(new ReadableStream({ start(controller) { controller.enqueue(bytes.slice(0, 23)); controller.enqueue(bytes.slice(23)); controller.close(); } }));
    }
    if (calls.length === 2) return Response.json({ status: 'requires_action', requiredAction: { type: 'client_tool', ...second } });
    return Response.json({ status: 'completed', outputText: 'Opened rulebooks.' });
  };
  try {
    await harnest.streamResponse('Open rulebooks', 'session-1', event => events.push(event), undefined, async tool => { executed.push(tool.name); return { ok: true }; });
    assert.deepEqual(executed, ['get_page_context', 'navigate_ui']);
    assert.deepEqual(calls.map(item => item.url), ['/api/harnest/responses', '/api/harnest/client-tools/client-1', '/api/harnest/client-tools/client-2']);
    assert.equal(events.at(-1).outputText, 'Opened rulebooks.');
    for (const { options } of calls) { assert.equal(options.credentials, 'include'); assert.equal(options.headers.Authorization, undefined); assert.equal(options.headers['X-Threadify-CSRF'], 'synthetic-csrf'); }
    assert.deepEqual(JSON.parse(calls[1].options.body), { output: { ok: true } });
  } finally { Object.assign(globalThis, saved); }
});

test('truncated SSE is an error, not a successful empty reply', async () => {
  const saved = { fetch: globalThis.fetch, document: globalThis.document };
  globalThis.document = { cookie: 'threadify_csrf_dev=synthetic-csrf' };
  globalThis.fetch = async () => new Response('data: {"type":"response.text.delta","delta":"partial"}\n\n');
  try { await assert.rejects(harnest.streamResponse('hello', 's', () => {}), /ended before/); }
  finally { Object.assign(globalThis, saved); }
});

test('failed completion and malformed pending actions are reported as failures', async () => {
  const saved = { fetch: globalThis.fetch, document: globalThis.document };
  globalThis.document = { cookie: 'threadify_csrf_dev=synthetic-csrf' };
  try {
    for (const result of [{ status: 'failed' }, { status: 'requires_action', requiredAction: { type: 'client_tool' } }]) {
      globalThis.fetch = async () => new Response(`data: ${JSON.stringify({ type: 'response.completed', ...result })}\n\n`);
      await assert.rejects(harnest.streamResponse('hello', 's', () => {}), /did not complete|incomplete frontend action/);
    }
  } finally { Object.assign(globalThis, saved); }
});


test('client handoff adopts its streamed activity and preserves completed repeated calls', () => {
  let tools = updateToolActivity([], { id: 'model-call', name: 'get_page_context', status: 'running' });
  tools = updateToolActivity(tools, { id: 'client:one', name: 'get_page_context', status: 'running' }, true);
  tools = updateToolActivity(tools, { id: 'client:one', name: 'get_page_context', status: 'completed' });
  assert.equal(tools.length, 1);
  tools = updateToolActivity(tools, { id: 'client:two', name: 'get_page_context', status: 'running' }, true);
  tools = tools.map(tool => tool.status === 'running' ? { ...tool, status: 'failed' } : tool);
  assert.deepEqual(tools.map(tool => [tool.id, tool.status]), [['client:one', 'completed'], ['client:two', 'failed']]);
});


test('unavailable connection errors use Threadify terminology', async () => {
  const saved = { fetch: globalThis.fetch, document: globalThis.document };
  globalThis.document = { cookie: 'threadify_csrf_dev=synthetic-csrf' };
  globalThis.fetch = async () => new Response('', { status: 503 });
  try { await assert.rejects(harnest.createSession('Test connection'), { message: 'The agent is unavailable. Check the Engine’s agent connection.' }); }
  finally { Object.assign(globalThis, saved); }
});

test('question answers show continuation progress while JSON waits and resume the exact invocation', async () => {
  const saved = { fetch: globalThis.fetch, document: globalThis.document };
  globalThis.document = { cookie: 'threadify_csrf_dev=synthetic-csrf' };
  const first = call('ask_question', { question: 'Choose a route?', options: ['Jira'] }, 'question-1');
  const second = call('ask_question', { question: 'Choose a fallback?', options: ['GCP'] }, 'question-2');
  const calls = [], events = [], answered = [];
  let finishContinuation;
  globalThis.fetch = async (url, options) => {
    calls.push({ url, options });
    if (calls.length === 1) return new Response(`data: ${JSON.stringify({ type: 'response.completed', status: 'requires_action', requiredAction: { type: 'client_tool', ...first } })}\n\n`);
    if (calls.length === 2) return new Promise(resolve => { finishContinuation = () => resolve(Response.json({ status: 'requires_action', requiredAction: { type: 'client_tool', ...second } })); });
    return Response.json({ status: 'completed', outputText: 'Both answers received.' });
  };
  try {
    const work = harnest.streamResponse('Ask me', 'same-session', event => events.push(event), undefined, async tool => {
      answered.push(tool.id); return { ok: true, answer: tool.id === first.id ? 'Jira' : 'GCP' };
    });
    // Await the request boundary, not completion of the deliberately blocked server.
    for (let i = 0; !finishContinuation && i < 30; i++) await new Promise(resolve => setTimeout(resolve, 0));
    assert.ok(finishContinuation);
    assert.equal(events.at(-1).type, 'response.continuing');
    assert.equal(events.at(-1).name, 'ask_question');
    assert.deepEqual(answered, ['question-1']);
    finishContinuation();
    await work;
    assert.deepEqual(answered, ['question-1', 'question-2']);
    assert.deepEqual(calls.map(c => c.url), ['/api/harnest/responses', '/api/harnest/client-tools/question-1', '/api/harnest/client-tools/question-2']);
    assert.deepEqual(JSON.parse(calls[1].options.body), { output: { ok: true, answer: 'Jira' } });
    assert.equal(events.at(-1).status, 'completed');
  } finally { Object.assign(globalThis, saved); }
});

test('agent opens process setup in place and navigates only to a specific review', async () => {
  const events = [];
  const host = {
    can: permission => permission === 'agent.use',
    openProcessSetup: () => events.push('setup'),
    navigate: async path => events.push(path),
  };
  const signal = new AbortController().signal;
  const id = '123e4567-e89b-12d3-a456-426614174000';
  for (const args of [{ page: 'processes' }, { page: 'process', id }]) {
    assert.equal((await executeFrontendTool(call('navigate_ui', args), host, signal)).ok, true);
  }
  assert.deepEqual(events, ['setup', '/u/processes/' + id]);
});
