import { useState, useEffect } from 'react';
import { GetCurrentPlanResponse } from '~/lib/api';
import Alert from '~/components/Alert';

interface BillingTabProps {
  billingInfo: GetCurrentPlanResponse | null;
  canManage: boolean;
  loading: boolean;
  upgrading: boolean;
  canceling?: boolean;
  onTopUp: (amount: number) => void;
  onUpdateMonthlyLimit: (limit: string) => void;
  onUpgrade: () => void;
  onCancelPlan?: () => void;
}

export function BillingTab(props: BillingTabProps) {
  const { billingInfo } = props;
  if (!billingInfo) return <p role="status" className="text-sm text-stone-500">Billing information is not available yet.</p>;
  if (billingInfo.billing_source !== 'registry') return <CreditControls {...props} />;

  const wallet = billingInfo.credit_account;
  return <div className="space-y-6">
    <PlanPricing {...props} />
    {wallet?.available && Number.isFinite(wallet.credit_balance_millicents)
      ? <CreditControls {...props} />
      : <section className="rounded-2xl border-[3px] border-ink bg-white p-6 shadow-md">
          <h3 className="font-display text-2xl text-ink">AI credits</h3>
          <Alert type="info" message="Your AI credit balance is unavailable right now. Checkout will verify whether this account can buy credits." className="mt-4" />
          {props.canManage
            ? <TopUpForm loading={props.loading} onTopUp={props.onTopUp} />
            : <p className="mt-4 text-sm text-gray-600">Ask a workspace administrator to buy AI credits.</p>}
        </section>}
  </div>;
}

function safeContactURL(raw?: string): string | undefined {
  if (!raw) return undefined;
  try {
    const url = new URL(raw);
    return (url.protocol === 'https:' && !url.username && !url.password) || url.protocol === 'mailto:' ? raw : undefined;
  } catch {
    return undefined;
  }
}

function planChangeMessage(reason?: string): string {
  switch (reason) {
    case 'payment_pending': return 'Your plan payment is being confirmed.';
    case 'provisioning_busy': return 'A hosted Engine change is already in progress.';
    case 'provisioning_unsupported': return 'This hosted Engine cannot be upgraded online yet. Contact us for help.';
    case 'not_hosted': return 'Self-hosted plan changes are handled with our team.';
    case 'account_suspended': return 'Your account needs attention before it can change plans.';
    case 'subscription_inactive': return 'An active subscription is required before upgrading.';
    case 'billing_unavailable': return 'Plan changes are temporarily unavailable.';
    case 'contact_required': return 'Contact us to change this plan.';
    default: return 'Online upgrades are unavailable for this account.';
  }
}

function cancelReasonMessage(reason?: string): string {
  switch (reason) {
    case 'already_canceling': return 'Your plan cancellation is already scheduled.';
    case 'provisioning_busy': return 'Wait for the current hosted Engine change to finish before canceling your plan.';
    case 'not_hosted': return 'Self-hosted plan changes are handled with our team.';
    case 'subscription_inactive': return 'There is no active subscription to cancel.';
    case 'billing_unavailable': return 'Online plan cancellation is temporarily unavailable.';
    case 'contact_required': return 'Contact us to cancel this plan.';
    default: return 'Online cancellation is unavailable for this account. Contact us for help.';
  }
}

function formatUtcDate(raw?: string | null): string | undefined {
  if (!raw) return undefined;
  const date = new Date(raw);
  if (Number.isNaN(date.getTime())) return undefined;
  return date.toLocaleDateString('en-US', { month: 'short', day: 'numeric', year: 'numeric', timeZone: 'UTC' });
}

