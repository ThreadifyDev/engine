import assert from 'node:assert/strict';
import test from 'node:test';
import { build } from 'esbuild';
import { fileURLToPath } from 'node:url';
import { createRequire } from 'node:module';

const output = await build({ stdin: { contents: `
export * from './app/components/agent/chat-cards';
export { finalResponseText } from './app/components/agent/response-text';
export { formatDraft } from './app/components/agent/format-draft';
export { executeFrontendTool } from './app/components/agent/client-tools';
export { default as ArtifactNavigator } from './app/components/processes/ArtifactNavigator';
export { default as RuleList } from './app/components/rulebooks/RuleList';
export { default as AgentActivity } from './app/components/agent/AgentActivity';
export { processActivity } from './app/components/agent/process-activity';
export { ProcessActivityDetails } from './app/components/agent/AgentActivity';
export { activitySteps, toolResult, completedToolActivities } from './app/components/agent/tool-activity';
export { default as AgentMarkdown } from './app/components/agent/AgentMarkdown';
export { default as ChatCardView } from './app/components/agent/ChatCardView';
export { createElement } from 'react';
export { renderToStaticMarkup } from 'react-dom/server';
`, resolveDir: fileURLToPath(new URL('..', import.meta.url)) }, bundle: true, write: false, format: 'cjs', platform: 'node', external: ['react', 'react-dom', 'react-dom/server', 'react/jsx-runtime'], define: { 'import.meta.env.PROD': 'false' } });
const compiled = { exports: {} };
new Function('require', 'module', 'exports', output.outputFiles[0].text)(createRequire(import.meta.url), compiled, compiled.exports);
const { AgentActivity, ProcessActivityDetails, activitySteps, processActivity, toolResult, completedToolActivities, questionSpec, waitForAnswer, draftProfileView, executeFrontendTool, AgentMarkdown, ChatCardView, createElement, renderToStaticMarkup, finalResponseText, formatDraft } = compiled.exports;
const call = (name, args) => ({ id: 'card-1', callId: 'call-1', name, arguments: args });
const signal = () => new AbortController().signal;

test('question cards validate bounded choices and always support free text', () => {
  assert.deepEqual(questionSpec({ question: 'Which route?', options: null }), { question: 'Which route?', options: [], multiple: false });
  for (const args of [{ question: '' }, { question: 'Choose', options: ['same', ' same '] }, { question: 'Choose', options: [123] }, { question: 'Choose', multiple: 'yes' }]) assert.throws(() => questionSpec(args));
  const card = { id: 'q', type: 'question', ...questionSpec({ question: 'Which route?', options: ['Jira', 'Docs'] }), status: 'pending' };
  const html = renderToStaticMarkup(createElement(ChatCardView, { card, answer() {}, edit() {} }));
  assert.match(html, /type="radio"/);
  assert.match(html, /Or add your own answer/);
  assert.match(html, /Send answer/);
  assert.doesNotMatch(html, /checked=""/);
});

test('question tool suspends until explicit answer and cancels without continuing', async () => {
  let answer, completed = false;
  const pending = executeFrontendTool(call('ask_question', { question: 'Approval required?', options: ['Yes', 'No'] }), {
    askQuestion: () => waitForAnswer(signal(), submit => { answer = submit; }),
  }, signal()).then(value => { completed = true; return value; });
  await Promise.resolve();
  assert.equal(completed, false);
  answer('No, below £20');
  assert.deepEqual(await pending, { ok: true, answer: 'No, below £20' });
  const controller = new AbortController();
  const cancelled = waitForAnswer(controller.signal, () => {});
  controller.abort();
  await assert.rejects(cancelled, { name: 'AbortError' });
});

test('preview tool returns compiler errors without claiming a preview succeeded', async () => {
  let called = false;
  const host = { previewDraft: async () => { called = true; throw new Error('Invalid source'); } };
  assert.equal((await executeFrontendTool(call('preview_draft', { kind: 'jsx', source: 'x' }), host, signal())).ok, false);
  assert.equal(called, false);
  assert.deepEqual(await executeFrontendTool(call('preview_draft', { kind: 'rulebook', source: 'bad' }), host, signal()), { ok: false, error: 'Invalid source' });
  const result = await executeFrontendTool(call('preview_draft', { kind: 'profile', source: 'source' }), { previewDraft: async () => ({ kind: 'profile' }) }, signal());
  assert.equal(result.saved, false);
  assert.equal(result.published, false);
});

test('profile draft uses shared renderer with metric key bindings and no fabricated data', () => {
  const preview = { kind: 'profile', definition: { slug: 'customer', name: 'Customer', refs: ['customer_id'], metrics: [{ key: 'volume', label: 'Volume' }], overview: { schemaVersion: 1, title: 'Health', description: '', range: '30d', columns: 1, blocks: [{ id: 'volume', source: 'metric', metricKey: 'volume', title: '', display: 'line' }] } } };
  assert.deepEqual(draftProfileView(preview).blocks[0], { id: 'volume', source: 'configuredMetric', title: 'Volume', metricId: 'volume', display: 'line' });
  const html = renderToStaticMarkup(createElement(ChatCardView, { card: { id: 'p', type: 'draft', kind: 'profile', source: 'source', preview, revision: 0 }, answer() {}, edit() {} }));
  assert.match(html, /Health/);
  assert.match(html, /line chart layout, awaiting data/);
  assert.match(html, /no live data/);
  assert.match(html, />Code<\/button>/);
  assert.doesNotMatch(html, /<textarea/);
});

