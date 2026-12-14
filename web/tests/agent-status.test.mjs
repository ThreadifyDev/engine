import assert from 'node:assert/strict';
import test from 'node:test';
import { build } from 'esbuild';
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';
import ReactMarkdown from 'react-markdown';

const output = await build({
  stdin: {
    contents: `import React from 'react';
      import { renderToStaticMarkup } from 'react-dom/server';
      import { MemoryRouter } from 'react-router';
      import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
      import { SessionProvider } from './app/components/SessionProvider';
      import { AgentStateContext } from './app/components/agent/agent-context';
      import AgentToggleButton from './app/components/agent/AgentToggleButton';
      import AgentSidebar from './app/components/agent/AgentSidebar';
      export * from './app/components/agent/agent-status';
      export * from './app/components/agent/agent-error';
      export const render = (state, sidebar = false, permissions = []) => {
        const client = new QueryClient();
        client.setQueryData(['auth-session'], { authenticated: true, user: { permissions } });
        return renderToStaticMarkup(React.createElement(MemoryRouter, { initialEntries: ['/u/rulebooks'] },
          React.createElement(QueryClientProvider, { client }, React.createElement(SessionProvider, null,
            React.createElement(AgentStateContext.Provider, { value: state }, React.createElement(sidebar ? AgentSidebar : AgentToggleButton, { isCompact: false }))))));
      };`,
    resolveDir: fileURLToPath(new URL('..', import.meta.url)),
  },
  bundle: true, write: false, format: 'cjs', packages: 'external', platform: 'node', jsx: 'automatic',
});
const compiled = { exports: {} };
const require = createRequire(import.meta.url);
new Function('require', 'module', 'exports', output.outputFiles[0].text)(name => name === 'react-markdown' ? { __esModule: true, default: ReactMarkdown } : require(name), compiled, compiled.exports);
const { render, disabledAgent, parseAgentStatus, fetchAgentStatus, unavailableAgent, agentPollInterval, agentError } = compiled.exports;
const state = status => ({
  isEnabled: status.enabled, agentStatus: status, isSupported: true, isOpen: false,
  context: { title: 'Rulebooks' }, messages: [], composer: 'Help me write a rulebook', attachments: [], includeContext: true,
});
const configured = status => ({ enabled: true, status, mode: 'local' });

test('ordinary agent chat accepts documents without choosing a skill or starting a process', () => {
  const chat = { ...state(configured('ready')), composer: '' };
  const first = render(chat, true, ['agent.use', 'rulebook.create']);
  assert.doesNotMatch(first, /Set up a process|Process design/i);
  assert.match(first, /Attach documents/);
  assert.match(first, /type="file"[^>]*multiple=""[^>]*accept="\.pdf,\.docx,\.md,\.markdown,\.txt"/);
  assert.match(first, /<button[^>]*disabled=""[^>]*aria-label="Send message"/);
  const selected = render({ ...chat, attachments: [{ name: 'workflow.md' }, { name: 'terms.pdf' }] }, true);
  assert.match(selected, /2 files/);
  assert.match(selected, /aria-label="Remove workflow.md"/);
  assert.match(selected, /aria-label="Remove terms.pdf"/);
  assert.doesNotMatch(selected, /<button[^>]*disabled=""[^>]*aria-label="Send message"/);
  const followUp = render({ ...chat, messages: [{ id: '1', role: 'user', text: '', attachments: [
    { name: 'workflow.md', warnings: ['Missing a page'], text: 'Do not echo source material' },
  ] }] }, true);
  assert.match(followUp, /workflow.md/);
  assert.match(followUp, /Missing a page/);
  assert.match(followUp, /Attach documents/);
  assert.doesNotMatch(followUp, /Do not echo source material|Process design/);
});

const creditFailure = 'litellm.APIError: APIError: OpenAIException - Insufficient Fused AI credits. Top up your credit balance to continue.';

test('credit failures explain the required recovery without recommending an immediate retry', () => {
  const failure = agentError(new Error(creditFailure));
  assert.match(failure.message, /Check your balance or monthly limit/);
  assert.doesNotMatch(failure.message, /litellm|APIError|OpenAIException/);
  assert.match(failure.reply, /conversation and draft are still here/);
  assert.doesNotMatch(failure.reply, /try again/i);
  assert.equal(agentError(new Error('Network unavailable')).message, 'Network unavailable');
});

