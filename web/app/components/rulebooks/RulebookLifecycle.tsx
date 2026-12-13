import { useEffect, useState } from 'react';
import { Link } from 'react-router';
import { ArrowDownToLine, ArrowUpFromLine, CircleDot, GitCommitHorizontal, Globe, Loader2, Lock, Share2, Users } from 'lucide-react';
import { api } from '~/lib/api';
import { graphqlClient } from '~/lib/graphql';
import { usePermissions } from '~/components/SessionProvider';
import { TeamChip } from '~/components/TeamChip';
import { useTeams } from '~/hooks/useTeams';
import { UnshareConfirmModal } from '~/components/rulebooks/RulebookSharingModals';
import {
  defaultVersion, displayDate, displayStatus, nextStatuses, originLabel, reachSummary, rulebookLink, statusLabel,
  type DisplayStatus, type RulebookImporter, type RulebookSharing, type RulebookVersion, type RulebookVersionsInfo, type VersionStatus,
} from '~/components/rulebooks/rulebook';

const statusClass: Record<DisplayStatus, string> = {
  draft: 'bg-stone-100 text-stone-700 ring-stone-200',
  testing: 'bg-sky-200 text-ink ring-ink ring-2 ring-inset',
  live: 'bg-emerald-200 text-ink ring-ink ring-2 ring-inset',
  replaced: 'bg-stone-50 text-stone-500 ring-stone-200',
  archived: 'bg-stone-50 text-stone-500 ring-stone-200',
};
const actionLabel: Record<VersionStatus, string> = { draft: 'Draft', testing: 'Move to testing', live: 'Publish', archived: 'Archive', replaced: 'Replaced' };

/** "Publish" for a new version; going back to an older one reads as that. */
function labelFor(target: VersionStatus, from: DisplayStatus) {
  return target === 'live' && from === 'replaced' ? 'Make live again' : actionLabel[target];
}
const card = 'min-w-0 rounded-xl border border-stone-200 bg-white p-5 [overflow-wrap:anywhere]';
const focus = 'focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark';

export function StatusBadge({ status }: { status: DisplayStatus }) {
  return <span className={`rounded-md px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide ring-1 ${statusClass[status]}`}>{statusLabel(status)}</span>;
}

function confirmText(target: VersionStatus, info: RulebookVersionsInfo | undefined) {
  if (target === 'live') return reachSummary(info?.reach);
  if (target === 'testing') return 'This doesn’t change which version is live.';
  return 'Archived versions can’t be published again.';
}

function StatusCard({ id, name, version, versionData, info, onChanged, publishedBy, canManage }: {
  id: string; name: string; version: number; versionData: RulebookVersion; info?: RulebookVersionsInfo; onChanged: () => Promise<void>;
  publishedBy?: string | null; canManage?: boolean;
}) {
  const { can } = usePermissions();
  const canTransition = can('rulebook.update.*') && (canManage ?? info?.rulebook.sharing !== undefined);
  const [confirming, setConfirming] = useState<VersionStatus | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const status = displayStatus(version, versionData.status, info);
  const current = defaultVersion(info);
  const actions = info && canTransition ? nextStatuses(status) : [];

  const apply = async (target: VersionStatus) => {
    setBusy(true);
    setError('');
    try {
      await api.setRulebookVersionStatus(name, version, target);
      setConfirming(null);
      await onChanged();
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : 'Could not change the status.');
    } finally {
      setBusy(false);
    }
  };

  return (
    <section aria-labelledby="status-heading" className={card}>
      <div className="flex items-center justify-between gap-2">
        <h2 id="status-heading" className="font-sans text-sm font-bold text-ink">Status</h2>
        <StatusBadge status={status} />
      </div>
      {info && (
        <p className="mt-2 text-xs leading-5 text-stone-500">
          {current === version
            ? 'Threads that don’t name a version use this one.'
            : current
              ? <>Threads that don’t name a version use <Link to={`/u/rulebooks/${id}/versions/${current}`} className="font-medium text-stone-800 underline underline-offset-2">version {current}</Link>.</>
              : 'No version is live yet, so threads that don’t name a version are rejected.'}
        </p>
      )}
      {versionData.publishedAt && <p className="mt-1 text-xs text-stone-500">Published {displayDate(versionData.publishedAt)}{publishedBy && <> by <span className="font-medium text-stone-700">{publishedBy}</span></>}</p>}
      {status === 'live' && info && <p className="mt-1 text-xs text-stone-500">To replace it, publish another version.</p>}

      {confirming ? (
        <div className="mt-4 rounded-xl border-2 border-ink bg-amber-50 p-3 text-xs leading-5 text-amber-900">
          <p className="font-semibold">{confirming === 'live'
              ? (status === 'replaced' ? `Make version ${version} live again?` : `Publish version ${version}?`)
              : `${actionLabel[confirming]}: version ${version}?`}</p>
          <p className="mt-1">{confirmText(confirming, info)}</p>
          <div className="mt-3 flex gap-2">
            <button type="button" disabled={busy} onClick={() => apply(confirming)} className={`inline-flex items-center gap-1.5 rounded-lg bg-pitch px-3 py-2 font-extrabold text-ink disabled:opacity-50 border-[2.5px] border-ink shadow-sm press ${focus}`}>
              {busy && <Loader2 className="h-3.5 w-3.5 animate-spin" aria-hidden="true" />}{labelFor(confirming, status)}
            </button>
            <button type="button" disabled={busy} onClick={() => setConfirming(null)} className={`rounded-lg border-2 border-ink bg-white px-3 py-2 font-extrabold text-ink hover:bg-stone-50 shadow-sm press ${focus}`}>Cancel</button>
          </div>
        </div>
      ) : actions.length > 0 && (
        <div className="mt-4 flex flex-wrap gap-2">
          {actions.map(target => (
            <button key={target} type="button" onClick={() => { setError(''); setConfirming(target); }}
              className={`rounded-lg px-3 py-2 text-xs font-medium ${target === 'live' ? 'bg-pitch text-ink border-[2.5px] border-ink shadow-sm press' : 'border-2 border-ink bg-white text-ink hover:bg-stone-50 shadow-sm press'} ${focus}`}>
              {labelFor(target, status)}
            </button>
          ))}
        </div>
      )}
      {error && <p role="alert" className="mt-3 rounded-lg border-2 border-ink bg-red-50 px-3 py-2 text-xs text-red-700">{error}</p>}
    </section>
  );
}

