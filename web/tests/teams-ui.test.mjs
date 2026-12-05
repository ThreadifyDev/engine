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
      export { formatTeamError } from './app/lib/team-errors';
      export { resolveTeamRef } from './app/hooks/useTeams';
      export { hasActiveThreadFilters } from './app/components/thread/ThreadSearchFilters';
      import { TeamSelect } from './app/components/TeamSelect';
      import { MoveToTeamModal } from './app/components/MoveToTeamModal';
      export const renderTeamSelect = (props) =>
        renderToStaticMarkup(React.createElement(TeamSelect, props));
      export const renderMoveModal = (props) =>
        renderToStaticMarkup(React.createElement(MoveToTeamModal, props));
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
  formatTeamError,
  resolveTeamRef,
  hasActiveThreadFilters,
  renderTeamSelect,
  renderMoveModal,
} = compiled.exports;

const defaultTeam = { id: 't-default', name: 'Default', slug: 'default', isDefault: true, deleted: false };
const paymentsTeam = { id: 't-pay', name: 'Payments', slug: 'payments', isDefault: false, deleted: false };
const deletedTeam = { id: 't-old', name: 'Legacy', slug: 'legacy', isDefault: false, deleted: true };

test('formatTeamError maps backend team and invite error messages and codes consistently', () => {
  assert.match(formatTeamError(new Error('team slug already in use'), 'fallback'), /already exists/i);
  assert.match(formatTeamError(new Error('cannot delete the default team'), 'fallback'), /cannot be deleted/i);
  assert.match(formatTeamError(new Error('target team is deleted'), 'fallback'), /deleted/i);
  assert.match(formatTeamError(new Error('team_deleted'), 'fallback'), /deleted/i);
  assert.match(formatTeamError(new Error('admins must belong to the default team'), 'fallback'), /default team/i);
  assert.match(formatTeamError(new Error('admin_must_be_default_team'), 'fallback'), /default team/i);
  assert.match(
    formatTeamError(new Error('target team already has a profile type with the same ref keys'), 'fallback'),
    /same ref keys/i,
  );
  assert.match(
    formatTeamError(new Error('move target must be a different active team'), 'fallback'),
    /different active team/i,
  );
  assert.match(
    formatTeamError(new Error("invite_required: joining another team's thread requires an invite token"), 'fallback'),
    /invite token/i,
  );
  assert.match(formatTeamError(new Error('access denied: different company'), 'fallback'), /Access denied/i);
  assert.match(formatTeamError(new Error('access_denied'), 'fallback'), /Access denied/i);
  assert.equal(formatTeamError(new Error('some unexpected detail'), 'fallback'), 'some unexpected detail');
  assert.equal(formatTeamError(null, 'Something went wrong'), 'Something went wrong');
});

test('resolveTeamRef resolves strictly by teamId and never falls back to defaultTeam', () => {
  const byRecord = { [defaultTeam.id]: defaultTeam, [paymentsTeam.id]: paymentsTeam };
  const byMap = new Map([
    [defaultTeam.id, defaultTeam],
    [paymentsTeam.id, paymentsTeam],
  ]);

  assert.deepEqual(resolveTeamRef('t-pay', byRecord), paymentsTeam);
  assert.deepEqual(resolveTeamRef('t-pay', byMap), paymentsTeam);

  // Critical: non-empty unknown teamId (loading or deleted) MUST return undefined, never defaultTeam.
  assert.equal(resolveTeamRef('t-missing', byRecord), undefined);
  assert.equal(resolveTeamRef('t-missing', byMap), undefined);
  assert.equal(resolveTeamRef('t-missing', {}, { team: { id: 't-default', name: 'Default', slug: 'default', is_default: true } }), undefined);

  // Empty teamId MUST return undefined.
  assert.equal(resolveTeamRef(undefined, byRecord), undefined);
  assert.equal(resolveTeamRef('', byRecord), undefined);

  // Session user team (snake_case REST shape) matches only when IDs match.
  assert.deepEqual(
    resolveTeamRef('t-pay', {}, { team: { id: 't-pay', name: 'Payments', slug: 'payments', is_default: false } }),
    paymentsTeam,
  );
});

