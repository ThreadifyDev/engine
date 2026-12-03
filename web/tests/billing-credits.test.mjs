import assert from 'node:assert/strict';
import test from 'node:test';
import { build } from 'esbuild';
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';

const output = await build({
  stdin: {
    contents: `import React from 'react';
      import { renderToStaticMarkup } from 'react-dom/server';
      import { BillingTab } from './app/components/settings/BillingTab';
      export const render = props => renderToStaticMarkup(React.createElement(BillingTab, props));`,
    resolveDir: fileURLToPath(new URL('..', import.meta.url)),
  },
  bundle: true, write: false, format: 'cjs', packages: 'external', platform: 'node', jsx: 'automatic',
});
const compiled = { exports: {} };
new Function('require', 'module', 'exports', output.outputFiles[0].text)(createRequire(import.meta.url), compiled, compiled.exports);
const { render } = compiled.exports;
const wallet = { available: true, credit_balance_millicents: 1234567, monthly_charged_millicents: 100000, max_monthly_charge_millicents: 5000000 };
const props = { canManage: true, loading: false, onTopUp() {}, onUpdateMonthlyLimit() {} };
const plan = credit_account => ({ billing_source: 'registry', credit_account, entitlements: { input_bandwidth_bytes: 1024 ** 3, output_bandwidth_bytes: 1024 ** 3, input_requests_per_second: 100, entity_profile_limit: -1 } });

test('Registry AI wallets display the actual balance and reuse credit controls alongside plan allowances', () => {
  const html = render({ ...props, billingInfo: plan(wallet) });
  assert.match(html, /Fused AI credits/);
  assert.match(html, /\$12\.34567/);
  assert.match(html, /Top up \$10/);
  assert.match(html, /Continue to checkout to pay/);
  assert.doesNotMatch(html, /No AI credits remaining|Monthly AI spending limit reached/);
  assert.match(html, /Save Limit/);
  assert.match(html, /Threadify plan/);
  assert.match(html, /Monthly input bandwidth/);
  assert.doesNotMatch(html, /Auto-Topup Status|Billing Cycle/);
});

test('a zero AI balance still offers top-up and a zero limit means no monthly limit', () => {
  const html = render({ ...props, billingInfo: plan({ ...wallet, credit_balance_millicents: 0, max_monthly_charge_millicents: 0 }) });
  assert.match(html, /\$0\.00/);
  assert.match(html, /No AI credits remaining/);
  assert.match(html, /Top up AI credits/);
  assert.match(html, /Top up \$10/);
  assert.match(html, /No monthly limit/);
  assert.doesNotMatch(html, /of \$0\.00 limit/);
  assert.doesNotMatch(html, /Monthly AI spending limit reached/);
});

test('a reached spending limit explains why buying credits alone will not restore AI', () => {
  const creditAccount = { ...wallet, monthly_charged_millicents: wallet.max_monthly_charge_millicents };
  const html = render({ ...props, billingInfo: plan(creditAccount) });
  assert.match(html, /Monthly AI spending limit reached/);
  assert.match(html, /adding credits alone won’t raise it/);
  assert.doesNotMatch(html, /No AI credits remaining/);
  const reader = render({ ...props, canManage: false, billingInfo: plan(creditAccount) });
  assert.match(reader, /Ask a workspace administrator to review the limit/);
  assert.doesNotMatch(reader, /Top up \$|Save Limit/);
});

test('missing or unavailable wallets never show a fabricated zero balance or a checkout action', () => {
  for (const creditAccount of [undefined, null, { ...wallet, available: false }, { available: true }]) {
    const html = render({ ...props, billingInfo: plan(creditAccount) });
    assert.match(html, /AI credit balance is unavailable/);
    assert.match(html, /Threadify plan/);
    assert.doesNotMatch(html, /Top up \$|Save Limit|\$0\.00|No AI credits remaining/);
  }
});

test('billing readers see their balance without actions that require company.update', () => {
  const html = render({ ...props, canManage: false, billingInfo: plan(wallet) });
  assert.match(html, /\$12\.34567/);
  assert.match(html, /Ask a workspace administrator/);
  assert.doesNotMatch(html, /Top up \$|Save Limit/);
});

test('legacy billing still reads its balance field', () => {
  const html = render({ ...props, billingInfo: { credit_account: { balance_millicents: 2500000 } } });
  assert.match(html, /\$25\.00/);
  assert.match(html, /Add \$10/);
});
