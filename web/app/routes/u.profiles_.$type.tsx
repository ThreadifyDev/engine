import { lazy, Suspense, useEffect, useMemo, useState } from 'react';
import { Link, useNavigate, useParams, useSearchParams } from 'react-router';
import {
  ArrowLeft,
  ArrowRight,
  ArrowRightLeft,
  Code2,
  GitBranch,
  Trash2,
  UserCircle,
  Users,
} from 'lucide-react';
import { formatDistanceToNow } from 'date-fns';
import AppLayout from '~/components/AppLayout';
import CopyButton from '~/components/CopyButton';
import CopyableCommand from '~/components/CopyableCommand';
import { GuideStepsPanel } from '~/components/GettingStartedGuide';
import { MoveToTeamModal } from '~/components/MoveToTeamModal';
import OverflowMenu, { type OverflowItem } from '~/components/OverflowMenu';
import Pagination, { parsePageParam } from '~/components/Pagination';
import SearchBox from '~/components/SearchBox';
import { useSession } from '~/components/SessionProvider';
import { TabBar } from '~/components/TabBar';
import { displayDate } from '~/components/rulebooks/rulebook';
import { useTeams } from '~/hooks/useTeams';
import { api, type EntityProfileType } from '~/lib/api';
import { formatTeamError } from '~/lib/team-errors';
import {
  graphqlClient,
  type EntityProfileListItem,
  type ProfileDefinitionVersionsResponse,
} from '~/lib/graphql';

const RulebookEditor = lazy(() => import('~/components/RulebookEditor'));

const PAGE_SIZE = 20;

type ProfileTypeTab = 'profiles' | 'source';

function formatProfileStatus(status?: string): string {
  switch ((status || '').toLowerCase()) {
    case 'live':
      return 'Live';
    case 'draft':
      return 'Draft';
    case 'archived':
      return 'Archived';
    default:
      return status || '';
  }
}

