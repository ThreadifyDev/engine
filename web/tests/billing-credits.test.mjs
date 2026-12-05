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
const offers = [
  { id: 'dev', name: 'Dev', monthly_price_cents: 2000, currency: 'USD', contact_sales: false, entitlements: { input_bandwidth_bytes: 10 * 1024 ** 3, output_bandwidth_bytes: 25 * 1024 ** 3, input_requests_per_second: 25, entity_profile_limit: 1000 } },
  { id: 'scale-up', name: 'Scale-Up', monthly_price_cents: 19900, currency: 'USD', contact_sales: false, entitlements: { input_bandwidth_bytes: 100 * 1024 ** 3, output_bandwidth_bytes: 250 * 1024 ** 3, input_requests_per_second: 150, entity_profile_limit: 25000 } },
];

test('Registry AI wallets display the actual balance and reuse credit controls alongside plan allowances', () => {
  const html = render({ ...props, billingInfo: plan(wallet) });
  assert.match(html, /Fused AI credits/);
  assert.match(html, /\$12\.34567/);
  assert.match(html, /Buy \$10 in AI credits/);
  assert.match(html, /review the payment in checkout/);
  assert.doesNotMatch(html, /No AI credits remaining|Monthly AI spending limit reached/);
  assert.match(html, /Save Limit/);
  // Allowances appear once, in the subscription card; there is no separate plan card.
  assert.match(html, /Your subscription/);
  assert.match(html, /Input bandwidth/);
  assert.doesNotMatch(html, /Threadify plan|Fused Registry/);
  assert.doesNotMatch(html, /Auto-Topup Status|Billing Cycle/);
});

test('a zero AI balance still offers top-up and a zero limit means no monthly limit', () => {
  const html = render({ ...props, billingInfo: plan({ ...wallet, credit_balance_millicents: 0, max_monthly_charge_millicents: 0 }) });
  assert.match(html, /\$0\.00/);
  assert.match(html, /No AI credits remaining/);
  assert.match(html, /Buy AI credits/);
  assert.match(html, /Buy \$10 in AI credits/);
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
  assert.doesNotMatch(reader, /Buy \$|Save Limit/);
});

test('missing or unavailable wallets do not fabricate a zero balance and still offer checkout', () => {
  for (const creditAccount of [undefined, null, { ...wallet, available: false }, { available: true }]) {
    const html = render({ ...props, billingInfo: plan(creditAccount) });
    assert.match(html, /AI credit balance is unavailable/);
    assert.match(html, /Your subscription/);
    assert.match(html, /Buy \$10 in AI credits/);
    assert.doesNotMatch(html, /Save Limit|\$0\.00|No AI credits remaining/);
  }
});

test('billing readers see their balance without actions that require company.update', () => {
  const html = render({ ...props, canManage: false, billingInfo: plan(wallet) });
  assert.match(html, /\$12\.34567/);
  assert.match(html, /Ask a workspace administrator/);
  assert.doesNotMatch(html, /Buy \$|Save Limit/);
});

test('the current plan card shows the account limits, other plans the catalogue', () => {
  const html = render({ ...props, billingInfo: { ...plan(wallet), subscription_plan: 'dev', plans: offers } });
  const dev = html.slice(html.indexOf('>Dev<'), html.indexOf('>Scale-Up<'));
  assert.match(dev, /1 GiB/); // the account's own input bandwidth, not the Dev catalogue's 10 GiB
  assert.doesNotMatch(dev, /10 GiB/);
  assert.match(html.slice(html.indexOf('>Scale-Up<')), /100 GiB/);
  assert.match(html, /reset at the start of each UTC calendar month/);
});

test('without plan pricing the subscription card still lists current allowances', () => {
  const html = render({ ...props, billingInfo: plan(wallet) });
  assert.match(html, /Plan pricing is temporarily unavailable/);
  assert.match(html, /Input bandwidth/);
  assert.match(html, /Unlimited/); // entity profiles -1
});

