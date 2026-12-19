import { useEffect, useState } from 'react';
import { Link, useSearchParams } from 'react-router';
import { ArrowRight, ArrowRightLeft, Layers3, Trash2, UserCircle } from 'lucide-react';
import { api } from '~/lib/api';
import { graphqlClient, type ProfileDefinitionSummary } from '~/lib/graphql';
import { formatTeamError } from '~/lib/team-errors';
import { MoveToTeamModal } from '~/components/MoveToTeamModal';
import OverflowMenu, { type OverflowItem } from '~/components/OverflowMenu';
import Pagination, { parsePageParam } from '~/components/Pagination';
import SearchBox from '~/components/SearchBox';
import { useSession } from '~/components/SessionProvider';
import { TeamChip } from '~/components/TeamChip';
import { TeamSelect } from '~/components/TeamSelect';
import { useTeams } from '~/hooks/useTeams';
import { GuideDisclosure } from '~/components/GettingStartedGuide';
import ProfileCliGuide from './ProfileCliGuide';
import ProfileGettingStarted from './ProfileGettingStarted';

const PAGE_SIZE = 20;

function displayDate(value?: string) {
  if (!value) return 'Date unavailable';
  const date = new Date(value);
  return Number.isNaN(date.getTime())
    ? 'Date unavailable'
    : date.toLocaleDateString(undefined, { month: 'short', day: 'numeric', year: 'numeric' });
}

