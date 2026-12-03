import { useState, useEffect } from 'react';
import { GetCurrentPlanResponse } from '~/lib/api';
import Alert from '~/components/Alert';

interface BillingTabProps {
  billingInfo: GetCurrentPlanResponse | null;
  canManage: boolean;
  loading: boolean;
  onTopUp: (amount: number) => void;
  onUpdateMonthlyLimit: (limit: string) => void;
}

export function BillingTab(props: BillingTabProps) {
  const { billingInfo } = props;
  if (!billingInfo) return <p role="status" className="text-sm text-stone-500">Billing information is not available yet.</p>;
  if (billingInfo.billing_source !== 'registry') return <CreditControls {...props} />;

  const wallet = billingInfo.credit_account;
  return <div className="space-y-6">
    {wallet?.available && Number.isFinite(wallet.credit_balance_millicents)
      ? <CreditControls {...props} />
      : <Alert type="info" message="AI credit balance is unavailable. Check your account in Fused Registry." />}
    <RegistryAllowances billingInfo={billingInfo} />
  </div>;
}

function CreditControls({ billingInfo, canManage, loading, onTopUp, onUpdateMonthlyLimit }: BillingTabProps) {
  const [topUpAmount, setTopUpAmount] = useState(10);
  const [customAmount, setCustomAmount] = useState('');
  const [showCustomInput, setShowCustomInput] = useState(false);
  const [maxMonthlyLimit, setMaxMonthlyLimit] = useState('');

  const creditAccount = billingInfo?.credit_account;
  const isRegistry = billingInfo?.billing_source === 'registry';

  // Initialize maxMonthlyLimit with current value when billingInfo loads
  useEffect(() => {
    if (creditAccount?.max_monthly_charge_millicents) {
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

  const handleTopUp = () => {
    if (!canManage || loading) return;
    const amount = showCustomInput ? parseFloat(customAmount) : topUpAmount;
    if (!isNaN(amount) && amount > 0) {
      onTopUp(amount);
    }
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
            {canManage ? <div className="border-t border-gray-100 pt-6">
              <h4 className="text-sm font-medium text-gray-900 mb-4">{isRegistry ? 'Top up AI credits' : 'Add Credits'}</h4>
              
              {/* Preset amounts */}
              <div className="flex flex-wrap items-center gap-3 mb-4">
                {[10, 25, 50, 100].map((amt) => (
                  <button
                    key={amt}
                    onClick={() => {
                      setTopUpAmount(amt);
                      setCustomAmount('');
                      setShowCustomInput(false);
                    }}
                    className={`px-4 py-2 text-sm font-extrabold rounded-lg border-2 transition-colors ${
                      !showCustomInput && topUpAmount === amt
                        ? 'border-ink bg-sun text-ink shadow-sm'
                        : 'border-ink/30 bg-white text-gray-700 hover:border-ink hover:bg-sun-light'
                    }`}
                  >
                    ${amt}
                  </button>
                ))}
                <button
                  onClick={() => {
                    setShowCustomInput(true);
                    setCustomAmount('');
                  }}
                  className={`px-4 py-2 text-sm font-extrabold rounded-lg border-2 transition-colors ${
                    showCustomInput
                      ? 'border-ink bg-sun text-ink shadow-sm'
                      : 'border-ink/30 bg-white text-gray-700 hover:border-ink hover:bg-sun-light'
                  }`}
                >
                  Custom
                </button>
              </div>

              {/* Custom amount input */}
              {showCustomInput && (
                <div className="mb-4">
                  <div className="relative">
                    <span className="absolute left-3 top-1/2 -translate-y-1/2 text-gray-500 text-sm">$</span>
                    <input
                      type="number"
                      placeholder="Enter amount"
                      value={customAmount}
                      onChange={(e) => setCustomAmount(e.target.value)}
                      className="w-full pl-8 pr-3 py-2 border-2 border-ink rounded-md text-sm focus:outline-none focus:ring-[3px] focus:ring-cloud-dark focus:border-ink"
                      autoFocus
                    />
                  </div>
                </div>
              )}

              <button 
                onClick={handleTopUp}
                disabled={loading}
                className="w-full px-6 py-2.5 bg-pitch text-ink rounded-md text-sm font-extrabold disabled:opacity-50 disabled:cursor-not-allowed border-[2.5px] border-ink shadow-sm press"
              >
                {loading ? 'Processing...' : `${isRegistry ? 'Top up' : 'Add'} $${customAmount || topUpAmount}`}
              </button>
              {isRegistry && <p className="mt-2 text-xs text-gray-500">Continue to checkout to pay for your AI credits.</p>}
            </div> : <p className="border-t border-gray-100 pt-6 text-sm text-gray-600">Ask a workspace administrator to add credits or change the spending limit.</p>}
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

// Registry values are display-only; plan changes are applied at the billing source.
function RegistryAllowances({ billingInfo }: { billingInfo: GetCurrentPlanResponse }) {
  const limits = billingInfo.entitlements;
  const formatLimit = (value: number | undefined, bytes = false) => {
    if (value === undefined) return 'Unavailable';
    if (value === -1) return 'Unlimited';
    if (!bytes) return value.toLocaleString();
    if (value >= 1024 ** 3) return `${(value / 1024 ** 3).toLocaleString(undefined, { maximumFractionDigits: 2 })} GiB`;
    if (value >= 1024 ** 2) return `${(value / 1024 ** 2).toLocaleString(undefined, { maximumFractionDigits: 2 })} MiB`;
    return `${value.toLocaleString()} bytes`;
  };
  const rows = [
    ['Monthly input bandwidth', formatLimit(limits?.input_bandwidth_bytes, true)],
    ['Monthly output bandwidth', formatLimit(limits?.output_bandwidth_bytes, true)],
    ['Incoming requests per second', formatLimit(limits?.input_requests_per_second)],
    ['Entity profiles', formatLimit(limits?.entity_profile_limit)],
  ];
  return (
    <section className="w-full rounded-2xl border-[3px] border-ink bg-white p-8 shadow-md">
      <h3 className="font-display text-2xl text-ink">Threadify plan</h3>
      <p className="mt-2 text-sm text-gray-600">Your plan is managed in Fused Registry. These are your current allowances.</p>
      <dl className="mt-6 divide-y divide-gray-100">
        {rows.map(([label, value]) => <div key={label} className="flex justify-between gap-6 py-3"><dt className="text-sm text-gray-600">{label}</dt><dd className="text-sm font-medium text-gray-900">{value}</dd></div>)}
      </dl>
      <p className="mt-6 text-sm text-gray-500">Threads have no count or individual size quota. Stored data is limited by your database capacity. Monthly bandwidth allowances reset at the start of each UTC calendar month.</p>
    </section>
  );
}
