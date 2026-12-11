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
      import {
        UnshareConfirmModal,
        DeleteBlockedModal,
        DeprecateRulebookModal,
      } from './app/components/rulebooks/RulebookSharingModals';
      export { RulebookHasImportersError } from './app/lib/api';
      export const renderUnshareModal = (props) =>
        renderToStaticMarkup(React.createElement(UnshareConfirmModal, props));
      export const renderDeleteBlockedModal = (props) =>
        renderToStaticMarkup(React.createElement(DeleteBlockedModal, props));
      export const renderDeprecateModal = (props) =>
        renderToStaticMarkup(React.createElement(DeprecateRulebookModal, props));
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
const require = createRequire(import.meta.url);
new Function('require', 'module', 'exports', output.outputFiles[0].text)(
  require,
  compiled,
  compiled.exports,
);

const {
  RulebookHasImportersError,
  renderUnshareModal,
  renderDeleteBlockedModal,
  renderDeprecateModal,
} = compiled.exports;

const paymentsTeam = { id: 't-pay', name: 'Payments', slug: 'payments', isDefault: false, deleted: false };
const billingTeam = { id: 't-bill', name: 'Billing', slug: 'billing', isDefault: false, deleted: false };

const sampleImporters = [
  { name: 'checkout', version: 4, status: 'live', team: paymentsTeam },
  { name: 'invoices', version: 2, status: 'testing', pinnedVersion: 3, team: billingTeam },
];

test('UnshareConfirmModal warns about active importers, shows deprecation hint when not deprecated, and scrolls the list', () => {
  const html = renderUnshareModal({
    open: true,
    onClose: () => {},
    rulebookName: 'fraud',
    targetSharing: 'private',
    importers: sampleImporters,
    isDeprecated: false,
    onDeprecateInstead: () => {},
    onConfirm: async () => {},
  });

  assert.ok(html.includes('Stop sharing fraud?'));
  assert.ok(html.includes('Threads already running will finish.'));
  assert.ok(html.includes('New threads under these rulebooks will be refused'));
  assert.ok(html.includes('Deprecate it first to give these teams notice.'));
  assert.ok(html.includes('Deprecate instead'));
  assert.ok(html.includes('max-h-64 overflow-y-auto'), 'importer list must scroll inside a fixed height');
  assert.ok(html.includes('checkout'));
  assert.ok(html.includes('Payments'));
  assert.ok(html.includes('v4 · Live'));
  assert.ok(html.includes('follows live'));
  assert.ok(html.includes('invoices'));
  assert.ok(html.includes('Billing'));
  assert.ok(html.includes('v2 · Testing'));
  assert.ok(html.includes('pinned to v3'));
  assert.ok(html.includes('Stop sharing and block new threads'));
});

test('UnshareConfirmModal hides deprecation hint when already deprecated and adapts copy for narrowing', () => {
  const html = renderUnshareModal({
    open: true,
    onClose: () => {},
    rulebookName: 'fraud',
    targetSharing: 'teams',
    importers: sampleImporters,
    isDeprecated: true,
    onDeprecateInstead: () => {},
    onConfirm: async () => {},
  });

  assert.ok(html.includes('Narrow sharing for fraud?'));
  assert.ok(!html.includes('Deprecate it first'));
  assert.ok(html.includes('Narrow sharing and block new threads'));
});

test('UnshareConfirmModal renders a plain confirmation when there are no active importers', () => {
  const html = renderUnshareModal({
    open: true,
    onClose: () => {},
    rulebookName: 'fraud',
    targetSharing: 'private',
    importers: [],
    isDeprecated: false,
    onConfirm: async () => {},
  });

  assert.ok(html.includes('Stop sharing fraud?'));
  assert.ok(html.includes('No active rulebooks from affected teams import'));
  assert.ok(!html.includes('block new threads'));
  assert.ok(html.includes('>Stop sharing</button>'));
});

test('DeleteBlockedModal shows fixed-height scrolling importer list and Close button only', () => {
  const html = renderDeleteBlockedModal({
    open: true,
    onClose: () => {},
    rulebookName: 'fraud',
    importers: [
      { name: 'refunds', version: 1, status: 'draft', teamId: 't-sup', teamName: 'Support', teamSlug: 'support' },
    ],
  });

  assert.ok(html.includes('Can&#x27;t delete fraud yet') || html.includes("Can't delete fraud yet"));
  assert.ok(html.includes('Remove these imports first.'));
  assert.ok(html.includes('max-h-64 overflow-y-auto'));
  assert.ok(html.includes('refunds'));
  assert.ok(html.includes('Support'));
  assert.ok(html.includes('v1 · Draft'));
  assert.ok(html.includes('>Close</button>'));
  assert.ok(!html.includes('Delete anyway'));
});

test('DeprecateRulebookModal renders create and edit states accurately', () => {
  const createHtml = renderDeprecateModal({
    open: true,
    onClose: () => {},
    rulebookName: 'fraud',
    onSave: async () => {},
  });
  assert.ok(createHtml.includes('Deprecate fraud'));
  assert.ok(createHtml.includes('Notice only'));
  assert.ok(!createHtml.includes('Remove deprecation'));
  assert.ok(createHtml.includes('disabled=""'), 'submit disabled when message is empty');

  const editHtml = renderDeprecateModal({
    open: true,
    onClose: () => {},
    rulebookName: 'fraud',
    existing: {
      message: 'Use fraud-v2 instead',
      date: '2027-01-31',
      deprecatedAt: '2026-12-08T00:00:00Z',
    },
    onSave: async () => {},
    onRemove: async () => {},
  });
  assert.ok(editHtml.includes('Update deprecation for fraud'));
  assert.ok(editHtml.includes('Use fraud-v2 instead'));
  assert.ok(editHtml.includes('value="2027-01-31"'));
  assert.ok(editHtml.includes('Remove deprecation'));
});

test('RulebookHasImportersError carries structured importers payload', () => {
  const err = new RulebookHasImportersError('rulebook is imported by active rulebooks', sampleImporters);
  assert.ok(err instanceof Error);
  assert.equal(err.name, 'RulebookHasImportersError');
  assert.equal(err.message, 'rulebook is imported by active rulebooks');
  assert.equal(err.importers.length, 2);
  assert.equal(err.importers[0].name, 'checkout');
});
