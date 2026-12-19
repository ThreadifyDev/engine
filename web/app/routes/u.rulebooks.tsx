import { useEffect, useState } from 'react';
import { Link, useNavigate, useSearchParams } from 'react-router';
import { useQueryClient } from '@tanstack/react-query';
import { ArrowRight, ArrowRightLeft, FileText, Layers3, Route, Trash2 } from 'lucide-react';
import { api, RulebookHasImportersError } from '~/lib/api';
import { graphqlClient, type RulebookSummary } from '~/lib/graphql';
import WorkspacePage from '~/components/WorkspacePage';
import { MoveToTeamModal } from '~/components/MoveToTeamModal';
import OverflowMenu, { type OverflowItem } from '~/components/OverflowMenu';
import Pagination, { parsePageParam } from '~/components/Pagination';
import SearchBox from '~/components/SearchBox';
import { TeamChip } from '~/components/TeamChip';
import { TeamSelect } from '~/components/TeamSelect';
import RulebookCliGuide from '~/components/rulebooks/RulebookCliGuide';
import RulebookGettingStarted from '~/components/rulebooks/RulebookGettingStarted';
import { DeleteBlockedModal } from '~/components/rulebooks/RulebookSharingModals';
import type { RulebookImporter } from '~/components/rulebooks/rulebook';
import { GuideDisclosure } from '~/components/GettingStartedGuide';
import { usePermissions } from '~/components/SessionProvider';
import { useTeams } from '~/hooks/useTeams';
import { formatTeamError } from '~/lib/team-errors';

const PAGE_SIZE = 20;

function displayDate(value?: string) {
  if (!value) return 'Date unavailable';
  const date = new Date(value);
  return Number.isNaN(date.getTime())
    ? 'Date unavailable'
    : date.toLocaleDateString(undefined, { month: 'short', day: 'numeric', year: 'numeric' });
}

