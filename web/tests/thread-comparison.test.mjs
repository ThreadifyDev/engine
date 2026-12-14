import assert from 'node:assert/strict';
import test from 'node:test';
import { build } from 'esbuild';
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';

const output = await build({
  stdin: {
    contents: `
      import { renderToStaticMarkup } from 'react-dom/server';
      import { StaticRouter } from 'react-router';
      import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
      import { ComparisonNodeDetail } from './app/components/thread/ComparisonNodeDetail';
      import { ThreadHeader } from './app/components/thread/ThreadHeader';
      import { ComparisonToolbar } from './app/components/thread/ComparisonToolbar';
      import { summarizeComparisonFlow, buildComparisonLayout } from './app/components/thread/comparison-layout';
      export { summarizeComparisonFlow, buildComparisonLayout };
      export const renderHeader = thread => renderToStaticMarkup(
        <StaticRouter location="/">
          <QueryClientProvider client={new QueryClient()}>
            <ThreadHeader thread={thread} rules={new Map()} />
          </QueryClientProvider>
        </StaticRouter>);
      export const renderToolbar = flow => renderToStaticMarkup(
        <ComparisonToolbar flow={flow} summary={summarizeComparisonFlow(flow)}
          options={{showRuleChecks: true, showUnreached: true, showActualPath: true, showJobs: true, direction: 'LR'}}
          onChange={() => {}} onOpenOmitted={() => {}} onOpenDenials={() => {}} />);
      export const renderDetail = node => renderToStaticMarkup(
        <StaticRouter location="/">
          <ComparisonNodeDetail node={node} jobRuns={[]} timers={[]} />
        </StaticRouter>);
    `,
    loader: 'tsx', resolveDir: fileURLToPath(new URL('..', import.meta.url)),
  },
  bundle: true, write: false, format: 'cjs', packages: 'external', platform: 'node', jsx: 'automatic',
});
const compiled = { exports: {} };
new Function('require', 'module', 'exports', output.outputFiles[0].text)(
  createRequire(import.meta.url), compiled, compiled.exports,
);
const { renderDetail, renderHeader, renderToolbar, summarizeComparisonFlow, buildComparisonLayout } = compiled.exports;

const checkout = {
  id: 'step:checkout', kind: 'step', label: 'checkout', status: 'passed', expected: true, actual: true,
  metadata: { rules: [{ name: 'Coupon', rulebook: 'orders', trigger: 'on', status: 'passed', stepReferences: ['coupon'] }] },
};
const coupon = {
  id: 'step:coupon', kind: 'step', label: 'coupon', status: 'unreached', expected: false, actual: false,
  metadata: { referenced: true },
};

test('the thread header shows the rulebook once even when it supplies the title', () => {
  const thread = { id: 'order-1042', rulebookId: 'orders', rulebookName: 'Order processing', rulebookVersion: 3 };
  for (const label of [undefined, 'Order 1042', thread.rulebookName]) {
    const html = renderHeader({ ...thread, label });
    assert.equal(html.match(/Order processing/g)?.length, 1);
    assert.match(html, /href="\/u\/rulebooks\/orders\/versions\/3"/);
    assert.match(html, />v3</);
  }
  const unlinked = renderHeader({ ...thread, rulebookId: undefined });
  assert.match(unlinked, /Order processing/);
  assert.doesNotMatch(unlinked, /\/u\/rulebooks\//);
});

test('Compare keeps counts and detail actions visible with display settings collapsed', () => {
  const html = renderToolbar({
    hasRulebook: true, rulebookName: 'Order processing', rulebookVersion: 3,
    rulebooks: [{ maxDuration: '1h' }, {}], nodes: [checkout, { ...coupon, expected: true, status: 'pending_next' }],
    denials: [{ count: 2 }], omittedSteps: { ignored: 3 }, nextSteps: [{ steps: ['coupon'] }],
  });
  assert.doesNotMatch(html, /Order processing|v3/);
  const [visible, settings] = html.split(/<div id="[^"]+-display" hidden="">/);
  assert.match(visible, /1\/2<\/strong> expected steps ran/);
  assert.match(visible, /2 denied<\/button>/);
  assert.match(visible, /3 omitted<\/button>/);
  assert.match(visible, /1 pending next/);
  assert.match(visible, /\+1 imported/);
  assert.match(visible, /max 1h/);
  assert.match(settings, /Rule checks/);
  assert.match(settings, /Unreached steps/);
  assert.match(settings, /Actual path/);
  assert.match(settings, /Vertical/);
});

test('Compare without a rulebook keeps the actual path and applicable job controls', () => {
  const html = renderToolbar({ hasRulebook: false, rulebooks: [], nodes: [{ kind: 'job', actual: true }] });
  assert.match(html, /No rulebook attached/);
  assert.doesNotMatch(html, /expected steps ran|Rule checks|Unreached steps/);
  assert.match(html, /Jobs/);
  assert.match(html, /Actual path/);
});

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
