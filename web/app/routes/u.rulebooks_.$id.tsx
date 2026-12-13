import { useEffect, useState } from 'react';
import { Link, useLocation, useNavigate, useParams } from 'react-router';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { ArrowLeft, ArrowRightLeft, GitCompare, ShieldAlert, Users } from 'lucide-react';
import { api } from '~/lib/api';
import { graphqlClient } from '~/lib/graphql';
import AppLayout from '~/components/AppLayout';
import { MoveToTeamModal } from '~/components/MoveToTeamModal';
import { DeprecateRulebookModal } from '~/components/rulebooks/RulebookSharingModals';
import { usePermissions } from '~/components/SessionProvider';
import OverflowMenu from '~/components/OverflowMenu';
import { useTeams } from '~/hooks/useTeams';
import RulebookVersionView from '~/components/rulebooks/RulebookVersionView';
import { comparedWith, displayStatus, statusLabel } from '~/components/rulebooks/rulebook';

type RulebookVersion = { version: number; status?: string };

/** A rulebook opens on its latest version; the dropdown switches versions, and
 * /versions/:version links open that version directly. */
export default function RulebookDetail() {
  const navigate = useNavigate();
  const { id, version: versionParam } = useParams();
  const { search } = useLocation();
  const queryClient = useQueryClient();
  const { can } = usePermissions();
  const canAssignTeam = can('team.assign');
  const canUpdate = can('rulebook.update.*');
  const { activeTeams, isLoading: teamsLoading } = useTeams({ includeDeleted: false, enabled: canAssignTeam });
  const [showMoveModal, setShowMoveModal] = useState(false);
  const [showDeprecateModal, setShowDeprecateModal] = useState(false);

  useEffect(() => {
    if (!api.isAuthenticated()) navigate('/login');
  }, [navigate]);

  const { data: rulebook, isLoading, error } = useQuery({
    queryKey: ['rulebook', id, 'versions'],
    queryFn: () => graphqlClient.getRulebookVersions({ id: id! }, { light: true })
      .then(info => ({ ...info.rulebook, versions: info.versions as RulebookVersion[] })),
    enabled: !!id && api.isAuthenticated(),
    staleTime: 5 * 60 * 1000,
  });
  const name: string | undefined = rulebook?.name;
  const { data: lifecycleInfo } = useQuery({
    queryKey: ['rulebook', name, 'versions'],
    queryFn: () => graphqlClient.getRulebookVersions({ name: name! }),
    enabled: !!name && api.isAuthenticated(),
    staleTime: 30 * 1000,
  });
  const refreshLifecycle = async () => {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['rulebook', name, 'versions'] }),
      queryClient.invalidateQueries({ queryKey: ['rulebook', id] }),
    ]);
  };
  const statusOf = (version: number) => {
    if (!lifecycleInfo) return null;
    const found = lifecycleInfo.versions.find(item => item.version === version);
    return found ? statusLabel(displayStatus(version, found.status, lifecycleInfo)) : null;
  };
  const versions: RulebookVersion[] = rulebook?.versions || [];
  const latestVersion = rulebook?.latestVersion || 0;
  const selectedVersion = Number(versionParam) || latestVersion;
  const versionOptions = [...versions].sort((a, b) => b.version - a.version);

  const handleMoveTeam = async (targetTeamId: string, options: { moveThreads: boolean }) => {
    if (!rulebook?.name) return;
    await api.moveRulebookTeam(rulebook.name, targetTeamId, options.moveThreads);
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['rulebook', id] }),
      queryClient.invalidateQueries({ queryKey: ['rulebook', name] }),
      queryClient.invalidateQueries({ queryKey: ['teams'] }),
    ]);
  };

  const detailRulebook = lifecycleInfo?.rulebook ?? rulebook;
  const canManage = Boolean(canUpdate && (canAssignTeam || detailRulebook?.sharing !== undefined));
  const isSharedOut = detailRulebook?.sharing === 'teams' || detailRulebook?.sharing === 'engine';
  const isSharedFromOtherTeam = detailRulebook != null && detailRulebook.sharing === undefined && !canAssignTeam;
  const deprecatedImports = detailRulebook?.deprecatedImports ?? [];
  const unsharedImports = detailRulebook?.unsharedImports ?? [];

  const handleSaveDeprecation = async (message: string, date?: string) => {
    if (!rulebook?.name) return;
    await api.setRulebookDeprecation(rulebook.name, { message, date });
    await refreshLifecycle();
  };

  const handleRemoveDeprecation = async () => {
    if (!rulebook?.name) return;
    await api.clearRulebookDeprecation(rulebook.name);
    await refreshLifecycle();
  };

  return (
    <AppLayout>
      <div className="min-h-screen bg-cream px-4 py-4 sm:px-7 sm:py-6 lg:px-10">
        <div className="mx-auto max-w-6xl">
          {isLoading ? (
            <div role="status" className="space-y-4">
              <div className="h-28 animate-pulse rounded-2xl bg-stone-200" />
              <div className="h-72 animate-pulse rounded-2xl bg-stone-200" />
              <span className="sr-only">Loading rulebook</span>
            </div>
          ) : error ? (
            <div role="alert" className="rounded-xl border-2 border-ink bg-white p-6 text-sm text-red-700">
              {error instanceof Error ? error.message : 'Failed to load rulebook'}
            </div>
          ) : (
            <>
              <header className="mb-4">
                <div className="mb-3 flex items-center justify-between gap-2">
                  <Link to="/u/rulebooks" className="inline-flex min-h-11 min-w-10 shrink-0 items-center gap-1.5 text-sm font-semibold text-stone-500 hover:text-stone-900 focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark">
                    <ArrowLeft className="h-4 w-4" aria-hidden="true" />
                    <span className={versionOptions.length > 1 ? 'sr-only sm:not-sr-only' : 'sr-only min-[375px]:not-sr-only'}>All rulebooks</span>
                  </Link>
                  <div className="flex min-w-0 items-center gap-1 sm:gap-2">
                    {versionOptions.length === 1 && (
                      <span className="text-sm font-semibold text-stone-600">
                        Version {selectedVersion}{statusOf(selectedVersion) && ` · ${statusOf(selectedVersion)}`}
                      </span>
                    )}
                    {versionOptions.length > 1 && (
                      <label className="flex min-w-0 max-w-full items-center gap-2 text-sm text-stone-500">
                        <span className="sr-only">Version</span>
                        <select value={selectedVersion} onChange={event => navigate(`/u/rulebooks/${id}/versions/${event.target.value}${search}`)}
                          className="min-w-0 max-w-full h-10 rounded-lg border border-stone-300 bg-white px-2 text-sm font-semibold text-ink focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark">
                          {versionOptions.map(option => (
                            <option key={option.version} value={option.version}>
                              Version {option.version}{option.version === latestVersion ? ' (latest)' : ''}{statusOf(option.version) ? ` · ${statusOf(option.version)}` : ''}
                            </option>
                          ))}
                        </select>
                      </label>
                    )}
                    {versionOptions.length > 1 && (
                      <Link to={`/u/rulebooks/${id}/compare?from=${comparedWith(versionOptions.map(o => o.version), selectedVersion)}&to=${selectedVersion}`}
                        title="Compare versions"
                        className="inline-flex h-11 shrink-0 items-center gap-2 rounded-lg px-3 text-sm font-semibold text-ink hover:bg-stone-100 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark">
                        <GitCompare className="h-4 w-4" aria-hidden="true" /> <span className="sr-only sm:not-sr-only">Compare</span>
                      </Link>
                    )}
                    {(canAssignTeam || canManage) && rulebook?.name && (
                      <OverflowMenu className="shrink-0" variant="plain" label="Actions for this rulebook" buttonLabel="Actions"
                        items={[
                          ...(canManage ? [{ label: detailRulebook?.deprecation ? 'Edit deprecation' : 'Deprecate', icon: <ShieldAlert className="h-4 w-4" />, onClick: () => setShowDeprecateModal(true) }] : []),
                          ...(canAssignTeam ? [{ label: 'Move to team', icon: <ArrowRightLeft className="h-4 w-4" />, onClick: () => setShowMoveModal(true) }] : []),
                        ]} />
                    )}
                  </div>
                </div>
                <h1 className="[overflow-wrap:anywhere] text-2xl leading-tight text-ink sm:text-3xl">{rulebook?.name || id}</h1>
                <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs font-medium text-stone-500">
                  {rulebook?.team && (
                    <span className="inline-flex min-w-0 items-center gap-1.5">
                      <Users className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
                      <span className="[overflow-wrap:anywhere]">{rulebook.team.name}{rulebook.team.deleted && ' (deleted)'}</span>
                    </span>
                  )}
                  {(isSharedOut || isSharedFromOtherTeam) && (
                    <span>{isSharedFromOtherTeam ? 'Shared · Read-only' : detailRulebook?.sharing === 'engine' ? 'Shared across engine' : 'Shared with teams'}</span>
                  )}
                </div>
                {rulebook?.description && rulebook.description !== rulebook.name && <p className="mt-3 max-w-2xl text-sm leading-6 text-stone-700">{rulebook.description}</p>}
              </header>
              {detailRulebook?.deprecation && (
                <div role="status" className="mb-4 rounded-xl border-2 border-ink bg-amber-100 px-4 py-3 text-sm text-amber-950">
                  <span className="font-bold">Deprecated:</span> {detailRulebook.deprecation.message}
                  {detailRulebook.deprecation.date && <span className="ml-2 font-mono text-xs font-semibold">({detailRulebook.deprecation.date})</span>}
                </div>
              )}
              {unsharedImports.length > 0 && (
                <div role="alert" className="mb-4 rounded-xl border-2 border-ink bg-red-100 px-4 py-3 text-sm text-red-950">
                  <p className="font-bold">Unshared import — new threads are refused</p>
                  <ul className="mt-1 list-disc pl-5 text-xs leading-5">
                    {unsharedImports.map(imp => (
                      <li key={imp.name}>
                        <span className="font-mono font-semibold">{imp.name}</span> is no longer shared with this rulebook&apos;s team. Remove the import to publish and start new threads.
                      </li>
                    ))}
                  </ul>
                </div>
              )}
              {deprecatedImports.length > 0 && (
                <div role="status" className="mb-4 rounded-xl border-2 border-ink bg-amber-50 px-4 py-3 text-sm text-amber-950">
                  <p className="font-bold">Imports a deprecated rulebook</p>
                  <ul className="mt-1 list-disc pl-5 text-xs leading-5">
                    {deprecatedImports.map(imp => (
                      <li key={imp.name}>
                        <span className="font-mono font-semibold">{imp.name}</span>
                        {imp.deprecation?.message ? `: ${imp.deprecation.message}` : ''}
                        {imp.deprecation?.date ? ` (target date: ${imp.deprecation.date})` : ''}
                      </li>
                    ))}
                  </ul>
                </div>
              )}
              {id && selectedVersion > 0
                ? <RulebookVersionView id={id} version={selectedVersion} sharedFromOtherTeam={isSharedFromOtherTeam}
                    lifecycle={name ? { name, info: lifecycleInfo, onChanged: refreshLifecycle, canManage, onOpenDeprecate: canManage ? () => setShowDeprecateModal(true) : undefined } : undefined} />
                : <p className="rounded-2xl border-[3px] border-ink bg-white px-6 py-10 text-sm text-stone-500">No versions are available for this rulebook.</p>}
            </>
          )}
        </div>
      </div>

      <MoveToTeamModal
        open={showMoveModal && canAssignTeam && Boolean(rulebook?.name)}
        onClose={() => setShowMoveModal(false)}
        resourceName={rulebook?.name ?? ''}
        resourceLabel="rulebook"
        submitLabel="Move rulebook"
        currentTeamId={rulebook?.team?.id}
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

      <DeprecateRulebookModal
        open={showDeprecateModal && canManage && Boolean(rulebook?.name)}
        onClose={() => setShowDeprecateModal(false)}
        rulebookName={rulebook?.name ?? ''}
        existing={detailRulebook?.deprecation}
        onSave={handleSaveDeprecation}
        onRemove={detailRulebook?.deprecation ? handleRemoveDeprecation : undefined}
      />
    </AppLayout>
  );
}
