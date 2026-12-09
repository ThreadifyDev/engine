import assert from 'node:assert/strict';
import test from 'node:test';
import { build } from 'esbuild';
import { matchRoutes } from 'react-router';
import { fileURLToPath } from 'node:url';

const output = await build({
  stdin: {contents: "export {pages, redirects} from './app/routes'; export {supportsAgent} from './app/components/agent/agent-preview';", resolveDir: fileURLToPath(new URL('..', import.meta.url))},
  bundle: true, write: false, format: 'esm', platform: 'node',
  plugins: [{name: 'defer-page-components', setup(b) {
    b.onResolve({filter: /^\.\/routes\//}, args => ({path: args.path, external: true}));
  }}],
});
const {pages, redirects, supportsAgent} = await import(`data:text/javascript;base64,${Buffer.from(output.outputFiles[0].text).toString('base64')}`);

test('agent is available on every signed-in page and hidden on public routes', () => {
  for (const page of pages.filter(page => page.path.startsWith('/u/'))) {
    const path = page.path.replace(/:[^/]+/g, 'example');
    assert.equal(supportsAgent(path), true, path);
  }
  for (const path of ['/login', '/cli-login', '/pricing', '/u/unknown']) {
    assert.equal(supportsAgent(path), false, path);
  }
});

test('deep links preserve thread, contract version and decoded entity identifiers', () => {
  for (const [url, expected, params] of [
    ['/u/threads/thread-123?tab=history', '/u/threads/:id', {id: 'thread-123'}],
    ['/u/contracts/order-flow/versions/2', '/u/contracts/:id/versions/:version', {id: 'order-flow', version: '2'}],
    ['/u/rulebooks/order-flow', '/u/rulebooks/:id', {id: 'order-flow'}],
    ['/u/rulebooks/order-flow/versions/2', '/u/rulebooks/:id/versions/:version', {id: 'order-flow', version: '2'}],
    ['/u/rulebooks/by-name/checkout%20flow?version=3', '/u/rulebooks/by-name/:name', {name: 'checkout flow'}],
    ['/u/rulebooks/generate', '/u/rulebooks/generate', {}],
    ['/u/rulebooks/order-flow/compare?from=1&to=3', '/u/rulebooks/:id/compare', {id: 'order-flow'}],
    ['/u/connectors?tab=browser', '/u/connectors', {}],
    ['/u/connectors?tab=providers', '/u/connectors', {}],
    ['/u/connectors?tab=webhooks', '/u/connectors', {}],
    ['/u/connectors/webhooks?team=payments', '/u/connectors/webhooks', {}],
    ['/u/connectors/providers/fused', '/u/connectors/providers/:provider', {provider: 'fused'}],
    ['/u/profiles/E2E%20Customers/customer_123?tab=delivery-health', '/u/profiles/:type/:refKey', {type: 'E2E Customers', refKey: 'customer_123'}],
    ['/u/settings?tab=engine', '/u/settings', {}],
    ['/u/settings?tab=api-keys', '/u/settings', {}],
    ['/u/account', '/u/account', {}],
    ['/cli-login?request_id=cli-123', '/cli-login', {}],
  ]) {
    const match = matchRoutes(pages, url)?.at(-1);
    assert.equal(match?.route.path, expected);
    assert.deepEqual(match.params, params);
  }
  assert.equal(matchRoutes(pages, '/u/unknown'), null);
  assert.equal(matchRoutes(pages, '/u/api-keys'), null);
  assert.equal(matchRoutes(pages, '/u/profile-views/Customer%20Accounts'), null);
});

test('the four primary areas replace contracts, team and developer pages', () => {
  assert.equal(redirects['/u/contracts'], '/u/rulebooks');
  assert.equal(redirects['/u/team'], '/u/settings?tab=team');
  assert.equal(redirects['/u/developer'], '/u/settings?tab=api-keys');
  assert.equal(redirects['/u/service-accounts'], '/u/settings?tab=service-accounts');
  for (const path of ['/u/contracts', '/u/team', '/u/developer', '/u/service-accounts']) {
    assert.equal(matchRoutes(pages, path), null, path + ' should only redirect');
  }
});

test('old authentication and assistant bookmarks redirect locally', () => {
  assert.equal(redirects['/'], '/u/dashboard');
  assert.equal(redirects['/u/assistant'], '/u/dashboard');
  for (const path of ['/signup', '/auth/forgot-password', '/auth/reset-password', '/auth/verify-otp']) {
    assert.equal(redirects[path], '/login');
  }
});
