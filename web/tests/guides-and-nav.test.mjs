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
      import SideNav from './app/components/SideNav';
      import ThreadsGettingStarted from './app/components/thread/ThreadsGettingStarted';
      import ThreadsSdkGuide, { TriggerOnlyStepGuide } from './app/components/thread/ThreadsSdkGuide';
      import ProfileGettingStarted from './app/components/profiles/ProfileGettingStarted';
      import ProfileCliGuide from './app/components/profiles/ProfileCliGuide';
      import DashboardSetupGuides from './app/components/dashboard/DashboardSetupGuides';
      import RulebookGettingStarted from './app/components/rulebooks/RulebookGettingStarted';
      import { AgentStateContext } from './app/components/agent/agent-context';
      import GettingStarted from './app/routes/u.getting-started';
      import { DOCS_URL } from './app/components/GettingStartedGuide';
      export { DOCS_URL };
      const wrap = el => renderToStaticMarkup(React.createElement(MemoryRouter, { initialEntries: ['/u/dashboard'] }, el));
      export const renderSideNav = props => wrap(React.createElement(SideNav, props));
      export const renderGettingStarted = () => wrap(React.createElement(AgentStateContext.Provider,
        { value: { isOpen: false } }, React.createElement(GettingStarted)));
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
  renderGettingStarted,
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
  assert.match(html, /Threadify Skills/);
  assert.match(html, /\/u\/connectors\?tab=opentelemetry/);
});

test('onboarding defaults to the SDK and offers CLI Agent and Skills as alternative tabs', () => {
  const html = renderGettingStarted();
  const methods = html.match(/role="tablist" aria-label="Setup method"[\s\S]*?<\/div>/)?.[0] ?? '';
  assert.equal((methods.match(/role="tab"/g) ?? []).length, 3);
  assert.match(methods, /aria-selected="true"[^>]*>.*SDK/);
  assert.match(methods, /Threadify CLI Agent/);
  assert.match(methods, /Threadify Skills/);
  assert.match(html, /role="tabpanel" aria-label="SDK"/);
  assert.doesNotMatch(html, /threadify agent &quot;|threadify skills install/);
});

test('setup commands stay inside the existing guides until opened', () => {
  for (const render of [renderDashboardSetupGuides, renderThreadsGettingStarted, renderRulebookGettingStarted]) {
    const html = render();
    assert.match(html, /CLI Agent/);
    assert.match(html, /Skills/);
    assert.match(html, /aria-expanded="false"/);
    assert.equal(html.match(/Show setup options/g)?.length, 1);
    assert.doesNotMatch(html, /Setup method|threadify agent &quot;|threadify skills install|Install or update the CLI/);
  }
});

test('setup copy buttons are icon-only and identify what they copy', () => {
  for (const [html, label] of [
    [renderGettingStarted(), 'Copy code'],
    [renderThreadsSdkGuide({ embedded: true }), 'Copy command'],
    [renderProfileCliGuide(), 'Copy command'],
  ]) {
    const buttons = [...html.matchAll(/<button\b([^>]*)>([\s\S]*?)<\/button>/g)]
      .filter(([, attrs]) => attrs.includes(`aria-label="${label}"`));
    assert.ok(buttons.length > 0, label);
    for (const [, attrs, content] of buttons) {
      assert.ok(attrs.includes(`title="${label}"`));
      assert.match(content, /<svg\b/);
      assert.equal(content.replace(/<[^>]+>/g, '').trim(), '');
    }
  }
});

test('the embedded SDK guide uses a language selector without a second tab bar', () => {
  const html = renderThreadsSdkGuide({ embedded: true });
  assert.match(html, /SDK language/);
  assert.match(html, /<select\b/);
  for (const language of ['javascript', 'python', 'go']) {
    assert.ok(html.includes(`<option value="${language}"`));
  }
  assert.doesNotMatch(html, /role="tab(list|panel)"/);
});

test('ThreadsSdkGuide pre-fills created API key when provided and omits key creation step', () => {
  const html = renderThreadsSdkGuide({ apiKey: 'tk_live_example', showApiKeyStep: false });
  assert.match(html, /role="tablist" aria-label="SDK language"/);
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

test('DashboardSetupGuides renders setup cards for skipped onboarding', () => {
  const html = renderDashboardSetupGuides();
  assert.match(html, /Setup &amp; CLI guides/);
  assert.match(html, /Record your first thread/);
  assert.match(html, /Create a rulebook/);
  assert.match(html, /Track entity profiles/);
  assert.ok(html.includes(DOCS_URL));
});

test('RulebookGettingStarted keeps its three-card Rulebook layout via shared guide components', () => {
  const html = renderRulebookGettingStarted();
  assert.match(html, /Create your first rulebook/);
  assert.match(html, /Use the CLI/);
  assert.match(html, /Write in the browser/);
  assert.match(html, /Use existing threads/);
});

test('trigger-only guide pairs service registration with the rule that dispatches it', () => {
  const html = renderTriggerOnlyGuide();
  assert.match(html, /triggerOnly: true/);
  assert.match(html, /steps: \[sendReceipt\]/);
  assert.match(html, /triggerStep\(&quot;send_receipt&quot;/);
  assert.match(html, /Python/);
  assert.match(html, />Go</);
});
