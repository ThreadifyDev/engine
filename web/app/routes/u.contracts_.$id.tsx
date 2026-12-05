import { useEffect, useState } from 'react';
import { Link, useLocation, useNavigate, useParams } from 'react-router';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { ArrowLeft, ArrowRightLeft, GitCompare } from 'lucide-react';
import { api } from '~/lib/api';
import { graphqlClient } from '~/lib/graphql';
import AppLayout from '~/components/AppLayout';
import { MoveToTeamModal } from '~/components/MoveToTeamModal';
import { usePermissions } from '~/components/SessionProvider';
import { TeamChip } from '~/components/TeamChip';
import { useTeams } from '~/hooks/useTeams';
import RulebookVersionView from '~/components/contracts/RulebookVersionView';
import { comparedWith, displayDate, displayStatus, statusLabel } from '~/components/contracts/rulebook';

type ContractVersion = { version: number; createdAt?: string; status?: string };

/** A rulebook opens on its latest version; the dropdown switches versions, and
 * /versions/:version links open that version directly. */
export default function ContractDetail() {
  const navigate = useNavigate();
  const { id, version: versionParam } = useParams();
  const { search } = useLocation();
  const queryClient = useQueryClient();
  const { can } = usePermissions();
  const canAssignTeam = can('team.assign');
  const { activeTeams, isLoading: teamsLoading } = useTeams({ includeDeleted: false, enabled: canAssignTeam });
  const [showMoveModal, setShowMoveModal] = useState(false);

  useEffect(() => {
    if (!api.isAuthenticated()) navigate('/login');
  }, [navigate]);

  const { data: contract, isLoading, error } = useQuery({
    queryKey: ['contract', id, 'versions'],
    queryFn: () => graphqlClient.getRulebookVersions({ id: id! }, { light: true })
      .then(info => ({ ...info.contract, versions: info.versions as ContractVersion[] })),
    enabled: !!id && api.isAuthenticated(),
    staleTime: 5 * 60 * 1000,
  });
  const name: string | undefined = contract?.name;
  const { data: lifecycleInfo } = useQuery({
    queryKey: ['rulebook', name, 'versions'],
    queryFn: () => graphqlClient.getRulebookVersions({ name: name! }),
    enabled: !!name && api.isAuthenticated(),
    staleTime: 30 * 1000,
  });
  const refreshLifecycle = async () => {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['rulebook', name, 'versions'] }),
      queryClient.invalidateQueries({ queryKey: ['contract', id] }),
    ]);
  };
  const statusOf = (version: number) => {
    if (!lifecycleInfo) return null;
    const found = lifecycleInfo.versions.find(item => item.version === version);
    return found ? statusLabel(displayStatus(version, found.status, lifecycleInfo)) : null;
  };
  const versions: ContractVersion[] = contract?.versions || [];
  const latestVersion = contract?.latestVersion || 0;
  const selectedVersion = Number(versionParam) || latestVersion;
  const versionOptions = [...versions].sort((a, b) => b.version - a.version);

  const handleMoveTeam = async (targetTeamId: string, options: { moveThreads: boolean }) => {
    if (!contract?.name) return;
    await api.moveRulebookTeam(contract.name, targetTeamId, options.moveThreads);
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['contract', id] }),
      queryClient.invalidateQueries({ queryKey: ['rulebook', name] }),
      queryClient.invalidateQueries({ queryKey: ['teams'] }),
    ]);
  };

  return (
    <AppLayout>
      <div className="min-h-screen bg-cream px-4 py-7 sm:px-7 sm:py-10 lg:px-10">
        <div className="mx-auto max-w-6xl">
          <Link to="/u/rulebooks" className="mb-8 inline-flex items-center gap-2 text-sm font-medium text-stone-500 hover:text-stone-900 focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark">
            <ArrowLeft className="h-4 w-4" /> All rulebooks
          </Link>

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
              <header className="mb-6 flex flex-wrap items-start justify-between gap-5">
                <div className="min-w-0">
                  <p className="eyebrow mb-4">Rulebook</p>
                  <div className="flex flex-wrap items-center gap-3">
                    <h1 className="break-words text-4xl leading-[1.05] text-ink sm:text-5xl">{contract?.name || id}</h1>
                    {contract?.team && <TeamChip team={contract.team} />}
                  </div>
                  {contract?.description && contract.description !== contract.name && <p className="mt-3 max-w-2xl text-base font-semibold leading-7 text-stone-700">{contract.description}</p>}
                </div>
                <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
                  {versionOptions.length > 0 && (
                    <label className="flex min-w-0 max-w-full items-center gap-2 text-sm text-stone-500">
                      <span className="sr-only sm:not-sr-only">Version</span>
                      <select value={selectedVersion} onChange={event => navigate(`/u/rulebooks/${id}/versions/${event.target.value}${search}`)}
                        className="min-w-0 max-w-full rounded-lg border-2 border-ink bg-white px-3 py-2.5 text-sm font-medium text-stone-900 shadow-sm focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark">
                        {versionOptions.map(option => (
                          <option key={option.version} value={option.version}>
                            Version {option.version}{option.version === latestVersion ? ' (latest)' : ''}{statusOf(option.version) ? ` · ${statusOf(option.version)}` : ''} · {displayDate(option.createdAt)}
                          </option>
                        ))}
                      </select>
                    </label>
                  )}
                  {versionOptions.length > 1 && (
                    <Link to={`/u/rulebooks/${id}/compare?from=${comparedWith(versionOptions.map(o => o.version), selectedVersion)}&to=${selectedVersion}`}
                      className="inline-flex items-center gap-2 rounded-lg border-2 border-ink bg-white px-4 py-2.5 text-sm font-extrabold text-ink shadow-sm hover:bg-stone-50 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark press">
                      <GitCompare className="h-4 w-4" aria-hidden="true" /> Compare
                    </Link>
                  )}
                  {canAssignTeam && contract?.name && (
                    <button
                      type="button"
                      onClick={() => setShowMoveModal(true)}
                      className="inline-flex items-center gap-2 rounded-lg border-2 border-ink bg-white px-4 py-2.5 text-sm font-extrabold text-ink shadow-sm hover:bg-stone-50 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark press"
                    >
                      <ArrowRightLeft className="h-4 w-4" aria-hidden="true" /> Move to team
                    </button>
                  )}
                </div>
              </header>
              <p className="mb-6 rounded-xl border-2 border-ink bg-white px-4 py-3 text-sm text-stone-600">
                Rulebook code is read-only here. It&apos;s edited in your repo, and each upload becomes a new version.
              </p>
              {id && selectedVersion > 0
                ? <RulebookVersionView id={id} version={selectedVersion}
                    lifecycle={name ? { name, info: lifecycleInfo, onChanged: refreshLifecycle } : undefined} />
                : <p className="rounded-2xl border-[3px] border-ink bg-white px-6 py-10 text-sm text-stone-500">No versions are available for this rulebook.</p>}
            </>
          )}
        </div>
      </div>

      <MoveToTeamModal
        open={showMoveModal && canAssignTeam && Boolean(contract?.name)}
        onClose={() => setShowMoveModal(false)}
        resourceName={contract?.name ?? ''}
        resourceLabel="rulebook"
        submitLabel="Move rulebook"
        currentTeamId={contract?.team?.id}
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
    </AppLayout>
  );
}