function SharingCard({
  name,
  info,
  onChanged,
  onOpenDeprecate,
}: {
  name: string;
  info: RulebookVersionsInfo;
  onChanged: () => Promise<void>;
  onOpenDeprecate?: () => void;
}) {
  const { can } = usePermissions();
  const isAdmin = can('team.assign');
  const canUpdate = can('rulebook.update.*');
  const currentSharing: RulebookSharing = info.rulebook.sharing ?? 'private';
  const currentTeamIds = (info.rulebook.sharedWith ?? []).map(t => t.id).sort();
  const ownerTeamId = info.rulebook.team?.id;

  const { activeTeams, isLoading: teamsLoading } = useTeams({
    includeDeleted: false,
    enabled: canUpdate,
  });
  const selectableTeams = activeTeams.filter(t => t.id !== ownerTeamId);

  const [mode, setMode] = useState<RulebookSharing>(currentSharing);
  const [selectedTeamIds, setSelectedTeamIds] = useState<string[]>(currentTeamIds);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [confirmOpen, setConfirmOpen] = useState(false);
  const [impactImporters, setImpactImporters] = useState<RulebookImporter[]>([]);

  const currentTeamKey = currentTeamIds.join(',');
  useEffect(() => {
    setMode(currentSharing);
    setSelectedTeamIds(currentTeamIds);
    setError('');
  }, [currentSharing, currentTeamKey]);

  const sortedSelected = [...selectedTeamIds].sort();
  const dirty = mode !== currentSharing || (mode === 'teams' && sortedSelected.join(',') !== currentTeamKey);

  const isNarrowing = () => {
    if (currentSharing === 'private') return false;
    if (mode === 'private') return true;
    if (currentSharing === 'engine' && mode === 'teams') return true;
    if (currentSharing === 'teams' && mode === 'teams') {
      return currentTeamIds.some(tid => !selectedTeamIds.includes(tid));
    }
    return false;
  };

  const applySharing = async () => {
    setBusy(true);
    setError('');
    try {
      await api.updateRulebookSharing(name, {
        sharing: mode,
        teams: mode === 'teams' ? selectedTeamIds : undefined,
      });
      await onChanged();
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : 'Could not update sharing.');
      throw cause;
    } finally {
      setBusy(false);
    }
  };

  const handleSave = async () => {
    setError('');
    if (isNarrowing()) {
      setBusy(true);
      try {
        const impact = await graphqlClient.getRulebookSharingImpact(
          name,
          mode,
          mode === 'teams' ? selectedTeamIds : undefined,
        );
        setImpactImporters(impact);
        setConfirmOpen(true);
      } catch (cause) {
        setError(cause instanceof Error ? cause.message : 'Could not check sharing impact.');
      } finally {
        setBusy(false);
      }
      return;
    }
    try {
      await applySharing();
    } catch {
      // error already set
    }
  };

  const toggleTeam = (teamId: string) => {
    setSelectedTeamIds(prev => (prev.includes(teamId) ? prev.filter(id => id !== teamId) : [...prev, teamId]));
  };

  return (
    <section aria-labelledby="sharing-heading" className={card}>
      <div className="flex items-center justify-between gap-2">
        <h2 id="sharing-heading" className="flex items-center gap-2 font-sans text-sm font-bold text-ink">
          <Share2 className="h-4 w-4 text-stone-400" aria-hidden="true" /> Sharing
        </h2>
        <span className="rounded-md bg-stone-100 px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-stone-700 ring-1 ring-stone-200">
          {currentSharing === 'engine' ? 'Whole engine' : currentSharing === 'teams' ? 'Specific teams' : 'Private'}
        </span>
      </div>
      <p className="mt-2 text-xs leading-5 text-stone-500">
        Controls which teams can read and import this rulebook. Never shares threads.
      </p>

      {canUpdate ? (
        <div className="mt-3 space-y-2">
          <label className="flex cursor-pointer items-center gap-2 rounded-lg border-2 border-ink bg-white px-3 py-2 text-xs font-medium text-stone-900">
            <input type="radio" name={`sharing-${name}`} checked={mode === 'private'} onChange={() => setMode('private')} disabled={busy} />
            <Lock className="h-3.5 w-3.5 text-stone-500" aria-hidden="true" />
            <span>Private (owning team only)</span>
          </label>
          <label className="flex cursor-pointer items-center gap-2 rounded-lg border-2 border-ink bg-white px-3 py-2 text-xs font-medium text-stone-900">
            <input type="radio" name={`sharing-${name}`} checked={mode === 'teams'} onChange={() => setMode('teams')} disabled={busy} />
            <Users className="h-3.5 w-3.5 text-stone-500" aria-hidden="true" />
            <span>Specific teams</span>
          </label>
          {mode === 'teams' && (
            <div className="max-h-40 space-y-1.5 overflow-y-auto rounded-lg border-2 border-ink/40 bg-stone-50 p-2.5">
              {teamsLoading ? (
                <p className="text-xs text-stone-500">Loading teams…</p>
              ) : selectableTeams.length === 0 ? (
                <p className="text-xs text-stone-500">No other active teams available.</p>
              ) : (
                selectableTeams.map(team => (
                  <label key={team.id} className="flex cursor-pointer items-center gap-2 text-xs text-stone-800">
                    <input
                      type="checkbox"
                      checked={selectedTeamIds.includes(team.id)}
                      onChange={() => toggleTeam(team.id)}
                      disabled={busy}
                      className="h-3.5 w-3.5 rounded border-ink"
                    />
                    <span className="truncate font-medium">{team.name}</span>
                  </label>
                ))
              )}
            </div>
          )}
          {(isAdmin || currentSharing === 'engine') && (
            <label className={`flex items-center gap-2 rounded-lg border-2 border-ink px-3 py-2 text-xs font-medium ${isAdmin ? 'cursor-pointer bg-white text-stone-900' : 'cursor-not-allowed bg-stone-50 text-stone-400'}`}>
              <input
                type="radio"
                name={`sharing-${name}`}
                checked={mode === 'engine'}
                onChange={() => isAdmin && setMode('engine')}
                disabled={busy || !isAdmin}
              />
              <Globe className="h-3.5 w-3.5 text-stone-500" aria-hidden="true" />
              <span>Whole engine{!isAdmin ? ' (admins only)' : ''}</span>
            </label>
          )}

          {dirty && (
            <div className="flex gap-2 pt-2">
              <button
                type="button"
                disabled={busy}
                onClick={handleSave}
                className={`inline-flex items-center gap-1.5 rounded-lg border-[2.5px] border-ink bg-pitch px-3 py-2 text-xs font-extrabold text-ink shadow-sm disabled:opacity-50 press ${focus}`}
              >
                {busy && <Loader2 className="h-3.5 w-3.5 animate-spin" aria-hidden="true" />}
                Save sharing
              </button>
              <button
                type="button"
                disabled={busy}
                onClick={() => { setMode(currentSharing); setSelectedTeamIds(currentTeamIds); setError(''); }}
                className={`rounded-lg border-2 border-ink bg-white px-3 py-2 text-xs font-extrabold text-ink hover:bg-stone-50 shadow-sm press ${focus}`}
              >
                Reset
              </button>
            </div>
          )}
          {error && <p role="alert" className="mt-2 rounded-lg border-2 border-ink bg-red-50 px-3 py-2 text-xs text-red-700">{error}</p>}
        </div>
      ) : null}

      <UnshareConfirmModal
        open={confirmOpen}
        onClose={() => setConfirmOpen(false)}
        rulebookName={name}
        targetSharing={mode}
        importers={impactImporters}
        isDeprecated={Boolean(info.rulebook.deprecation)}
        onDeprecateInstead={onOpenDeprecate}
        onConfirm={applySharing}
      />
    </section>
  );
}

