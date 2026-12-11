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
      import { MemoryRouter } from 'react-router';
      import { ComparisonNodeDetail } from './app/components/thread/ComparisonNodeDetail';
      export { summarizeComparisonFlow, buildComparisonLayout } from './app/components/thread/comparison-layout';
      export const renderDetail = node => renderToStaticMarkup(
        React.createElement(MemoryRouter, null,
          React.createElement(ComparisonNodeDetail, { node, jobRuns: [], timers: [] })));
    `,
    resolveDir: fileURLToPath(new URL('..', import.meta.url)),
  },
  bundle: true, write: false, format: 'cjs', packages: 'external', platform: 'node', jsx: 'automatic',
});
const compiled = { exports: {} };
new Function('require', 'module', 'exports', output.outputFiles[0].text)(
  createRequire(import.meta.url), compiled, compiled.exports,
);
const { renderDetail, summarizeComparisonFlow, buildComparisonLayout } = compiled.exports;

const checkout = {
  id: 'step:checkout', kind: 'step', label: 'checkout', status: 'passed', expected: true, actual: true,
  metadata: { rules: [{ name: 'Coupon', rulebook: 'orders', trigger: 'on', status: 'passed', stepReferences: ['coupon'] }] },
};
const coupon = {
  id: 'step:coupon', kind: 'step', label: 'coupon', status: 'unreached', expected: false, actual: false,
  metadata: { referenced: true },
};

test('inferred references do not count as required or missing steps', () => {
  const flow = {
    hasRulebook: true, nodes: [checkout, coupon],
    edges: [{ id: 'reference', from: checkout.id, to: coupon.id, kind: 'references_step', status: 'reference', label: 'references', animated: false }],
  };
  const summary = summarizeComparisonFlow(flow);
  assert.equal(summary.expectedSteps, 1);
  assert.equal(summary.missingSteps, 0);
  assert.equal(summary.violatedSteps, 0);
  const layout = buildComparisonLayout(flow, { showRuleChecks: true, showJobs: true, showUnreached: true, showActualPath: true, direction: 'LR' });
  assert.equal(layout.edges.length, 1);
  assert.equal(layout.edges[0].edge.status, 'reference');
});

test('step details describe lookups as references', () => {
  const html = renderDetail(checkout);
  assert.match(html, /References:/);
  assert.match(html, /coupon/);
  assert.doesNotMatch(html, /Requires:|Missing prerequisite/);
  const referenceHtml = renderDetail(coupon);
  assert.match(referenceHtml, /Referenced by a check/);
  assert.doesNotMatch(referenceHtml, /No · Undeclared|Missing prerequisite/);
});
