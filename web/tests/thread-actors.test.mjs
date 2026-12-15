import assert from 'node:assert/strict';
import test from 'node:test';
import { build } from 'esbuild';
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';

const output = await build({
  stdin: {
    contents: `
      import React from 'react';
      import { renderToStaticMarkup } from 'react-dom/server';
      import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
      import { StepDetailContent } from './app/components/thread/StepDetailContent';
      import { StepHistoryContent } from './app/components/thread/StepHistoryContent';
      import { ParticipantsView } from './app/components/thread/ParticipantsView';
      export function render(view, steps, actors, failed = false) {
        const client = new QueryClient({ defaultOptions: { queries: { retry: false, retryOnMount: false, staleTime: Infinity } } });
        const ids = [...new Set(steps.map(step => step.actor))];
        client.setQueryData(['stepHistory', 'thread', steps[0].stepName, steps[0].idempotencyKey], steps);
        const keys = [['resolveActors', ids], ['resolveActorsHistory', ids],
          ...steps.map(step => ['resolveActor', step.actor])];
        for (const queryKey of keys) {
          if (failed) {
            client.getQueryCache().build(client, { queryKey }).setState({ status: 'error', error: new Error('offline') });
          } else {
            client.setQueryData(queryKey, actors);
          }
        }
        const content = view === 'step'
          ? React.createElement(StepDetailContent, { step: steps[0], validations: [], showContext: false })
          : view === 'history'
            ? React.createElement(StepHistoryContent, { threadId: 'thread', step: steps[0] })
            : React.createElement(ParticipantsView, { steps });
        return renderToStaticMarkup(React.createElement(QueryClientProvider, { client }, content));
      }
    `,
    resolveDir: fileURLToPath(new URL('..', import.meta.url)),
  },
  bundle: true, write: false, format: 'cjs', packages: 'external', platform: 'node', jsx: 'automatic',
});
const compiled = { exports: {} };
new Function('require', 'module', 'exports', output.outputFiles[0].text)(
  createRequire(import.meta.url), compiled, compiled.exports,
);
const { render } = compiled.exports;
const step = {
  stepName: 'connected', actor: 'nango:nango', actorService: 'nango/nango', status: 'success',
  firstSeenAt: '2026-12-11T17:00:00Z', lastUpdatedAt: '2026-12-11T17:00:00Z', retryCount: 0,
};
const actor = { id: 'nango:nango', name: 'Nango webhook', type: 'connector' };

test('connector attribution appears in step details and participants', () => {
  assert.match(render('step', [step], [actor]), /Nango webhook/);
  const participants = render('participants', [step], [actor]);
  assert.match(participants, /Nango webhook/);
  assert.match(participants, />Connector</);
  assert.doesNotMatch(participants, /Service Account/);
});

test('unresolved actors remain visible alongside resolved participants', () => {
  const unknown = { ...step, actor: 'deleted-account' };
  const detail = render('step', [unknown], []);
  assert.match(detail, /deleted-account/);
  assert.match(detail, /nango\/nango/);
  assert.match(detail, /Recorded actor ID/);
  assert.doesNotMatch(detail, /Actor not found/);
  const participants = render('participants', [step, unknown], [actor]);
  assert.match(participants, /Nango webhook/);
  assert.match(participants, /deleted-account/);
});

test('lookup failures retain attribution without claiming the actor is missing', () => {
  for (const view of ['step', 'participants', 'history']) {
    const html = render(view, [step], [], true);
    assert.match(html, /nango:nango/);
    assert.match(html, /Actor details could not be loaded/);
    assert.doesNotMatch(html, /Actor not found|Recorded actor ID/);
  }
});

test('missing account shows the recorded service for each attempt and keeps the ID collapsed', () => {
  const id = '383ec0e8-e7af-4e16-97b8-83ea8490df2b';
  const inventory = { ...step, actor: id, actorService: 'Inventory', attempt: 1, timestamp: step.firstSeenAt };
  const checkout = { ...inventory, actorService: 'Checkout', attempt: 2 };
  for (const view of ['step', 'history']) {
    const html = render(view, [inventory, checkout], []);
    assert.match(html, />Inventory</);
    assert.doesNotMatch(html, /Checkout/);
    assert.match(html, /<details[^>]*><summary[^>]*>Recorded actor ID<\/summary>/);
    assert.ok(html.includes(id));
    assert.ok(!html.replace(/<details[^>]*>.*?<\/details>/gs, '').includes(id));
  }
  const participants = render('participants', [inventory, checkout, inventory], []);
  assert.match(participants, />Inventory, Checkout</);
  assert.match(participants, /Actors \(1\)/);
});

test('resolved names take precedence and a missing service never promotes the ID', () => {
  const account = { id: 'sa-1', name: 'Order worker', type: 'service_account' };
  const recorded = { ...step, actor: account.id, actorService: 'Inventory' };
  for (const view of ['step', 'history', 'participants']) {
    const html = render(view, [recorded], [account]);
    assert.match(html, /Order worker/);
    assert.match(html, /Inventory/);
    assert.doesNotMatch(html, /Recorded actor ID/);
    const missing = render(view, [{ ...recorded, actorService: '  ' }], []);
    assert.match(missing, /Name unavailable/);
    assert.match(missing, /<details[^>]*>.*sa-1.*<\/details>/);
  }
});
