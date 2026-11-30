import assert from 'node:assert/strict';
import test from 'node:test';
import { build } from 'esbuild';
import { fileURLToPath } from 'node:url';

const output = await build({
  stdin: {contents: "export * from './app/components/contracts/generate';", resolveDir: fileURLToPath(new URL('..', import.meta.url))},
  bundle: true, write: false, format: 'esm', platform: 'node', packages: 'external',
});
const g = await import(`data:text/javascript;base64,${Buffer.from(output.outputFiles[0].text).toString('base64')}`);

const path = (id, score) => ({id, score, steps: ['a'], threads: 1, share: 0.1, clean: 1, failing: 0, avgRetries: 0, endsOnUsualStep: true, reasons: [], examples: []});

test('the filter form becomes the same selectors `rule test` uses', () => {
  const now = Date.parse('2026-11-28T00:00:00Z');
  const form = {...g.emptyFilters, contract: ' refunds ', step: 'issue_refund', refKey: 'tier', refValue: 'gold', status: 'completed', since: '7d', limit: '900', privateKeys: ' email, card ,email '};
  assert.deepEqual(g.selectorsFromForm(form, now), {
    contract: 'refunds', step: 'issue_refund', refs: [{key: 'tier', value: 'gold'}], status: 'completed',
    since: '2026-11-21T00:00:00.000Z', limit: 500,
  });
  assert.deepEqual(g.privateKeysFromForm(form), ['email', 'card']);
  // A ref needs both halves; "Any time" sends no date.
  assert.deepEqual(g.selectorsFromForm({...g.emptyFilters, refKey: 'tier', since: ''}, now), {limit: 500});
  // Shared ThreadSearchFilters quick search prefixes & multiple refs map cleanly.
  assert.deepEqual(g.selectorsFromForm({...g.emptyFilters, searchQuery: 'step:issue_refund', since: '24h'}, now), {
    step: 'issue_refund', since: '2026-11-27T00:00:00.000Z', limit: 500,
  });
  assert.deepEqual(g.selectorsFromForm({...g.emptyFilters, searchQuery: 'ref:tier=enterprise', refs: [{key: 'region', value: 'eu'}], since: 'all'}, now), {
    refs: [{key: 'region', value: 'eu'}, {key: 'tier', value: 'enterprise'}], limit: 500,
  });
  assert.deepEqual(g.selectorsFromForm({...g.emptyFilters, searchQuery: 'refunds', since: ''}, now), {
    contract: 'refunds', limit: 500,
  });
});

test('unsure paths wait for a decision and only changed decisions are sent', () => {
  const paths = [path('p1', 'right'), path('p2', 'wrong'), path('p3', 'unsure')];
  const decisions = g.initialDecisions(paths);
  assert.deepEqual(decisions, {p1: 'right', p2: 'wrong'});
  assert.deepEqual(g.undecided(paths, decisions).map(p => p.id), ['p3']);
  const settled = {...decisions, p3: 'right', p2: 'right'};
  assert.deepEqual(g.undecided(paths, settled), []);
  assert.deepEqual(g.decisionOverrides(paths, settled), {p2: 'right', p3: 'right'});
});

test('suggested names follow the Engine\'s naming rule', () => {
  assert.equal(g.suggestedName({...g.emptyFilters, contract: 'Order Fulfilment'}), 'order_fulfilment');
  assert.equal(g.suggestedName(g.emptyFilters, {steps: [{name: 'issue_refund', threads: 3, share: 1}]}), 'issue_refund_rules');
  assert.equal(g.suggestedName(g.emptyFilters), '');
  assert.ok(g.RULEBOOK_NAME.test('refunds-v2'));
  assert.ok(!g.RULEBOOK_NAME.test('Refunds'));
  assert.equal(g.sharePercent(0.004), '<1%');
  assert.equal(g.sharePercent(0.256), '26%');
});