function PlanPricing({ billingInfo, canManage, upgrading, canceling = false, onUpgrade, onCancelPlan }: BillingTabProps) {
  const [confirming, setConfirming] = useState(false);
  const [reprovisionAcknowledged, setReprovisionAcknowledged] = useState(false);
  const [downgradeAcknowledged, setDowngradeAcknowledged] = useState(false);
  const [confirmingCancel, setConfirmingCancel] = useState(false);
  const [deletionAcknowledged, setDeletionAcknowledged] = useState(false);
  const current = billingInfo?.subscription_plan;
  const offers = billingInfo?.plans ?? [];
  const currentOffer = offers.find(offer => offer.id === current);
  const contactURL = safeContactURL(billingInfo?.contact_url);
  const provisioning = billingInfo?.provisioning;
  const changing = provisioning?.status === 'pending' || provisioning?.status === 'reprovisioning';
  const awaitingPayment = billingInfo?.pending_change === 'awaiting_payment' && !changing;
  const scheduledChange = billingInfo?.pending_change === 'scheduled' && !changing;
  const cancellation = billingInfo?.cancellation;
  const isCanceling = Boolean(cancellation && ['scheduled', 'canceling', 'canceled'].includes(cancellation.status ?? ''))
    || billingInfo?.pending_change === 'canceling'
    || billingInfo?.status === 'canceled';
  const canUpgrade = canManage && !isCanceling && billingInfo?.upgrade?.available === true && billingInfo.upgrade.target_plan === 'scale-up';
  const canCancel = Boolean(onCancelPlan) && canManage && !isCanceling && (
    billingInfo?.cancel?.available === true
    || (billingInfo?.cancel === undefined && billingInfo?.hosted_threadify === true && !changing && !awaitingPayment && ['active', 'past_due', 'trialing'].includes(billingInfo?.status ?? ''))
  );
  const periodEndDate = formatUtcDate(cancellation?.effective_at ?? billingInfo?.change_at ?? billingInfo?.access_until);
  const currentPeriodEndDate = formatUtcDate(billingInfo?.access_until);
  const deletionDate = formatUtcDate(cancellation?.instance_deletion_at);
  const cancellationMessage = periodEndDate
    ? `Your subscription is scheduled to end on ${periodEndDate}. You keep access until then, and your hosted instance and its data will be permanently deleted ${deletionDate ? `by ${deletionDate}` : 'within 1 day after your billing period ends'}.`
    : deletionDate
      ? `Your subscription has been canceled. Your hosted instance and its data will be permanently deleted by ${deletionDate}.`
      : 'Your subscription is scheduled for cancellation. You keep access until the end of your current billing period, after which your hosted instance and its data will be permanently deleted within 1 day.';

  return <section className="rounded-2xl border-[3px] border-ink bg-white p-5 shadow-md sm:p-8" aria-labelledby="subscription-heading">
    <div className="flex flex-wrap items-start justify-between gap-3">
      <div>
        <h2 id="subscription-heading" className="font-display text-2xl text-ink">Your subscription</h2>
        <p className="mt-2 text-sm text-gray-600">{currentOffer ? `${currentOffer.name} plan` : current ? `${current} plan` : 'Plan details are not available yet.'}</p>
        <p className="mt-1 text-xs text-gray-500">This account plan also affects Fused entitlements if you use both products.</p>
      </div>
      {billingInfo?.status && <span className="rounded-full border-2 border-ink bg-cream px-3 py-1 text-xs font-bold capitalize text-ink">{billingInfo.status.replaceAll('_', ' ')}</span>}
    </div>
    {isCanceling && <Alert type="warning" className="mt-5" message={cancellationMessage} />}
    {awaitingPayment && <Alert type="info" className="mt-5" message="Your plan checkout is pending. Your current plan stays in effect until payment is confirmed." />}
    {scheduledChange && !isCanceling && <Alert type="info" className="mt-5" message="A plan change is scheduled. Your current plan stays in effect until that change takes effect." />}
    {changing && <Alert type="info" className="mt-5" message={provisioning?.status === 'pending'
      ? 'Your upgraded subscription is active. The hosted Engine is waiting to be reprovisioned.'
      : 'Your upgraded plan is being applied to the hosted Engine. This page refreshes until the new capacity is ready.'} />}
    {(provisioning?.status === 'blocked' || provisioning?.status === 'failed') &&
      <Alert type="warning" className="mt-5" message="Your plan changed, but the hosted Engine needs attention before its new capacity is ready. Contact us for help." />}
    {offers.length > 0 && <div className="mt-6 grid gap-4 md:grid-cols-2 xl:grid-cols-3">
      {offers.map(offer => {
        const isCurrent = offer.id === current;
        const price = typeof offer.monthly_price_cents === 'number'
          ? new Intl.NumberFormat('en-US', { style: 'currency', currency: offer.currency || 'USD' }).format(offer.monthly_price_cents / 100)
          : null;
        return <div key={offer.id} className={`flex min-w-0 flex-col rounded-xl border-[2.5px] p-5 ${isCurrent ? 'border-ink bg-sun-light' : 'border-ink/20 bg-white'}`}>
          <div className="flex items-start justify-between gap-2">
            <h3 className="font-display text-xl text-ink">{offer.name}</h3>
            {isCurrent && <span className="rounded-full bg-ink px-2.5 py-1 text-[11px] font-bold text-white">Current</span>}
          </div>
          <p className="mt-2 text-lg font-extrabold text-ink">{offer.contact_sales ? 'Contact us' : price ? `${price} / month` : 'Price on request'}</p>
          {/* The current plan shows this account's own limits, which can differ from the catalogue. */}
          <PlanLimits limits={isCurrent ? billingInfo?.entitlements ?? offer.entitlements : offer.entitlements} />
          {offer.id === 'scale-up' && !isCurrent && canUpgrade &&
            <button type="button" onClick={() => { setConfirming(true); setConfirmingCancel(false); }} className="mt-5 rounded-lg border-[2.5px] border-ink bg-pitch px-4 py-2 text-sm font-extrabold text-ink shadow-sm press">Upgrade to Scale-Up</button>}
        </div>;
      })}
    </div>}
    {offers.length === 0 && <div className="mt-5 max-w-sm">
      <p className="text-sm text-gray-600">Plan pricing is temporarily unavailable. Your current allowances:</p>
      <PlanLimits limits={billingInfo?.entitlements} />
    </div>}
    <p className="mt-5 text-xs text-gray-500">Bandwidth allowances reset at the start of each UTC calendar month. Threads have no count or size quota; stored data is limited by your database capacity.</p>
    {!canUpgrade && !isCanceling && current === 'dev' && <p className="mt-5 text-sm text-gray-600">{canManage ? planChangeMessage(billingInfo?.upgrade?.reason) : 'Ask a workspace administrator to upgrade this plan.'}</p>}
    {current === 'scale-up' && !isCanceling && <p className="mt-5 text-sm text-gray-600">For higher limits or to scale down, contact our team. Self-service downgrades are unavailable.</p>}
    {!isCanceling && canManage && billingInfo?.cancel?.available === false && billingInfo.cancel.reason && billingInfo.cancel.reason !== 'not_hosted' &&
      <p className="mt-3 text-sm text-gray-600">{cancelReasonMessage(billingInfo.cancel.reason)}</p>}
    {(contactURL || (canCancel && !confirmingCancel)) && (
      <div className="mt-4 flex flex-wrap items-center gap-3">
        {contactURL &&
          <a href={contactURL} className="inline-flex rounded-lg border-2 border-ink bg-white px-4 py-2 text-sm font-extrabold text-ink hover:bg-cream">Contact us about your plan</a>}
        {canCancel && !confirmingCancel &&
          <button type="button" onClick={() => { setConfirmingCancel(true); setConfirming(false); setDeletionAcknowledged(false); }}
            className="inline-flex rounded-lg border-2 border-ink bg-white px-4 py-2 text-sm font-extrabold text-red-700 hover:bg-red-50">
            Cancel plan
          </button>}
      </div>
    )}
    {confirming && canUpgrade && <div className="mt-6 rounded-xl border-[2.5px] border-ink bg-amber-50 p-5" role="group" aria-label="Confirm Scale-Up upgrade">
      <h3 className="font-display text-xl text-ink">Before you upgrade</h3>
      <p className="mt-2 text-sm text-amber-950">After checkout, your hosted Engine will be reprovisioned for Scale-Up. It may briefly restart while its capacity changes.</p>
      <p className="mt-2 text-sm text-amber-950">You cannot downgrade yourself. Contact our team if you need to scale down later.</p>
      <p className="mt-2 text-sm text-amber-950">The account plan is shared with Fused. If you have a hosted Fused Engine, its limits and capacity may also change.</p>
      <label className="mt-4 flex items-start gap-2 text-sm text-ink"><input type="checkbox" checked={reprovisionAcknowledged} onChange={event => setReprovisionAcknowledged(event.target.checked)} className="mt-1" />I understand my Engine will be reprovisioned.</label>
      <label className="mt-2 flex items-start gap-2 text-sm text-ink"><input type="checkbox" checked={downgradeAcknowledged} onChange={event => setDowngradeAcknowledged(event.target.checked)} className="mt-1" />I understand there is no self-service downgrade.</label>
      <div className="mt-5 flex flex-wrap gap-3">
        <button type="button" onClick={onUpgrade} disabled={upgrading || !reprovisionAcknowledged || !downgradeAcknowledged}
          className="rounded-lg border-[2.5px] border-ink bg-pitch px-4 py-2 text-sm font-extrabold text-ink shadow-sm press disabled:cursor-not-allowed disabled:opacity-50">
          {upgrading ? 'Opening checkout…' : 'Continue to checkout'}
        </button>
        <button type="button" onClick={() => setConfirming(false)} disabled={upgrading} className="rounded-lg border-2 border-ink bg-white px-4 py-2 text-sm font-bold text-ink">Cancel</button>
      </div>
    </div>}
    {confirmingCancel && canCancel && <div className="mt-6 rounded-xl border-[2.5px] border-ink bg-red-50 p-5" role="group" aria-label="Confirm plan cancellation">
      <h3 className="font-display text-xl text-ink">Cancel your plan</h3>
      <p className="mt-2 text-sm text-red-950">
        {currentPeriodEndDate
          ? `Your subscription will not renew, and you will keep access until the end of your current billing period (${currentPeriodEndDate}).`
          : 'Your subscription will not renew, and you will keep access until the end of your current billing period.'}
      </p>
      <p className="mt-2 text-sm font-semibold text-red-950">
        After your billing period ends, your hosted Threadify instance and all its data will be permanently deleted within 1 day. Export anything you need before the end of your period.
      </p>
      <p className="mt-2 text-sm text-red-950">The account plan is shared with Fused. Canceling also affects Fused entitlements on this account.</p>
      <label className="mt-4 flex items-start gap-2 text-sm text-ink">
        <input type="checkbox" checked={deletionAcknowledged} onChange={event => setDeletionAcknowledged(event.target.checked)} className="mt-1" />
        I understand I have until the end of my current billing period, after which my hosted instance and its data will be permanently deleted.
      </label>
      <div className="mt-5 flex flex-wrap gap-3">
        <button type="button" onClick={() => onCancelPlan?.()} disabled={canceling || !deletionAcknowledged}
          className="rounded-lg border-[2.5px] border-ink bg-coral px-4 py-2 text-sm font-extrabold text-ink shadow-sm press disabled:cursor-not-allowed disabled:opacity-50">
          {canceling ? 'Canceling plan…' : 'Confirm cancellation'}
        </button>
        <button type="button" onClick={() => { setConfirmingCancel(false); setDeletionAcknowledged(false); }} disabled={canceling}
          className="rounded-lg border-2 border-ink bg-white px-4 py-2 text-sm font-bold text-ink">
          Keep my plan
        </button>
      </div>
    </div>}
  </section>;
}

