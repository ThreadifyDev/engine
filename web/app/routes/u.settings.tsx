import { TabBar } from '~/components/TabBar';
import { useState, useEffect } from 'react';
import { useNavigate, useSearchParams } from 'react-router';
import { api, type User, type GetCurrentPlanResponse, ValidationError } from '~/lib/api';
import WorkspacePage from '~/components/WorkspacePage';
import Alert, { isCreditError } from '~/components/Alert';
import { ProfileTab } from '~/components/settings/ProfileTab';
import { BillingTab } from '~/components/settings/BillingTab';
import { CompanyTab } from '~/components/settings/CompanyTab';
import { EngineTab } from '~/components/settings/EngineTab';
import { AITab } from '~/components/settings/AITab';
import { TeamTab } from '~/components/settings/TeamTab';
import { APIKeysTab } from '~/components/developer/APIKeysTab';
import { ServiceAccountsTab } from '~/components/developer/ServiceAccountsTab';
import { Plus } from 'lucide-react';

const settingsTabs = ['engine', 'ai', 'team', 'api-keys', 'service-accounts', 'profile', 'company', 'billing'] as const;
type SettingsTab = typeof settingsTabs[number];

function formatBillingDate(dateString: string): string {
  const date = new Date(dateString);
  const day = date.getDate();
  const month = date.toLocaleDateString('en-US', { month: 'short' });
  const year = date.getFullYear();
  
  // Add ordinal suffix (st, nd, rd, th)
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
}

export default function Settings() {
  const navigate = useNavigate();
  const [searchParams] = useSearchParams();
  const [user, setUser] = useState<any>(null);
  const [activeTab, setActiveTab] = useState<SettingsTab>('profile');
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<{ message: string; details?: Array<{ field: string; message: string }> } | null>(null);
  const [success, setSuccess] = useState('');
  const [billingInfo, setBillingInfo] = useState<GetCurrentPlanResponse | null>(null);

  // Profile form
  const [profileForm, setProfileForm] = useState({
    full_name: '',
    job_role: '',
  });

  // Company form
  const [companyForm, setCompanyForm] = useState({
    industry: '',
    company_size: '',
    use_case: '',
  });

  useEffect(() => {
    // Check for tab in query params
    const tabParam = searchParams.get('tab');
    if (tabParam === 'traces') {
      // Trace ingestion rules moved to Connectors → OpenTelemetry.
      navigate('/u/connectors?tab=opentelemetry', { replace: true });
      return;
    }
    if (tabParam && (settingsTabs as readonly string[]).includes(tabParam)) {
      setActiveTab(tabParam as SettingsTab);
    }
  }, [navigate, searchParams]);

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

    // Load company info
    loadCompanyInfo();
    loadBillingInfo();
  }, [navigate]);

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
    try {
      const response = await api.getBillingInfo();
      setBillingInfo(response);
    } catch (err) {
      console.error('Failed to load billing info:', err);
    }
  };

  const handleTopUp = async (amount: number) => {
    setLoading(true);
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
      setLoading(false);
    }
  };

  const handleUpdateMonthlyLimit = async (limitStr: string) => {
    setLoading(true);
    setError(null);
    setSuccess('');
    try {
      const limit = parseFloat(limitStr);

      if (isNaN(limit) || limit <= 0) {
        throw new Error('Please enter a valid monthly spending limit');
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
      setLoading(false);
    }
  };

  const handleProfileUpdate = async (e: React.FormEvent) => {
    e.preventDefault();
    setLoading(true);
    setError(null);
    setSuccess('');

    try {
      const response = await api.updateProfile({
        ...profileForm,
        ...(activeTab === "company" ? companyForm : {industry:"",company_size:"",use_case:""}),
      });
      const updated = {...user, ...response.user};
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
      setLoading(false);
    }
  };

  return (
    <WorkspacePage eyebrow="Workspace / Preferences" title="Settings" description="Manage the Engine, who can use it, the keys your integrations use, your account and billing.">
      <div className="min-w-0">
        <TabBar label="Settings" value={activeTab} onChange={tab => navigate(`?tab=${tab}`)} panelId="settings-panel" className="mb-6"
          items={[{value:'engine',label:'Engine'},{value:'ai',label:'AI'},{value:'team',label:'Team'},{value:'api-keys',label:'API keys'},{value:'service-accounts',label:'Service accounts'},{value:'profile',label:'Profile'},{value:'company',label:'Company'},{value:'billing',label:'Billing & Credits'}]} />
        <div id="settings-panel" role="tabpanel" aria-label="Settings content">

        {/* Messages */}
        {error && (
          <Alert
            type="error"
            message={error.message}
            details={error.details}
            className="mb-6"
            action={
              isCreditError(error.message)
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

        {activeTab === 'engine' && <EngineTab />}
        {activeTab === 'ai' && <AITab />}
        {activeTab === 'team' && <TeamTab />}
        {(activeTab === 'api-keys' || activeTab === 'service-accounts') && (
          <>
            <div className="mb-4 flex justify-end">
              <button type="button" onClick={() => window.dispatchEvent(new CustomEvent(activeTab === 'api-keys' ? 'create-api-key' : 'create-service-account'))}
                className="inline-flex items-center gap-2 rounded-lg bg-pitch px-4 py-2.5 text-sm font-extrabold text-ink shadow-sm focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark border-[2.5px] border-ink press">
                <Plus className="h-4 w-4" /> {activeTab === 'api-keys' ? 'New API key' : 'New service account'}
              </button>
            </div>
            {activeTab === 'api-keys' ? <APIKeysTab /> : <ServiceAccountsTab />}
          </>
        )}
        {activeTab === 'profile' && (
          <ProfileTab
            user={user}
            profileForm={profileForm}
            setProfileForm={setProfileForm}
            loading={loading}
            onSubmit={handleProfileUpdate}
          />
        )}

        {activeTab === 'billing' && (
          <BillingTab
            billingInfo={billingInfo}
            loading={loading}
            onTopUp={handleTopUp}
            onUpdateMonthlyLimit={handleUpdateMonthlyLimit}
          />
        )}

        {activeTab === 'company' && (
          <CompanyTab
            user={user}
            companyForm={companyForm}
            setCompanyForm={setCompanyForm}
            loading={loading}
            onSubmit={handleProfileUpdate}
          />
        )}
        </div>
      </div>
    </WorkspacePage>
  );
}
