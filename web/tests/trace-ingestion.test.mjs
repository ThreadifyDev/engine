import assert from 'node:assert/strict';
import test from 'node:test';
import { build } from 'esbuild';
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';

globalThis.window = { location: { origin: 'https://engine.example', protocol: 'https:', host: 'engine.example' } };
globalThis.localStorage = { getItem: () => null, setItem() { }, removeItem() { } };

const resolveDir = fileURLToPath(new URL('..', import.meta.url));
const output = await build({
  stdin: {
    contents: `
      import React from 'react';
      import { MemoryRouter } from 'react-router';
      import { renderToStaticMarkup } from 'react-dom/server';
      export {
        parseTraceFilters,
        formatTraceFilters,
        formatThreadKeyExample,
        buildDraftMap,
        buildSaveRows,
        isDraftDirty,
        estimateDraftDailyVolume,
        computeLiveRulebookLinks,
        operationRowKey,
      } from './app/lib/trace-ingestion';
      export { api } from './app/lib/api';
      import { TraceIngestionView } from './app/components/settings/TraceIngestionTab';
      export const renderView = props =>
        renderToStaticMarkup(React.createElement(MemoryRouter, null, React.createElement(TraceIngestionView, props)));
    `,
    resolveDir,
  },
  bundle: true,
  write: false,
  format: 'cjs',
  packages: 'external',
  platform: 'node',
  jsx: 'automatic',
});
const compiled = { exports: {} };
new Function('require', 'module', 'exports', output.outputFiles[0].text)(
  createRequire(import.meta.url),
  compiled,
  compiled.exports,
);
const {
  parseTraceFilters,
  formatTraceFilters,
  formatThreadKeyExample,
  buildDraftMap,
  buildSaveRows,
  isDraftDirty,
  estimateDraftDailyVolume,
  computeLiveRulebookLinks,
  operationRowKey,
  api,
  renderView,
} = compiled.exports;

test('advanced pattern parser handles keep/drop sections and regex validation', () => {
  const rules = { filters: ['*'], exclude: ['POST /graphql*', 'internal.*'] };
  assert.deepEqual(parseTraceFilters('[keep spans]\n*\n\n[drop spans]\nPOST /graphql*\ninternal.*'), rules);
  assert.deepEqual(parseTraceFilters(formatTraceFilters({ include: rules.filters, exclude: rules.exclude })), rules);
  assert.deepEqual(parseTraceFilters('request*'), { filters: ['request*'], exclude: [] });
  assert.deepEqual(parseTraceFilters('# help text\n[keep spans]\n  # indented note\nrequest*'), { filters: ['request*'], exclude: [] });
  assert.deepEqual(parseTraceFilters('[keep spans]\n\n[drop spans]'), { filters: [], exclude: [] });

  for (const text of ['[keep urls]\n/health', '[keep spans', '[drop spans]\na*b', '[drop spans]\nregex:']) {
    assert.throws(() => parseTraceFilters(text), /Line/);
  }
});

test('formatThreadKeyExample derives thread key prefix from attribute name', () => {
  assert.equal(formatThreadKeyExample('order.id'), 'order:<value>');
  assert.equal(formatThreadKeyExample('order_id'), 'order:<value>');
  assert.equal(formatThreadKeyExample('correlation_key'), 'correlation_key:<value>');
  assert.equal(formatThreadKeyExample(''), '');
});