function TopUpForm({ loading, onTopUp }: Pick<BillingTabProps, 'loading' | 'onTopUp'>) {
  const [topUpAmount, setTopUpAmount] = useState(10);
  const [customAmount, setCustomAmount] = useState('');
  const [showCustomInput, setShowCustomInput] = useState(false);
  const amount = showCustomInput ? Number(customAmount) : topUpAmount;
  const validAmount = Number.isFinite(amount) && amount >= 0.01 && (!showCustomInput || /^\d+(\.\d{1,2})?$/.test(customAmount));
  const amountLabel = Number.isFinite(amount) ? amount.toLocaleString('en-US', { minimumFractionDigits: showCustomInput ? 2 : 0, maximumFractionDigits: 2 }) : '0';

  return <div className="border-t border-gray-100 pt-6">
    <h4 className="mb-2 text-sm font-bold text-gray-900">Buy AI credits</h4>
    <p className="mb-4 text-xs text-gray-500">Choose an amount, then review the payment in checkout.</p>
    <div className="mb-4 flex flex-wrap items-center gap-3">
      {[10, 25, 50, 100].map(amt => <button key={amt} type="button" onClick={() => { setTopUpAmount(amt); setCustomAmount(''); setShowCustomInput(false); }}
        className={`rounded-lg border-2 px-4 py-2 text-sm font-extrabold transition-colors ${!showCustomInput && topUpAmount === amt ? 'border-ink bg-sun text-ink shadow-sm' : 'border-ink/30 bg-white text-gray-700 hover:border-ink hover:bg-sun-light'}`}>
        ${amt}
      </button>)}
      <button type="button" onClick={() => { setShowCustomInput(true); setCustomAmount(''); }}
        className={`rounded-lg border-2 px-4 py-2 text-sm font-extrabold transition-colors ${showCustomInput ? 'border-ink bg-sun text-ink shadow-sm' : 'border-ink/30 bg-white text-gray-700 hover:border-ink hover:bg-sun-light'}`}>
        Custom
      </button>
    </div>
    {showCustomInput && <label className="mb-4 block text-sm font-medium text-gray-900">
      Amount in USD
      <input type="number" min="0.01" step="0.01" value={customAmount} onChange={event => setCustomAmount(event.target.value)}
        className="mt-1 w-full rounded-md border-2 border-ink px-3 py-2 text-sm focus:outline-none focus:ring-[3px] focus:ring-cloud-dark" autoFocus />
    </label>}
    <button type="button" onClick={() => onTopUp(amount)} disabled={loading || !validAmount}
      className="w-full rounded-md border-[2.5px] border-ink bg-pitch px-6 py-2.5 text-sm font-extrabold text-ink shadow-sm press disabled:cursor-not-allowed disabled:opacity-50">
      {loading ? 'Opening checkout…' : `Buy $${amountLabel} in AI credits`}
    </button>
  </div>;
}

