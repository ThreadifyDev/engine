import { TabBar } from '~/components/TabBar';
import { useState, useEffect } from 'react';
import { useNavigate, useSearchParams } from 'react-router';
import { api, type User, type GetCurrentPlanResponse, ValidationError } from '~/lib/api';
import WorkspacePage from '~/components/WorkspacePage';
import Alert, { isCreditError } from '~/components/Alert';
import { BillingTab } from '~/components/settings/BillingTab';
import { CompanyTab } from '~/components/settings/CompanyTab';
import { EngineTab } from '~/components/settings/EngineTab';
import { AITab } from '~/components/settings/AITab';
import { TeamTab } from '~/components/settings/TeamTab';
import { TeamsTab } from '~/components/settings/TeamsTab';
import { APIKeysTab } from '~/components/developer/APIKeysTab';
import { ServiceAccountsTab } from '~/components/developer/ServiceAccountsTab';
import { Plus } from 'lucide-react';
import { usePermissions } from '~/components/SessionProvider';

// Your own profile lives at /u/account, opened from your avatar in the sidebar.
const settingsTabs = ['billing', 'ai', 'members', 'teams', 'api-keys', 'service-accounts', 'company', 'engine'] as const;
type SettingsTab = typeof settingsTabs[number];

function parseSettingsTab(
  tabParam: string | null,
  canManageTeams: boolean,
  permsLoading: boolean,
  defaultTab: SettingsTab,
): SettingsTab {
  if (tabParam === 'team') return 'members';
  if (tabParam === 'teams' && !permsLoading && !canManageTeams) return defaultTab;
  if (tabParam && (settingsTabs as readonly string[]).includes(tabParam)) {
    return tabParam as SettingsTab;
  }
  return defaultTab;
}