export default function EntityProfilesByType() {
  const { type } = useParams();
  const navigate = useNavigate();
  const [searchParams, setSearchParams] = useSearchParams();

  const { can } = useSession();
  const canAssignTeam = can('team.assign');
  const canDelete = can('entity_profile_type.delete');
  const { activeTeams, isLoading: teamsLoading, invalidate: invalidateTeams } = useTeams({
    includeDeleted: false,
    enabled: canAssignTeam,
  });

  const activeTab: ProfileTypeTab = searchParams.get('tab') === 'source' ? 'source' : 'profiles';
  const requestedVersion = Number(searchParams.get('version') || '') || null;

  const [items, setItems] = useState<EntityProfileListItem[]>([]);
  const [total, setTotal] = useState(0);
  const [profileType, setProfileType] = useState<EntityProfileType | null>(null);
  const [definition, setDefinition] = useState<ProfileDefinitionVersionsResponse | null>(null);
  const [sourceLoading, setSourceLoading] = useState(false);
  const [refresh, setRefresh] = useState(0);
  const [showMoveModal, setShowMoveModal] = useState(false);
  const [showArchiveModal, setShowArchiveModal] = useState(false);
  const [isArchiving, setIsArchiving] = useState(false);
  const [archiveError, setArchiveError] = useState<string | null>(null);

  const page = parsePageParam(searchParams.get('page'));
  const offset = (page - 1) * PAGE_SIZE;
  const [isLoading, setIsLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const setPage = (nextPage: number, replace = false) => {
    const safeNext = Math.max(1, nextPage);
    setSearchParams(
      prev => {
        const next = new URLSearchParams(prev);
        if (safeNext <= 1) next.delete('page');
        else next.set('page', String(safeNext));
        return next;
      },
      { replace },
    );
  };

  const urlQuery = searchParams.get('q') || '';
  const [search, setSearch] = useState(urlQuery);

  useEffect(() => {
    setSearch(urlQuery);
  }, [urlQuery]);

  useEffect(() => {
    const trimmed = search.trim();
    if (trimmed === urlQuery) return;
    const timer = window.setTimeout(() => {
      setSearchParams(
        prev => {
          const next = new URLSearchParams(prev);
          if (trimmed) next.set('q', trimmed);
          else next.delete('q');
          next.delete('page');
          return next;
        },
        { replace: true },
      );
    }, 250);
    return () => window.clearTimeout(timer);
  }, [search, urlQuery, setSearchParams]);

  const commitSearch = (nextValue: string, replace = false) => {
    const trimmed = nextValue.trim();
    if (trimmed === urlQuery) {
      setRefresh(v => v + 1);
      return;
    }
    setSearchParams(
      prev => {
        const next = new URLSearchParams(prev);
        if (trimmed) next.set('q', trimmed);
        else next.delete('q');
        next.delete('page');
        return next;
      },
      { replace },
    );
  };

  const clearSearch = () => {
    setSearch('');
    setSearchParams(prev => {
      const next = new URLSearchParams(prev);
      next.delete('q');
      next.delete('page');
      return next;
    });
  };

  useEffect(() => {
    if (!api.isAuthenticated()) navigate('/login');
  }, [navigate]);

  useEffect(() => {
    if (!type) return;
    let active = true;
    (async () => {
      try {
        setIsLoading(true);
        setError(null);
        const res = await graphqlClient.getEntityProfilesByType({
          type,
          search: urlQuery || undefined,
          limit: PAGE_SIZE,
          offset,
        });
        if (!active) return;
        setItems(res.items || []);
        setTotal(res.totalCount || 0);
        if (res.profileType) {
          setProfileType(res.profileType as EntityProfileType);
        }
      } catch (err: any) {
        if (active) setError(err.message || 'Failed to load entity profiles');
      } finally {
        if (active) setIsLoading(false);
      }
    })();
    return () => { active = false; };
  }, [type, offset, urlQuery, refresh]);

  useEffect(() => {
    if (!type) return;
    let active = true;
    setSourceLoading(true);
    graphqlClient
      .getProfileVersions(type)
      .then(res => {
        if (active) setDefinition(res);
      })
      .finally(() => {
        if (active) setSourceLoading(false);
      });
    return () => { active = false; };
  }, [type, refresh]);

  const versions = definition?.versions ?? [];
  const latestVersion = definition?.profile.latestVersion ?? versions[0]?.version ?? null;
  const liveVersion = definition?.profile.liveVersion ?? null;
  const selectedVersionData = useMemo(() => {
    if (!versions.length) return null;
    if (requestedVersion) {
      const matched = versions.find(v => v.version === requestedVersion);
      if (matched) return matched;
    }
    if (liveVersion) {
      const live = versions.find(v => v.version === liveVersion);
      if (live) return live;
    }
    return versions[0];
  }, [versions, requestedVersion, liveVersion]);

  const setTab = (nextTab: ProfileTypeTab) => {
    setSearchParams(prev => {
      const next = new URLSearchParams(prev);
      if (nextTab === 'profiles') {
        next.delete('tab');
        next.delete('version');
      } else {
        next.set('tab', nextTab);
        next.delete('page');
        next.delete('q');
      }
      return next;
    });
  };

  const setVersionParam = (ver: number) => {
    setSearchParams(prev => {
      const next = new URLSearchParams(prev);
      next.set('version', String(ver));
      return next;
    });
  };

  const refKeys = profileType?.type?.length ? profileType.type : (definition?.profile.refs ?? []);
  const team = profileType?.team ?? definition?.profile.team;
  const description = profileType?.description || definition?.profile.description;
  const versionSections = selectedVersionData?.sections ?? [];
  const profileSlug = definition?.profile.slug || profileType?.slug || type || '';
  const profileId = profileType?.id || definition?.profile.id || '';
  const profileDisplayName = profileType?.name || definition?.profile.name || type || '';

  const handleMoveTeam = async (targetTeamId: string) => {
    const target = profileId || profileSlug;
    if (!target) return;
    await api.moveEntityProfileTypeTeam(target, targetTeamId);
    await invalidateTeams();
    setRefresh(v => v + 1);
  };

  const handleArchive = async () => {
    if (!profileSlug) return;
    setArchiveError(null);
    try {
      setIsArchiving(true);
      await api.archiveEntityProfileType(profileSlug);
      await invalidateTeams();
      setShowArchiveModal(false);
      navigate('/u/profiles');
    } catch (err) {
      setArchiveError(formatTeamError(err, 'Failed to archive profile type'));
    } finally {
      setIsArchiving(false);
    }
  };

  const headerActions: OverflowItem[] = [];
  if (canAssignTeam && (profileId || profileSlug)) {
    headerActions.push({
      label: 'Move to team',
      icon: <ArrowRightLeft className="h-4 w-4" aria-hidden="true" />,
      onClick: () => setShowMoveModal(true),
    });
  }
  if (canDelete && profileSlug) {
    headerActions.push({
      label: 'Archive',
      icon: <Trash2 className="h-4 w-4" aria-hidden="true" />,
      danger: true,
      onClick: () => setShowArchiveModal(true),
    });
  }

  return (
    <AppLayout>
      <div className="min-h-screen bg-cream px-4 py-4 sm:px-7 sm:py-6 lg:px-10">
        <div className="mx-auto max-w-6xl">
          {/* Header — matches Rulebook detail header directly on bg-cream */}
          <header className="mb-5">
            <div className="mb-3 flex items-center justify-between gap-2">
              <Link
                to="/u/profiles"
                className="inline-flex min-h-11 min-w-10 shrink-0 items-center gap-1.5 text-sm font-semibold text-stone-500 hover:text-stone-900 focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark"
              >
                <ArrowLeft className="h-4 w-4" aria-hidden="true" />
                <span>All entity profiles</span>
              </Link>

              {(selectedVersionData || headerActions.length > 0) && (
                <div className="flex min-w-0 items-center gap-2">
                  {selectedVersionData && (versions.length === 1 ? (
                    <span className="text-sm font-semibold text-stone-600">
                      Version {selectedVersionData.version}
                      {formatProfileStatus(selectedVersionData.status) && ` · ${formatProfileStatus(selectedVersionData.status)}`}
                    </span>
                  ) : (
                    <label className="flex min-w-0 max-w-full items-center gap-2 text-sm text-stone-500">
                      <span className="sr-only">Version</span>
                      <select
                        value={selectedVersionData.version}
                        onChange={e => setVersionParam(Number(e.target.value))}
                        className="h-10 min-w-0 max-w-full rounded-lg border border-stone-300 bg-white px-2.5 text-sm font-semibold text-ink focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark"
                      >
                        {versions.map(v => (
                          <option key={v.version} value={v.version}>
                            Version {v.version}
                            {v.version === latestVersion ? ' (latest)' : ''}
                            {formatProfileStatus(v.status) ? ` · ${formatProfileStatus(v.status)}` : ''}
                          </option>
                        ))}
                      </select>
                    </label>
                  ))}
                  {headerActions.length > 0 && (
                    <OverflowMenu
                      className="shrink-0"
                      label="Actions for this profile type"
                      buttonLabel="Actions"
                      items={headerActions}
                    />
                  )}
                </div>
              )}
            </div>

            <h1 className="[overflow-wrap:anywhere] text-2xl leading-tight text-ink sm:text-3xl">
              {profileType?.name || definition?.profile.name || type}
            </h1>

            <div className="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs font-medium text-stone-500">
              {team && (
                <span className="inline-flex min-w-0 items-center gap-1.5">
                  <Users className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
                  <span className="[overflow-wrap:anywhere]">
                    {team.name}
                    {team.deleted && ' (deleted)'}
                  </span>
                </span>
              )}
              {refKeys.length > 0 && (
                <span className="inline-flex flex-wrap items-center gap-1.5">
                  <span>Refs:</span>
                  {refKeys.map(key => (
                    <code
                      key={key}
                      className="inline-flex shrink-0 items-center rounded border border-gray-200 bg-gray-50 px-2 py-0.5 font-mono text-xs text-gray-700"
                    >
                      {key}
                    </code>
                  ))}
                </span>
              )}
              {versionSections.length > 0 && (
                <button
                  type="button"
                  onClick={() => setTab('source')}
                  className="inline-flex items-center gap-1 text-stone-500 underline-offset-2 hover:text-ink hover:underline"
                >
                  <span>
                    {versionSections.length} {versionSections.length === 1 ? 'section' : 'sections'}
                  </span>
                </button>
              )}
            </div>

            {description && (
              <p className="mt-3 max-w-2xl text-sm leading-6 text-stone-700">
                {description}
              </p>
            )}
          </header>

          <TabBar
            label="Profile type views"
            value={activeTab}
            onChange={setTab}
            panelId="profile-type-panel"
            className="mb-6 sm:!w-fit"
            selectOnMobile
            items={[
              {
                value: 'profiles',
                text: 'Profiles',
                label: (
                  <>
                    <Users className="h-4 w-4" aria-hidden="true" />
                    <span>Profiles</span>
                    {!isLoading && !error && (
                      <span className="rounded-full bg-white/80 px-1.5 py-0.5 text-xs font-bold tabular-nums text-ink ring-1 ring-ink/30">
                        {total}
                      </span>
                    )}
                  </>
                ),
              },
              {
                value: 'source',
                text: 'Source',
                label: (
                  <>
                    <Code2 className="h-4 w-4" aria-hidden="true" />
                    <span>Source</span>
                  </>
                ),
              },
            ]}
          />

          <div id="profile-type-panel" role="tabpanel" aria-label="Profile type content" className="min-w-0">
          {activeTab === 'source' ? (
            <section aria-label="Profile source" className="min-w-0 space-y-5">
              {versionSections.length > 0 && (
                <div className="overflow-hidden rounded-xl border border-stone-200 bg-white">
                  <div className="border-b border-stone-200 px-5 py-3.5 sm:px-6">
                    <h2 className="font-sans text-sm font-bold text-ink">Sections &amp; fields</h2>
                  </div>
                  <div className="divide-y divide-stone-200">
                    {versionSections.map(sec => (
                      <div key={sec.key} className="px-5 py-4 sm:px-6">
                        <div className="flex flex-wrap items-center gap-2">
                          <h3 className="text-sm font-bold text-ink">{sec.label}</h3>
                          <code className="rounded bg-stone-100 px-2 py-0.5 font-mono text-xs text-stone-600">
                            {sec.key}
                          </code>
                          <span className="text-xs text-stone-400">
                            {sec.fields.length} {sec.fields.length === 1 ? 'field' : 'fields'}
                          </span>
                        </div>
                        {sec.description && (
                          <p className="mt-1 text-xs text-stone-500">{sec.description}</p>
                        )}
                        <ul className="mt-3 divide-y divide-stone-100 rounded-lg border border-stone-200 bg-stone-50/40">
                          {sec.fields.map(field => (
                            <li
                              key={field.key}
                              className="flex flex-wrap items-center justify-between gap-2 px-3.5 py-2.5 text-sm"
                            >
                              <div className="min-w-0">
                                <span className="font-semibold text-stone-900">{field.label || field.key}</span>
                                {field.description && (
                                  <span className="ml-2 text-xs text-stone-500">{field.description}</span>
                                )}
                              </div>
                              <div className="flex items-center gap-1.5">
                                {field.unit && (
                                  <span className="rounded bg-stone-100 px-1.5 py-0.5 text-[11px] text-stone-500">
                                    {field.unit}
                                  </span>
                                )}
                                <code className="rounded bg-white px-2 py-0.5 font-mono text-xs text-stone-700 ring-1 ring-stone-200">
                                  {field.key}
                                </code>
                              </div>
                            </li>
                          ))}
                        </ul>
                      </div>
                    ))}
                  </div>
                </div>
              )}

              {sourceLoading ? (
                <div role="status" className="h-64 animate-pulse rounded-xl bg-stone-200">
                  <span className="sr-only">Loading profile source</span>
                </div>
              ) : selectedVersionData?.source ? (
                <div className="space-y-3">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <p className="text-sm font-semibold text-ink [overflow-wrap:anywhere]">
                      Uploaded {displayDate(selectedVersionData.createdAt)}
                      {formatProfileStatus(selectedVersionData.status) && ` · ${formatProfileStatus(selectedVersionData.status)}`}
                    </p>
                    <CopyButton text={selectedVersionData.source} label="Copy profile source" />
                  </div>
                  <p className="text-sm text-stone-600">
                    Read-only. Edit <code className="font-mono text-xs text-ink">{selectedVersionData.slug}.profile.ts</code> in your repository and sync it with the CLI to create a new version.
                  </p>
                  <div className="overflow-hidden rounded-xl border border-stone-200">
                    <Suspense fallback={<p role="status" className="p-4 text-sm">Loading source…</p>}>
                      <RulebookEditor
                        value={selectedVersionData.source}
                        readOnly
                        appearance="soft"
                        height="min(60vh, 36rem)"
                        onChange={() => {}}
                      />
                    </Suspense>
                  </div>
                </div>
              ) : (
                <div className="rounded-xl border border-stone-200 bg-white p-6 text-sm text-stone-600">
                  No TypeScript source is stored for this profile type yet. Sync a{' '}
                  <code className="font-mono text-xs text-ink">.profile.ts</code> file with{' '}
                  <code className="font-mono text-xs text-ink">threadify profile sync</code> to view its code here.
                </div>
              )}
            </section>
          ) : (
            <section
              aria-label={`${profileType?.name || type || 'Entity'} profiles`}
              className="isolate transform-gpu overflow-hidden rounded-2xl border-[3px] border-ink bg-white shadow-md"
            >
              <div className="flex flex-wrap items-center justify-between gap-4 border-b border-stone-200 px-5 py-4 sm:px-6">
                <div className="flex items-center gap-3">
                  <span className="flex h-9 w-9 items-center justify-center rounded-lg bg-emerald-200 text-ink ring-2 ring-inset ring-ink">
                    <Users className="h-4 w-4" />
                  </span>
                  <div>
                    <h2 className="text-sm font-semibold text-stone-900">Profiles</h2>
                    <p className="text-xs text-stone-500">
                      {total}{' '}
                      {urlQuery
                        ? total === 1
                          ? 'matching profile'
                          : 'matching profiles'
                        : total === 1
                          ? 'profile tracked'
                          : 'profiles tracked'}
                    </p>
                  </div>
                </div>
                <SearchBox
                  label="Search profiles"
                  placeholder="Search profiles"
                  value={search}
                  onChange={setSearch}
                  onSubmit={() => commitSearch(search)}
                  onClear={clearSearch}
                  isLoading={isLoading && Boolean(urlQuery)}
                />
              </div>

              {error && (
                <div role="alert" className="border-b-2 border-ink bg-[#FFE3E3] px-5 py-3 text-sm font-bold text-red-800 sm:px-6">
                  {error}
                </div>
              )}

              {isLoading && items.length === 0 ? (
                <div role="status" className="space-y-3 p-6">
                  {[0, 1, 2].map(item => (
                    <div key={item} className="h-16 animate-pulse rounded-xl bg-stone-100" />
                  ))}
                  <span className="sr-only">Loading profiles</span>
                </div>
              ) : items.length === 0 ? (
                urlQuery ? (
                  <div className="flex flex-col items-center px-6 py-16 text-center">
                    <span className="mb-4 flex h-14 w-14 items-center justify-center rounded-2xl bg-stone-100 text-stone-500">
                      <UserCircle className="h-6 w-6" />
                    </span>
                    <h3 className="text-base font-semibold text-stone-900">No matching profiles</h3>
                    <p className="mt-2 max-w-sm text-sm leading-6 text-stone-500">
                      No profiles match &ldquo;{urlQuery}&rdquo;.
                    </p>
                    <button
                      type="button"
                      onClick={clearSearch}
                      className="mt-5 text-sm font-medium text-emerald-700 hover:text-emerald-800"
                    >
                      Clear search
                    </button>
                  </div>
                ) : (
                  <div className="p-5 sm:p-6">
                    <GuideStepsPanel
                      ariaLabel={`Start populating ${profileType?.name || type} profiles`}
                      title={`Start populating ${profileType?.name || type} profiles`}
                      icon={GitBranch}
                      intro="Profiles appear here automatically as threads reference entities matching this profile type's keys."
                      steps={[
                        {
                          title: 'Attach a matching ref when recording a thread',
                          content: (
                            <>
                              <CopyableCommand
                                command={`await thread.addRefs({ ${JSON.stringify(refKeys[0] || 'entity_id')}: 'example_123' });`}
                              />
                              <p className="mt-2 text-xs leading-5 text-stone-500">
                                Configured ref keys:{' '}
                                {(refKeys.length ? refKeys : ['entity_id']).map((refKey, idx) => (
                                  <span key={refKey}>
                                    {idx > 0 ? ', ' : ''}
                                    <code className="font-mono text-ink">{refKey}</code>
                                  </span>
                                ))}
                              </p>
                            </>
                          ),
                        },
                        {
                          title: 'Backtest against existing threads (optional)',
                          content: (
                            <>
                              <CopyableCommand
                                command={`threadify profile test threadify/profiles/${profileType?.slug || type || 'profile'}.profile.ts`}
                              />
                              <p className="mt-2 text-xs leading-5 text-stone-500">
                                Check which historical threads match this profile type before making changes.
                              </p>
                            </>
                          ),
                        },
                      ]}
                      footerLink={{
                        href: 'https://docs.threadify.dev/entity-profiles/overview',
                        label: 'Entity profile documentation',
                      }}
                    />
                  </div>
                )
              ) : (
                <ul className="divide-y divide-stone-100">
                  {items.map(p => (
                    <ProfileRow key={p.id} type={type!} profile={p} />
                  ))}
                </ul>
              )}

              {!isLoading && (
                <Pagination
                  page={page}
                  pageSize={PAGE_SIZE}
                  total={total}
                  onPageChange={setPage}
                  variant="embedded"
                />
              )}
            </section>
          )}
          </div>
        </div>
      </div>

      <MoveToTeamModal
        open={showMoveModal && canAssignTeam && Boolean(profileId || profileSlug)}
        onClose={() => setShowMoveModal(false)}
        resourceName={profileDisplayName}
        resourceLabel="profile type"
        submitLabel="Move profile type"
        currentTeamId={team?.id || profileType?.team_id}
        teams={activeTeams}
        teamsLoading={teamsLoading}
        consequences={({ target, current }) => [
          <>Only {target} members (and admins) see this profile type and its profiles from now on.</>,
          <>Its metrics are recalculated from {target}&apos;s threads only, so the numbers can change.</>,
          <>{current} members lose access to it.</>,
        ]}
        onConfirm={handleMoveTeam}
      />

      {showArchiveModal && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4 backdrop-blur-sm">
          <div className="w-full max-w-sm rounded-2xl border-[3px] border-ink bg-white p-6 text-center shadow-xl">
            <div className="mx-auto mb-4 flex h-12 w-12 items-center justify-center rounded-full border-[2.5px] border-ink bg-coral-light shadow-sm">
              <Trash2 className="h-6 w-6 text-ink" strokeWidth={2.4} />
            </div>
            <h3 className="mb-2 font-display text-xl text-ink">Archive Profile Type?</h3>
            <p className="mb-6 text-sm text-gray-500">
              Are you sure you want to archive <strong>{profileDisplayName}</strong>? This will stop tracking new profiles of this type, but existing data will be preserved.
            </p>
            {archiveError && (
              <div className="mb-4 rounded border-2 border-ink bg-red-50 p-3 text-left text-sm text-red-600">
                {archiveError}
              </div>
            )}
            <div className="flex justify-center gap-3">
              <button
                type="button"
                onClick={() => {
                  setShowArchiveModal(false);
                  setArchiveError(null);
                }}
                className="press rounded border-2 border-ink bg-white px-4 py-2 text-sm font-extrabold text-ink shadow-sm transition-colors hover:bg-gray-50"
                disabled={isArchiving}
              >
                Cancel
              </button>
              <button
                type="button"
                onClick={handleArchive}
                disabled={isArchiving}
                className="press flex items-center gap-2 rounded-lg border-[2.5px] border-ink bg-coral px-4 py-2 text-sm font-extrabold text-ink shadow-sm disabled:opacity-50"
              >
                {isArchiving && <div className="h-3.5 w-3.5 animate-spin rounded-full border-2 border-ink/30 border-t-ink" />}
                Archive Profile Type
              </button>
            </div>
          </div>
        </div>
      )}
    </AppLayout>
  );
}

