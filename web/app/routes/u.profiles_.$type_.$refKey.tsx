import { TabBar } from '~/components/TabBar';
import { useState, useEffect, useMemo } from 'react';
import { useParams, useNavigate, useSearchParams } from 'react-router';
import { type EntityProfile } from '~/lib/api';
import { graphqlClient } from '~/lib/graphql';
import AppLayout from '~/components/AppLayout';
import { RefCard, Referee } from '~/components/Mascots';
import {
  Activity,
  ChevronLeft,
  History as HistoryIcon, LayoutDashboard, BarChart2
} from 'lucide-react';

import SavedProfileOverview from '~/components/profiles/view/SavedProfileOverview';
import MetricsTab from '~/components/profiles/MetricsTab';
import DeliveryHealthTab from '~/components/profiles/DeliveryHealthTab';
import HistoryTab from '~/components/profiles/HistoryTab';
import ProcessDesignLink from '~/components/processes/ProcessDesignLink';

type TabType = 'overview' | 'history' | 'metrics' | 'delivery-health';

export default function EntityProfileDetail() {
  const params = useParams();
  const navigate = useNavigate();
  const { type, refKey } = params;

  const [profile, setProfile] = useState<EntityProfile | null>(null);
  const [isLoading, setIsLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [searchParams, setSearchParams] = useSearchParams();
  const urlTab = searchParams.get('tab') as TabType | null;
  const activeTab: TabType = (urlTab === 'history' || urlTab === 'overview' || urlTab === 'metrics' || urlTab === 'delivery-health') ? urlTab : 'overview';

  useEffect(() => {
    if (!type || !refKey) {
      setError("Invalid profile parameters");
      setIsLoading(false);
      return;
    }
    
    let active = true;
    fetchProfile(refKey, type, () => active);
    return () => { active = false; };
  }, [type, refKey]);

  const fetchProfile = async (rKey: string, pType: string, isCurrent: () => boolean) => {
    try {
      setIsLoading(true);
      setError(null);
      setProfile(null);
      const res = await graphqlClient.getEntityProfile({ refKey: rKey, type: pType });
      if (!isCurrent()) return;
      if (res) {
        setProfile(res);
      } else {
        setError("Entity profile not found or has no active metrics yet.");
      }
    } catch (err: any) {
      console.error(err);
      if (isCurrent()) setError(err.message || 'Entity profile not found or currently unindexed.');
    } finally {
      if (isCurrent()) setIsLoading(false);
    }
  };

  const memoizedOverviewTab = useMemo(() => {
    if (!profile) return null;
    return <SavedProfileOverview key={profile.id} profile={profile} type={type!} />;
  }, [profile, type]);

  const memoizedDeliveryHealthTab = useMemo(() => {
    if (!refKey || !type) return null;
    return <DeliveryHealthTab refKey={refKey} type={type} />;
  }, [refKey, type]);

  const memoizedMetricsTab = useMemo(() => {
    if (!refKey || !type) return null;
    const hasMetricsConfig = ((profile as any)?.profileType?.metricsConfig?.length ?? 0) > 0;
    return <MetricsTab refKey={refKey} type={type} hasMetricsConfig={hasMetricsConfig} />;
  }, [refKey, type, (profile as any)?.profileType?.metricsConfig?.length]);

  const memoizedHistoryTab = useMemo(() => {
    if (!profile || !refKey) return null;
    return (
      <HistoryTab 
        profileId={profile.id}
        refValue={refKey} 
        navigate={navigate} 
      />
    );
  }, [profile?.id, refKey, navigate]);

  if (isLoading) {
    return (
      <AppLayout>
        <div className="flex min-h-[calc(100vh-73px)] items-center justify-center px-4 lg:min-h-screen">
          <div className="flex items-center gap-2 text-gray-500">
            <Activity className="w-5 h-5 animate-pulse" />
            <span>Loading profile...</span>
          </div>
        </div>
      </AppLayout>
    );
  }

  if (error || !profile) {
    return (
      <AppLayout>
        <div className="p-4 sm:p-6 lg:p-8">
          <button
            onClick={() => navigate(type ? `/u/profiles/${encodeURIComponent(type)}` : '/u/profiles')}
            className="text-stone-600 hover:text-ink mb-6 flex items-center gap-2 text-sm font-extrabold transition-colors"
          >
            <ChevronLeft className="w-4 h-4" /> Back to Profiles
          </button>

          <div className="bg-white border-[3px] border-ink rounded-2xl p-5 text-center flex flex-col items-center shadow-md sm:p-8">
            <div className="mb-4 flex items-end gap-1"><Referee className="h-24 w-auto" /><RefCard color="yellow" className="mb-12 h-10 w-auto" /></div>
            <h2 className="text-2xl text-ink mb-2">Profile Not Found</h2>
            <p className="font-bold text-red-700">{error}</p>
            <p className="text-sm text-stone-600 mt-4 max-w-md">
              The entity <strong>{refKey}</strong> of type <strong>{type}</strong> either doesn't exist, has no associated activity logged in Archival storage, or has not yet been processed by the Intelligence stream.
            </p>
          </div>
        </div>
      </AppLayout>
    );
  }

  return (
    <AppLayout>
      <div className="min-h-screen overflow-hidden bg-cream px-4 py-7 sm:px-7 sm:py-10 lg:px-10">
        <div className="mx-auto max-w-6xl">
        {/* Back */}
        <button
          onClick={() => navigate(type ? `/u/profiles/${encodeURIComponent(type)}` : '/u/profiles')}
          className="mb-4 flex items-center text-sm font-medium text-gray-600 transition-colors hover:text-gray-900 sm:mb-6"
        >
          ← Back to Profiles
        </button>

        {/* Identity header */}
        <header className="mb-7 min-w-0 rounded-2xl border-[3px] border-ink bg-white p-6 shadow-md sm:p-8">
          <div className="mb-4 flex justify-end"><ProcessDesignLink label="Build a process around this entity" context={`Entity profile type ${type}; reference ${refKey}. Reuse the existing profile definition and its identity references where appropriate.`} /></div>
          <p className="eyebrow mb-4">Entity profiles / {type}</p>
          <h1 className="break-words text-4xl leading-[1.05] text-ink sm:text-5xl">
            {profile.name || refKey}
          </h1>
          {profile.profileType?.name && (
            <p className="mt-1 text-sm text-gray-500">{profile.profileType.name}</p>
          )}
          <details className="group mt-3 text-sm text-gray-500">
            <summary className="w-fit cursor-pointer rounded hover:text-gray-900 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-cloud-dark">
              Reference details
            </summary>
            <dl className="mt-3 space-y-3 border-l border-gray-200 pl-4 text-xs">
              <div>
                <dt className="mb-1 font-medium text-gray-600">Reference</dt>
                <dd className="break-all font-mono text-gray-700">{profile.refKey}</dd>
              </div>
              {!!profile.profileType?.type?.length && (
                <div>
                  <dt className="mb-1 font-medium text-gray-600">Identifier fields</dt>
                  <dd className="break-words text-gray-700">{profile.profileType.type.join(', ')}</dd>
                </div>
              )}
            </dl>
          </details>
        </header>

        <TabBar label="Entity profile" value={activeTab} onChange={tab => setSearchParams(prev => { prev.set('tab', tab); return prev; })} panelId="profile-panel" className="mb-6" selectOnMobile
          items={[
            {value:'overview',text:'Overview',label:<><LayoutDashboard className="h-4 w-4" />Overview</>},
            {value:'delivery-health',text:'Delivery Health',label:<><BarChart2 className="h-4 w-4" />Delivery Health</>},
            {value:'metrics',text:'Metrics',label:<><BarChart2 className="h-4 w-4" />Metrics</>},
            {value:'history',text:'History',label:<><HistoryIcon className="h-4 w-4" />History</>}
          ]} />

        <div id="profile-panel" role="tabpanel" aria-label="Entity profile content" className="min-w-0 mt-4">
          {activeTab === 'overview' && memoizedOverviewTab}
          {activeTab === 'delivery-health' && memoizedDeliveryHealthTab}
          {activeTab === 'metrics' && memoizedMetricsTab}
          {activeTab === 'history' && memoizedHistoryTab}
        </div>
        </div>
      </div>
    </AppLayout>
  );
}
