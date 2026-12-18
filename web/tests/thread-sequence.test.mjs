import assert from 'node:assert/strict';
import test from 'node:test';
import { build } from 'esbuild';
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';

const bundle = await build({
  stdin: {
    contents: `
      import { renderToStaticMarkup } from 'react-dom/server';
      import SequenceView from './app/components/thread/SequenceView';
      import { SequenceRuleStatus } from './app/components/thread/ExecutionRules';
      import { PreviousSteps } from './app/components/thread/PreviousSteps';
      export const renderPrevious = (step, steps) =>
        renderToStaticMarkup(<PreviousSteps step={step} steps={steps} onOpenStep={() => {}} />);
      import { executionRules, threadView } from './app/components/thread/execution';
      export * from './app/components/thread/execution';
      export * from './app/components/thread/thread-panel';
      export { graphqlClient } from './app/lib/graphql';
      export const render = (thread, show = true, flow, search = '') => {
        const {live} = threadView(new URLSearchParams(search), thread.status === 'active');
        return renderToStaticMarkup(<>
          <SequenceView thread={thread} rules={executionRules(thread, flow)} showRules={show}
            live={live} flow={show ? flow : undefined} />
          {show && <SequenceRuleStatus thread={thread} />}
        </>);
      };
    `,
    loader: 'tsx', resolveDir: fileURLToPath(new URL('..', import.meta.url)),
  },
  bundle: true, write: false, format: 'cjs', packages: 'external', platform: 'node', jsx: 'automatic',
});
const compiled = { exports: {} };
new Function('require', 'module', 'exports', bundle.outputFiles[0].text)(
  createRequire(import.meta.url), compiled, compiled.exports,
);
const { buildSequence, currentSteps, elapsed, executionRules, filterSequence, graphqlClient, instant, render, threadView } = compiled.exports;
const live = (thread, flow) => render(thread, true, flow, 'live=1');

const iso = part => '2026-09-01T12:00:00.' + part + 'Z';
function step(name, start, end, key = name) {
  return {
    stepName: name, idempotencyKey: key, latestStepID: 'id-' + key, retryCount: 0,
    startedAt: iso(start), firstSeenAt: iso(start), finishedAt: end ? iso(end) : undefined,
    status: end ? 'success' : 'in_progress', actorService: 'Shop',
  };
}
const checkout = step('Checkout', '000', '080');
const pay = step('Authorize', '080', '400');
const stock = step('Reserve', '080', '240');
const risk = step('Risk', '140', '300');
const strict = { mode: '$threadify.strict', steps: ['Capture', 'Refund'], rule: 'Settle', reason: 'Choose a payment outcome' };

test('previous step uses the recorded occurrence and never guesses between repeated calls', () => {
  const { previousStepLinks } = compiled.exports;
  const first = step('Reserve stock', '020', '200', 'item:1');
  const second = step('Reserve stock', '080', '130', 'item:2');
  const current = { ...risk, previousStep: 'Reserve stock', previousStepKey: 'Reserve stock:item:2' };
  const steps = [current, first, second];
  assert.deepEqual(previousStepLinks(current, steps), { targets: [second], showKey: true });
  assert.deepEqual(previousStepLinks(current, [first, current]).targets, []);
  assert.deepEqual(previousStepLinks({ ...current, previousStepKey: null }, steps).targets, [first, second]);
  assert.deepEqual(previousStepLinks({ ...second, previousStep: 'Reserve stock' }, steps).targets, [first]);
});

test('panel URLs restore the exact step across retries and preserve thread view options', () => {
  const { panelParams, readPanel } = compiled.exports;
  const search = new URLSearchParams('view=comparison&rules=off&live=0');
  const item = step('Reserve / stock', '010', '070', 'part+2:&=');
  const updated = { ...item, latestStepID: 'retry-2' };
  const steps = [{ ...item, idempotencyKey: 'other' }, updated];
  for (const sidebar of ['step', 'step-history', 'step-violations']) {
    const url = new URLSearchParams(panelParams(search, { sidebar, step: item }).toString());
    assert.deepEqual(readPanel(url, steps), { sidebar, step: updated });
    assert.equal(readPanel(url, []), null);
    url.set('notification', 'alert');
    for (const next of ['participants', 'validations']) {
      const switched = panelParams(url, { sidebar: next });
      assert.deepEqual(readPanel(switched, []), { sidebar: next });
      assert.equal(switched.toString(), search.toString() + '&sidebar=' + next);
      assert.equal(panelParams(switched, null).toString(), search.toString());
    }
  }
  assert.equal(readPanel(new URLSearchParams('sidebar=step&step=Reserve'), [stock]), null);
  assert.equal(readPanel(new URLSearchParams('sidebar=unknown'), steps), null);
});