test('draft persistence, live daily preview, and live rulebook warnings', () => {
  const now = Date.parse('2026-12-07T12:00:00Z');
  const firstSeen = '2026-12-06T12:00:00Z';
  const saved = {
    team_id: 'team-a',
    team_name: 'Checkout',
    team_slug: 'checkout',
    revision: 'rev-1',
    can_manage: true,
    window_hours: 24,
    advanced: { include: [], exclude: [] },
    estimated_threads_per_day: 200,
    estimated_spans_per_day: 200,
    operations: [
      {
        service: 'checkout',
        operation: 'POST /orders',
        ticked: false,
        explicit: false,
        marked: false,
        default_step_name: 'POST /orders',
        span_count: 1000,
        trace_count: 1000,
        first_seen_at: firstSeen,
        last_seen_at: '2026-12-07T11:55:00Z',
        attributes: [{ name: 'order.id', count: 980, percent: 98 }],
        used_by_rulebooks: [],
      },
      {
        service: 'payments',
        operation: 'charge_card',
        ticked: true,
        explicit: false,
        marked: true,
        default_step_name: 'charge_card',
        span_count: 200,
        trace_count: 200,
        first_seen_at: firstSeen,
        last_seen_at: '2026-12-07T11:58:00Z',
        attributes: [{ name: 'order.id', count: 200, percent: 100 }],
        used_by_rulebooks: [{ id: 'rb-1', name: 'refunds' }],
      },
    ],
    unproduced_rulebook_steps: [
      { step_name: 'order_created', rulebooks: [{ id: 'rb-1', name: 'refunds' }] },
    ],
  };

  const drafts = buildDraftMap(saved.operations);
  assert.equal(isDraftDirty(saved, drafts, formatTraceFilters(saved.advanced)), false);
  assert.equal(estimateDraftDailyVolume(saved, drafts, now).threadsPerDay, 200);

  // Tick POST /orders, rename to order_created, and untick the marked span!
  drafts[operationRowKey('checkout', 'POST /orders')].ticked = true;
  drafts[operationRowKey('checkout', 'POST /orders')].step_name = 'order_created';
  drafts[operationRowKey('checkout', 'POST /orders')].thread_key_attribute = 'order.id';
  drafts[operationRowKey('payments', 'charge_card')].ticked = false;

  assert.equal(isDraftDirty(saved, drafts, formatTraceFilters(saved.advanced)), true);
  assert.equal(estimateDraftDailyVolume(saved, drafts, now).threadsPerDay, 1000);

  // Saving emits BOTH the newly ticked row AND the explicitly unticked marked span.
  const rowsToSave = buildSaveRows(saved.operations, drafts);
  assert.deepEqual(rowsToSave, [
    {
      service: 'checkout',
      operation: 'POST /orders',
      ticked: true,
      step_name: 'order_created',
      thread_key_attribute: 'order.id',
    },
    {
      service: 'payments',
      operation: 'charge_card',
      ticked: false,
    },
  ]);

  // Live rulebook warning swaps: order_created is now produced, charge_card is now unproduced!
  const { unproducedSteps } = computeLiveRulebookLinks(saved, drafts);
  assert.deepEqual(unproducedSteps.map(u => u.step_name), ['charge_card']);
});

test('per-team OTel operations GraphQL read and REST save/preview include team and CSRF', async () => {
  const original = {
    fetch: globalThis.fetch,
    window: globalThis.window,
    document: globalThis.document,
    localStorage: globalThis.localStorage,
  };
  const calls = [];
  globalThis.window = { location: { origin: 'https://engine.example' } };
  globalThis.document = { cookie: 'threadify_csrf_dev=csrf-tok' };
  globalThis.localStorage = { removeItem() { } };
  globalThis.fetch = async (url, options) => {
    calls.push({ url, options });
    if (String(url).endsWith('/graphql')) {
      return Response.json({ data: { otelOperations: { team_id: 'team-a', operations: [] } } });
    }
    return Response.json({ estimated_threads_per_day: 1200 });
  };
  try {
    await api.getOTelOperations('checkout');
    await api.saveOTelOperations({
      team: 'checkout',
      revision: 'rev-1',
      rows: [{ service: 'checkout', operation: 'POST /orders', ticked: true, step_name: 'order_placed', thread_key_attribute: 'order.id' }],
      advanced: { include: [], exclude: [] },
    });
    await api.previewOTelOperations({
      team: 'checkout',
      rows: [{ service: 'checkout', operation: 'POST /orders', ticked: true }],
      advanced: { include: ['POST *'], exclude: [] },
      sample_spans: ['POST /orders'],
    });

    assert.equal(calls.length, 3);
    assert.match(String(calls[0].url), /\/graphql$/);
    assert.deepEqual(JSON.parse(calls[0].options.body).variables, { team: 'checkout' });

    assert.match(String(calls[1].url), /\/v1\/engine\/otel-operations$/);
    assert.equal(calls[1].options.method, 'PUT');
    assert.equal(calls[1].options.headers['X-Threadify-CSRF'], 'csrf-tok');
    assert.equal(calls[1].options.credentials, 'include');

    assert.match(String(calls[2].url), /\/v1\/engine\/otel-operations\/preview$/);
    assert.equal(calls[2].options.method, 'POST');
  } finally {
    Object.assign(globalThis, original);
  }
});