/**
 * A code rulebook version's place in the lifecycle (Draft → Testing → Live,
 * or Archived), where it came from, what it imports and what imports it.
 */
export default function RulebookLifecycle(props: {
  id: string;
  name: string;
  version: number;
  versionData: RulebookVersion;
  info?: RulebookVersionsInfo;
  onChanged: () => Promise<void>;
  /** Who published this version, when known. */
  publishedBy?: string | null;
  canManage?: boolean;
  onOpenDeprecate?: () => void;
}) {
  const { versionData, info, canManage, onOpenDeprecate } = props;
  const importers = [...(info?.reach?.followingLatest ?? []), ...(info?.reach?.pinned ?? [])];
  const origin = originLabel(versionData.origin);
  const showSharing = Boolean(info && (canManage ?? info.rulebook.sharing !== undefined));

  return (
    <aside className="space-y-4">
      <StatusCard {...props} />

      {showSharing && info && (
        <SharingCard name={props.name} info={info} onChanged={props.onChanged} onOpenDeprecate={onOpenDeprecate} />
      )}

      {origin && (
        <section aria-labelledby="origin-heading" className={card}>
          <h2 id="origin-heading" className="font-sans text-sm font-bold text-ink">Where it came from</h2>
          <p className="mt-2 flex items-start gap-2 text-xs leading-5 text-stone-600">
            {versionData.gitCommit
              ? <GitCommitHorizontal className="mt-0.5 h-3.5 w-3.5 shrink-0 text-stone-400" aria-hidden="true" />
              : <CircleDot className="mt-0.5 h-3.5 w-3.5 shrink-0 text-stone-400" aria-hidden="true" />}
            <span>
              {origin}
              {versionData.gitCommit && <> at commit <code title={versionData.gitCommit} className="rounded bg-stone-100 px-1 py-0.5 font-mono text-[11px] text-stone-800">{versionData.gitCommit.slice(0, 7)}</code></>}
            </span>
          </p>
        </section>
      )}

      <section aria-labelledby="imports-heading" className={card}>
        <h2 id="imports-heading" className="flex items-center gap-2 font-sans text-sm font-bold text-ink"><ArrowDownToLine className="h-4 w-4 text-stone-400" aria-hidden="true" /> Imports</h2>
        {versionData.imports?.length ? (
          <ul className="mt-3 space-y-2">
            {versionData.imports.map(item => (
              <li key={item.name} className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1 rounded-lg border-2 border-ink bg-stone-50 px-3 py-2 text-xs">
                <Link to={rulebookLink(item.name, item.version)} className="min-w-0 break-all font-medium text-stone-800 underline-offset-2 hover:underline">{item.name}</Link>
                <span className="shrink-0 text-stone-500">{item.version ? `pinned to v${item.version}` : 'uses its live version'}</span>
              </li>
            ))}
          </ul>
        ) : <p className="mt-2 text-xs text-stone-500">This version doesn&apos;t import other rulebooks.</p>}
      </section>

      {info && (
        <section aria-labelledby="used-by-heading" className={card}>
          <h2 id="used-by-heading" className="flex items-center gap-2 font-sans text-sm font-bold text-ink"><ArrowUpFromLine className="h-4 w-4 text-stone-400" aria-hidden="true" /> Used by</h2>
          {importers.length ? (
            <ul className="mt-3 space-y-2">
              {importers.map(item => (
                <li key={item.name + ':' + item.version} className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1.5 rounded-lg border-2 border-ink bg-stone-50 px-3 py-2 text-xs">
                  <span className="flex min-w-0 flex-wrap items-center gap-1.5">
                    <Link to={rulebookLink(item.name, item.version)} className="min-w-0 break-all font-medium text-stone-800 underline-offset-2 hover:underline">{item.name} v{item.version}</Link>
                    {item.team && <TeamChip team={item.team} compact />}
                  </span>
                  <span className="shrink-0 text-stone-500">{item.pinnedVersion ? `pinned to v${item.pinnedVersion}` : 'uses the live version'}</span>
                </li>
              ))}
            </ul>
          ) : (info.reach?.hiddenImporters ?? 0) === 0 ? (
            <p className="mt-2 text-xs text-stone-500">No other rulebooks import this one.</p>
          ) : null}
          {(info.reach?.hiddenImporters ?? 0) > 0 && (
            <p className="mt-2 text-xs text-stone-500">+{info.reach!.hiddenImporters} in other team(s)</p>
          )}
        </section>
      )}
    </aside>
  );
}
