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
      import { MemoryRouter } from 'react-router';
      import { renderToStaticMarkup } from 'react-dom/server';
      import { FusedConnectorView } from './app/components/settings/FusedConnectorTab';
      import { ConnectorProvidersView } from './app/components/settings/ConnectorProvidersTab';
      import { WebhookHandlersView } from './app/components/settings/WebhookHandlersTab';
      import { SearchableSelect, filterSearchableOptions } from './app/components/SearchableSelect';
      import { api } from './app/lib/api';
      export { api, filterSearchableOptions };
      export const renderFusedView = props => renderToStaticMarkup(React.createElement(FusedConnectorView, props));
      export const renderProvidersView = props => renderToStaticMarkup(React.createElement(MemoryRouter, null, React.createElement(ConnectorProvidersView, props)));
      export const renderWebhooksView = props => renderToStaticMarkup(React.createElement(WebhookHandlersView, props));
      export const renderSearchableSelect = props => renderToStaticMarkup(React.createElement(SearchableSelect, props));
    `,
    resolveDir: fileURLToPath(new URL('..', import.meta.url)),
  },
  bundle: true,
  write: false,
  format: 'cjs',
  packages: 'external',
  platform: 'node',
  jsx: 'automatic',
});

const compiled = { exports: {} };
new Function('require', 'module', 'exports', output.outputFiles[0].text)(
  createRequire(import.meta.url),
  compiled,
  compiled.exports,
);
const { api, renderFusedView, renderProvidersView, renderWebhooksView, renderSearchableSelect, filterSearchableOptions } = compiled.exports;

const baseProps = {
  mappings: [],
  teams: [
    { id: 't-def', name: 'Default', slug: 'default', isDefault: true },
    { id: 't-pay', name: 'Payments', slug: 'payments', isDefault: false },
  ],
  selectedTeam: 'default',
  onSelectTeam() {},
  connectMode: 'oauth',
  onConnectModeChange() {},
  oauthEngineUrl: 'https://fused.example.test',
  onOauthEngineUrlChange() {},
  oauthClientId: '',
  onOauthClientIdChange() {},
  oauthClientSecret: '',
  onOauthClientSecretChange() {},
  onStartOAuth() {},
  availableApps: [],
  availableVersions: [],
  selectedFamilyId: '',
  onSelectFamilyId() {},
  selectedVersionId: '',
  onSelectVersionId() {},
  onConfirmAppSelection() {},
  directEngineUrl: '',
  onDirectEngineUrlChange() {},
  directAppName: '',
  onDirectAppNameChange() {},
  directVersionId: '',
  onDirectVersionIdChange() {},
  directVersionLabel: '',
  onDirectVersionLabelChange() {},
  directExecutionToken: '',
  onDirectExecutionTokenChange() {},
  directGrpcUrl: '',
  onDirectGrpcUrlChange() {},
  directWebhooksEnabled: true,
  onDirectWebhooksEnabledChange() {},
  onSaveDirect() {},
  switchVersionId: '',
  onSwitchVersionIdChange() {},
  switchVersionLabel: '',
  onSwitchVersionLabelChange() {},
  onSwitchVersion() {},
  onToggleWebhooks() {},
  onTestConnection() {},
  onDisconnect() {},
};

test('FusedConnectorView renders OAuth and Direct Token modes when disconnected', () => {
  const disconnectedStatus = {
    connected: false,
    can_manage: true,
    team: { id: 't-def', name: 'Default', slug: 'default', isDefault: true },
    hasExecutionToken: false,
    oauthLinked: false,
    webhooksEnabled: false,
    hasWebhookSecret: false,
    operations: [],
    operationCount: 0,
    eventMappingsCount: 0,
  };

  const oauthHtml = renderFusedView({ ...baseProps, status: disconnectedStatus, connectMode: 'oauth' });
  assert.match(oauthHtml, /Connect with Fused OAuth/);
  assert.match(oauthHtml, /Connect with App ID &amp; Execution Token/);
  assert.match(oauthHtml, /Sign in to Fused/);
  assert.match(oauthHtml, /POST \/oauth\/register/);
  assert.doesNotMatch(oauthHtml, /disabled=""[^>]*>Sign in to Fused/);
  assert.match(oauthHtml, /Team scope/);

  const directHtml = renderFusedView({ ...baseProps, status: disconnectedStatus, connectMode: 'direct' });
  assert.match(directHtml, /Fused Execution Token/);
  assert.match(directHtml, /Save Fused Connection/);
});

test('the one-time webhook secret can only be copied by the matching team manager', () => {
  const team = baseProps.teams[0];
  const status = { team, can_manage: true, oauthLinked: true, hasWebhookSecret: true };
  const webhookSecret = { teamId: team.id, value: 'one-time-secret-value' };
  const html = renderFusedView({ ...baseProps, status, webhookSecret });
  assert.match(html, /Copy signing secret/);
  assert.doesNotMatch(html, /one-time-secret-value/);
  assert.doesNotMatch(renderFusedView({ ...baseProps, status }), /Copy signing secret/);
  for (const changed of [{ can_manage: false }, { team: baseProps.teams[1] }]) {
    assert.doesNotMatch(renderFusedView({ ...baseProps, status: { ...status, ...changed }, webhookSecret }), /Copy signing secret/);
  }
});

test('FusedConnectorView renders decluttered connected bar with Actions dropdown, operations, and read-only @threadify/webhooks handlers', () => {
  const connectedStatus = {
    connected: true,
    can_manage: true,
    team: { id: 't-pay', name: 'Payments', slug: 'payments', isDefault: false },
    engineUrl: 'https://fused.example.test',
    appName: 'billing-sdk',
    appFamilyId: 'aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa',
    activeVersionId: '11111111-1111-1111-1111-111111111111',
    activeVersionLabel: '1.1.0',
    hasExecutionToken: true,
    executionTokenPreview: 'fsk_••••••••9999',
    oauthLinked: true,
    webhooksEnabled: true,
    hasWebhookSecret: true,
    webhookEndpointUrl: 'https://acme.run.threadify.dev/v1/webhooks/fused/payments',
    operations: [
      {
        name: 'createChatCompletion',
        kind: 'physical',
        inputFields: ['_headers', 'messages', 'model', 'temperature', 'tools', 'top_p', 'max_tokens', 'stream'],
      },
    ],
    operationCount: 1,
    services: [
      {
        serviceId: 'svc-stripe-1',
        service: 'stripe',
        serviceName: 'Stripe',
        endpointCount: 3,
        webhookCount: 2,
        webhooks: ['charge.disputed', 'charge.succeeded'],
      },
    ],
    webhooks: [
      { service: 'stripe', serviceName: 'Stripe', event: 'charge.disputed' },
      { service: 'stripe', serviceName: 'Stripe', event: 'charge.succeeded' },
    ],
    webhookCount: 2,
    webhookHandlers: [
      {
        id: 'wh-1',
        name: 'stripe-charges',
        enabled: true,
        latestVersion: 2,
        liveVersion: 2,
        events: ['stripe.charge.disputed', 'stripe.charge.succeeded'],
        declaredSteps: ['charge_disputed', 'charge_succeeded'],
      },
    ],
    webhookHandlersCount: 1,
    eventMappingsCount: 1,
    lastHealthStatus: 'healthy',
  };

  const html = renderFusedView({
    ...baseProps,
    status: connectedStatus,
    onToggleWebhookHandler() {},
  });

  assert.match(html, /billing-sdk/);
  assert.match(html, /v1\.1\.0/);
  assert.match(html, /fsk_••••••••9999/);
  assert.match(html, /Stripe/);
  // Standard Actions menu dropdown button
  assert.match(html, /aria-haspopup="menu"/);
  assert.match(html, /aria-label="Fused connection actions"/);
  assert.match(html, />Actions</);
  // Operations strip _headers, collapse >5 inputs, and offer icon-only copy
  assert.match(html, /createChatCompletion/);
  assert.doesNotMatch(html, /_headers/);
  assert.match(html, /\+2 more/);
  assert.match(html, /aria-label="Copy ctx\.fused\(&quot;createChatCompletion&quot;\) call"/);
  // Compact link to the inbound webhooks page under Connectors (no UI form builder!)
  assert.match(html, /Inbound Webhooks \(1 synced\)/);
  assert.match(html, /2 available on this Fused App/);
  assert.match(html, /href="\/u\/connectors\/webhooks(\?team=[^"]+)?"/);
  // Minimal 1-line CLI hint bar for both TypeScript SDKs
  assert.match(html, /threadify job init/);
  assert.match(html, /threadify webhook init/);
  assert.doesNotMatch(html, /threadify job setup/);
  assert.doesNotMatch(html, /threadify fused init/);
  assert.doesNotMatch(html, /Save your inbound Fused webhook signing secret/);

  // Dedicated Providers catalog links Fused to /u/connectors/providers/fused and lists Nango
  const providersHtml = renderProvidersView({
    fusedStatus: connectedStatus,
    teams: baseProps.teams,
    selectedTeam: 'payments',
    onSelectTeam() {},
  });
  assert.match(providersHtml, /href="\/u\/connectors\/providers\/fused\?team=payments"/);
  assert.match(providersHtml, /billing-sdk v1\.1\.0/);
  assert.match(providersHtml, /Nango/);
  assert.match(providersHtml, /href="\/u\/connectors\/providers\/nango\?team=payments"/);
  assert.doesNotMatch(providersHtml, /Coming soon/);

  // Dedicated Webhooks tab renders provider-agnostic @threadify/webhooks handlers + Pause toggle
  const webhooksHtml = renderWebhooksView({
    handlers: connectedStatus.webhookHandlers,
    availableEvents: ['stripe.charge.disputed', 'stripe.charge.succeeded'],
    sources: ['fused: billing-sdk (v1.1.0)'],
    teams: baseProps.teams,
    selectedTeam: 'payments',
    onSelectTeam() {},
    canManage: true,
    onToggleEnabled() {},
    onReload() {},
  });
  assert.match(webhooksHtml, /@threadify\/webhooks/);
  assert.match(webhooksHtml, /stripe-charges/);
  assert.match(webhooksHtml, /live v2/);
  assert.match(webhooksHtml, /stripe\.charge\.disputed/);
  assert.match(webhooksHtml, /stripe\.charge\.succeeded/);
  assert.match(webhooksHtml, /charge_disputed, charge_succeeded/);
  assert.match(webhooksHtml, /aria-label="Pause webhook handler stripe-charges"/);
  assert.match(webhooksHtml, /webhook-events\.d\.ts/);
});

test('SearchableSelect renders accessible combobox trigger in Fused App picker and filters options across label, badge, description, and keywords', () => {
  const oauthAppSelectStatus = {
    connected: true,
    can_manage: true,
    team: { id: 't-def', name: 'Default', slug: 'default', isDefault: true },
    engineUrl: 'https://fused.example.test',
    hasExecutionToken: false,
    oauthLinked: true,
    webhooksEnabled: false,
    hasWebhookSecret: false,
    operations: [],
    operationCount: 0,
    eventMappingsCount: 0,
  };
  const pickerHtml = renderFusedView({
    ...baseProps,
    status: oauthAppSelectStatus,
    availableApps: [
      {
        app_family_id: 'fam-billing-123',
        name: 'billing-sdk',
        kind: 'sdk',
        version_count: 2,
        latest_version: '1.2.0',
      },
    ],
    availableVersions: [
      {
        app_family_id: 'fam-billing-123',
        app_id: 'ver-120-uuid',
        name: 'billing-sdk',
        version: '1.2.0',
        kind: 'sdk',
        status: 'active',
        created_at: '2026-12-06T00:00:00Z',
      },
    ],
    selectedFamilyId: 'fam-billing-123',
    selectedVersionId: 'ver-120-uuid',
  });
  assert.match(pickerHtml, /role="combobox"/);
  assert.match(pickerHtml, /billing-sdk/);
  assert.match(pickerHtml, /v1\.2\.0/);

  const options = [
    { value: 'fam-1', label: 'billing-sdk', badge: 'sdk', description: 'latest v1.2.0', keywords: ['stripe'] },
    { value: 'fam-2', label: 'support-unified', badge: 'unified_app', description: 'latest v2.0.0', keywords: ['zendesk'] },
  ];
  assert.equal(filterSearchableOptions(options, 'BILLING').length, 1);
  assert.equal(filterSearchableOptions(options, 'zendesk')[0].value, 'fam-2');
  assert.equal(filterSearchableOptions(options, 'v1.2.0')[0].value, 'fam-1');
  assert.equal(filterSearchableOptions(options, 'nonexistent').length, 0);

  const standaloneHtml = renderSearchableSelect({
    options,
    value: '',
    onChange() {},
    placeholder: 'Select a Fused App…',
  });
  assert.match(standaloneHtml, /Select a Fused App…/);
});

test('Fused API client routes reads through GraphQL and writes through /v1/connectors/fused with CSRF cookie auth', async () => {
  const saved = {
    fetch: globalThis.fetch,
    window: globalThis.window,
    document: globalThis.document,
    localStorage: globalThis.localStorage,
  };
  const calls = [];
  globalThis.window = { __ENV__: { ENGINE_URL: 'http://127.0.0.1:8083' } };
  globalThis.document = { cookie: 'threadify_csrf_dev=csrf-token-fused' };
  globalThis.localStorage = { getItem: () => null, removeItem() {} };
  globalThis.fetch = async (url, options) => {
    calls.push({ url, options });
    if (url.endsWith('/graphql')) {
      return Response.json({ data: { fusedConnector: { connected: false }, fusedEventMappings: { items: [] } } });
    }
    return Response.json({ ok: true });
  };
  try {
    await api.getFusedConnectorStatus('payments');
    await api.getFusedEventMappings('payments');
    await api.switchFusedActiveVersion({
      team: 'payments',
      activeVersionId: '22222222-2222-2222-2222-222222222222',
      activeVersionLabel: '1.2.0',
    });
    await api.testFusedConnection('payments');
    await api.upsertFusedEventMappings({
      team: 'payments',
      mappings: [
        {
          service: 'stripe',
          event: 'charge.disputed',
          rulebook: 'order_flow',
          step: 'dispute_opened',
          threadRefKey: 'order_id',
          threadKeyPath: 'data.object.metadata.order_id',
        },
        {
          service: 'shippo',
          event: 'track_updated',
          rulebook: 'order_flow',
          step: 'shipment_updated',
          threadRefKey: 'order_id',
          threadKeyPath: 'metadata.order_id',
        },
      ],
    });
    assert.deepEqual(calls.map(c => c.url), [
      'http://127.0.0.1:8083/graphql',
      'http://127.0.0.1:8083/graphql',
      'http://127.0.0.1:8083/v1/connectors/fused/switch-version',
      'http://127.0.0.1:8083/v1/connectors/fused/test',
      'http://127.0.0.1:8083/v1/connectors/fused/mappings',
    ]);
    for (const c of calls) {
      assert.equal(c.options.credentials, 'include');
      assert.equal(c.options.headers['X-Threadify-CSRF'], 'csrf-token-fused');
    }
    assert.deepEqual(JSON.parse(calls[2].options.body), {
      team: 'payments',
      activeVersionId: '22222222-2222-2222-2222-222222222222',
      activeVersionLabel: '1.2.0',
    });
    assert.equal(JSON.parse(calls[4].options.body).mappings.length, 2);
  } finally {
    Object.assign(globalThis, saved);
  }
});