export default function Rulebooks() {
  const navigate = useNavigate();
  const [searchParams, setSearchParams] = useSearchParams();
  const queryClient = useQueryClient();
  const { can } = usePermissions();
  const canCreate = can('rulebook.create');
  const canDelete = can('rulebook.delete.*');
  const canAssignTeam = can('team.assign');
  const { activeTeams, isLoading: teamsLoading, invalidate: invalidateTeams } = useTeams({ includeDeleted: false, enabled: canAssignTeam });
  const [rulebooks, setRulebooks] = useState<RulebookSummary[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [total, setTotal] = useState(0);
  const page = parsePageParam(searchParams.get('page'));
  const offset = (page - 1) * PAGE_SIZE;
  const urlQuery = searchParams.get('q') || '';
  const teamFilter = searchParams.get('team') || '';
  const [search, setSearch] = useState(urlQuery);
  const [refresh, setRefresh] = useState(0);
  const [deleteBlocked, setDeleteBlocked] = useState<{ name: string; importers: RulebookImporter[] } | null>(null);
  const [moveRulebook, setMoveRulebook] = useState<RulebookSummary | null>(null);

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

  const commitSearch = (nextValue: string, replace = false) => {
    const trimmed = nextValue.trim();
    if (trimmed === urlQuery) {
      setRefresh(value => value + 1);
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

  const setTeamFilter = (nextTeam: string) => {
    setSearchParams(prev => {
      const next = new URLSearchParams(prev);
      if (nextTeam) next.set('team', nextTeam);
      else next.delete('team');
      next.delete('page');
      return next;
    });
  };

  const clearFilters = () => {
    setSearch('');
    setSearchParams(prev => {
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

  useEffect(() => {
    if (!api.isAuthenticated()) {
      navigate('/login');
      return;
    }
    let active = true;
    setLoading(true);
    setError('');
    graphqlClient.getRulebooks({
      search: urlQuery || undefined,
      team: teamFilter || undefined,
      limit: PAGE_SIZE,
      offset,
    })
      .then(response => {
        if (!active) return;
        setRulebooks(response.items);
        setTotal(response.totalCount);
      })
      .catch(cause => {
        if (active) setError(formatTeamError(cause, 'Failed to load rulebooks'));
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => { active = false; };
  }, [urlQuery, teamFilter, navigate, offset, refresh]);

  const handleDelete = async (rulebook: RulebookSummary) => {
    if (!window.confirm('Delete rulebook "' + rulebook.name + '"?')) return;
    try {
      await api.deleteRulebook(rulebook.id);
      await queryClient.invalidateQueries({ queryKey: ['teams'] });
      if (rulebooks.length === 1 && page > 1) setPage(page - 1, true);
      setRefresh(value => value + 1);
    } catch (cause) {
      if (cause instanceof RulebookHasImportersError) {
        setDeleteBlocked({ name: rulebook.name, importers: cause.importers });
        return;
      }
      setError(formatTeamError(cause, 'Failed to delete rulebook'));
    }
  };

  const handleMoveTeam = async (targetTeamId: string, options: { moveThreads: boolean }) => {
    if (!moveRulebook) return;
    await api.moveRulebookTeam(moveRulebook.name, targetTeamId, options.moveThreads);
    await invalidateTeams();
    setRefresh(value => value + 1);
  };

  return (
    <WorkspacePage eyebrow="Workflow library" title="Rulebooks"
      description="Each process has its own rulebook. Every synced or contributed update becomes a new version here."
      actions={canCreate && (
        <div className="flex flex-wrap gap-2 sm:gap-3">
          <Link to="/u/rulebooks/generate"
            className="inline-flex items-center gap-2 rounded-lg bg-white px-3 py-2 text-sm sm:px-4 sm:py-2.5 font-extrabold text-ink shadow-sm focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark border-[2.5px] border-ink press">
            <Route className="h-4 w-4" /> <span className="sm:hidden">Generate</span><span className="hidden sm:inline">Generate from threads</span>
          </Link>
        </div>
      )}>
      <section aria-label="Rulebook library" className="isolate transform-gpu rounded-2xl border-[3px] border-ink bg-white shadow-md">
        <div className="flex flex-wrap items-center justify-between gap-4 rounded-t-[13px] border-b border-stone-200 px-5 py-4 sm:px-6">
          <div className="flex items-center gap-3">
            <span className="flex h-9 w-9 items-center justify-center rounded-lg bg-emerald-200 text-ink ring-2 ring-inset ring-ink"><Layers3 className="h-4 w-4" /></span>
            <div>
              <h2 className="text-sm font-semibold text-stone-900">Rulebooks</h2>
              <p className="text-xs text-stone-500">{total} {(urlQuery || teamFilter) ? (total === 1 ? 'matching rulebook' : 'matching rulebooks') : (total === 1 ? 'rulebook in this workspace' : 'rulebooks in this workspace')}</p>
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
              label="Search rulebooks"
              placeholder="Search rulebooks"
              value={search}
              onChange={setSearch}
              onSubmit={() => commitSearch(search)}
              onClear={() => {
                setSearch('');
                commitSearch('', true);
              }}
              isLoading={loading && Boolean(urlQuery)}
            />
          </div>
        </div>

        {error && <div role="alert" className="border-b-2 border-ink bg-[#FFE3E3] px-5 py-3 text-sm font-bold text-red-800 sm:px-6">{error}</div>}

        {loading ? (
          <div role="status" className="space-y-3 p-6">
            {[0, 1, 2].map(item => <div key={item} className="h-20 animate-pulse rounded-xl bg-stone-100" />)}
            <span className="sr-only">Loading rulebooks</span>
          </div>
        ) : rulebooks.length === 0 && !urlQuery && !teamFilter && canCreate ? (
          <RulebookGettingStarted />
        ) : rulebooks.length === 0 ? (
          <div className="flex flex-col items-center px-6 py-16 text-center">
            <span className="mb-4 flex h-14 w-14 items-center justify-center rounded-2xl bg-stone-100 text-stone-500"><FileText className="h-6 w-6" /></span>
            <h3 className="text-base font-semibold text-stone-900">{(urlQuery || teamFilter) ? 'No matching rulebooks' : 'No rulebooks yet'}</h3>
            <p className="mt-2 max-w-sm text-sm leading-6 text-stone-500">{(urlQuery || teamFilter) ? 'Try a different filter or clear your search.' : 'Ask a workspace member with permission to create rulebooks to upload the first one.'}</p>
            {(urlQuery || teamFilter) ? (
              <button type="button" onClick={clearFilters} className="mt-5 text-sm font-medium text-emerald-700 hover:text-emerald-800">Clear filters</button>
            ) : null}
          </div>
        ) : (
          <ul className="divide-y divide-stone-100">
            {rulebooks.map(rulebook => {
              const canManageRow = canAssignTeam || rulebook.sharing !== undefined;
              const isShared = rulebook.sharing === 'teams' || rulebook.sharing === 'engine' || !canManageRow;
              const hasLive = Boolean(rulebook.liveVersion && rulebook.liveVersion > 0);
              const latestVer = rulebook.latestVersion || 1;
              const hasNewerDraft = hasLive && latestVer > (rulebook.liveVersion ?? 0);
              const hasDeprecatedImport = (rulebook.deprecatedImports?.length ?? 0) > 0;
              const hasUnsharedImport = (rulebook.unsharedImports?.length ?? 0) > 0;
              const rowActions: OverflowItem[] = [];
              if (canAssignTeam && rulebook.isOwner !== false && canManageRow) {
                rowActions.push({
                  label: 'Move to team',
                  icon: <ArrowRightLeft className="h-4 w-4" aria-hidden="true" />,
                  onClick: () => setMoveRulebook(rulebook),
                });
              }
              if (canDelete && rulebook.isOwner !== false && canManageRow) {
                rowActions.push({
                  label: 'Delete',
                  icon: <Trash2 className="h-4 w-4" aria-hidden="true" />,
                  danger: true,
                  onClick: () => handleDelete(rulebook),
                });
              }
              return (
              <li key={rulebook.id} className="group flex items-center gap-2 px-3 py-2 transition-colors last:rounded-b-[13px] hover:bg-stone-50 sm:px-4">
                <Link to={'/u/rulebooks/' + rulebook.id} className="flex min-w-0 flex-1 items-center gap-4 rounded-lg px-2 py-3 focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark sm:px-3">
                  <span className="hidden h-10 w-10 shrink-0 items-center justify-center rounded-xl border-2 border-ink bg-white text-stone-500 sm:flex"><FileText className="h-4 w-4" /></span>
                  <span className="min-w-0 flex-1">
                    <span className="flex flex-wrap items-center gap-2">
                      <span className="truncate text-sm font-semibold text-stone-900">{rulebook.name}</span>
                      {hasLive ? (
                        <span className="rounded-md bg-emerald-200 px-1.5 py-0.5 text-[10px] font-bold uppercase tracking-wide text-ink ring-1 ring-ink/40">
                          {hasNewerDraft ? `Live v${rulebook.liveVersion}` : 'Live'}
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
                      {rulebook.team && <TeamChip team={rulebook.team} compact />}
                      {isShared && (
                        <span className="rounded-md bg-sky-100 px-1.5 py-0.5 text-[10px] font-bold uppercase tracking-wide text-ink ring-1 ring-ink/30">
                          {rulebook.sharing === 'engine' ? 'Shared · Engine' : !canManageRow ? 'Shared (read-only)' : 'Shared'}
                        </span>
                      )}
                      {rulebook.deprecation && (
                        <span className="rounded-md bg-amber-200 px-1.5 py-0.5 text-[10px] font-bold uppercase tracking-wide text-ink ring-1 ring-ink/40">
                          Deprecated
                        </span>
                      )}
                      {hasDeprecatedImport && (
                        <span className="rounded-md bg-amber-100 px-1.5 py-0.5 text-[10px] font-bold uppercase tracking-wide text-amber-950 ring-1 ring-amber-400">
                          Deprecated import
                        </span>
                      )}
                      {hasUnsharedImport && (
                        <span className="rounded-md bg-red-100 px-1.5 py-0.5 text-[10px] font-bold uppercase tracking-wide text-red-900 ring-1 ring-red-400">
                          Unshared import
                        </span>
                      )}
                    </span>
                    <span className="mt-1 block truncate text-xs text-stone-500">
                      {rulebook.description && rulebook.description !== rulebook.name
                        ? rulebook.description
                        : !hasLive
                          ? 'Draft only — not live yet'
                          : hasNewerDraft
                            ? 'Live rulebook · newer draft waiting'
                            : 'Live rulebook'}
                    </span>
                  </span>
                  <span className="hidden text-xs text-stone-500 md:block">Created {displayDate(rulebook.createdAt)}</span>
                  <span className={`shrink-0 rounded-md border-2 border-ink px-2 py-1 text-xs font-semibold text-ink ${hasLive ? 'bg-emerald-200' : 'bg-sun-light'}`}>v{latestVer}</span>
                  <ArrowRight className="h-4 w-4 shrink-0 text-stone-400 transition-transform group-hover:translate-x-0.5 group-hover:text-stone-700" />
                </Link>
                <OverflowMenu
                  variant="plain"
                  className="shrink-0"
                  label={`Options for ${rulebook.name}`}
                  items={rowActions}
                />
              </li>
              );
            })}
          </ul>
        )}

        {!loading && (
          <Pagination
            page={page}
            pageSize={PAGE_SIZE}
            total={total}
            onPageChange={setPage}
            variant="embedded"
          />
        )}
      </section>
      {canCreate && (rulebooks.length > 0 || urlQuery || teamFilter) && (
        <GuideDisclosure openLabel="Create a rulebook with the CLI" closeLabel="Hide CLI guide">
          <RulebookCliGuide />
        </GuideDisclosure>
      )}
      <MoveToTeamModal
        open={Boolean(moveRulebook) && canAssignTeam}
        onClose={() => setMoveRulebook(null)}
        resourceName={moveRulebook?.name ?? ''}
        resourceLabel="rulebook"
        submitLabel="Move rulebook"
        currentTeamId={moveRulebook?.team?.id}
        teams={activeTeams}
        teamsLoading={teamsLoading}
        showMoveThreadsOption
        consequences={({ target, current }) => [
          <>New threads that use this rulebook belong to {target}, and only {target} (and admins) can edit or publish it.</>,
          <>Threads already run on it stay with {current} unless you tick the box above.</>,
          <>{current} members stop seeing the rulebook.</>,
        ]}
        onConfirm={handleMoveTeam}
      />
      <DeleteBlockedModal
        open={deleteBlocked !== null}
        onClose={() => setDeleteBlocked(null)}
        rulebookName={deleteBlocked?.name ?? ''}
        importers={deleteBlocked?.importers ?? []}
      />
    </WorkspacePage>
  );
}