test('hasActiveThreadFilters detects team and other search filters', () => {
  const empty = { searchQuery: '', refs: [{ key: '', value: '' }], timeRange: 'all' };
  assert.equal(hasActiveThreadFilters(empty), false);
  assert.equal(hasActiveThreadFilters({ ...empty, team: 't-pay' }), true);
  assert.equal(hasActiveThreadFilters({ ...empty, searchQuery: 'tag:vip' }), true);
  assert.equal(hasActiveThreadFilters({ ...empty, status: 'failed' }), true);
  assert.equal(hasActiveThreadFilters({ ...empty, timeRange: '24h' }), true);
  assert.equal(hasActiveThreadFilters({ ...empty, refs: [{ key: 'customer', value: '' }] }), true);
});

test('TeamSelect filters deleted and excluded teams and supports all-option and slug valueKey', () => {
  const activeHtml = renderTeamSelect({
    teams: [defaultTeam, paymentsTeam, deletedTeam],
    value: 't-pay',
    onChange: () => {},
    excludeId: 't-default',
  });
  assert.ok(!activeHtml.includes('Default'));
  assert.ok(activeHtml.includes('Payments'));
  assert.ok(!activeHtml.includes('Legacy'));

  const filterHtml = renderTeamSelect({
    teams: [defaultTeam, paymentsTeam, deletedTeam],
    value: '',
    onChange: () => {},
    includeDeleted: true,
    includeAllOption: true,
    allLabel: 'All teams',
  });
  assert.ok(filterHtml.includes('All teams'));
  assert.ok(filterHtml.includes('Legacy (deleted)'));

  const slugHtml = renderTeamSelect({
    teams: [defaultTeam, paymentsTeam],
    value: 'payments',
    valueKey: 'slug',
    onChange: () => {},
  });
  assert.ok(slugHtml.includes('value="payments"'));
  assert.ok(slugHtml.includes('>Default</option>'));
  assert.ok(!slugHtml.includes('(Default)'));
});

test('MoveToTeamModal excludes currentTeamId, explains moving past threads in plain words, and disables submit without valid destination', () => {
  const html = renderMoveModal({
    open: true,
    onClose: () => {},
    resourceName: 'checkout',
    resourceLabel: 'rulebook',
    submitLabel: 'Move rulebook',
    currentTeamId: 't-default',
    teams: [defaultTeam, paymentsTeam],
    showMoveThreadsOption: true,
    onConfirm: async () => {},
  });
  assert.ok(!html.includes('value="t-default"'));
  assert.ok(html.includes('value="t-pay"'));
  assert.ok(html.includes('Also move threads already run on this rulebook'));
  assert.ok(!html.includes('source ='), 'no internal SQL in user-facing copy');
  assert.ok(!html.includes('type="submit" disabled=""'));

  const noOtherTeamHtml = renderMoveModal({
    open: true,
    onClose: () => {},
    resourceName: 'checkout',
    resourceLabel: 'rulebook',
    submitLabel: 'Move rulebook',
    currentTeamId: 't-default',
    teams: [defaultTeam],
    showMoveThreadsOption: true,
    onConfirm: async () => {},
  });
  assert.ok(noOtherTeamHtml.includes('No other active teams available'));
  assert.ok(noOtherTeamHtml.includes('type="submit" disabled=""'));
});

test('MoveToTeamModal preselects initialTargetTeamId and lists consequences naming both teams', () => {
  const supportTeam = { id: 't-sup', name: 'Support', slug: 'support', isDefault: false, deleted: false };
  const html = renderMoveModal({
    open: true,
    onClose: () => {},
    resourceName: 'ana@example.com',
    resourceLabel: 'member',
    currentTeamId: 't-default',
    initialTargetTeamId: 't-sup',
    teams: [defaultTeam, paymentsTeam, supportTeam],
    consequences: ({ target, current }) => [`Leaves ${current} for ${target}`],
    onConfirm: async () => {},
  });
  assert.match(html, /<option value="t-sup" selected="">/);
  assert.ok(html.includes('Leaves Default for Support'));
});

test('formatTeamError explains a missing invite role', () => {
  assert.match(formatTeamError(new Error('role is required'), 'fallback'), /role the invited party/i);
});

