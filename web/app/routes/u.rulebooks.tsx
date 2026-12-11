import { useEffect, useState } from 'react';
import { Link, useNavigate } from 'react-router';
import { useQueryClient } from '@tanstack/react-query';
import { ArrowRight, Code2, FileText, Layers3, Route, Search, Trash2 } from 'lucide-react';
import { api, RulebookHasImportersError } from '~/lib/api';
import { graphqlClient, type RulebookSummary } from '~/lib/graphql';
import AppLayout from '~/components/AppLayout';
import WorkspacePage from '~/components/WorkspacePage';
import { TeamChip } from '~/components/TeamChip';
import { TeamSelect } from '~/components/TeamSelect';
import RulebookDraftEditor from '~/components/rulebooks/RulebookDraftEditor';
import RulebookCliGuide from '~/components/rulebooks/RulebookCliGuide';
import RulebookGettingStarted from '~/components/rulebooks/RulebookGettingStarted';
import { DeleteBlockedModal } from '~/components/rulebooks/RulebookSharingModals';
import type { RulebookImporter } from '~/components/rulebooks/rulebook';
import { GuideDisclosure } from '~/components/GettingStartedGuide';
import { useAgent } from '~/components/agent/agent-context';
import { usePermissions } from '~/components/SessionProvider';
import { useTeams } from '~/hooks/useTeams';
import { formatTeamError } from '~/lib/team-errors';
import ProcessDesignLink from '~/components/processes/ProcessDesignLink';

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
  const queryClient = useQueryClient();
  const { can } = usePermissions();
  const canCreate = can('rulebook.create');
  const canDelete = can('rulebook.delete.*');
  const canAssignTeam = can('team.assign');
  const { activeTeams } = useTeams({ includeDeleted: false, enabled: canAssignTeam });
  const [rulebooks, setRulebooks] = useState<RulebookSummary[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [total, setTotal] = useState(0);
  const [offset, setOffset] = useState(0);
  const [search, setSearch] = useState('');
  const [debouncedSearch, setDebouncedSearch] = useState('');
  const [teamFilter, setTeamFilter] = useState('');
  const [refresh, setRefresh] = useState(0);
  const [deleteBlocked, setDeleteBlocked] = useState<{ name: string; importers: RulebookImporter[] } | null>(null);
  const { rulebookDraft, setRulebookEditorOpen } = useAgent();
  const hasDraft = Boolean(rulebookDraft.source.trim());

  useEffect(() => {
    const timer = window.setTimeout(() => setDebouncedSearch(search.trim()), 250);
    return () => window.clearTimeout(timer);
  }, [search]);

  useEffect(() => {
    if (!api.isAuthenticated()) {
      navigate('/login');
      return;
    }
    let active = true;
    setLoading(true);
    setError('');
    graphqlClient.getRulebooks({
      search: debouncedSearch || undefined,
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
  }, [debouncedSearch, teamFilter, navigate, offset, refresh]);

  const handleDelete = async (rulebook: RulebookSummary) => {
    if (!window.confirm('Delete rulebook "' + rulebook.name + '"?')) return;
    try {
      await api.deleteRulebook(rulebook.id);
      await queryClient.invalidateQueries({ queryKey: ['teams'] });
      if (rulebooks.length === 1 && offset > 0) setOffset(Math.max(0, offset - PAGE_SIZE));
      setRefresh(value => value + 1);
    } catch (cause) {
      if (cause instanceof RulebookHasImportersError) {
        setDeleteBlocked({ name: rulebook.name, importers: cause.importers });
        return;
      }
      setError(formatTeamError(cause, 'Failed to delete rulebook'));
    }
  };

  if (rulebookDraft.open) {
    return (
      <AppLayout>
        <div className="min-h-screen bg-cream px-4 py-7 sm:px-7 sm:py-10 lg:px-10">
          <RulebookDraftEditor />
        </div>
      </AppLayout>
    );
  }

  return (
    <WorkspacePage eyebrow="Workflow library" title="Rulebooks"
      description="Each process has its own rulebook. They live in your repo as code; every upload becomes a new version here."
      actions={(
        <div className="flex flex-wrap gap-2 sm:gap-3">
          <ProcessDesignLink />
          {canCreate && <>
          <button type="button" onClick={() => setRulebookEditorOpen(true)} className="inline-flex items-center gap-2 rounded-lg border-[2.5px] border-ink bg-pitch px-3 py-2 text-sm sm:px-4 sm:py-2.5 font-extrabold text-ink shadow-sm press focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark"><Code2 className="h-4 w-4" />{hasDraft ? 'Continue draft' : 'Write code'}</button>
          <Link to="/u/rulebooks/generate"
            className="inline-flex items-center gap-2 rounded-lg bg-white px-3 py-2 text-sm sm:px-4 sm:py-2.5 font-extrabold text-ink shadow-sm focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark border-[2.5px] border-ink press">
            <Route className="h-4 w-4" /> <span className="sm:hidden">Generate</span><span className="hidden sm:inline">Generate from threads</span>
          </Link>
          </>}
        </div>
      )}>
      <section aria-label="Rulebook library" className="isolate transform-gpu overflow-hidden rounded-2xl border-[3px] border-ink bg-white shadow-md">
        <div className="flex flex-wrap items-center justify-between gap-4 border-b border-stone-200 px-5 py-4 sm:px-6">
          <div className="flex items-center gap-3">
            <span className="flex h-9 w-9 items-center justify-center rounded-lg bg-emerald-200 text-ink ring-2 ring-inset ring-ink"><Layers3 className="h-4 w-4" /></span>
            <div>
              <h2 className="text-sm font-semibold text-stone-900">Rulebooks</h2>
              <p className="text-xs text-stone-500">{total} {(debouncedSearch || teamFilter) ? (total === 1 ? 'matching rulebook' : 'matching rulebooks') : (total === 1 ? 'rulebook in this workspace' : 'rulebooks in this workspace')}</p>
            </div>
          </div>
          <div className="flex w-full flex-col gap-2 sm:w-auto sm:flex-row sm:items-center">
            {canAssignTeam && (
              <TeamSelect
                aria-label="Filter by team"
                teams={activeTeams}
                includeAllOption
                allLabel="All teams"
                value={teamFilter}
                onChange={value => { setTeamFilter(value); setOffset(0); }}
                className="rounded-lg border-2 border-ink bg-stone-50 px-3 py-2.5 text-sm text-stone-900 focus:border-ink focus:bg-white focus:outline-none focus:ring-[3px] focus:ring-cloud-dark sm:w-44"
              />
            )}
            <label className="relative block w-full sm:w-72">
              <span className="sr-only">Search rulebooks</span>
              <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-stone-400" />
              <input value={search} onChange={event => { setSearch(event.target.value); setOffset(0); }}
                placeholder="Search rulebooks"
                className="w-full rounded-lg border-2 border-ink bg-stone-50 py-2.5 pl-9 pr-3 text-sm text-stone-900 placeholder:text-stone-400 focus:border-ink focus:bg-white focus:outline-none focus:ring-[3px] focus:ring-cloud-dark" />
            </label>
          </div>
        </div>

        {error && <div role="alert" className="border-b-2 border-ink bg-[#FFE3E3] px-5 py-3 text-sm font-bold text-red-800 sm:px-6">{error}</div>}

        {loading ? (
          <div role="status" className="space-y-3 p-6">
            {[0, 1, 2].map(item => <div key={item} className="h-20 animate-pulse rounded-xl bg-stone-100" />)}
            <span className="sr-only">Loading rulebooks</span>
          </div>
        ) : rulebooks.length === 0 && !debouncedSearch && !teamFilter && canCreate ? (
          <RulebookGettingStarted onWriteCode={() => setRulebookEditorOpen(true)} hasDraft={hasDraft} />
        ) : rulebooks.length === 0 ? (
          <div className="flex flex-col items-center px-6 py-16 text-center">
            <span className="mb-4 flex h-14 w-14 items-center justify-center rounded-2xl bg-stone-100 text-stone-500"><FileText className="h-6 w-6" /></span>
            <h3 className="text-base font-semibold text-stone-900">{(debouncedSearch || teamFilter) ? 'No matching rulebooks' : 'No rulebooks yet'}</h3>
            <p className="mt-2 max-w-sm text-sm leading-6 text-stone-500">{(debouncedSearch || teamFilter) ? 'Try a different filter or clear your search.' : 'Ask a workspace member with permission to create rulebooks to upload the first one.'}</p>
            {(debouncedSearch || teamFilter) ? (
              <button type="button" onClick={() => { setSearch(''); setTeamFilter(''); setOffset(0); }} className="mt-5 text-sm font-medium text-emerald-700 hover:text-emerald-800">Clear filters</button>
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
              return (
              <li key={rulebook.id} className="group flex items-center gap-2 px-3 py-2 transition-colors hover:bg-stone-50 sm:px-4">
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
                {canDelete && rulebook.isOwner !== false && canManageRow && (
                  <button type="button" onClick={() => handleDelete(rulebook)} aria-label={'Delete ' + rulebook.name}
                    className="rounded-lg p-2 text-stone-400 hover:bg-red-50 hover:text-red-700 focus-visible:outline focus-visible:outline-2 focus-visible:outline-red-600">
                    <Trash2 className="h-4 w-4" />
                  </button>
                )}
              </li>
              );
            })}
          </ul>
        )}

        {!loading && total > PAGE_SIZE && (
          <div className="flex items-center justify-between border-t border-stone-200 px-5 py-4 text-xs text-stone-500 sm:px-6">
            <span>Showing {offset + 1}–{Math.min(offset + PAGE_SIZE, total)} of {total}</span>
            <div className="flex gap-2">
              <button type="button" onClick={() => setOffset(Math.max(0, offset - PAGE_SIZE))} disabled={offset === 0} aria-label="Previous page" className="rounded-lg border-2 border-ink p-2 text-ink hover:bg-stone-50 disabled:opacity-40 shadow-sm press">Previous</button>
              <button type="button" onClick={() => setOffset(offset + PAGE_SIZE)} disabled={offset + PAGE_SIZE >= total} aria-label="Next page" className="rounded-lg border-2 border-ink p-2 text-ink hover:bg-stone-50 disabled:opacity-40 shadow-sm press">Next</button>
            </div>
          </div>
        )}
      </section>
      {canCreate && (rulebooks.length > 0 || debouncedSearch) && (
        <GuideDisclosure openLabel="Create a rulebook with the CLI" closeLabel="Hide CLI guide">
          <RulebookCliGuide />
        </GuideDisclosure>
      )}
      <DeleteBlockedModal
        open={deleteBlocked !== null}
        onClose={() => setDeleteBlocked(null)}
        rulebookName={deleteBlocked?.name ?? ''}
        importers={deleteBlocked?.importers ?? []}
      />
    </WorkspacePage>
  );
}
