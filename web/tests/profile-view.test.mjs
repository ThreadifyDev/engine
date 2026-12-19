import assert from 'node:assert/strict';
import test from 'node:test';
import { build } from 'esbuild';
import { fileURLToPath } from 'node:url';

const output = await build({
  entryPoints: [fileURLToPath(new URL('../app/components/profiles/view/profile-view.ts', import.meta.url))],
  bundle: true,
  write: false,
  format: 'esm',
  platform: 'node',
});
const { withMetricPresentations, defaultView, validateProfileView } = await import(
  `data:text/javascript;base64,${Buffer.from(output.outputFiles[0].text).toString('base64')}`
);

test('presentations reference distinct profile fields and normalize metricKey to metricId', () => {
  const a = { id: 'a', source: 'configuredMetric', title: 'Count', metricKey: 'order_count', display: 'card' };
  const b = { id: 'b', source: 'configuredMetric', title: 'Daily', metricId: 'daily_volume', display: 'line' };
  const definition = validateProfileView({ ...defaultView(), blocks: [a, b] });
  assert.equal(definition.blocks[0].metricId, 'order_count');
  assert.equal(definition.blocks[1].metricId, 'daily_volume');
  assert.throws(() => validateProfileView({ ...definition, blocks: [a, { ...a, id: 'duplicate' }] }));
  assert.throws(() => validateProfileView({ ...definition, blocks: [{ ...a, display: 'script' }] }));
  assert.throws(() => validateProfileView({ ...definition, blocks: [{ ...a, metricKey: '../bad' }] }));
  assert.throws(() => validateProfileView({ ...definition, blocks: [{ id: 'h', source: 'deliveryHealth', title: 'Legacy' }] }));
});

test('rejects arbitrary code, queries, unknown sources, and invalid layouts', () => {
  const view = defaultView();
  for (const invalid of [
    { ...view, code: '<script>' },
    { ...view, schemaVersion: 2 },
    { ...view, range: 'forever' },
    { ...view, blocks: [] },
    { ...view, blocks: [{ id: 'one', source: '__proto__', title: 'Unsafe' }] },
    { ...view, blocks: [{ id: 'history', source: 'history', title: 'Thread history' }] },
    { ...view, blocks: [{ ...view.blocks[0], query: 'deleteAll' }] },
    { ...view, blocks: [view.blocks[0], view.blocks[0]] },
    { ...view, blocks: [view.blocks[0], { ...view.blocks[0], id: 'another' }] },
    { ...view, range: ['7d'] },
    { ...view, columns: 0 },
    { ...view, title: '   ' },
    { ...view, description: 'x'.repeat(501) },
  ]) {
    assert.throws(() => validateProfileView(invalid));
  }
  assert.deepEqual(validateProfileView(view), view);
});

test('every declared field receives an idempotent default presentation and respects options', () => {
  const fields = [
    { key: 'volume', label: 'Volume' },
    { key: 'daily_volume', label: 'Daily volume', groupBy: ['period'] },
    { key: 'outcomes', label: 'Outcomes', groupBy: ['outcome'] },
  ];
  const view = withMetricPresentations(defaultView(), fields);
  assert.deepEqual(view.blocks.slice(-3).map(b => b.display), ['card', 'line', 'table']);
  assert.deepEqual(withMetricPresentations(view, fields), view);

  const custom = validateProfileView({
    ...defaultView(),
    blocks: [
      { id: 'details', source: 'details', title: 'Details', accent: 'purple', width: 'wide' },
      { id: 'g', source: 'configuredMetric', title: 'Orders', metricId: 'orders', display: 'gauge', goal: 500, width: 'full' },
    ],
  });
  assert.equal(custom.blocks[1].goal, 500);
  assert.throws(() =>
    validateProfileView({
      ...defaultView(),
      blocks: [{ id: 's', source: 'configuredMetric', title: 'Orders', metricId: 'orders', display: 'stat', goal: 5 }],
    }),
  );
});