test('TraceIngestionView renders empty state, key dropdown suggestions, preview, rulebook links, and warnings', () => {
  const savedEmpty = {
    team_id: 'team-a',
    revision: '',
    can_manage: true,
    window_hours: 24,
    advanced: { include: [], exclude: [] },
    estimated_threads_per_day: 0,
    estimated_spans_per_day: 0,
    unproduced_rulebook_steps: [],
    operations: [
      {
        service: 'checkout',
        operation: 'POST /orders',
        ticked: false,
        explicit: false,
        marked: false,
        default_step_name: 'POST /orders',
        span_count: 500,
        trace_count: 500,
        attributes: [{ name: 'order.id', count: 490, percent: 98 }],
        used_by_rulebooks: [],
      },
      {
        service: 'billing',
        operation: 'POST /orders',
        ticked: false,
        explicit: false,
        marked: false,
        default_step_name: 'POST /orders',
        span_count: 300,
        trace_count: 300,
        attributes: [],
        used_by_rulebooks: [],
      },
    ],
  };

  const noop = () => { };
  const emptyHtml = renderView({
    saved: savedEmpty,
    drafts: buildDraftMap(savedEmpty.operations),
    advancedText: formatTraceFilters(savedEmpty.advanced),
    samples: '',
    preview: null,
    search: '',
    serviceFilter: '',
    advancedOpen: false,
    busy: false,
    loading: false,
    error: '',
    message: '',
    teams: [
      { id: 'team-a', name: 'Checkout', slug: 'checkout', isDefault: true },
      { id: 'team-b', name: 'Billing', slug: 'billing', isDefault: false },
    ],
    selectedTeam: 'checkout',
    onSelectTeam: noop,
    onSearchChange: noop,
    onServiceFilterChange: noop,
    onToggleRow: noop,
    onUpdateRow: noop,
    onAdvancedTextChange: noop,
    onToggleAdvanced: noop,
    onSamplesChange: noop,
    onRunPreview: noop,
    onReload: noop,
    onDiscard: noop,
    onSave: noop,
  });
  assert.match(emptyHtml, /Your collector is sending 2 operations\. Tick the ones that matter\./);
  assert.match(emptyHtml, /Team scope/);

  // Now render with a ticked row, key attribute dropdown, rulebook link, unproduced warning, and preview.
  const savedActive = {
    ...savedEmpty,
    estimated_threads_per_day: 1200,
    operations: [
      {
        ...savedEmpty.operations[0],
        ticked: true,
        explicit: true,
        step_name: 'order_created',
        thread_key_attribute: 'order.id',
        used_by_rulebooks: [{ id: 'rb-1', name: 'refunds' }],
      },
      {
        ...savedEmpty.operations[1],
        marked: true,
        ticked: true,
      },
    ],
    unproduced_rulebook_steps: [
      { step_name: 'issue_refund', rulebooks: [{ id: 'rb-1', name: 'refunds' }] },
    ],
  };

  // By default, ticked rows stay compact with inline mapping chips and an Edit button (no auto-expanded form box).
  const compactHtml = renderView({
    saved: savedActive,
    drafts: buildDraftMap(savedActive.operations),
    advancedText: formatTraceFilters(savedActive.advanced),
    samples: '',
    preview: {
      estimated_threads_per_day: 1200,
      estimated_spans_per_day: 1200,
      ticked_operations: 2,
      total_operations: 2,
      unproduced_rulebook_steps: savedActive.unproduced_rulebook_steps,
    },
    search: '',
    serviceFilter: '',
    advancedOpen: false,
    busy: false,
    loading: false,
    error: '',
    message: '',
    teams: [{ id: 'team-a', name: 'Checkout', slug: 'checkout', isDefault: true }],
    selectedTeam: 'checkout',
    onSelectTeam: noop,
    onSearchChange: noop,
    onServiceFilterChange: noop,
    onToggleRow: noop,
    onUpdateRow: noop,
    onAdvancedTextChange: noop,
    onToggleAdvanced: noop,
    onSamplesChange: noop,
    onRunPreview: noop,
    onReload: noop,
    onDiscard: noop,
    onSave: noop,
  });
  assert.match(compactHtml, /This will create up to about .*1,200.* threads a day\./);
  assert.match(compactHtml, /→ order_created/);
  assert.match(compactHtml, /key: order\.id/);
  assert.match(compactHtml, />Edit</);
  assert.doesNotMatch(compactHtml, /Step name \(optional\)/);
  assert.match(compactHtml, /used by/);
  assert.match(compactHtml, /refunds/);
  assert.match(compactHtml, /issue_refund/);
  assert.match(compactHtml, /marked/);
  assert.match(compactHtml, /Advanced/);
  // Syntax help lives in the editor's placeholder rather than a separate panel.
  assert.doesNotMatch(compactHtml, /Rule syntax &amp; examples/);
  assert.match(compactHtml, /# One pattern per line/);
  assert.match(compactHtml, /Insert example/);
  assert.match(compactHtml, /POST \/orders\/\*/);
  assert.match(compactHtml, /regex:\(\?i\)heartbeat\|metrics/);

  // Expanding a single row reveals the step name input and thread key dropdown on demand.
  const expandedHtml = renderView({
    saved: savedActive,
    drafts: buildDraftMap(savedActive.operations),
    advancedText: formatTraceFilters(savedActive.advanced),
    samples: '',
    preview: null,
    search: '',
    serviceFilter: '',
    expandedKey: operationRowKey('checkout', 'POST /orders'),
    advancedOpen: false,
    busy: false,
    loading: false,
    error: '',
    message: '',
    teams: [{ id: 'team-a', name: 'Checkout', slug: 'checkout', isDefault: true }],
    selectedTeam: 'checkout',
    onSelectTeam: noop,
    onSearchChange: noop,
    onServiceFilterChange: noop,
    onToggleRow: noop,
    onUpdateRow: noop,
    onAdvancedTextChange: noop,
    onToggleAdvanced: noop,
    onSamplesChange: noop,
    onRunPreview: noop,
    onReload: noop,
    onDiscard: noop,
    onSave: noop,
  });
  assert.match(expandedHtml, /Step name \(optional\)/);
  assert.match(expandedHtml, /order\.id — on 98% of these spans/);
  assert.match(expandedHtml, /order:&lt;value&gt;/);
  assert.match(expandedHtml, />Done</);

  // 60 operations paginate cleanly (25 per page) and support status filtering.
  const manyOps = Array.from({ length: 60 }, (_, idx) => ({
    service: idx % 2 === 0 ? 'checkout' : 'billing',
    operation: `GET /op-${String(idx + 1).padStart(2, '0')}`,
    ticked: idx < 5,
    explicit: idx < 5,
    marked: false,
    default_step_name: `op_${idx + 1}`,
    span_count: 1000 - idx,
    trace_count: 500 - idx,
    attributes: [],
    used_by_rulebooks: [],
  }));
  const pagedHtml = renderView({
    saved: { ...savedEmpty, operations: manyOps },
    drafts: buildDraftMap(manyOps),
    advancedText: formatTraceFilters(savedEmpty.advanced),
    samples: '',
    preview: null,
    search: '',
    serviceFilter: '',
    statusFilter: 'all',
    sortOrder: 'frequent',
    page: 1,
    advancedOpen: false,
    busy: false,
    loading: false,
    error: '',
    message: '',
    teams: [{ id: 'team-a', name: 'Checkout', slug: 'checkout', isDefault: true }],
    selectedTeam: 'checkout',
    onSelectTeam: noop,
    onSearchChange: noop,
    onServiceFilterChange: noop,
    onToggleRow: noop,
    onUpdateRow: noop,
    onAdvancedTextChange: noop,
    onToggleAdvanced: noop,
    onSamplesChange: noop,
    onRunPreview: noop,
    onReload: noop,
    onDiscard: noop,
    onSave: noop,
  });
  assert.match(pagedHtml, /Showing 1–25 of 60/);
  assert.match(pagedHtml, /Page 1 of 3/);
  assert.match(pagedHtml, /All \(60\)/);
  assert.match(pagedHtml, /Ticked \(5\)/);
  assert.match(pagedHtml, /Unticked \(55\)/);

  // Invalid advanced syntax surfaces a line-numbered inline error immediately.
  const invalidHtml = renderView({
    saved: savedActive,
    drafts: buildDraftMap(savedActive.operations),
    advancedText: '[keep spans]\nfoo*bar',
    samples: '',
    preview: null,
    search: '',
    serviceFilter: '',
    advancedOpen: true,
    busy: false,
    loading: false,
    error: '',
    message: '',
    teams: [{ id: 'team-a', name: 'Checkout', slug: 'checkout', isDefault: true }],
    selectedTeam: 'checkout',
    onSelectTeam: noop,
    onSearchChange: noop,
    onServiceFilterChange: noop,
    onToggleRow: noop,
    onUpdateRow: noop,
    onAdvancedTextChange: noop,
    onToggleAdvanced: noop,
    onSamplesChange: noop,
    onRunPreview: noop,
    onReload: noop,
    onDiscard: noop,
    onSave: noop,
  });
  assert.match(invalidHtml, /Line 2: use an exact name, trailing \*, or regex:/);
});