test('groups exact starts, keeps overlapping work separate and expires steps at their end', () => {
  const steps = [risk, pay, checkout, stock, step('Finish', '300', '301')];
  const groups = buildSequence(steps, true);
  assert.deepEqual(groups.map(g => g.steps.map(s => s.stepName)), [['Checkout'], ['Authorize','Reserve'], ['Risk'], ['Finish']]);
  assert.deepEqual(groups[1].running, []);
  assert.deepEqual(groups[2].running, [pay,stock]);
  assert.deepEqual(groups[3].running, [pay]);
  assert.equal(steps[0], risk);
});

test('normalizes time zones and distinguishes starts a nanosecond apart', () => {
  const other = { ...pay, startedAt: '2026-09-01T13:00:00.080000000+01:00' };
  const later = step('Later', '080000001', '090');
  const groups = buildSequence([later, pay, other], true);
  assert.deepEqual(groups.map(g => g.steps.length), [2, 1]);
  assert.equal(elapsed(groups[1].time - instant(checkout.startedAt)), '80.000001 ms');
  assert.equal(elapsed(61_001_000_000n), '1m 1.001s');
});

test('search and status filters preserve call identity, timing and overlap', () => {
  const other = { ...step('Authorize', '080', '210', 'order-b'), actorService:'Billing', status:'error' };
  const steps = [checkout, pay, other, stock, risk, step('Dispatch', '400')];
  const rules = executionRules({steps,validationResults:[{stepName:risk.stepName,warningCount:1}]});
  const groups = buildSequence(steps, true);
  assert.equal(filterSequence(groups, ' ', '', rules), groups);
  assert.deepEqual(filterSequence(groups, ' AUTHORIZE ', '', rules)[0].steps, [pay, other]);
  assert.deepEqual(filterSequence(groups, 'order-B', '', rules)[0].steps, [other]);
  assert.deepEqual(filterSequence(groups, 'billing', 'failed', rules)[0].steps, [other]);
  assert.deepEqual(filterSequence(groups, 'billing', 'success', rules), []);
  assert.equal(filterSequence(groups, '', 'in_progress', rules)[0].steps[0].stepName, 'Dispatch');
  const [issue] = filterSequence(groups, '', 'violated', rules);
  assert.deepEqual(issue.steps, [risk]);
  assert.equal(issue.time, instant(risk.startedAt));
  assert.deepEqual(issue.running, [pay, other, stock]);
  assert.equal(groups[1].steps.length, 3);
});

test('observations do not imply simultaneous starts or known durations', () => {
  const observed = { ...stock, startedAt: undefined };
  const open = step('Pending', '001');
  const unknown = { ...checkout, startedAt: 'bad', firstSeenAt: undefined };
  const groups = buildSequence([open, observed, pay, risk, unknown], true);
  assert.deepEqual(groups.map(g => g.observed), [false, false, true, false, true]);
  assert.deepEqual(groups[3].running, [open,pay]);
  assert.deepEqual(groups.at(-1).running, []);
  assert.deepEqual(buildSequence([open, pay], false)[1].running, []);
  assert.doesNotMatch(render({steps:[observed,pay]}), /Same start/);
});

test('large starts fold without losing counts or growing previews unboundedly', () => {
  const steps = Array.from({length:500}, (_, i) => step('item', '080', '400', String(i)));
  const groups = buildSequence([...steps, risk], true);
  assert.equal(groups[1].runningCount, 500);
  assert.equal(groups[1].running.length, 3);
  assert.match(render({steps}), /Show 496 more with the same start/);
});