test('legacy billing still reads its balance field', () => {
  const html = render({ ...props, billingInfo: { credit_account: { balance_millicents: 2500000 } } });
  assert.match(html, /\$25\.00/);
  assert.match(html, /Buy \$10 in AI credits/);
});

test('eligible Dev customers see live plan prices and the Scale-Up checkout entry', () => {
  const html = render({ ...props, billingInfo: { ...plan(wallet), subscription_plan: 'dev', status: 'active', plans: offers, upgrade: { available: true, target_plan: 'scale-up' } } });
  assert.match(html, /Your subscription/);
  assert.match(html, /Dev plan/);
  assert.match(html, /\$199\.00 \/ month/);
  assert.match(html, /Upgrade to Scale-Up/);
  assert.doesNotMatch(html, /Continue to checkout/);
});

test('Scale-Up customers get contact guidance and unsafe contact URLs are rejected', () => {
  const html = render({ ...props, billingInfo: { ...plan(wallet), subscription_plan: 'scale-up', plans: offers, contact_url: 'mailto:hello@usefused.com', upgrade: { available: false, reason: 'contact_required' } } });
  assert.match(html, /higher limits or to scale down/);
  assert.match(html, /mailto:hello@usefused.com/);
  assert.doesNotMatch(html, /Upgrade to Scale-Up/);

  const unsafe = render({ ...props, billingInfo: { ...plan(wallet), subscription_plan: 'scale-up', plans: offers, contact_url: 'javascript:alert(1)' } });
  assert.doesNotMatch(unsafe, /javascript:alert/);
});

test('payment and hosted rollout states are explained separately', () => {
  const base = { ...plan(wallet), subscription_plan: 'dev', plans: offers, pending_plan: 'scale-up' };
  const payment = render({ ...props, billingInfo: { ...base, pending_change: 'awaiting_payment' } });
  assert.match(payment, /checkout is pending/);
  assert.doesNotMatch(payment, /subscription is active/);

  const rollout = render({ ...props, billingInfo: { ...base, pending_change: '', subscription_plan: 'scale-up', provisioning: { status: 'pending' } } });
  assert.match(rollout, /upgraded subscription is active/);
  assert.doesNotMatch(rollout, /checkout is pending/);
});

test('hosted active plans offer cancellation for admins and display scheduled end and instance deletion dates', () => {
  const active = render({
    ...props,
    onCancelPlan() {},
    billingInfo: {
      ...plan(wallet),
      subscription_plan: 'dev',
      status: 'active',
      hosted_threadify: true,
      plans: offers,
      cancel: { available: true, deletion_grace_days: 1 },
    },
  });
  assert.match(active, /Cancel plan/);

  const reader = render({
    ...props,
    canManage: false,
    onCancelPlan() {},
    billingInfo: {
      ...plan(wallet),
      subscription_plan: 'dev',
      status: 'active',
      hosted_threadify: true,
      plans: offers,
      cancel: { available: true },
    },
  });
  assert.doesNotMatch(reader, /Cancel plan/);

  const scheduled = render({
    ...props,
    onCancelPlan() {},
    billingInfo: {
      ...plan(wallet),
      subscription_plan: 'dev',
      status: 'active',
      hosted_threadify: true,
      plans: offers,
      cancellation: {
        status: 'scheduled',
        effective_at: '2026-12-31T00:00:00Z',
        instance_deletion_at: '2027-01-01T00:00:00Z',
        deletion_grace_days: 1,
      },
    },
  });
  assert.match(scheduled, /scheduled to end on Dec 31, 2026/);
  assert.match(scheduled, /permanently deleted by Jan 1, 2027/);
  assert.doesNotMatch(scheduled, /Cancel plan/);
  assert.doesNotMatch(scheduled, /Upgrade to Scale-Up/);
});
