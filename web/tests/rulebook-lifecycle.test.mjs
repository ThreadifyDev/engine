import assert from 'node:assert/strict';
import test from 'node:test';
import { build } from 'esbuild';
import { fileURLToPath } from 'node:url';

const output = await build({
  stdin: {contents: "export * from './app/components/contracts/rulebook';", resolveDir: fileURLToPath(new URL('..', import.meta.url))},
  bundle: true, write: false, format: 'esm', platform: 'node', packages: 'external',
});
const {defaultVersion, displayStatus, nextStatuses, originLabel, reachSummary} = await import(`data:text/javascript;base64,${Buffer.from(output.outputFiles[0].text).toString('base64')}`);

const info = (liveVersion, latestVersion, versions) => ({contract: {id: 'c1', name: 'checkout', latestVersion, liveVersion}, versions});

test('the live version is the one threads use when they name none', () => {
  const published = info(2, 3, [{version: 1, status: 'live'}, {version: 2, status: 'live'}, {version: 3, status: 'draft'}]);
  assert.equal(defaultVersion(published), 2);
  assert.equal(displayStatus(2, 'live', published), 'live');
  // Publishing v2 leaves v1's stored status as live; it reads as replaced.
  assert.equal(displayStatus(1, 'live', published), 'replaced');
  assert.equal(displayStatus(3, 'draft', published), 'draft');
  // Newer Engines store the replaced status themselves.
  assert.equal(displayStatus(1, 'replaced', published), 'replaced');
});

test('rulebooks from before the lifecycle fall back to the latest version unless it is a draft', () => {
  assert.equal(defaultVersion(info(undefined, 2, [{version: 1}, {version: 2}])), 2);
  assert.equal(displayStatus(1, undefined, info(undefined, 2, [{version: 1}, {version: 2}])), 'replaced');
  assert.equal(defaultVersion(info(undefined, 1, [{version: 1, status: 'draft'}])), undefined);
  assert.equal(defaultVersion(info(undefined, 1, [{version: 1, status: 'archived'}])), undefined);
});

test('status actions follow what the Engine allows: the live version can\'t be archived, a replaced one can go live again', () => {
  assert.deepEqual(nextStatuses('draft'), ['testing', 'live', 'archived']);
  assert.deepEqual(nextStatuses('testing'), ['live', 'archived']);
  assert.deepEqual(nextStatuses('live'), []);
  assert.deepEqual(nextStatuses('replaced'), ['live', 'archived']);
  assert.deepEqual(nextStatuses('archived'), []);
});

test('origin and reach read as plain sentences', () => {
  assert.equal(originLabel('cli'), 'Synced from the CLI');
  assert.equal(originLabel('dashboard'), 'Uploaded in the dashboard');
  assert.equal(originLabel(undefined), null);
  assert.equal(reachSummary(undefined), 'No other rulebooks import this one.');
  assert.equal(
    reachSummary({followingLatest: [{name: 'a', version: 1, status: 'live'}], pinned: [{name: 'b', version: 4, status: 'live', pinnedVersion: 2}, {name: 'c', version: 1, status: 'live', pinnedVersion: 1}]}),
    "1 rulebook imports it without pinning a version and will switch to this one; 2 are pinned to a version and won't change.",
  );
});