test('final replies exclude cumulative narration from earlier tool boundaries', () => {
  const message = text => ({ type: 'message', role: 'assistant', agent: 'threadify_agent', content: [{ type: 'output_text', text }] });
  const output = [message('Checking.'), { type: 'tool_call' }, message('Showing drafts.'), { type: 'tool_result' }, { type: 'thinking', content: [{ text: 'Private' }] }, { ...message('Specialist work'), agent: 'specialist' }, message('Ready.')];
  assert.equal(finalResponseText('Checking.Showing drafts.Ready.', output), 'Ready.');
  assert.equal(finalResponseText('Ready.', undefined), 'Ready.');
  assert.equal(finalResponseText('Ready.', []), 'Ready.');
  assert.equal(finalResponseText('Earlier progress', [message('Earlier progress'), { type: 'tool_result' }]), '');
});

test('agent markdown renders tables and does not execute generated HTML', () => {
  const html = renderToStaticMarkup(createElement(AgentMarkdown, { text: '| Jira result | Next action |\n| --- | --- |\n| Found | Stop |\n\n<script>alert(1)</script>' }));
  assert.match(html, /<table/);
  assert.match(html, /<th>Jira result<\/th>/);
  assert.doesNotMatch(html, /<script>/);
});

test('TypeScript drafts format consistently without executing code or accepting invalid syntax', async () => {
  const source = 'import{rulebook,buildRule}from"@threadify/rules";export default rulebook("demo",[buildRule("Review",{on:"review_completed",check(){throw new Error("do not execute")}})]);';
  const formatted = await formatDraft(source);
  assert.match(formatted, /import \{ rulebook, buildRule \} from "@threadify\/rules";/);
  assert.match(formatted, /\n  buildRule\("Review", \{/);
  assert.match(formatted, /\n    check\(\) \{\n      throw new Error\("do not execute"\);/);
  assert.equal(await formatDraft(formatted), formatted);
  assert.match(await formatDraft('const label:string="Customers";'), /const label: string = "Customers";/);
  await assert.rejects(formatDraft('export default {'), /expected|unexpected/i);
});

test('an answered question retains the answer and shows continuation even with no text deltas', () => {
  const card = { id: 'q', type: 'question', question: 'What if GCP has no answer?', options: ['Escalate'], multiple: false, status: 'answered', answer: 'Escalate to a human' };
  const answer = renderToStaticMarkup(createElement(ChatCardView, { card, answer() {}, edit() {} }));
  assert.match(answer, /Answer sent/);
  assert.match(answer, /Escalate to a human/);
  assert.doesNotMatch(answer, /Send answer|<fieldset|<textarea/);
  const message = { id: 'reply', role: 'assistant', text: '', cards: [card], phase: 'continuing', continuingFrom: 'ask_question', tools: [{ id: 'q', name: 'ask_question', status: 'completed' }] };
  const progress = renderToStaticMarkup(createElement(AgentActivity, { message }));
  assert.match(progress, /Continuing with your answer/);
  assert.match(progress, /role="status"/);
  assert.match(progress, /View steps/);
  assert.doesNotMatch(progress, /activities|<summary/);
  const completed = renderToStaticMarkup(createElement(AgentActivity, { message: { ...message, phase: 'completed' } }));
  assert.doesNotMatch(completed, /Continuing with your answer|animate-spin|role="status"/);
  const waiting = renderToStaticMarkup(createElement(AgentActivity, { message: { ...message, phase: 'waiting' } }));
  assert.match(waiting, /Waiting for your answer/);
  assert.doesNotMatch(waiting, /animate-spin/);
});

test('continuations show server steps without duplicating client actions or exposing private output', () => {
  const prior = [{ id: 'server-1', name: 'get_process_design', status: 'completed' }, { id: 'client:q', name: 'ask_question', status: 'completed' }];
  const output = [
    { type: 'tool_result', callId: 'server-1', name: 'get_process_design', output: {} },
    { type: 'tool_result', callId: 'model-q', name: 'ask_question', output: { answer: 'PRIVATE' } },
    { type: 'tool_result', callId: 'server-2', name: 'revise_process_design', output: { status: 'revised', source: 'PRIVATE' } },
    { type: 'thinking', text: 'PRIVATE' },
    { type: 'tool_result', callId: 'nested', name: 'specialist', agent: 'specialist', output: 'PRIVATE' },
  ];
  const tools = completedToolActivities(prior, output);
  assert.equal(tools.length, 3);
  assert.equal(tools[2].name, 'revise_process_design');
  assert.doesNotMatch(JSON.stringify(tools), /PRIVATE|nested/);
  assert.deepEqual(completedToolActivities(tools, output), tools);
  assert.equal(completedToolActivities([], [{ type: 'tool_result', callId: 'failed', name: 'revise_process_design', output: { status: 'error' } }])[0].status, 'failed');
});

test('live progress shows writing, correction, review and an unconfirmed save without exposing results', () => {
  const author = { role: 'rulebook', label: 'Draft order_check', status: 'running', result: { source: 'PRIVATE' } };
  const review = { role: 'review_artifact', label: 'Review order_check', status: 'queued' };
  const run = { phase: 'generation', status: 'running', tasks: [author, review] };
  assert.equal(processActivity(run).label, 'Writing the rulebook');
  author.repairAttempt = 1;
  assert.match(processActivity(run).detail, /attempt 1 of 2/);
  author.status = 'completed';
  review.status = 'running';
  const progress = processActivity(run);
  assert.equal(progress.label, 'Reviewing order check');
  const card = renderToStaticMarkup(createElement(ProcessActivityDetails, { progress }));
  assert.match(card, /1 of 2 steps done/);
  assert.match(card, /width:50%/);
  assert.doesNotMatch(JSON.stringify(progress), /PRIVATE/);
  review.status = 'completed';
  assert.match(processActivity(run).label, /Saving/);
  run.status = 'completed';
  assert.equal(processActivity(run).label, 'Drafts saved');
});

test('analysis shows parallel activity and failed steps by their public labels', () => {
  const run = { phase: 'analysis', status: 'running', tasks: ['Policies', 'Handoffs'].map(label => ({ label, status: 'running' })) };
  assert.match(processActivity(run).label, /2 steps running in parallel/);
  assert.match(processActivity(run).detail, /Policies.*Handoffs/);
  run.tasks[0].status = 'failed';
  assert.equal(processActivity(run).detail, 'Policies');
});

test('generation waves share one timeline entry and only confirmed saves claim completion', () => {
  const name = 'generate_process_resources';
  const first = toolResult('first', name, { status: 'in_progress', design_id: 'one' });
  const second = { id: 'second', name, status: 'running', designId: 'one' };
  assert.equal(first.status, 'partial');
  assert.deepEqual(activitySteps([first, second]), [second]);
  assert.equal(activitySteps([first, { ...second, designId: 'two' }]).length, 2);
  const results = completedToolActivities([first, second], [{
    type: 'tool_result', name, callId: 'second', output: { status: 'error', message: 'PRIVATE' },
  }]);
  const render = tools => renderToStaticMarkup(createElement(AgentActivity, {
    message: { phase: 'completed', tools, id: 'turn' }, expanded: true,
  }));
  const failed = render(results);
  assert.doesNotMatch(failed, /PRIVATE|Drafts saved|Drafts prepared/);
  assert.match(failed, /Needs attention/);
  assert.equal((failed.match(/Draft generation/g) || []).length, 1);
  const ready = toolResult('done', name, { status: 'resources_ready_for_review', design_id: 'one' });
  assert.match(render([first, ready]), /Drafts saved for review/);
});

test('file navigation exposes named destinations and selects by ID even across similar files', () => {
  const artifacts = ['checkout_quality', 'payment_compliance', 'warehouse_shipping'].map((name, index) =>
    ({ id: 'file-' + index, name, kind: 'rulebook', area: ['Checkout', 'Finance', 'Warehouse'][index] }));
  const nav = files => renderToStaticMarkup(createElement(compiled.exports.ArtifactNavigator, {
    artifacts: files, selectedId: 'file-1', onSelect() {},
  }));
  const html = nav(artifacts);
  assert.match(html, /Checkout Quality/);
  assert.match(html, /Warehouse Shipping/);
  assert.match(html, /aria-current="true" title="payment_compliance.rulebook.ts"/);
  assert.equal((html.match(/aria-current/g) ?? []).length, 1);
  const large = nav([...artifacts, { id: 'four', name: 'returns', kind: 'job' }, { id: 'five', name: 'customer', kind: 'profile' }]);
  assert.match(large, /<option value="file-1" selected="">Payment Compliance/);
  assert.match(large, /Customer · profile/);
});

test('rule review opens the first rule and keeps each other rule selectable by name', () => {
  const rules = [
    { name: 'Missing customer', severity: 'major', on: ['order_submitted'], description: 'Check customer identity.' },
    { name: 'Invalid amount', severity: 'major', on: ['payment_captured'], description: 'Check the total.' },
  ];
  const render = expandable => renderToStaticMarkup(createElement(compiled.exports.RuleList, { rules, expandable }));
  const html = render(true);
  assert.match(html, /aria-expanded="true".*Missing customer.*order_submitted/);
  assert.match(html, /aria-expanded="false".*Invalid amount/);
  assert.doesNotMatch(html, /Check the total/);
  assert.match(render(false), /Check the total/);
});