function CreditControls({ billingInfo, canManage, loading, onTopUp, onUpdateMonthlyLimit }: BillingTabProps) {
  const [maxMonthlyLimit, setMaxMonthlyLimit] = useState('');

  const creditAccount = billingInfo?.credit_account;
  const isRegistry = billingInfo?.billing_source === 'registry';

  // Initialize maxMonthlyLimit with current value when billingInfo loads
  useEffect(() => {
    if (creditAccount?.max_monthly_charge_millicents !== undefined) {
      const currentLimit = (creditAccount.max_monthly_charge_millicents / 100000).toFixed(2);
      setMaxMonthlyLimit(currentLimit);
    }
  }, [creditAccount?.max_monthly_charge_millicents]);

  const formatMicroCurrency = (millicents: number | undefined | null) => {
    if (!millicents) return '0.00';
    const dollars = millicents / 100000;
    if (millicents % 1000 === 0) {
      return dollars.toFixed(2);
    }
    return dollars.toFixed(5).replace(/0+$/, '');
  };

  const handleUpdateLimit = () => {
    if (!canManage || loading) return;
    onUpdateMonthlyLimit(maxMonthlyLimit);
    setMaxMonthlyLimit('');
  };

  const formatBillingDate = (dateString: string): string => {
    const date = new Date(dateString);
    const day = date.getDate();
    const month = date.toLocaleDateString('en-US', { month: 'short' });
    const year = date.getFullYear();
    const suffix = (day: number) => {
      if (day > 3 && day < 21) return 'th';
      switch (day % 10) {
        case 1: return 'st';
        case 2: return 'nd';
        case 3: return 'rd';
        default: return 'th';
      }
    };
    return `${day}${suffix(day)} ${month} ${year}`;
  };

  const monthlyCharged = creditAccount?.monthly_charged_millicents || 0;
  const monthlyLimit = creditAccount?.max_monthly_charge_millicents || 0;
  const limitReached = monthlyLimit > 0 && monthlyCharged >= monthlyLimit;
  const noAICredits = isRegistry && (creditAccount?.credit_balance_millicents ?? 0) <= 0;
  const progressPercent = monthlyLimit > 0 ? Math.min(100, (monthlyCharged / monthlyLimit) * 100) : 0;
  const progressColor = monthlyLimit > 0 && monthlyCharged >= monthlyLimit
    ? 'bg-red-500'
    : monthlyLimit > 0 && (monthlyCharged / monthlyLimit) >= 0.8
    ? 'bg-yellow-500'
    : 'bg-emerald-500';

  return (
    <div key="billing-tab" className="max-w-6xl space-y-4">
      {noAICredits && <Alert type="warning" message="No AI credits remaining. Top up to use the Threadify Cloud AI gateway." />}
      {isRegistry && limitReached && <Alert type="warning" message={canManage
        ? 'Monthly AI spending limit reached. Increase the limit to continue; adding credits alone won’t raise it.'
        : 'Monthly AI spending limit reached. Ask a workspace administrator to review the limit.'} />}
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-6">
        {/* Left Column - Balance & Credits */}
        <div className="space-y-6">
          {/* Main Balance Section */}
          <div className="bg-white border-[3px] border-ink rounded-2xl shadow-md p-8">
            <div className="flex items-center justify-between mb-6">
              <div>
                <h3 className="text-sm font-medium text-gray-500 mb-1">{isRegistry ? 'Fused AI credits' : 'Current Balance'}</h3>
                <div className="font-display text-4xl text-ink">
                  ${formatMicroCurrency(isRegistry ? creditAccount?.credit_balance_millicents : creditAccount?.balance_millicents)}
                </div>
              </div>
              <div className="text-right">
                <div className="text-sm text-gray-500 mb-1">Monthly Usage</div>
                <div className="font-display text-2xl text-ink">
                  ${formatMicroCurrency(creditAccount?.monthly_charged_millicents)}
                </div>
                <div className="text-xs text-gray-500">
                  {monthlyLimit > 0 ? `of $${formatMicroCurrency(monthlyLimit)} limit` : 'No monthly limit'}
                </div>
              </div>
            </div>

            {/* Usage Progress Bar */}
            <div className="mb-8">
              <div className="w-full bg-gray-100 rounded-full h-2">
                <div 
                  className={`h-2 rounded-full transition-all ${progressColor}`}
                  style={{ width: `${progressPercent}%` }}
                ></div>
              </div>
            </div>

            {/* Add Credits Section */}
            {canManage ? <TopUpForm loading={loading} onTopUp={onTopUp} /> : <p className="border-t border-gray-100 pt-6 text-sm text-gray-600">Ask a workspace administrator to add credits or change the spending limit.</p>}
          </div>
        </div>

        {/* Right Column - Billing Details */}
        <div className="space-y-6">
          {/* Billing Cycle */}
          {!isRegistry && <div className="bg-white border-[3px] border-ink rounded-2xl shadow-md p-6">
            <div className="text-sm text-gray-500 mb-1">Billing Cycle</div>
            <div className="text-lg font-semibold text-gray-900">
              {creditAccount?.billing_cycle_start
                ? `Started ${formatBillingDate(creditAccount.billing_cycle_start)}`
                : 'No active cycle'}
            </div>
          </div>}

          {/* Auto-Topup Status */}
          {!isRegistry && <div className="bg-white border-[3px] border-ink rounded-2xl shadow-md p-6">
            <h4 className="text-sm font-medium text-gray-900 mb-4">Auto-Topup Status</h4>
            <div className="space-y-3">
              {creditAccount?.auto_topup_millicents && creditAccount.auto_topup_millicents > 0 ? (
                <div className="flex items-center justify-between">
                  <div>
                    <div className="text-sm font-medium text-gray-900">Enabled</div>
                    <div className="text-xs text-gray-500">
                      ${formatMicroCurrency(creditAccount.auto_topup_millicents)} when balance is low
                    </div>
                  </div>
                  <span className="inline-flex items-center px-2.5 py-0.5 rounded-full text-xs font-medium bg-green-200 text-ink ring-2 ring-inset ring-ink">
                    Active
                  </span>
                </div>
              ) : (
                <div className="flex items-center justify-between">
                  <div className="text-sm text-gray-500">Not configured</div>
                  <span className="inline-flex items-center px-2.5 py-0.5 rounded-full text-xs font-extrabold bg-cream text-gray-800 ring-2 ring-inset ring-ink">
                    Inactive
                  </span>
                </div>
              )}
            </div>
          </div>}

          {/* Monthly Spending Limit */}
          {canManage && <div className="bg-white border-[3px] border-ink rounded-2xl shadow-md p-6">
            <h4 className="text-sm font-medium text-gray-900 mb-4">Monthly Spending Limit</h4>
            <div className="space-y-3">
              <div className="relative">
                <span className="absolute left-3 top-1/2 -translate-y-1/2 text-gray-500 text-sm">$</span>
                <input
                  type="number"
                  value={maxMonthlyLimit}
                  onChange={(e) => setMaxMonthlyLimit(e.target.value)}
                  placeholder="Enter limit"
                  className="w-full pl-8 pr-3 py-2 border-2 border-ink rounded-md text-sm focus:outline-none focus:ring-[3px] focus:ring-cloud-dark focus:border-ink"
                />
              </div>
              <p className="text-xs text-gray-500">
                {isRegistry ? 'Set a maximum monthly budget for Fused AI usage' : 'Set a maximum monthly budget for Threadify usage'}
              </p>
              <button
                onClick={handleUpdateLimit}
                disabled={loading}
                className="w-full px-4 py-2 bg-pitch text-ink rounded-md text-sm font-extrabold disabled:opacity-50 disabled:cursor-not-allowed border-[2.5px] border-ink shadow-sm press"
              >
                {loading ? 'Saving...' : 'Save Limit'}
              </button>
            </div>
          </div>}
        </div>
      </div>
    </div>
  );
}

