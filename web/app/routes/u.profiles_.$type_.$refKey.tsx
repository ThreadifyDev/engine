import { TabBar } from '~/components/TabBar';
import { useState, useEffect, useMemo } from 'react';
import { useParams, useNavigate, useSearchParams, Link } from 'react-router';
import { type EntityProfile } from '~/lib/api';
import { graphqlClient } from '~/lib/graphql';
import AppLayout from '~/components/AppLayout';
import CopyButton from '~/components/CopyButton';
import { RefCard, Referee } from '~/components/Mascots';
import {
  Activity,
  ArrowLeft,
  Braces,
  ChevronLeft,
  Code2,
  History as HistoryIcon,
  LayoutDashboard,
} from 'lucide-react';

import SavedProfileOverview from '~/components/profiles/view/SavedProfileOverview';
import ProfileDataTab from '~/components/profiles/ProfileDataTab';
import HistoryTab from '~/components/profiles/HistoryTab';

type TabType = 'overview' | 'data' | 'history';

export default function EntityProfileDetail() {
  const params = useParams();
  const navigate = useNavigate();
  const { type, refKey } = params;

  const [profile, setProfile] = useState<EntityProfile | null>(null);
  const [isLoading, setIsLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [searchParams, setSearchParams] = useSearchParams();
  const urlTab = searchParams.get('tab');
  const activeTab: TabType =
    urlTab === 'data' || urlTab === 'metrics'
      ? 'data'
      : urlTab === 'history'
        ? 'history'
        : 'overview';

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

  const memoizedDataTab = useMemo(() => {
    if (!refKey || !type) return null;
    return <ProfileDataTab refKey={refKey} type={type} />;
  }, [refKey, type]);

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
      <div className="min-h-screen overflow-hidden bg-cream px-4 py-4 sm:px-7 sm:py-6 lg:px-10">
        <div className="mx-auto max-w-6xl">
        {/* Identity header — directly on bg-cream matching Rulebook & Profile Type headers */}
        <header className="mb-6 min-w-0">
          <div className="mb-3 flex items-center justify-between gap-2">
            <Link
              to={type ? `/u/profiles/${encodeURIComponent(type)}` : '/u/profiles'}
              className="inline-flex min-h-11 min-w-10 shrink-0 items-center gap-1.5 text-sm font-semibold text-stone-500 hover:text-stone-900 focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark"
            >
              <ArrowLeft className="h-4 w-4" aria-hidden="true" />
              <span>Back to {profile.profileType?.name || type || 'Profiles'}</span>
            </Link>
            {type && (
              <Link
                to={`/u/profiles/${encodeURIComponent(type)}?tab=source`}
                className="inline-flex h-10 shrink-0 items-center gap-1.5 rounded-lg px-3 text-sm font-semibold text-ink hover:bg-stone-200/60 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark"
              >
                <Code2 className="h-4 w-4" aria-hidden="true" />
                <span>View source</span>
              </Link>
            )}
          </div>

          <h1 className="[overflow-wrap:anywhere] text-2xl leading-tight text-ink sm:text-3xl">
            {profile.name || refKey}
          </h1>
          {profile.profileType?.name && (
            <p className="mt-1 text-xs font-medium text-stone-500">{profile.profileType.name}</p>
          )}

          {/* References — matches ThreadHeader External References chip layout */}
          {(() => {
            const refFields = profile.profileType?.type?.length ? profile.profileType.type : ['ref'];
            return (
              <div className="mt-3 flex flex-wrap items-center gap-2 border-t border-gray-100 pt-2">
                <div className="flex shrink-0 items-center gap-2 text-xs font-semibold text-gray-700">
                  <span>External References</span>
                  <span className="rounded-full bg-cream px-1.5 py-0.5 text-xs text-ink ring-2 ring-inset ring-ink">
                    {refFields.length}
                  </span>
                </div>
                <div
                  role="region"
                  aria-label="External references"
                  tabIndex={0}
                  className="scrollbar-hide flex min-w-0 flex-wrap items-center gap-1.5 rounded focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-cloud-dark"
                >
                  {refFields.map((field) => (
                    <div
                      key={field}
                      className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap rounded border border-gray-200 bg-gray-50 px-1.5 py-0.5 text-xs"
                    >
                      <span className="font-medium text-gray-500" title={field}>{field}:</span>
                      <span className="font-mono text-gray-700" title={profile.refKey}>
                        {profile.refKey}
                      </span>
                      <CopyButton text={profile.refKey} label={`Copy ${field} value`} compact />
                    </div>
                  ))}
                </div>
              </div>
            );
          })()}
        </header>

        <TabBar label="Entity profile" value={activeTab} onChange={tab => setSearchParams(prev => {
          const next = new URLSearchParams(prev);
          if (tab === 'overview') next.delete('tab');
          else next.set('tab', tab);
          if (tab !== 'history') next.delete('page');
          return next;
        })} panelId="profile-panel" className="mb-6 sm:!w-fit" selectOnMobile
          items={[
            {value:'overview',text:'Overview',label:<><LayoutDashboard className="h-4 w-4" />Overview</>},
            {value:'data',text:'Data / JSON',label:<><Braces className="h-4 w-4" />Data / JSON</>},
            {value:'history',text:'History',label:<><HistoryIcon className="h-4 w-4" />History</>}
          ]} />

        <div id="profile-panel" role="tabpanel" aria-label="Entity profile content" className="min-w-0 mt-4">
          {activeTab === 'overview' && memoizedOverviewTab}
          {activeTab === 'data' && memoizedDataTab}
          {activeTab === 'history' && memoizedHistoryTab}
        </div>
        </div>
      </div>
    </AppLayout>
  );
}