function ProfileRow({ type, profile }: { type: string; profile: EntityProfileListItem }) {
  const p = profile;
  const source = (p.name || p.refKey || '?').trim();
  const initials = useMemo(
    () =>
      source
        .split(/[\s_-]+/)
        .filter(Boolean)
        .slice(0, 2)
        .map(s => s[0]?.toUpperCase())
        .join('') ||
      source[0]?.toUpperCase() ||
      '?',
    [source],
  );

  const displayName = p.name || p.refKey;
  const showRefKey = Boolean(p.name) && p.name !== p.refKey;

  return (
    <li className="group flex items-center gap-2 px-3 py-2 transition-colors hover:bg-stone-50 sm:px-4">
      <Link
        to={`/u/profiles/${encodeURIComponent(type)}/${encodeURIComponent(p.refKey)}`}
        className="flex min-w-0 flex-1 items-center gap-4 rounded-lg px-2 py-3 focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark sm:px-3"
      >
        <span className="hidden h-10 w-10 shrink-0 items-center justify-center rounded-xl border-2 border-ink bg-cream text-xs font-extrabold tracking-wide text-ink sm:flex">
          {initials}
        </span>
        <span className="min-w-0 flex-1">
          <span className="flex flex-wrap items-center gap-2">
            <span className="truncate text-sm font-semibold text-stone-900">{displayName}</span>
            {showRefKey && (
              <code className="rounded bg-stone-100 px-1.5 py-0.5 font-mono text-[11px] text-stone-600">
                {p.refKey}
              </code>
            )}
          </span>
          <span className="mt-1 block truncate text-xs text-stone-500">
            Active{' '}
            {p.lastActiveAt
              ? formatDistanceToNow(new Date(p.lastActiveAt), { addSuffix: true })
              : '—'}
          </span>
        </span>
        <ArrowRight className="h-4 w-4 shrink-0 text-stone-400 transition-transform group-hover:translate-x-0.5 group-hover:text-stone-700" />
      </Link>
    </li>
  );
}