function formatPlanLimit(value: number | undefined, bytes = false): string {
  if (value === undefined) return 'Unavailable';
  if (value === -1) return 'Unlimited';
  if (!bytes) return value.toLocaleString();
  if (value >= 1024 ** 3) return `${(value / 1024 ** 3).toLocaleString(undefined, { maximumFractionDigits: 2 })} GiB`;
  if (value >= 1024 ** 2) return `${(value / 1024 ** 2).toLocaleString(undefined, { maximumFractionDigits: 2 })} MiB`;
  return `${value.toLocaleString()} bytes`;
}

type Limits = NonNullable<GetCurrentPlanResponse['entitlements']>;

function PlanLimits({ limits }: { limits?: Limits }) {
  return <dl className="mt-4 space-y-2 text-xs text-gray-700">
    <div className="flex justify-between gap-3"><dt>Input bandwidth</dt><dd className="font-bold">{formatPlanLimit(limits?.input_bandwidth_bytes, true)}</dd></div>
    <div className="flex justify-between gap-3"><dt>Output bandwidth</dt><dd className="font-bold">{formatPlanLimit(limits?.output_bandwidth_bytes, true)}</dd></div>
    <div className="flex justify-between gap-3"><dt>Requests / second</dt><dd className="font-bold">{formatPlanLimit(limits?.input_requests_per_second)}</dd></div>
    <div className="flex justify-between gap-3"><dt>Entity profiles</dt><dd className="font-bold">{formatPlanLimit(limits?.entity_profile_limit)}</dd></div>
  </dl>;
}
