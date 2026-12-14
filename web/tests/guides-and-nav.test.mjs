import assert from 'node:assert/strict';
import test from 'node:test';
import { build } from 'esbuild';
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';

globalThis.window = {
  location: { origin: 'https://acme.run.threadify.dev', protocol: 'https:', host: 'acme.run.threadify.dev' },
};
globalThis.localStorage = { getItem: () => null, setItem() {}, removeItem() {} };

const output = await build({
  stdin: {
    contents: `
      import React from 'react';
      import { renderToStaticMarkup } from 'react-dom/server';
      import { MemoryRouter } from 'react-router';
      import AgentSidebar from './app/components/agent/AgentSidebar';
      import SideNav from './app/components/SideNav';
      import ThreadsGettingStarted from './app/components/thread/ThreadsGettingStarted';
      import ThreadsSdkGuide, { TriggerOnlyStepGuide } from './app/components/thread/ThreadsSdkGuide';
      import ProfileGettingStarted from './app/components/profiles/ProfileGettingStarted';
      import ProfileCliGuide from './app/components/profiles/ProfileCliGuide';
      import DashboardSetupGuides from './app/components/dashboard/DashboardSetupGuides';
      import RulebookGettingStarted from './app/components/rulebooks/RulebookGettingStarted';
      import { DOCS_URL } from './app/components/GettingStartedGuide';
      import { AgentStateContext } from './app/components/agent/agent-context';
      export { DOCS_URL };
      const wrap = el => renderToStaticMarkup(React.createElement(MemoryRouter, { initialEntries: ['/u/dashboard'] }, el));
      export const renderSideNav = props => wrap(React.createElement(SideNav, props));
      export const renderSetup = (draft = {}, extra = {}) => wrap(React.createElement(AgentStateContext.Provider, { value: {
        agentStatus: {status: 'ready'}, messages: [], context: { title: 'Dashboard' }, processSetup: {text: '', files: [], ...draft}, ...extra
      } }, React.createElement(AgentSidebar, { isCompact: false })));
      export const renderThreadsGettingStarted = () => wrap(React.createElement(ThreadsGettingStarted));
      export const renderTriggerOnlyGuide = () => wrap(React.createElement(TriggerOnlyStepGuide));
      export const renderThreadsSdkGuide = props => wrap(React.createElement(ThreadsSdkGuide, props));
      export const renderProfileGettingStarted = () => wrap(React.createElement(ProfileGettingStarted));
      export const renderProfileCliGuide = () => wrap(React.createElement(ProfileCliGuide));
      export const renderDashboardSetupGuides = () => wrap(React.createElement(DashboardSetupGuides));
      export const renderRulebookGettingStarted = () => wrap(React.createElement(RulebookGettingStarted, { onWriteCode() {}, hasDraft: false }));
    `,
    resolveDir: fileURLToPath(new URL('..', import.meta.url)),
  },
  bundle: true,
  write: false,
  format: 'cjs',
  packages: 'external',
  plugins: [{ name: 'defer-page-components', setup(build) {
    build.onResolve({filter: /^\.\/routes\//}, args => ({path: args.path, external: true}));
  }}],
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
  DOCS_URL,
  renderSideNav,
  renderSetup,
  renderThreadsGettingStarted,
  renderThreadsSdkGuide,
  renderTriggerOnlyGuide,
  renderProfileGettingStarted,
  renderProfileCliGuide,
  renderDashboardSetupGuides,
  renderRulebookGettingStarted,
} = compiled.exports;

test('SideNav places Dashboard first and consolidates footer utilities in an expandable menu', () => {
  const expanded = renderSideNav({ isCollapsed: false });
  assert.match(expanded, /href="https:\/\/docs\.threadify\.dev"/);
  assert.match(expanded, /Documentation/);
  assert.doesNotMatch(expanded, /Process designer|Process setup|\/u\/processes/);
  assert.match(expanded, /aria-controls="sidenav-footer-menu"/);
  assert.match(expanded, /aria-expanded="false"/);
  // Dashboard must appear before Threads in the primary navigation list.
  const navStart = expanded.indexOf('aria-label="Main"');
  const dashboardIndex = expanded.indexOf('Dashboard', navStart);
  assert.ok(dashboardIndex > navStart, 'Dashboard should be rendered inside Main nav');
  const threadsIndex = expanded.indexOf('Threads', navStart);
  if (threadsIndex !== -1) {
    assert.ok(dashboardIndex < threadsIndex, 'Dashboard should appear before Threads');
  }

  const compact = renderSideNav({ isCollapsed: true });
  assert.match(compact, /href="https:\/\/docs\.threadify\.dev"/);
  assert.match(compact, /aria-label="Documentation"/);
  assert.match(compact, /aria-label="More options"/);
  assert.match(compact, /id="sidenav-footer-menu" hidden=""/);
});

test('ThreadsGettingStarted renders Rulebook-style cards for empty threads', () => {
  const html = renderThreadsGettingStarted();
  assert.match(html, /Record your first thread/);
  assert.match(html, /Instrument with an SDK/);
  assert.match(html, /OpenTelemetry Bridge/);
  assert.match(html, /Use an AI coding agent/);
  assert.match(html, /Show SDK steps/);
  assert.match(html, /\/u\/connectors\?tab=opentelemetry/);
});

test('ThreadsSdkGuide pre-fills created API key when provided and omits key creation step', () => {
  const html = renderThreadsSdkGuide({ apiKey: 'tk_live_example', showApiKeyStep: false });
  assert.match(html, /tk_live_example/);
  assert.match(html, /npm install @threadify\/sdk/);
  assert.doesNotMatch(html, /Create an API key/);
});

test('ProfileGettingStarted and ProfileCliGuide render Rulebook-style entity profile guides', () => {
  const emptyHtml = renderProfileGettingStarted();
  assert.match(emptyHtml, /Create your first entity profile/);
  assert.match(emptyHtml, /Use the CLI/);
  assert.match(emptyHtml, /Tag threads with refs/);
  assert.match(emptyHtml, /Author with an AI agent/);
  assert.match(emptyHtml, /Show CLI steps/);

  const cliHtml = renderProfileCliGuide();
  assert.match(cliHtml, /threadify login --api-url/);
  assert.match(cliHtml, /threadify profile init customers/);
  assert.match(cliHtml, /threadify profile test/);
  assert.match(cliHtml, /threadify profile sync/);
});

test('DashboardSetupGuides renders setup cards and AI skill command for skipped onboarding', () => {
  const html = renderDashboardSetupGuides();
  assert.match(html, /Setup &amp; CLI guides/);
  assert.match(html, /Record your first thread/);
  assert.match(html, /Create a rulebook/);
  assert.match(html, /Track entity profiles/);
  assert.match(html, /threadify skills install --agent all/);
  assert.ok(html.includes(DOCS_URL));
});

test('RulebookGettingStarted keeps its three-card Rulebook layout via shared guide components', () => {
  const html = renderRulebookGettingStarted();
  assert.match(html, /Create your first rulebook/);
  assert.match(html, /Use the CLI/);
  assert.match(html, /Write in the browser/);
  assert.match(html, /Use existing threads/);
});

test('setup opens in normal chat with a first question and optional documents', () => {
  const setup = renderSetup({ files: [new File(['Steps'], 'steps.txt')] });
  assert.match(setup, /walk me through/);
  assert.match(setup, /Remove steps.txt/);
  assert.match(setup, /Resume a process/);
  assert.match(setup, /Dismiss process design skill/);
  assert.doesNotMatch(setup, /Process name|Save draft|Save and analyze/);
  assert.match(setup, /id="agent-message"/);
  assert.doesNotMatch(setup, /type="submit"[^>]*disabled=""/);
  assert.match(renderSetup(), /type="submit"[^>]*disabled=""/);
  assert.doesNotMatch(renderSetup({text:'A refund'}), /type="submit"[^>]*disabled=""/);
});

test('starting the process skill keeps the conversation visible above the next question', () => {
  const chat = renderSetup({}, { messages: [{ role: 'user', id: 'before', text: 'Map our hiring process' }] });
  assert.match(chat, /Map our hiring process.*Process design skill.*walk me through/s);
  assert.equal(chat.match(/id="agent-message"/g)?.length, 1);
  assert.doesNotMatch(chat, /Back to chat/);
});

test('resuming reopens the saved question and its choices without a second composer', () => {
  const resumed = renderSetup({ draft: { id:'draft-1', title:'Returns', intakeQuestion: {
    question: 'Who approves refunds?', options: ['Finance', 'Support'], multiple: false,
  } } });
  assert.match(resumed, /Who approves refunds/);
  assert.match(resumed, /Finance/);
  assert.match(resumed, /Support/);
  assert.match(resumed, /Send answer/);
  assert.doesNotMatch(resumed, /id="agent-message"/);
});

test('a partial upload links to the saved draft and a dirty review blocks switching', () => {
  const saved = renderSetup({ draft: {id:'draft-1'}, files:[new File(['a'], 'broken.pdf')], error: 'Invalid file' });
  assert.match(saved, /Invalid file/);
  assert.match(saved, /Retry remaining uploads/);
  assert.match(saved, /href="\/u\/processes\/draft-1"/);
  const blocked = renderSetup({}, {processReviewBlocked: true});
  assert.match(blocked, /Back to review/);
  assert.doesNotMatch(blocked, /Resume a process|id="agent-message"/);
});

test('trigger-only guide pairs service registration with the rule that dispatches it', () => {
  const html = renderTriggerOnlyGuide();
  assert.match(html, /triggerOnly: true/);
  assert.match(html, /steps: \[sendReceipt\]/);
  assert.match(html, /triggerStep\(&quot;send_receipt&quot;/);
  assert.match(html, /Python/);
  assert.match(html, />Go</);
});
