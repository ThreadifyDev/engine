import assert from 'node:assert/strict';
import test from 'node:test';
import { build } from 'esbuild';
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';

globalThis.window = { location: { origin: 'https://threadify.test', protocol: 'https:', host: 'threadify.test' } };
globalThis.localStorage = { getItem: () => null, setItem() {}, removeItem() {} };

const output = await build({
  stdin: {
    contents: `import React from 'react';
      import { MemoryRouter } from 'react-router';
      import { renderToStaticMarkup } from 'react-dom/server';
      import { NangoConnectorView } from './app/components/settings/NangoConnectorTab';
      import { ConnectorProvidersView } from './app/components/settings/ConnectorProvidersTab';
      import { api } from './app/lib/api';
      export { api };
      export const render = props => renderToStaticMarkup(React.createElement(MemoryRouter, null, React.createElement(NangoConnectorView, props)));
      export const renderProviders = props => renderToStaticMarkup(React.createElement(MemoryRouter, null, React.createElement(ConnectorProvidersView, props)));`,
    resolveDir: fileURLToPath(new URL('..', import.meta.url)),
  }, bundle: true, write: false, format: 'cjs', packages: 'external', platform: 'node', jsx: 'automatic',
});
const compiled = { exports: {} };
new Function('require', 'module', 'exports', output.outputFiles[0].text)(createRequire(import.meta.url), compiled, compiled.exports);
const { api, render, renderProviders } = compiled.exports;

const status = { connected: true, can_manage: true, team: { id: 't1', slug: 'payments', name: 'Payments', isDefault: false }, baseUrl: 'https://api.nango.dev', hasSecretKey: true, hasWebhookSigningKey: true, webhooksEnabled: true, webhookUrl: 'https://threadify.test/v1/webhooks/nango/payments' };
const props = { status, input: { baseUrl: status.baseUrl, secretKey: '', webhookSigningKey: '', webhooksEnabled: true }, busy: false, onChange() {}, onSave() {}, onTest() {}, onDisconnect() {} };

test('Nango settings expose separate secret fields and team-specific webhook setup', () => {
  const html = render(props);
  assert.equal((html.match(/type="password"/g) || []).length, 2);
  assert.match(html, /Save configuration/);
  assert.match(html, /Test saved connection/);
  assert.match(html, /webhooks\/nango\/payments/);
  assert.match(html, /nango\.forward/);
  assert.match(html, /ctx\.nango/);
  assert.match(html, /Saved — leave blank to keep/);
});

test('Nango readers cannot edit credentials or disconnect', () => {
  const html = render({ ...props, status: { ...status, can_manage: false } });
  assert.doesNotMatch(html, /type="password"|Save configuration|Disconnect/);
  assert.match(html, /fieldset disabled/);
  assert.match(html, /Test saved connection/);
});

test('Provider catalog respects independent connector permissions', () => {
  const html = renderProviders({ fusedStatus: null, nangoStatus: status, canFused: false, canNango: true, teams: [status.team], selectedTeam: 'payments', onSelectTeam() {} });
  assert.match(html, /providers\/nango\?team=payments/);
  assert.match(html, /Manage Nango/);
  assert.doesNotMatch(html, /providers\/fused|Coming soon/);
});

test('Nango mutations retain explicit team scope', async () => {
  const calls = [];
  const original = api.request;
  api.request = async (path, options) => { calls.push({ path, options }); return {}; };
  try {
    await api.saveNangoConnection({ ...props.input, team: 'payments' });
    await api.testNangoConnection('payments');
    await api.disconnectNango('payments');
  } finally { api.request = original; }
  assert.equal(JSON.parse(calls[0].options.body).team, 'payments');
  assert.equal(calls[1].path, '/connectors/nango/test?team=payments');
  assert.equal(calls[2].path, '/connectors/nango?team=payments');
  assert.equal(calls[2].options.method, 'DELETE');
});