test('the credit alert offers top-up to billing managers and balance viewing to readers', () => {
  for (const error of [creditFailure, agentError(new Error(creditFailure)).message]) {
    const current = { ...state(configured('ready')), error, messages: [{ id: 'one', role: 'user', text: 'Keep this request' }] };
    const reader = render(current, true);
    assert.match(reader, /Ask a workspace administrator to review AI credits/);
    assert.doesNotMatch(reader, /Top up AI credits|View AI credits|litellm|OpenAIException/);
    for (const permission of ['engine_settings.read', 'company.update']) {
      const admin = render(current, true, [permission]);
      assert.match(admin, permission === 'company.update' ? /Top up AI credits/ : /View AI credits/);
      if (permission === 'engine_settings.read') assert.doesNotMatch(admin, /Top up AI credits/);
      assert.match(admin, /Keep this request/);
      assert.match(admin, /role="alert"/);
      assert.doesNotMatch(admin, /litellm|OpenAIException/);
    }
  }
});

test('custom provider quota errors do not direct users to buy Threadify AI credits', () => {
  const error = 'OpenAI API error: insufficient_quota';
  const html = render({ ...state(configured('ready')), error }, true, ['company.update']);
  assert.match(html, /insufficient_quota/);
  assert.doesNotMatch(html, /Top up AI credits|View AI credits/);
});

test('agent launcher stays hidden until explicitly enabled, including supported pages', () => {
  assert.equal(render(state(disabledAgent)), '');
  for (const status of ['ready', 'starting', 'unavailable']) {
    const enabled = state(configured(status));
    assert.match(render(enabled), /aria-label="Ask agent"/);
    assert.equal(render({ ...enabled, isSupported: false }), '');
    assert.equal(render({ ...enabled, isOpen: true }), '');
  }
});

test('configured unavailable and starting agents keep conversation and offer a connection check without sending', () => {
  for (const status of ['starting', 'unavailable']) {
    const html = render({ ...state(configured(status)), messages: [{ id: 'one', role: 'user', text: 'Keep this draft' }] }, true);
    assert.match(html, /Keep this draft/);
    assert.match(html, /Check connection/);
    assert.match(html, /disabled="" aria-label="Send message"/);
    assert.doesNotMatch(html, /Harnest/);
  }
  const ready = render(state(configured('ready')), true);
  assert.doesNotMatch(ready, /Check connection/);
  assert.doesNotMatch(ready, /disabled="" aria-label="Send message"/);
});

test('invalid status cannot enable AI, and connection loss preserves only an explicitly configured agent', () => {
  assert.deepEqual(parseAgentStatus(disabledAgent), disabledAgent);
  for (const value of [{ enabled: true }, { enabled: false, status: 'ready', mode: 'external' }, { enabled: true, status: 'ready', mode: 'none' }, '<html>']) {
    assert.throws(() => parseAgentStatus(value));
  }
  assert.deepEqual(unavailableAgent(disabledAgent), disabledAgent);
  assert.deepEqual(unavailableAgent(configured('ready')), configured('unavailable'));
  assert.ok(agentPollInterval(configured('starting')) < agentPollInterval(configured('ready')));
});

test('status uses Engine origin and cookie authentication; expired sessions hide AI', async () => {
  const saved = { fetch: globalThis.fetch, window: globalThis.window, document: globalThis.document };
  globalThis.window = { location: { origin: 'https://engine.example' } };
  globalThis.document = { cookie: 'threadify_csrf_dev=csrf' };
  const signal = new AbortController().signal;
  try {
    globalThis.fetch = async (url, options) => {
      // Reads are GraphQL, like every other dashboard and CLI read.
      assert.equal(url, 'https://engine.example/graphql');
      assert.equal(options.method, 'POST');
      assert.match(JSON.parse(options.body).query, /\{ agentStatus \}/);
      assert.equal(options.credentials, 'include');
      assert.equal(options.headers.Authorization, undefined);
      assert.equal(options.cache, 'no-store');
      assert.equal(options.signal, signal);
      return Response.json({ data: { agentStatus: configured('ready') } });
    };
    assert.deepEqual(await fetchAgentStatus(signal), configured('ready'));
    globalThis.fetch = async () => new Response('', { status: 401 });
    assert.deepEqual(await fetchAgentStatus(signal), disabledAgent);
    // The Engine refuses the status read itself for a session that lost access.
    for (const status of [401, 403]) {
      globalThis.fetch = async () => Response.json({ errors: [{ message: 'Unauthorized', extensions: { status } }], data: null });
      assert.deepEqual(await fetchAgentStatus(signal), disabledAgent);
    }
    globalThis.fetch = async () => Response.json({ errors: [{ message: 'boom', extensions: { status: 500 } }], data: null });
    await assert.rejects(fetchAgentStatus(signal), /Unable to check/);
    globalThis.fetch = async () => new Response('', { status: 503 });
    await assert.rejects(fetchAgentStatus(signal), /Unable to check/);
  } finally { Object.assign(globalThis, saved); }
});