export default function Settings() {
  const navigate = useNavigate();
  const [searchParams] = useSearchParams();
  const { can, canAny, isServiceAccount, loading: permsLoading } = usePermissions();
  const canManageTeams = canAny(['team.create', 'team.update', 'team.delete']);
  const [user, setUser] = useState<any>(null);

  const visibleTabs: Array<{ value: SettingsTab; label: string }> = [
    ...(!isServiceAccount || canAny(['engine_settings.read', 'company.update']) ? [{ value: 'billing' as const, label: 'Plan & AI credits' }] : []),
    ...(can('ai_settings.read') ? [{ value: 'ai' as const, label: 'AI' }] : []),
    ...(can('member.view') ? [{ value: 'members' as const, label: 'Members' }] : []),
    ...(canManageTeams ? [{ value: 'teams' as const, label: 'Teams' }] : []),
    ...(can('apikey.read') ? [{ value: 'api-keys' as const, label: 'API keys' }] : []),
    ...(can('serviceaccount.read') ? [{ value: 'service-accounts' as const, label: 'Service accounts' }] : []),
    ...(!isServiceAccount && can('company.update') ? [{ value: 'company' as const, label: 'Company' }] : []),
    ...(can('engine_settings.read') ? [{ value: 'engine' as const, label: 'Engine' }] : []),
  ];
  const visibleTabValues = visibleTabs.map(t => t.value);
  const hasVisibleTabs = visibleTabValues.length > 0;
  const defaultTab: SettingsTab = visibleTabValues[0] ?? 'billing';

  // Initialize synchronously from URL query param so reloading a non-billing tab does not flash BillingTab.
  const [activeTab, setActiveTab] = useState<SettingsTab>(() =>
    parseSettingsTab(searchParams.get('tab'), canManageTeams, permsLoading, defaultTab),
  );
  // Separate flags so one action's progress never shows on another tab's button.
  const [billingBusy, setBillingBusy] = useState(false);
  const [companySaving, setCompanySaving] = useState(false);
  const [error, setError] = useState<{ message: string; details?: Array<{ field: string; message: string }> } | null>(null);
  const [success, setSuccess] = useState('');
  const [billingInfo, setBillingInfo] = useState<GetCurrentPlanResponse | null>(null);
  const [billingError, setBillingError] = useState('');
  const [upgrading, setUpgrading] = useState(false);
  const [cancelingPlan, setCancelingPlan] = useState(false);

  const effectiveTab: SettingsTab | null =
    visibleTabValues.includes(activeTab) ? activeTab : (visibleTabValues[0] ?? null);

  // Profile form
  const [profileForm, setProfileForm] = useState({
    full_name: '',
    job_role: '',
  });

  // Company form
  const [companyForm, setCompanyForm] = useState({
    company_name: '',
    industry: '',
    company_size: '',
    use_case: '',
  });

  useEffect(() => {
    // Check for tab in query params
    const tabParam = searchParams.get('tab');
    if (tabParam === 'profile') {
      navigate('/u/account', { replace: true });
      return;
    }
    if (tabParam === 'traces') {
      // Trace ingestion rules moved to Connectors → OpenTelemetry.
      navigate('/u/connectors?tab=opentelemetry', { replace: true });
      return;
    }
    if (tabParam === 'team') {
      setActiveTab('members');
      const next = new URLSearchParams(searchParams);
      next.set('tab', 'members');
      navigate({ search: `?${next.toString()}` }, { replace: true });
      return;
    }
    if (tabParam === 'teams' && !permsLoading && !canManageTeams) {
      setActiveTab(defaultTab);
      const next = new URLSearchParams(searchParams);
      if (hasVisibleTabs) next.set('tab', defaultTab);
      else next.delete('tab');
      const nextSearch = next.toString();
      navigate({ search: nextSearch ? `?${nextSearch}` : '' }, { replace: true });
      return;
    }
    if (tabParam && (settingsTabs as readonly string[]).includes(tabParam)) {
      setActiveTab(tabParam as SettingsTab);
    } else if (!tabParam) {
      setActiveTab(defaultTab);
    }
  }, [navigate, searchParams, permsLoading, canManageTeams, hasVisibleTabs, defaultTab]);

  useEffect(() => {
    // Check authentication
    const token = api.isAuthenticated();
    if (!token) {
      navigate('/login');
      return;
    }

    const storedUser = api.getStoredUser();
    if (storedUser) {
      setUser(storedUser);
      setProfileForm({
        full_name: storedUser.full_name || '',
        job_role: storedUser.job_role || '',
      });
    }

    if (!isServiceAccount && can('company.update')) {
      loadCompanyInfo();
    }
    if (!isServiceAccount || canAny(['engine_settings.read', 'company.update'])) {
      loadBillingInfo();
    }
  }, [navigate, isServiceAccount, can, canAny]);

  const loadCompanyInfo = async () => {
    try {
      const response = await api.getUserProfile();
      if (response.user) {
        setUser((current: User | null) => ({...current, ...response.user}));
        setProfileForm({full_name: response.user.full_name || "", job_role: response.user.job_role || ""});
      }
      if (response.company) {
        setUser((current: User | null) => current ? {...current, company_name: response.company.name} : current);
        setCompanyForm({
          company_name: response.company.name || '',
          industry: response.company.industry || '',
          company_size: response.company.company_size || '',
          use_case: response.company.use_case || '',
        });
      }
    } catch (err) {
      console.error('Failed to load company info:', err);
    }
  };

  const loadBillingInfo = async () => {
    setBillingError('');
    try {
      if (searchParams.get('topup') === 'return' && can('company.update')) {
        await api.syncCredits().catch(() => undefined);
      }
      if (searchParams.get('subscription') === 'return' && can('company.update')) {
        await api.syncPlan();
        navigate('/u/settings?tab=billing', { replace: true });
      }
      const response = await api.getBillingInfo();
      setBillingInfo(response);
    } catch (err) {
      setBillingError(err instanceof Error ? err.message : 'Could not load plan and AI credit information.');
    }
  };

  useEffect(() => {
    const restored = (event: PageTransitionEvent) => {
      if (!event.persisted) return;
      setBillingBusy(false);
      setUpgrading(false);
      setCancelingPlan(false);
    };
    window.addEventListener('pageshow', restored);
    return () => window.removeEventListener('pageshow', restored);
  }, []);

  useEffect(() => {
    if (!billingInfo?.pending_plan && billingInfo?.provisioning?.status !== 'pending' && billingInfo?.provisioning?.status !== 'reprovisioning') return;
    const timer = window.setInterval(() => {
      api.getBillingInfo().then(setBillingInfo).catch(() => undefined);
    }, 15000);
    return () => window.clearInterval(timer);
  }, [billingInfo?.pending_plan, billingInfo?.provisioning?.status]);

  const handlePlanUpgrade = async () => {
    setUpgrading(true);
    setError(null);
    try {
      const response = await api.createPlanUpgrade();
      if (!response.url) throw new Error('No upgrade checkout URL returned from the server');
      window.location.href = response.url;
    } catch (err) {
      setError({ message: err instanceof Error ? err.message : 'Could not start plan upgrade.' });
      setUpgrading(false);
    }
  };

  const handlePlanCancel = async () => {
    setCancelingPlan(true);
    setError(null);
    setSuccess('');
    try {
      const result = await api.cancelPlan();
      await loadBillingInfo();
      setBillingInfo(current => {
        if (!current || current.cancellation || current.pending_change === 'canceling' || current.status === 'canceled') {
          return current;
        }
        return {
          ...current,
          cancellation: {
            status: (result.status as 'scheduled' | 'canceling' | 'canceled') || 'scheduled',
            effective_at: result.effective_at ?? current.access_until ?? null,
            instance_deletion_at: result.instance_deletion_at ?? null,
            deletion_grace_days: result.deletion_grace_days ?? 1,
          },
        };
      });
      setSuccess('Your plan cancellation is scheduled. You keep access until the end of your current billing period, after which your hosted instance will be deleted.');
    } catch (err) {
      setError({ message: err instanceof Error ? err.message : 'Could not cancel plan.' });
    } finally {
      setCancelingPlan(false);
    }
  };

  const handleTopUp = async (amount: number) => {
    setBillingBusy(true);
    setError(null);
    try {
      if (isNaN(amount) || amount <= 0) {
        throw new Error('Please enter a valid top-up amount');
      }
      
      // Convert USD to millicents (1 USD = 100,000 millicents)
      const amountMillicents = Math.round(amount * 100000);
      const response = await api.createCheckoutSession(amountMillicents);
      if (response.url) {
        window.location.href = response.url;
      } else {
        throw new Error('No checkout URL returned from server');
      }
    } catch (err: any) {
      if (err instanceof ValidationError) {
        setError({
          message: err.message,
          details: err.details,
        });
      } else {
        setError({
          message: err.message || 'Failed to initiate checkout',
        });
      }
      setBillingBusy(false);
    }
  };

  const handleUpdateMonthlyLimit = async (limitStr: string) => {
    setBillingBusy(true);
    setError(null);
    setSuccess('');
    try {
      const limit = parseFloat(limitStr);

      if (isNaN(limit) || limit < 0) {
        throw new Error('Enter zero for no monthly spending limit, or a positive amount');
      }
      
      // Convert USD to millicents (1 USD = 100,000 millicents)
      const maxLimitMillicents = Math.round(limit * 100000);

      await api.updateMonthlyLimit(maxLimitMillicents);
      setSuccess('Monthly spending limit updated successfully!');
      await loadBillingInfo(); // Reload billing info
    } catch (err: any) {
      if (err instanceof ValidationError) {
        setError({
          message: err.message,
          details: err.details,
        });
      } else {
        setError({
          message: err.message || 'Failed to update monthly limit',
        });
      }
    } finally {
      setBillingBusy(false);
    }
  };

  const handleProfileUpdate = async (e: React.FormEvent) => {
    e.preventDefault();
    setCompanySaving(true);
    setError(null);
    setSuccess('');

    try {
      const response = await api.updateProfile({
        ...profileForm,
        ...(activeTab === "company" ? companyForm : {industry:"",company_size:"",use_case:""}),
      });
      const updated = {...user, ...response.user};
      if (activeTab === 'company' && companyForm.company_name.trim()) updated.company_name = companyForm.company_name.trim();
      api.setUser(updated);
      setUser(updated);
      setSuccess('Profile updated successfully!');
    } catch (err) {
      if (err instanceof ValidationError) {
        setError({
          message: err.message,
          details: err.details,
        });
      } else {
        setError({
          message: err instanceof Error ? err.message : 'Failed to update profile',
        });
      }
    } finally {
      setCompanySaving(false);
    }
  };

  return (
    <WorkspacePage eyebrow="Workspace / Preferences" title="Settings" description="Manage the Engine, who can use it, the keys your integrations use, your company and billing.">
      <div className="min-w-0">
        {permsLoading ? (
          <div role="status" className="h-40 animate-pulse rounded-2xl bg-stone-200"><span className="sr-only">Loading settings</span></div>
        ) : visibleTabs.length === 0 || !effectiveTab ? (
          <p className="rounded-2xl border-[3px] border-ink bg-white px-6 py-10 text-sm text-stone-600">
            You don&apos;t have permission to view workspace settings.
          </p>
        ) : (
        <>
        <TabBar label="Settings" value={effectiveTab} onChange={tab => navigate(`?tab=${tab}`)} panelId="settings-panel" className="mb-6"
          items={visibleTabs} />
        <div id="settings-panel" role="tabpanel" aria-label="Settings content">

        {/* Messages */}
        {error && (
          <Alert
            type="error"
            message={error.message}
            details={error.details}
            className="mb-6"
            action={
              isCreditError(error.message) && visibleTabValues.includes('billing')
                ? { label: 'Go to Billing', onClick: () => navigate('?tab=billing'), variant: 'primary' }
                : undefined
            }
          />
        )}
        {success && (
          <div className="mb-6 rounded-xl border-2 border-ink bg-emerald-50 px-4 py-3 text-sm text-emerald-800">
            {success}
          </div>
        )}

        {effectiveTab === 'engine' && <EngineTab />}
        {effectiveTab === 'ai' && <AITab />}
        {effectiveTab === 'members' && <TeamTab />}
        {effectiveTab === 'teams' && <TeamsTab />}
        {(effectiveTab === 'api-keys' || effectiveTab === 'service-accounts') && (
          <>
            {((effectiveTab === 'api-keys' && can('apikey.create')) ||
              (effectiveTab === 'service-accounts' && can('serviceaccount.create'))) && (
              <div className="mb-4 flex justify-end">
                <button type="button" onClick={() => window.dispatchEvent(new CustomEvent(effectiveTab === 'api-keys' ? 'create-api-key' : 'create-service-account'))}
                  className="inline-flex items-center gap-2 rounded-lg bg-pitch px-4 py-2.5 text-sm font-extrabold text-ink shadow-sm focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark border-[2.5px] border-ink press">
                  <Plus className="h-4 w-4" /> {effectiveTab === 'api-keys' ? 'New API key' : 'New service account'}
                </button>
              </div>
            )}
            {effectiveTab === 'api-keys' ? <APIKeysTab /> : <ServiceAccountsTab />}
          </>
        )}
        {effectiveTab === 'billing' && (
          <>
          {billingError && <Alert type="error" message={billingError} className="mb-4" action={{ label: 'Retry', onClick: loadBillingInfo }} />}
          <BillingTab
            billingInfo={billingInfo}
            canManage={can('company.update')}
            loading={billingBusy}
            onTopUp={handleTopUp}
            onUpdateMonthlyLimit={handleUpdateMonthlyLimit}
            onUpgrade={handlePlanUpgrade}
            onCancelPlan={handlePlanCancel}
            upgrading={upgrading}
            canceling={cancelingPlan}
          />
          </>
        )}

        {effectiveTab === 'company' && (
          <CompanyTab
            user={user}
            companyForm={companyForm}
            setCompanyForm={setCompanyForm}
            loading={companySaving}
            onSubmit={handleProfileUpdate}
          />
        )}
        </div>
        </>
        )}
      </div>
    </WorkspacePage>
  );
}
