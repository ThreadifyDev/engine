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
      import { executionRules, threadView } from './app/components/thread/execution';
      export * from './app/components/thread/execution';
      export { graphqlClient } from './app/lib/graphql';
      export const render = (thread, show = true, flow, search = '') => {
        const {live} = threadView(new URLSearchParams(search), thread.status === 'active');
        return renderToStaticMarkup(<>
          <SequenceView thread={thread} rules={executionRules(thread, flow)} showRules={show}
            live={live} flow={show ? flow : undefined} />
          {show && <SequenceRuleStatus thread={thread} live={live} />}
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
  const history = render(thread, true, undefined, 'live=0');
  const current = render(thread);
  for (const html of [history,current]) {
    assert.equal((html.match(/class="sequence-view /g) ?? []).length, 1);
    assert.match(html,/Execution sequence.*role="switch".*Live/);
    assert.match(html,/\+80 ms.*Authorize/);
  }
  assert.match(history,/aria-checked="false".*Checkout/);
  assert.match(current,/aria-checked="true".*Last result/);
  assert.doesNotMatch(current,/Checkout|Reserve/);
});

test('ending an active thread restores every step and hides live controls even on a live link', () => {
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

test('live tracks concurrent calls and the latest result by finish time, including ties', () => {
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
  assert.doesNotMatch(html,/Risk|Reserve|Overlapped with|Required next/);
});

test('large groups of active calls keep separate keys and a bounded preview without a rulebook', () => {
  const steps = Array.from({length:500}, (_, i) => step('Pick', '030', undefined, 'sku-' + i));
  const html = live({status:'active',steps});
  assert.equal((html.match(/class="sequence-step /g) ?? []).length, 4);
  assert.match(html,/sku-0.*sku-3.*Show 496 more with the same start/);
  assert.doesNotMatch(html,/Required next|Last result|expected steps/);
});

test('live names the rule source only when known and immediately clears a satisfied requirement', () => {
  const next = {...strict,rulebook:'checkout',steps:['Capture']};
  const thread = {status:'active',rulebookName:'checkout',rulebookVersion:3,steps:[pay,risk,stock],nextSteps:[next]};
  const check = {rulebook:'checkout',name:'Settle',trigger:'on',status:'passed'};
  const node = {kind:'step',label:'Risk',actual:true,expected:true,metadata:{rules:[check]}};
  const flow = {hasRulebook:true,nodes:[node,{kind:'step',label:'Capture',expected:true}],nextSteps:[next]};
  const html = live(thread,flow);
  assert.match(html,/1 of 2 expected steps reached/);
  assert.match(html,/Authorize.*Last result.*No steps are running/);
  assert.match(html,/Required next.*Capture.*After <strong>Risk/);
  assert.match(html,/href="\/u\/rulebooks\/by-name\/checkout\?version=3" target="_blank"/);
  assert.doesNotMatch(live(thread),/After <strong>/);
  assert.doesNotMatch(live(thread,{...flow,nodes:[node,{...node,label:'Reserve'}]}),/After <strong>/);
  const cleared = live({...thread,nextSteps:[]}, flow);
  assert.doesNotMatch(cleared,/Required next|Settle/);
  assert.match(cleared,/no pending next step/);
});

test('history contains recorded attempts and no outstanding requirements, even before the first step', () => {
  const thread = { status:'active',steps:[],nextSteps:[strict],denials:[{step:'Dispatch',count:2}] };
  const html = render(thread,true,undefined,'live=0');
  assert.match(html,/Waiting for the first step/);
  assert.match(html,/2 denied attempts/);
  assert.doesNotMatch(html,/sequence-step|Required next|Capture|Settle/);
  assert.doesNotMatch(render(thread,false,undefined,'live=0'),/denied attempts/);
  const current = live(thread);
  assert.match(current,/Required next/);
  assert.match(current,/>OR</);
  assert.match(current,/Choose a payment outcome/);
  assert.doesNotMatch(current,/denied attempts/);
  const concise = render(thread,false,undefined,'live=1');
  assert.match(concise,/Waiting for Capture or Refund/);
  assert.doesNotMatch(concise,/Choose a payment outcome|Settle/);
  assert.doesNotMatch(live({...thread,status:'completed'}),/Required next|Waiting for|Running now/);
});

test('strict requirements are conjunctive, guidance optional and current timers only appear in Live', () => {
  const thread = {status:'active',steps:[pay],nextSteps:[strict,{...strict,steps:['Capture']},{mode:'$threadify.guided',steps:['Call']} ]};
  const timers = [{status:'pending',rule:'Deadline',deadlineAt:iso('200')},{status:'cancelled',rule:'Old timer'}];
  const flow = {timers, nodes:[]};
  const html = live(thread,flow);
  assert.match(html,/every strict rule/);
  assert.match(html,/Suggested next/);
  assert.match(html,/Deadline/);
  assert.doesNotMatch(html,/Old timer/);
  assert.doesNotMatch(render(thread,true,flow,'live=0'),/Deadline|Suggested next|Required next/);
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
    assert.equal(first.step.stepName,'Authorize');
    assert.equal(second.nextSteps, undefined);
    assert.match(queries[0],/nextSteps \{ steps mode reason rule rulebook setAt \}/);
    assert.doesNotMatch(queries[1],/nextSteps/);
  } finally {
    Object.assign(globalThis,saved);
  }
});