export default function ProfileTypesTab() {
  const [searchParams, setSearchParams] = useSearchParams();
  const { can } = useSession();
  const canDelete = can('entity_profile_type.delete');
  const canAssignTeam = can('team.assign');
  const { activeTeams, isLoading: teamsLoading, invalidate: invalidateTeams } = useTeams({
    includeDeleted: false,
    enabled: can('team.read') || canAssignTeam,
  });

  const page = parsePageParam(searchParams.get('page'));
  const offset = (page - 1) * PAGE_SIZE;
  const urlQuery = searchParams.get('q') || '';
  const teamFilter = searchParams.get('team') || '';

  const [items, setItems] = useState<ProfileDefinitionSummary[]>([]);
  const [total, setTotal] = useState(0);
  const [isLoading, setIsLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [search, setSearch] = useState(urlQuery);
  const [refresh, setRefresh] = useState(0);

  const [isDeleting, setIsDeleting] = useState(false);
  const [deleteData, setDeleteData] = useState<ProfileDefinitionSummary | null>(null);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const [moveData, setMoveData] = useState<ProfileDefinitionSummary | null>(null);

  const setPage = (nextPage: number, replace = false) => {
    const safeNext = Math.max(1, nextPage);
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        if (safeNext <= 1) next.delete('page');
        else next.set('page', String(safeNext));
        return next;
      },
      { replace },
    );
  };

  const commitSearch = (nextValue: string, replace = false) => {
    const trimmed = nextValue.trim();
    if (trimmed === urlQuery) {
      setRefresh((v) => v + 1);
      return;
    }
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        if (trimmed) next.set('q', trimmed);
        else next.delete('q');
        next.delete('page');
        return next;
      },
      { replace },
    );
  };

  const setTeamFilter = (nextTeam: string) => {
    setSearchParams((prev) => {
      const next = new URLSearchParams(prev);
      if (nextTeam) next.set('team', nextTeam);
      else next.delete('team');
      next.delete('page');
      return next;
    });
  };

  const clearFilters = () => {
    setSearch('');
    setSearchParams((prev) => {
      const next = new URLSearchParams(prev);
      next.delete('q');
      next.delete('team');
      next.delete('page');
      return next;
    });
  };

  useEffect(() => {
    setSearch(urlQuery);
  }, [urlQuery]);

  useEffect(() => {
    const trimmed = search.trim();
    if (trimmed === urlQuery) return;
    const timer = window.setTimeout(() => {
      setSearchParams(
        (prev) => {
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

  useEffect(() => {
    if (!api.isAuthenticated()) return;
    let active = true;
    setIsLoading(true);
    setError(null);
    graphqlClient
      .getProfileDefinitions({
        search: urlQuery || undefined,
        team: teamFilter || undefined,
        limit: PAGE_SIZE,
        offset,
      })
      .then((res) => {
        if (!active) return;
        setItems(res.items || []);
        setTotal(res.totalCount || 0);
      })
      .catch((cause) => {
        if (active) setError(formatTeamError(cause, 'Failed to load profile types'));
      })
      .finally(() => {
        if (active) setIsLoading(false);
      });
    return () => {
      active = false;
    };
  }, [urlQuery, teamFilter, offset, refresh]);

  const hasFilters = Boolean(urlQuery || teamFilter);

  const handleMove = async (targetTeamId: string) => {
    if (!moveData) return;
    await api.moveEntityProfileTypeTeam(moveData.id || moveData.slug, targetTeamId);
    await invalidateTeams();
    setRefresh((v) => v + 1);
  };

  const handleDelete = async () => {
    if (!deleteData) return;
    setDeleteError(null);
    try {
      setIsDeleting(true);
      await api.archiveEntityProfileType(deleteData.slug);
      setDeleteData(null);
      await invalidateTeams();
      if (items.length === 1 && page > 1) setPage(page - 1, true);
      setRefresh((v) => v + 1);
    } catch (err) {
      setDeleteError(formatTeamError(err, 'Failed to archive profile type'));
    } finally {
      setIsDeleting(false);
    }
  };

  return (
    <>
      <section
        aria-label="Profile library"
        className="isolate transform-gpu rounded-2xl border-[3px] border-ink bg-white shadow-md"
      >
        <div className="flex flex-wrap items-center justify-between gap-4 rounded-t-[13px] border-b border-stone-200 px-5 py-4 sm:px-6">
          <div className="flex items-center gap-3">
            <span className="flex h-9 w-9 items-center justify-center rounded-lg bg-emerald-200 text-ink ring-2 ring-inset ring-ink">
              <Layers3 className="h-4 w-4" />
            </span>
            <div>
              <h2 className="text-sm font-semibold text-stone-900">Profile types</h2>
              <p className="text-xs text-stone-500">
                {total}{' '}
                {hasFilters
                  ? total === 1
                    ? 'matching profile type'
                    : 'matching profile types'
                  : total === 1
                    ? 'profile type in this workspace'
                    : 'profile types in this workspace'}
              </p>
            </div>
          </div>
          <div className="flex w-full flex-col gap-2 sm:w-auto sm:flex-row sm:items-center">
            {canAssignTeam && (
              <TeamSelect
                aria-label="Filter by team"
                teams={activeTeams}
                valueKey="slug"
                includeAllOption
                allLabel="All teams"
                value={teamFilter}
                onChange={setTeamFilter}
                className="rounded-lg border-2 border-ink bg-stone-50 px-3 py-2.5 text-sm text-stone-900 focus:border-ink focus:bg-white focus:outline-none focus:ring-[3px] focus:ring-cloud-dark sm:w-44"
              />
            )}
            <SearchBox
              label="Search profile types"
              placeholder="Search profile types"
              value={search}
              onChange={setSearch}
              onSubmit={() => commitSearch(search)}
              onClear={() => {
                setSearch('');
                commitSearch('', true);
              }}
              isLoading={isLoading && Boolean(urlQuery)}
            />
          </div>
        </div>

        {error && (
          <div role="alert" className="border-b-2 border-ink bg-[#FFE3E3] px-5 py-3 text-sm font-bold text-red-800 sm:px-6">
            {error}
          </div>
        )}

        {isLoading ? (
          <div role="status" className="space-y-3 p-6">
            {[0, 1, 2].map((item) => (
              <div key={item} className="h-20 animate-pulse rounded-xl bg-stone-100" />
            ))}
            <span className="sr-only">Loading profile types</span>
          </div>
        ) : items.length === 0 && !hasFilters ? (
          <ProfileGettingStarted />
        ) : items.length === 0 ? (
          <div className="flex flex-col items-center px-6 py-16 text-center">
            <span className="mb-4 flex h-14 w-14 items-center justify-center rounded-2xl bg-stone-100 text-stone-500">
              <UserCircle className="h-6 w-6" />
            </span>
            <h3 className="text-base font-semibold text-stone-900">No matching profile types</h3>
            <p className="mt-2 max-w-sm text-sm leading-6 text-stone-500">
              Try a different filter or clear your search.
            </p>
            <button
              type="button"
              onClick={clearFilters}
              className="mt-5 text-sm font-medium text-emerald-700 hover:text-emerald-800"
            >
              Clear filters
            </button>
          </div>
        ) : (
          <ul className="divide-y divide-stone-100">
            {items.map((pt) => {
              const hasLive = Boolean(pt.liveVersion && pt.liveVersion > 0);
              const latestVer = pt.latestVersion || 1;
              const hasNewerDraft = hasLive && latestVer > (pt.liveVersion ?? 0);
              const rowActions: OverflowItem[] = [];
              if (canAssignTeam) {
                rowActions.push({
                  label: 'Move to team',
                  icon: <ArrowRightLeft className="h-4 w-4" aria-hidden="true" />,
                  onClick: () => setMoveData(pt),
                });
              }
              if (canDelete) {
                rowActions.push({
                  label: 'Archive',
                  icon: <Trash2 className="h-4 w-4" aria-hidden="true" />,
                  danger: true,
                  onClick: () => setDeleteData(pt),
                });
              }

              return (
                <li
                  key={pt.id}
                  className="group flex items-center gap-2 px-3 py-2 transition-colors last:rounded-b-[13px] hover:bg-stone-50 sm:px-4"
                >
                  <Link
                    to={`/u/profiles/${encodeURIComponent(pt.slug || pt.name || '')}`}
                    className="flex min-w-0 flex-1 items-center gap-4 rounded-lg px-2 py-3 focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark sm:px-3"
                  >
                    <span className="hidden h-10 w-10 shrink-0 items-center justify-center rounded-xl border-2 border-ink bg-white text-stone-500 sm:flex">
                      <UserCircle className="h-4 w-4" />
                    </span>
                    <span className="min-w-0 flex-1">
                      <span className="flex flex-wrap items-center gap-2">
                        <span className="truncate text-sm font-semibold text-stone-900">{pt.name}</span>
                        {hasLive ? (
                          <span className="rounded-md bg-emerald-200 px-1.5 py-0.5 text-[10px] font-bold uppercase tracking-wide text-ink ring-1 ring-ink/40">
                            {hasNewerDraft ? `Live v${pt.liveVersion}` : 'Live'}
                          </span>
                        ) : (
                          <span className="rounded-md bg-sun-light px-1.5 py-0.5 text-[10px] font-bold uppercase tracking-wide text-ink ring-1 ring-ink/40">
                            Draft
                          </span>
                        )}
                        {hasNewerDraft && (
                          <span className="rounded-md bg-sun-light px-1.5 py-0.5 text-[10px] font-bold uppercase tracking-wide text-ink ring-1 ring-ink/40">
                            v{latestVer} draft
                          </span>
                        )}
                        {pt.team && <TeamChip team={pt.team} compact />}
                      </span>
                      <span className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-stone-500">
                        <span className="truncate">{pt.description || 'Entity profile'}</span>
                        {pt.refs.length > 0 && (
                          <>
                            <span aria-hidden="true">·</span>
                            <span className="font-mono text-[11px] text-stone-500">{pt.refs.join(', ')}</span>
                          </>
                        )}
                      </span>
                    </span>
                    <span className="hidden text-xs text-stone-500 md:block">
                      Updated {displayDate(pt.updatedAt || pt.createdAt)}
                    </span>
                    <span
                      className={`shrink-0 rounded-md border-2 border-ink px-2 py-1 text-xs font-semibold text-ink ${
                        hasLive ? 'bg-emerald-200' : 'bg-sun-light'
                      }`}
                    >
                      v{latestVer}
                    </span>
                    <ArrowRight className="h-4 w-4 shrink-0 text-stone-400 transition-transform group-hover:translate-x-0.5 group-hover:text-stone-700" />
                  </Link>
                  <OverflowMenu
                    variant="plain"
                    className="shrink-0"
                    label={`Options for ${pt.name}`}
                    items={rowActions}
                  />
                </li>
              );
            })}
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

      {!isLoading && !error && (items.length > 0 || hasFilters) && (
        <GuideDisclosure openLabel="Create a profile type with the CLI" closeLabel="Hide CLI guide">
          <ProfileCliGuide />
        </GuideDisclosure>
      )}

      {/* Move to Team Modal */}
      <MoveToTeamModal
        open={Boolean(moveData) && canAssignTeam}
        onClose={() => setMoveData(null)}
        resourceName={moveData?.name ?? ''}
        resourceLabel="profile type"
        submitLabel="Move profile type"
        currentTeamId={moveData?.team?.id}
        teams={activeTeams}
        teamsLoading={teamsLoading}
        consequences={({ target, current }) => [
          <>Only {target} members (and admins) see this profile type and its profiles from now on.</>,
          <>Its metrics are recalculated from {target}&apos;s threads only, so the numbers can change.</>,
          <>{current} members lose access to it.</>,
        ]}
        onConfirm={handleMove}
      />

      {/* Delete/Archive Confirmation Modal */}
      {deleteData && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4 backdrop-blur-sm">
          <div className="w-full max-w-sm rounded-2xl border-[3px] border-ink bg-white p-6 text-center shadow-xl">
            <div className="mx-auto mb-4 flex h-12 w-12 items-center justify-center rounded-full border-[2.5px] border-ink bg-coral-light shadow-sm">
              <Trash2 className="h-6 w-6 text-ink" strokeWidth={2.4} />
            </div>
            <h3 className="mb-2 font-display text-xl text-ink">Archive Profile Type?</h3>
            <p className="mb-6 text-sm text-gray-500">
              Are you sure you want to archive <strong>{deleteData.name}</strong>? This will stop tracking new profiles of this type, but existing data will be preserved.
            </p>
            {deleteError && (
              <div className="mb-4 rounded border-2 border-ink bg-red-50 p-3 text-left text-sm text-red-600">
                {deleteError}
              </div>
            )}
            <div className="flex justify-center gap-3">
              <button
                type="button"
                onClick={() => {
                  setDeleteData(null);
                  setDeleteError(null);
                }}
                className="press rounded border-2 border-ink bg-white px-4 py-2 text-sm font-extrabold text-ink shadow-sm transition-colors hover:bg-gray-50"
                disabled={isDeleting}
              >
                Cancel
              </button>
              <button
                type="button"
                onClick={handleDelete}
                disabled={isDeleting}
                className="press flex items-center gap-2 rounded-lg border-[2.5px] border-ink bg-coral px-4 py-2 text-sm font-extrabold text-ink shadow-sm disabled:opacity-50"
              >
                {isDeleting && <div className="h-3.5 w-3.5 animate-spin rounded-full border-2 border-ink/30 border-t-ink" />}
                Archive Profile Type
              </button>
            </div>
          </div>
        </div>
      )}
    </>
  );
}
