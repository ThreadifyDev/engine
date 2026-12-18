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
      import { StepDetailContent } from './app/components/thread/StepDetailContent';
      import { RuleDetails } from './app/components/thread/ExecutionRules';
      import { NotificationDetailView } from './app/components/thread/NotificationDetailView';
      import { ComparisonToolbar } from './app/components/thread/ComparisonToolbar';
      import { summarizeComparisonFlow, buildComparisonLayout } from './app/components/thread/comparison-layout';
      export { summarizeComparisonFlow, buildComparisonLayout };
      export const renderStep = (validations, props = {}) => renderToStaticMarkup(
        <StepDetailContent step={{stepName: 'Risk', status: 'success', retryCount: 0,
          firstSeenAt: '2026-10-12T10:00:00Z', lastUpdatedAt: '2026-10-12T10:00:00Z'}}
          validations={validations} showContext={false} {...props} />);
      export const renderHeader = (thread, liveConnected, isRefetching = false) => renderToStaticMarkup(
        <StaticRouter location="/">
          <QueryClientProvider client={new QueryClient()}>
            <ThreadHeader thread={thread} rules={new Map()} liveConnected={liveConnected} isRefetching={isRefetching} />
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
      export const renderChecks = (thread, checks, shared = false) => renderToStaticMarkup(<RuleDetails thread={thread} rules={{ checks, shared }} />);
      export const renderNotification = (thread, details, rulebooks) => renderToStaticMarkup(
        <NotificationDetailView thread={thread} rulebooks={rulebooks}
          notification={{ details, timestamp: '2026-10-12T10:00:00Z', notificationType: 'rule.violated' }} />);
    `,
    loader: 'tsx', resolveDir: fileURLToPath(new URL('..', import.meta.url)),
  },
  bundle: true, write: false, format: 'cjs', packages: 'external', platform: 'node', jsx: 'automatic',
});
const compiled = { exports: {} };
new Function('require', 'module', 'exports', output.outputFiles[0].text)(
  createRequire(import.meta.url), compiled, compiled.exports,
);
const { renderDetail, renderHeader, renderChecks, renderNotification, renderToolbar, summarizeComparisonFlow, buildComparisonLayout } = compiled.exports;

test('step warnings put severity and time before the message and only offer useful filters', () => {
  const warning = { stepName: 'Risk', timestamp: '2026-10-12T10:00:00Z', validationId: 'slow',
    warningCount: 1, validations: [{message: 'Risk check took 180 ms'}] };
  const passed = { ...warning, validationId: 'passed', warningCount: 0, validations: [] };
  const single = compiled.exports.renderStep([warning, passed]);
  assert.match(single, /Validation Issues \(1\).*Warning.*<time .*Risk check took 180 ms/);
  assert.doesNotMatch(single, /<select|Validation completed/);
  const mixed = compiled.exports.renderStep([warning, { ...passed, validationId: 'limit', criticalCount: 1,
    validations: [{ message: 'Limit exceeded', field: 'amount' }] }]);
  assert.match(mixed, /Filter validation issues by severity.*All \(2\).*Critical \(1\).*Warning \(1\)/);
  assert.match(mixed, /Limit exceeded.*amount/);
  assert.doesNotMatch(mixed, /Info \(0\)/);
});

test('step details surface failure notifications and validation issues above timeline and hide empty rule checks', () => {
  assert.equal(renderChecks({ id: 't1' }, [], true), '');
  const html = compiled.exports.renderStep(
    [{ stepName: 'Risk', timestamp: '2026-10-12T10:00:00Z', validationId: 'v1', criticalCount: 1,
      validations: [{ message: 'Schema mismatch' }] }],
    {
      step: { stepName: 'Risk', status: 'failed', retryCount: 0,
        firstSeenAt: '2026-10-12T10:00:00Z', lastUpdatedAt: '2026-10-12T10:00:00Z' },
      notifications: [
        { notificationId: 'n1', stepName: 'Risk', severity: 'major', stepStatus: 'failed',
          message: 'Tool call failed: claim_lookup (ValueError)', timestamp: '2026-10-12T10:00:00Z' },
        { notificationId: 'n2', stepName: 'Risk', severity: 'info', notificationType: 'step.success',
          message: 'Step succeeded', timestamp: '2026-10-12T10:00:00Z' },
      ],
    },
  );
  assert.match(html, /Risk.*Validation Issues \(1\).*Schema mismatch.*major.*Tool call failed: claim_lookup \(ValueError\).*Timeline/);
  assert.doesNotMatch(html, /Step succeeded|Compare groups checks/);
});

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
    assert.match(html, /href="\/u\/rulebooks\/orders\/versions\/3" target="_blank" rel="noopener noreferrer"/);
    assert.match(html, />v3</);
  }
  const byName = renderHeader({ ...thread, rulebookId: undefined });
  assert.match(byName, /href="\/u\/rulebooks\/by-name\/Order%20processing\?version=3" target="_blank"/);
});

test('thread metadata distinguishes teams from the creator and omits email addresses', () => {
  const defaultTeam = { id: 'default', name: 'Threadify test-account@example.test', isDefault: true };
  const thread = { id: 'order-1042', teams: [defaultTeam], createdBy: 'Checkout' };
  const html = renderHeader(thread);
  assert.match(html, />Team<.*?>Default</);
  assert.match(renderHeader({ ...thread, teams: [{ ...defaultTeam, name: 'Acme' }] }), />Team<.*?>Acme</);
  assert.match(html, />Created By<.*?>Checkout</);
  assert.doesNotMatch(html, /test-account|example\.test/);
  const multiple = renderHeader({
    ...thread, createdBy: 'alice@example.test',
    teams: [{ ...defaultTeam, name: 'owner@example.test' }, { id: 'qa', name: 'Order QA', deleted: true }],
  });
  assert.match(multiple, />Teams<.*?>Default, Order QA \(deleted\)</);
  assert.match(multiple, />Created By<.*?>alice</);
  assert.doesNotMatch(multiple, /example\.test/);
});

test('Created By uses the creator name and does not flash an unresolved owner ID', () => {
  const thread = { id: 'order-1042', ownerId: 'deleted-owner-id', createdBy: 'Checkout' };
  assert.match(renderHeader(thread), />Checkout</);
  for (const createdBy of [thread.createdBy, undefined, thread.ownerId]) {
    assert.doesNotMatch(renderHeader({ ...thread, createdBy }), /deleted-owner-id/);
  }
});

test('violation links open the recorded version at the exact rule line in a new tab in all three panels', () => {
  const thread = { rulebookId: 'orders', rulebookName: 'Checkout', rulebookVersion: 3 };
  const check = { name: 'Fraud review', rulebook: 'Risk & Fraud', rulebookVersion: 2, status: 'violated' };
  const details = { rule: check.name, rulebook: check.rulebook, evidence: 'Retained' };
  for (const html of [
    renderChecks(thread, [check]),
    renderDetail({ ...checkout, metadata: { rules: [check] } }),
    renderNotification(thread, JSON.stringify(details), [{ name: check.rulebook, version: 2 }]),
  ]) {
    assert.match(html, /href="\/u\/rulebooks\/by-name\/Risk%20%26%20Fraud\?version=2&amp;tab=source&amp;rule=Fraud(\+|%20)review" target="_blank" rel="noopener noreferrer"/);
    assert.match(html, /Risk &amp; Fraud v2/);
    assert.doesNotMatch(html, /\/orders\/versions/);
  }
  const html = renderNotification(thread, { ...details, rulebook: 'Checkout' });
  assert.match(html, /href="\/u\/rulebooks\/orders\/versions\/3\?tab=source&amp;rule=Fraud%20review" target="_blank"/);
  assert.match(html, /Retained/);
  assert.doesNotMatch(renderNotification(thread, 'Unstructured details'), /href=/);
});

test('findRuleLine locates rule declarations across quote styles and multiline buildRule calls', async () => {
  const { findRuleLine, rulebookLink } = await import('../app/components/rulebooks/rulebook.ts');
  const source = [
    'import { rulebook, buildRule } from "@threadify/rules";',
    '',
    'export default rulebook("payments", [',
    '  buildRule("Guard charge_payment ($500+)", {',
    '    before: "charge_payment",',
    '    check() {},',
    '  }),',
    '  buildRule(',
    "    'Send receipt',",
    '    { on: "charge_payment", check() {} }',
    '  ),',
    '  buildRule(`Alert on failure`, { on: "$job.failed", check() {} }),',
    ']);',
  ].join('\n');
  assert.equal(findRuleLine(source, 'Guard charge_payment ($500+)'), 4);
  assert.equal(findRuleLine(source, 'Send receipt'), 8);
  assert.equal(findRuleLine(source, 'Alert on failure'), 12);
  assert.equal(findRuleLine(source, 'Missing rule'), undefined);
  assert.equal(rulebookLink('payments', 2, 'Send receipt'), '/u/rulebooks/by-name/payments?version=2&tab=source&rule=Send+receipt');
});

test('bundled violations link each source rulebook once, using its recorded version', () => {
  const thread = { rulebookName: 'Checkout', rulebookVersion: 3 };
  const imported = { details: { rulebook: 'Checkout', sourceRulebook: 'Risk', sourceVersion: 2 } };
  const root = { details: { rulebook: 'Checkout' } };
  const html = renderNotification(thread, { violations: [imported, imported, root] }, [{ name: 'Risk', version: 4 }]);
  assert.equal(html.match(/href=/g)?.length, 2);
  assert.match(html, /by-name\/Risk\?version=2/);
  assert.match(html, /by-name\/Checkout\?version=3/);
});

test('the active badge includes the live connection without a separate Live label', () => {
  const thread = { id: 'order-1042', status: 'active' };
  const connected = renderHeader(thread, true);
  assert.match(connected, /role="status"[^>]*title="Live updates connected".*?Active/);
  assert.match(connected, /class="sr-only">, Live updates connected/);
  assert.doesNotMatch(connected, />Live<|Connecting…/);
  assert.match(renderHeader(thread, false), /Active.*?Connecting…/);
  assert.doesNotMatch(renderHeader(thread), /Live updates|Connecting/);
  assert.match(renderHeader(thread, true, true), /aria-label="Refreshing"/);
  const completed = renderHeader({ ...thread, status: 'completed' }, true, true);
  assert.match(completed, />Completed</);
  assert.doesNotMatch(completed, /Live updates|Connecting|Refreshing/);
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

test('Compare fits the full route back to a repeated step in both orientations', () => {
  const nodes = ['create', 'reserve', 'check', 'approve'].map(id => ({ ...checkout, id }));
  const edges = [['create', 'reserve'], ['reserve', 'check'], ['check', 'reserve'], ['reserve', 'approve']]
    .map(([from, to]) => ({ id: from + to, from, to, kind: 'actual_sequence', status: 'actual', label: 'ran' }));
  for (const direction of ['LR', 'TB']) {
    const layout = buildComparisonLayout({ nodes, edges }, {
      direction, showRuleChecks: true, showJobs: true, showUnreached: true, showActualPath: true,
    });
    const { x, y, width, height } = layout.bounds;
    assert.equal(layout.edges.length, edges.length);
    for (const node of layout.nodes) {
      assert.ok(node.x >= x && node.x + node.width <= x + width);
      assert.ok(node.y >= y && node.y + node.height <= y + height);
    }
    for (const edge of layout.edges) {
      for (const point of edge.waypoints) {
        assert.ok(point.x >= x && point.x <= x + width);
        assert.ok(point.y >= y && point.y <= y + height);
      }
    }
  }
});

test('Previous Steps lists recorded requirements, including failed reports and unavailable steps', () => {
  const steps = [
    {stepName:'Stock', idempotencyKey:'stock-1'},
    {stepName:'Stock', idempotencyKey:'stock-2'},
    {stepName:'Risk', idempotencyKey:'risk-1'},
  ];
  const step = {stepName:'Approve', status:'success', retryCount:0,
    firstSeenAt:'2026-10-12T10:00:00Z', lastUpdatedAt:'2026-10-12T10:00:00Z', previousStep:'Unrelated',
    requiredSteps:[
      {...steps[1],status:'success',condition:'succeeded'},
      {...steps[2],status:'failed',condition:'has'},
      {stepName:'Card',status:'missing',condition:'succeeded',idempotencyKey:''},
    ]};
  const html = compiled.exports.renderStep([], {step,steps,onOpenStep(){}});
  assert.match(html,/Previous Steps \(3\).*Stock.*stock-2.*Succeeded.*Risk.*Recorded · failed.*disabled="".*Card.*missing/);
  assert.equal(html.match(/Check returned true/g)?.length,2);
  assert.doesNotMatch(html,/stock-1|Unrelated/);
});

test('approved checkout keeps a declined card clickable when cash succeeds', () => {
  const steps = [
    {stepName:'Reserve stock', idempotencyKey:'s', status:'success'},
    {stepName:'Card payment', idempotencyKey:'c', status:'failed'},
    {stepName:'Cash payment', idempotencyKey:'p', status:'success'},
  ];
  const step = {stepName:'Approve order', status:'success', retryCount:0,
    firstSeenAt:'2026-10-12T10:00:00Z', lastUpdatedAt:'2026-10-12T10:00:00Z',
    requiredSteps:steps.map(s => ({...s, condition:'succeeded'}))};
  const render = () => compiled.exports.renderStep([], {step,steps,onOpenStep(){}});
  const html = render();
  assert.match(html,/Previous Steps \(3\).*Reserve stock.*Check returned false.*Card payment.*failed.*Cash payment.*Succeeded/);
  assert.doesNotMatch(html,/disabled=""|Success required|Requirement unmet/);
  step.requiredSteps = step.requiredSteps.slice(0,2);
  step.requiredSteps[1].status = 'success';
  assert.doesNotMatch(render(),/Cash payment|Check returned false/);
});
