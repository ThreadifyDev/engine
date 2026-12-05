import assert from 'node:assert/strict';
import test from 'node:test';
import { build } from 'esbuild';
import { fileURLToPath } from 'node:url';

const output = await build({
  stdin: {
    contents: "export * from './app/lib/permissions'; export { executeFrontendTool } from './app/components/agent/client-tools';",
    resolveDir: fileURLToPath(new URL('..', import.meta.url)),
  },
  bundle: true,
  write: false,
  format: 'esm',
  platform: 'node',
});
const { hasPermission, hasAnyPermission, hasAllPermissions, executeFrontendTool } = await import(
  `data:text/javascript;base64,${Buffer.from(output.outputFiles[0].text).toString('base64')}`
);

test('hasPermission matches exact permissions and trailing .* wildcards', () => {
  const viewerPerms = ['contract.read.*', 'member.view', 'entity_profile_type.read', 'metrics_template.read', 'query.execution.read', 'agent.use', 'thread.read'];
  assert.equal(hasPermission(viewerPerms, 'agent.use'), true);
  assert.equal(hasPermission(viewerPerms, 'contract.read'), true);
  assert.equal(hasPermission(viewerPerms, 'contract.read.abc-123'), true);
  assert.equal(hasPermission(viewerPerms, 'contract.read.*'), true);
  assert.equal(hasPermission(viewerPerms, 'contract.create'), false);
  assert.equal(hasPermission(viewerPerms, 'engine_settings.read'), false);
  assert.equal(hasPermission(viewerPerms, 'ai_settings.read'), false);
  assert.equal(hasPermission(viewerPerms, 'apikey.read'), false);
  assert.equal(hasPermission(undefined, 'agent.use'), false);
  assert.equal(hasPermission([], 'agent.use'), false);

  assert.equal(hasAnyPermission(viewerPerms, ['engine_settings.read', 'member.view']), true);
  assert.equal(hasAnyPermission(viewerPerms, ['engine_settings.read', 'apikey.read']), false);
  assert.equal(hasAllPermissions(viewerPerms, ['agent.use', 'query.execution.read']), true);
  assert.equal(hasAllPermissions(viewerPerms, ['agent.use', 'contract.create']), false);
});

test('AI client tools enforce caller permissions', async () => {
  const viewerPerms = ['contract.read.*', 'query.execution.read', 'entity_profile_type.read', 'agent.use'];
  let navigated = '';
  let engineCalled = false;
  let draftWritten = false;
  const host = {
    can: (perm) => hasPermission(viewerPerms, perm),
    getContext: () => ({ page: 'threads' }),
    getEngineSettings: async () => {
      engineCalled = true;
      return { public_url: 'http://engine', config_public_url: 'http://engine', source: 'config' };
    },
    navigate: async (p) => { navigated = p; },
    getDraft: () => ({ source: '', revision: 0, open: false }),
    writeDraft: (s) => { draftWritten = true; return { source: s, revision: 1, open: true }; },
  };
  const signal = new AbortController().signal;

  const settingsRes = await executeFrontendTool({ id: '1', callId: 'c1', name: 'get_engine_settings', arguments: {} }, host, signal);
  assert.equal(settingsRes.ok, false);
  assert.match(settingsRes.error, /engine_settings\.read/);
  assert.equal(engineCalled, false);

  const navTraceRes = await executeFrontendTool({ id: '2', callId: 'c2', name: 'navigate_ui', arguments: { page: 'trace_settings' } }, host, signal);
  assert.equal(navTraceRes.ok, false);
  assert.match(navTraceRes.error, /ingestion_rules\.read/);
  assert.equal(navigated, '');

  const navDesignerRes = await executeFrontendTool({ id: '3', callId: 'c3', name: 'navigate_ui', arguments: { page: 'profile_designer', profile_type: 'Customers' } }, host, signal);
  assert.equal(navDesignerRes.ok, false);
  assert.match(navDesignerRes.error, /entity_profile_type\.update/);

  const draftRes = await executeFrontendTool({
    id: '4', callId: 'c4', name: 'open_contract_draft',
    arguments: { expected_revision: 0, source: 'import { rulebook } from "@threadify/rules"; export default rulebook("x", []);' },
  }, host, signal);
  assert.equal(draftRes.ok, false);
  assert.match(draftRes.error, /contract\.create/);
  assert.equal(draftWritten, false);

  const navThreadsRes = await executeFrontendTool({ id: '5', callId: 'c5', name: 'navigate_ui', arguments: { page: 'threads' } }, host, signal);
  assert.equal(navThreadsRes.ok, true);
  assert.equal(navigated, '/u/threads');
});

test('thread management permissions match and remain strictly independent', () => {
  // thread.end only satisfies thread.end
  assert.equal(hasPermission(['thread.end'], 'thread.end'), true);
  assert.equal(hasPermission(['thread.end'], 'thread.delete'), false);
  assert.equal(hasPermission(['thread.end'], 'thread.delete.running'), false);

  // thread.delete only satisfies thread.delete, NOT thread.delete.running or thread.end
  assert.equal(hasPermission(['thread.delete'], 'thread.delete'), true);
  assert.equal(hasPermission(['thread.delete'], 'thread.delete.running'), false);
  assert.equal(hasPermission(['thread.delete'], 'thread.end'), false);

  // thread.delete.running only satisfies thread.delete.running, NOT thread.delete or thread.end
  assert.equal(hasPermission(['thread.delete.running'], 'thread.delete.running'), true);
  assert.equal(hasPermission(['thread.delete.running'], 'thread.delete'), false);
  assert.equal(hasPermission(['thread.delete.running'], 'thread.end'), false);

  // Combining thread.delete + thread.delete.running satisfies both
  assert.equal(hasAllPermissions(['thread.delete', 'thread.delete.running'], ['thread.delete', 'thread.delete.running']), true);
  assert.equal(hasAllPermissions(['thread.delete'], ['thread.delete', 'thread.delete.running']), false);

  // Wildcard thread.delete.* matches both thread.delete and thread.delete.running
  assert.equal(hasPermission(['thread.delete.*'], 'thread.delete'), true);
  assert.equal(hasPermission(['thread.delete.*'], 'thread.delete.running'), true);
});
