import assert from 'node:assert/strict';
import test from 'node:test';
import { build } from 'esbuild';
import { fileURLToPath } from 'node:url';

const output = await build({
  stdin: {contents: "export * from './app/components/rulebooks/results';", resolveDir: fileURLToPath(new URL('..', import.meta.url))},
  bundle: true, write: false, format: 'esm', platform: 'node', packages: 'external',
});
const {
  resultWindow, versionTab, resultParts, resultsHeadline, noThreadsReason, timeAgo, threadName, actorName, actorIds, importedVersion,
} = await import(`data:text/javascript;base64,${Buffer.from(output.outputFiles[0].text).toString('base64')}`);

const results = (threads, version = 3, days = 30) => ({name: 'refunds', version, days, since: '', threads, rules: [], recent: []});

test('the results window and tab come from the URL, with safe defaults', () => {
  assert.equal(resultWindow('7'), 7);
  assert.equal(resultWindow('90'), 90);
  assert.equal(resultWindow('45'), 30);
  assert.equal(resultWindow(null), 30);
  assert.equal(versionTab('results'), 'results');
  assert.equal(versionTab('source'), 'source');
  assert.equal(versionTab('code'), 'rules');
  assert.equal(versionTab(null), 'rules');
});

test('the three groups of threads add up to 100 percent', () => {
  const parts = resultParts({total: 3, violated: 1, clean: 1, running: 1, failed: 0});
  assert.deepEqual(parts.map(p => p.key), ['violated', 'clean', 'running']);
  assert.equal(parts.reduce((sum, p) => sum + p.percent, 0), 100);
  assert.deepEqual(parts.map(p => p.percent).sort(), [33, 33, 34]);
  const skewed = resultParts({total: 200, violated: 1, clean: 198, running: 1, failed: 4});
  assert.deepEqual(skewed.map(p => p.percent), [1, 99, 0]);
  assert.equal(skewed.reduce((sum, p) => sum + p.percent, 0), 100);
  assert.deepEqual(resultParts({total: 0, violated: 0, clean: 0, running: 0, failed: 0}).map(p => p.percent), [0, 0, 0]);
});

test('the headline says what the version caught', () => {
  assert.equal(resultsHeadline(results({total: 40, violated: 3, clean: 35, running: 2, failed: 1})), '3 of 40 threads broke a rule.');
  assert.equal(resultsHeadline(results({total: 1, violated: 0, clean: 1, running: 0, failed: 0})), 'None of the 1 thread broke a rule.');
  assert.equal(resultsHeadline(results({total: 0, violated: 0, clean: 0, running: 0, failed: 0}, 2, 7)), 'No threads used version 2 in the last 7 days.');
});

test('an empty version says why, from where it is in the lifecycle', () => {
  assert.match(noThreadsReason('live', 3), /use this one/);
  assert.match(noThreadsReason('draft', 3), /only use a draft or testing version when they name it/);
  assert.match(noThreadsReason('testing'), /Publish it/);
  assert.equal(noThreadsReason('replaced', 4), 'Threads that don’t name a version use version 4 now.');
  assert.match(noThreadsReason('archived'), /No version is live/);
});

test('times and thread names read plainly', () => {
  const now = new Date('2026-11-28T12:00:00Z');
  assert.equal(timeAgo('2026-11-28T11:59:40Z', now), 'just now');
  assert.equal(timeAgo('2026-11-28T11:15:00Z', now), '45 min ago');
  assert.equal(timeAgo('2026-11-28T07:00:00Z', now), '5 h ago');
  assert.equal(timeAgo('2026-11-27T12:00:00Z', now), '1 day ago');
  assert.equal(timeAgo('not a date', now), 'Time unavailable');
  assert.equal(threadName('8f2c1d9e-0000', 'Refund 1042'), 'Refund 1042');
  assert.equal(threadName('8f2c1d9e-0000', '  '), 'Thread 8f2c1d9e');
});

test('uploaders and publishers show by name', () => {
  const actors = [{id: 'u1', name: 'Ada Obi', type: 'user'}, {id: 'sa1', name: 'ci-deploy', type: 'service_account'}];
  assert.deepEqual(actorIds('u1', undefined, 'u1', '', 'sa1'), ['sa1', 'u1']);
  assert.equal(actorName('u1', actors), 'Ada Obi');
  assert.equal(actorName('sa1', actors), 'ci-deploy (service account)');
  assert.equal(actorName('gone-1234-5678', actors), 'an unknown user (gone-123)');
  // Before the lookup returns, show nothing rather than an ID.
  assert.equal(actorName('u1', undefined), null);
  assert.equal(actorName(undefined, actors), null);
});

test('an import runs its pinned version, or the version threads get by default', () => {
  const info = (liveVersion, latestVersion, versions) => ({rulebook: {id: 'c', name: 'shared', latestVersion, liveVersion}, versions});
  assert.deepEqual(importedVersion({name: 'shared', version: 2}, info(3, 4, [])), {version: 2, label: 'pinned to v2'});
  assert.deepEqual(importedVersion({name: 'shared'}, info(3, 4, [{version: 3, status: 'live'}, {version: 4, status: 'draft'}])), {version: 3, label: 'live version, v3'});
  assert.deepEqual(importedVersion({name: 'shared'}, info(undefined, 1, [{version: 1, status: 'draft'}])), {version: undefined, label: 'no live version yet'});
  assert.equal(importedVersion({name: 'shared'}, undefined).version, undefined);
});

test('GraphQL nulls read as absent, the way the views expect', async () => {
  const gql = await build({
    stdin: {contents: "export { withoutNulls } from './app/lib/graphql';", resolveDir: fileURLToPath(new URL('..', import.meta.url))},
    bundle: true, write: false, format: 'esm', platform: 'node', packages: 'external',
  });
  const {withoutNulls} = await import(`data:text/javascript;base64,${Buffer.from(gql.outputFiles[0].text).toString('base64')}`);
  const out = withoutNulls({usualEnd: null, liveVersion: 2, paths: [{id: 'a', breaksLive: null, steps: ['x']}], backtest: null, warnings: []});
  assert.deepEqual(out, {liveVersion: 2, paths: [{id: 'a', steps: ['x']}], warnings: []});
  assert.equal('usualEnd' in out, false);
  assert.equal(withoutNulls(null), null);
});

test('a GraphQL rulebook version reads the way the views expect', async () => {
  const gql = await build({
    stdin: {contents: "export { toRulebookVersion } from './app/lib/graphql';", resolveDir: fileURLToPath(new URL('..', import.meta.url))},
    bundle: true, write: false, format: 'esm', platform: 'node', packages: 'external',
  });
  const {toRulebookVersion} = await import(`data:text/javascript;base64,${Buffer.from(gql.outputFiles[0].text).toString('base64')}`);
  const rules = [{name: 'cap', severity: 'critical', on: ['refund'], before: []}];
  const v = toRulebookVersion({version: 2, name: 'refunds', compiled: 'module.exports = 1', source: 'ts', sourceFormat: 'code', status: 'live', rules});
  assert.equal(v.rulebookName, 'refunds');
  assert.equal(v.content, 'module.exports = 1');
  assert.deepEqual(v.graph, {format: 'code', rules});
  assert.equal('compiled' in v, false);
  assert.deepEqual(toRulebookVersion({version: 1, status: 'draft'}).graph.rules, []);
});