test('distinct calls keep their positions and display only their own recorded retries', () => {
  const first = step('Inspect', '010', '020', 'a');
  const second = { ...step('Inspect', '010', '030', 'b'), retryCount: 1 };
  const third = { ...step('Inspect', '025', '040', 'c'), retryCount: 2 };
  const html = render({steps:[first,second,third]});
  assert.equal((html.match(/class="sequence-step /g) ?? []).length, 3);
  assert.equal((html.match(/Same start/g) ?? []).length, 1);
  assert.match(html, /Overlapped with/);
  assert.doesNotMatch(html, /Still running/);
  assert.match(html, /1 retry/);
  assert.match(html, /2 retries/);
  assert.doesNotMatch(html, /0 retries|attempts/);
});

test('matches repeated step names by key or step ID, never by shared comparison results', () => {
  const first = step('pick','010','020','a');
  const second = step('pick','030','040','b');
  const warning = {stepName:'pick',idempotencyKey:'b',warningCount:1,validations:[{message:'Slow'}]};
  const shared = {kind:'step',actual:true,label:'pick',metadata:{instanceCount:2,rules:[{status:'passed'}]}};
  const rules = executionRules({steps:[first,second], validationResults:[
    warning, {stepName:'pick',overallStatus:'violated'}, {stepName:'pick',stepId:'id-a',overallStatus:'passed'},
  ]}, {nodes:[shared]});
  assert.equal(rules.get(first).issueCount, 0);
  assert.equal(rules.get(first).validations.length, 1);
  assert.equal(rules.get(second).issueCount, 1);
  assert.equal(rules.get(second).warningOnly, true);
  assert.equal(rules.get(second).checks.length, 0);
  assert.equal(executionRules({steps:[first]}, {nodes:[shared]}).get(first).shared, true);
  assert.equal(executionRules({steps:[first]}, {nodes:[{...shared,metadata:{...shared.metadata,instanceCount:1}}]}).get(first).checks.length,1);
});

test('active sequences follow by default and honour an explicit pause across tabs', () => {
  const mode = (query, active = true) => threadView(new URLSearchParams(query), active);
  for (const query of ['', 'view=sequence', 'view=live', 'live=1']) {
    assert.deepEqual(mode(query), { tab: 'sequence', live: true });
  }
  for (const query of ['live=0', 'view=history']) {
    assert.deepEqual(mode(query), { tab: 'sequence', live: false });
  }
  assert.deepEqual(mode('view=comparison'), {tab:'comparison', live:true});
  assert.deepEqual(mode('view=comparison&live=0'), {tab:'comparison', live:false});

  const thread = {status:'active', steps:[checkout, pay, stock], startedAt:iso('000')};
  const paused = render(thread, true, undefined, 'live=0');
  const streaming = render(thread);
  for (const html of [paused, streaming]) {
    assert.equal((html.match(/class="sequence-view /g) ?? []).length, 1);
    assert.match(html,/Execution sequence.*role="switch".*Live/);
    assert.match(html,/3 steps/);
    assert.match(html,/Checkout.*\+80 ms.*Authorize.*Reserve/);
    assert.match(html,/Search steps/);
    assert.match(html,/No steps are running/);
    assert.doesNotMatch(html,/Last result/);
  }
  assert.match(paused,/aria-checked="false"/);
  assert.match(streaming,/aria-checked="true"/);
});

test('ending an active thread hides live controls and active expectations even on a live link', () => {
  const thread = {status:'active', steps:[checkout, pay, stock], nextSteps:[strict]};
  for (const query of ['', 'live=1', 'view=live']) {
    assert.match(render(thread,true,undefined,query), /aria-checked="true".*Required next/);
    for (const status of ['completed', 'closed', 'cancelled']) {
      const html = render({...thread,status},true,undefined,query);
      assert.match(html, /Checkout.*Authorize.*Reserve/);
      assert.match(html, new RegExp('Thread ' + status));
      assert.doesNotMatch(html, /role="switch"|Last result|Required next|No steps are running/);
    }
  }
});

test('active sequence keeps full history while highlighting running and pending steps', () => {
  const a = step('Pick', '030', undefined, 'sku-1');
  const b = step('Pick', '040', undefined, 'sku-2');
  const queued = {...step('Pack','050'), status: 'pending'};
  const tied = {...step('Invoice','320','400'), status: 'failed'};
  const steps = [a, pay, risk, b, queued, tied, stock];
  assert.deepEqual(currentSteps(steps), {latest:[pay,tied], running:[a,b], pending:[queued]});
  const html = live({status:'active',steps});
  assert.match(html,/Running now.*sku-1.*sku-2/);
  assert.match(html,/Pack.*Pending/);
  assert.match(html,/Invoice.*failed/);
  assert.match(html,/Risk.*Overlapped with/);
  assert.match(html,/Reserve/);
  assert.doesNotMatch(html,/Required next|Last result/);
});

test('large groups of active calls keep separate keys and a bounded preview without a rulebook', () => {
  const steps = Array.from({length:500}, (_, i) => step('Pick', '030', undefined, 'sku-' + i));
  const html = live({status:'active',steps});
  assert.equal((html.match(/class="sequence-step /g) ?? []).length, 4);
  assert.match(html,/sku-0.*sku-3.*Show 496 more with the same start/);
  assert.doesNotMatch(html,/Required next|Last result|expected steps/);
});

test('active sequence names the rule source only when known and immediately clears a satisfied requirement', () => {
  const next = {...strict,rulebook:'checkout',steps:['Capture']};
  const thread = {status:'active',rulebookName:'checkout',rulebookVersion:3,steps:[pay,risk,stock],nextSteps:[next]};
  const check = {rulebook:'checkout',name:'Settle',trigger:'on',status:'passed'};
  const node = {kind:'step',label:'Risk',actual:true,expected:true,metadata:{rules:[check]}};
  const flow = {hasRulebook:true,nodes:[node,{kind:'step',label:'Capture',expected:true}],nextSteps:[next]};
  const html = live(thread,flow);
  assert.match(html,/1 of 2 expected steps reached/);
  assert.match(html,/Authorize.*Reserve.*Risk.*No steps are running/);
  assert.match(html,/Required next.*Capture.*After <strong>Risk/);
  assert.match(html,/href="\/u\/rulebooks\/by-name\/checkout\?version=3&amp;tab=source&amp;rule=Settle" target="_blank"/);
  assert.doesNotMatch(live(thread),/After <strong>/);
  assert.doesNotMatch(live(thread,{...flow,nodes:[node,{...node,label:'Reserve'}]}),/After <strong>/);
  const cleared = live({...thread,nextSteps:[]}, flow);
  assert.doesNotMatch(cleared,/Required next|Settle/);
  assert.match(cleared,/no pending next step/);
});

test('active threads show denials and expectations consistently whether live updates are on or paused', () => {
  const thread = { status:'active',steps:[],nextSteps:[strict],denials:[{step:'Dispatch',count:2}] };
  for (const query of ['live=0', 'live=1']) {
    const html = render(thread,true,undefined,query);
    assert.match(html,/Waiting for the first step/);
    assert.match(html,/2 denied attempts/);
    assert.match(html,/Required next/);
    assert.match(html,/>OR</);
    assert.match(html,/Choose a payment outcome/);
    assert.doesNotMatch(html,/sequence-step/);
    assert.doesNotMatch(render(thread,false,undefined,query),/denied attempts/);
  }
  const concise = render(thread,false,undefined,'live=1');
  assert.match(concise,/Waiting for Capture or Refund/);
  assert.doesNotMatch(concise,/Choose a payment outcome|Settle/);
  assert.doesNotMatch(live({...thread,status:'completed'}),/Required next|Waiting for|Running now/);
});

test('strict requirements are conjunctive, guidance optional and pending timers appear on active threads', () => {
  const thread = {status:'active',steps:[pay],nextSteps:[strict,{...strict,steps:['Capture']},{mode:'$threadify.guided',steps:['Call']} ]};
  const timers = [{status:'pending',rule:'Deadline',deadlineAt:iso('200')},{status:'cancelled',rule:'Old timer'}];
  const flow = {timers, nodes:[]};
  for (const query of ['live=1', 'live=0']) {
    const html = render(thread,true,flow,query);
    assert.match(html,/every strict rule/);
    assert.match(html,/Suggested next/);
    assert.match(html,/Deadline/);
    assert.doesNotMatch(html,/Old timer/);
  }
  assert.doesNotMatch(render({...thread,status:'completed'},true,flow,'live=1'),/Deadline|Suggested next|Required next/);
});

test('the live step query requests next steps once per rulebook batch and returns an empty list when a gate clears', async () => {
  const saved = {fetch:globalThis.fetch,window:globalThis.window,document:globalThis.document,localStorage:globalThis.localStorage};
  try {
    globalThis.window = {location:{origin:'https://example.test'}};
    globalThis.document = {cookie:''};
    globalThis.localStorage = {removeItem(){}};
    const queries = [];
    globalThis.fetch = async (_url, init) => {
      const {query} = JSON.parse(init.body);
      queries.push(query);
      return Response.json({data:{thread:{steps:[pay],...(query.includes('nextSteps') ? {nextSteps:[]} : {})}}});
    };
    const first = await graphqlClient.getThreadStepUpdate('test','Authorize','a',true);
    const second = await graphqlClient.getThreadStepUpdate('test','Authorize','b',false);
    assert.deepEqual(first.nextSteps, []);
    for (const query of queries) assert.match(query, /requiredSteps \{ stepName idempotencyKey status condition group \}/);
    assert.equal(first.step.stepName,'Authorize');
    assert.equal(second.nextSteps, undefined);
    assert.match(queries[0],/nextSteps \{ steps mode reason rule rulebook setAt \}/);
    assert.doesNotMatch(queries[1],/nextSteps/);
  } finally {
    Object.assign(globalThis,saved);
  }
});

test('recorded requirements navigate to exact keys and never substitute a later call', () => {
  const {previousStepRows, panelParams, readPanel} = compiled.exports;
  const stock = {stepName:'stock',idempotencyKey:'a'};
  const card = {stepName:'card',idempotencyKey:'b'};
  const approval = {stepName:'approval', previousStep:'risk', requiredSteps:[
    {...stock, status:'success',condition:'succeeded'}, {...card,status:'failed',condition:'has'},
    {stepName:'risk',status:'missing',condition:'has',idempotencyKey:''},
  ]};
  const steps = [approval,stock,card,{...stock,idempotencyKey:'later'},{stepName:'risk',idempotencyKey:'later'}];
  const rows = previousStepRows(approval,steps);
  assert.deepEqual(rows.map(row => row.target), [stock,card,undefined]);
  for (const {target} of rows.slice(0,2)) {
    const params = panelParams(new URLSearchParams('live=0'),{sidebar:'step',step:target});
    assert.equal(readPanel(params,steps).step,target);
  }
});

function approvalFixture(cardPasses) {
  const report = (stepName, status = 'success') => ({
    stepName, idempotencyKey: stepName + '-1', condition: 'succeeded', status,
  });
  const stock = report('Stock');
  const card = report('Card', cardPasses ? 'success' : 'failed');
  const cash = report('Cash');
  const group = { op: 'and', result: true, children: [
    { op: 'succeeded', stepName: 'Stock', result: true },
    { op: 'or', result: true, children: [
      { op: 'succeeded', stepName: 'Card', result: cardPasses },
      { op: 'succeeded', stepName: 'Cash', ...(!cardPasses && { result: true }) },
    ] },
  ] };
  return {
    approval: { requiredSteps: [{ ...stock, group }, card, ...(cardPasses ? [] : [cash])] },
    steps: [stock, card, cash],
  };
}

test('a card approval shows nested AND/OR groups and cannot link skipped cash to a later report', () => {
  const { previousStepTree, renderPrevious } = compiled.exports;
  const { approval, steps } = approvalFixture(true);
  const [root] = previousStepTree(approval, steps);
  assert.equal(root.op, 'and');
  assert.equal(root.children[1].op, 'or');
  const [card, cash] = root.children[1].children;
  assert.equal(card.target, steps[1]);
  assert.equal(cash.target, undefined);
  const html = renderPrevious(approval, steps);
  assert.match(html, /Previous Steps.*Both requirements met.*Stock.*Only one needs to succeed.*Met by Card.*Card.*Cash.*Not checked/);
  const toggles = [...html.matchAll(/aria-expanded="true" aria-controls="([^"]+)"/g)];
  assert.equal(toggles.length, 2);
  assert.notEqual(toggles[0][1], toggles[1][1]);
  for (const [, id] of toggles) assert.ok(html.includes(`<div id="${id}"`));
  assert.equal(html.match(/disabled=""/g)?.length, 1);
});

test('cash satisfies the payment group and the failed card remains clickable', () => {
  const { previousStepTree, renderPrevious } = compiled.exports;
  const { approval, steps } = approvalFixture(false);
  const [root] = previousStepTree(approval, steps);
  const payment = root.children[1];
  assert.equal(payment.result, true);
  assert.deepEqual(payment.children.map(row => row.target), steps.slice(1));
  const html = renderPrevious(approval, steps);
  assert.match(html, /Both requirements met.*Only one needs to succeed.*Met by Cash.*Card.*failed.*Cash.*Succeeded/);
  assert.doesNotMatch(html, /disabled|Not checked|Not met|Met by Card/);
});

test('a failed group shows the unmet condition and never credits an alternative', () => {
  const { approval, steps } = approvalFixture(false);
  const root = approval.requiredSteps[0].group;
  root.result = root.children[1].result = root.children[1].children[1].result = false;
  approval.requiredSteps[2].status = 'failed';
  const html = compiled.exports.renderPrevious(approval, steps);
  assert.match(html, /Not all requirements met.*Only one needs to succeed.*Not met/);
  assert.doesNotMatch(html, /Met by/);
});

test('a single OR group explains recorded steps without implying the step succeeded', () => {
  const group = { op: 'or', result: true, children: [
    { op: 'has', stepName: 'Card', result: true },
    { op: 'has', stepName: 'Cash' },
  ] };
  const report = { stepName: 'Card', idempotencyKey: 'c1', condition: 'has', status: 'failed', group };
  const html = compiled.exports.renderPrevious({ requiredSteps: [report] }, [report]);
  assert.equal(html.match(/aria-expanded/g)?.length, 1);
  assert.match(html, /Only one needs to be recorded.*Met by Card.*Recorded · failed.*Cash.*Not checked/);
  assert.doesNotMatch(html, /succeed/i);
});

test('incomplete group evidence falls back to the original rows', () => {
  const { previousStepTree, previousStepRows } = compiled.exports;
  const { approval, steps } = approvalFixture(false);
  approval.requiredSteps.splice(1, 1);
  assert.deepEqual(previousStepTree(approval, steps), previousStepRows(approval, steps));
  const html = compiled.exports.renderPrevious(approval, steps);
  assert.match(html, /aria-expanded="true".*Previous Steps \(2\)/);
  assert.doesNotMatch(html, /requirements met|Met by/);
});

test('a recorded skipped step still satisfies require.has and retains its link', () => {
  const report = { stepName: 'Card', idempotencyKey: 'c1', condition: 'has', status: 'skipped' };
  const html = compiled.exports.renderPrevious({ requiredSteps: [report] }, [report]);
  assert.match(html, /Check returned true.*Recorded · skipped/);
  assert.doesNotMatch(html, /disabled/);
});

test('failed steps never show green passed rule badges; they show triggered, denied, violated, or failed', () => {
  const failedRefund = { ...step('refund_order', '100', '120'), status: 'failed' };

  // Failed step whose rule returned backend status "triggered" -> "1 triggered", not "1 passed"
  const triggeredNode = {
    id: 'step:refund_order', kind: 'step', label: 'refund_order', actual: true,
    metadata: { rules: [{ name: 'Freeze account on failed refund', rulebook: 'guards', status: 'triggered' }] },
  };
  const htmlTriggered = render({ status: 'completed', steps: [failedRefund] }, true, { hasRulebook: true, nodes: [triggeredNode], edges: [] });
  assert.match(htmlTriggered, /1 triggered/);
  assert.doesNotMatch(htmlTriggered, /1 passed/);

  // Failed step whose rule produced no violation/denial/trigger -> "Failed", not "1 passed"
  const noOutputNode = {
    id: 'step:refund_order', kind: 'step', label: 'refund_order', actual: true,
    metadata: { rules: [{ name: 'Check refund', rulebook: 'guards', status: 'passed' }] },
  };
  const htmlFailed = render({ status: 'completed', steps: [failedRefund] }, true, { hasRulebook: true, nodes: [noOutputNode], edges: [] });
  assert.match(htmlFailed, />Failed</);
  assert.doesNotMatch(htmlFailed, /1 passed/);

  // Denied rule -> "1 denied", not "1 passed"
  const deniedNode = { id: 'step:charge', kind: 'step', label: 'charge', actual: true, metadata: { rules: [{ name: 'Limit', rulebook: 'guards', status: 'denied', denialCount: 1 }] } };
  const htmlDenied = render({ status: 'completed', steps: [step('charge', '100', '120')] }, true, { hasRulebook: true, nodes: [deniedNode], edges: [] });
  assert.match(htmlDenied, /1 denied/);
  assert.doesNotMatch(htmlDenied, /1 passed/);
});
