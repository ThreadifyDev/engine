import { useEffect, useId, useMemo, useState, type FormEvent } from 'react';
import { ArrowRightLeft, Loader2, X } from 'lucide-react';
import { TeamSelect } from '~/components/TeamSelect';
import type { TeamRef } from '~/lib/graphql';
import { formatTeamError } from '~/lib/team-errors';

export interface MoveToTeamModalProps {
  open: boolean;
  onClose: () => void;
  title?: string;
  resourceName: string;
  resourceLabel?: string;
  submitLabel?: string;
  currentTeamId?: string;
  teams: readonly TeamRef[];
  teamsLoading?: boolean;
  showMoveThreadsOption?: boolean;
  onConfirm: (targetTeamId: string, options: { moveThreads: boolean }) => Promise<void>;
}

export function MoveToTeamModal({
  open,
  onClose,
  title = 'Move to team',
  resourceName,
  resourceLabel = 'resource',
  submitLabel,
  currentTeamId,
  teams,
  teamsLoading = false,
  showMoveThreadsOption = false,
  onConfirm,
}: MoveToTeamModalProps) {
  const selectId = useId();
  const eligibleTeams = useMemo(
    () => teams.filter(team => !team.deleted && team.id !== currentTeamId),
    [teams, currentTeamId],
  );
  const [targetTeamId, setTargetTeamId] = useState(() => (open ? (eligibleTeams[0]?.id ?? '') : ''));
  const [moveThreads, setMoveThreads] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState('');

  // Reset modal transient state whenever it opens/closes or switches target resource.
  useEffect(() => {
    if (!open) {
      setError('');
      setMoveThreads(false);
      setTargetTeamId('');
      return;
    }
    setError('');
    setMoveThreads(false);
  }, [open, resourceName, currentTeamId]);

  // Initialize or resync destination team once activeTeams finishes loading (excluding currentTeamId).
  useEffect(() => {
    if (!open) return;
    setTargetTeamId(prev => {
      if (prev && eligibleTeams.some(team => team.id === prev)) return prev;
      return eligibleTeams[0]?.id ?? '';
    });
  }, [open, eligibleTeams]);

  if (!open) return null;

  const isSameTeam = Boolean(currentTeamId) && targetTeamId === currentTeamId;
  const submitDisabled = submitting || teamsLoading || !targetTeamId || isSameTeam;
  const resolvedSubmitLabel = submitLabel ?? `Move ${resourceLabel}`;

  const handleSubmit = async (event: FormEvent) => {
    event.preventDefault();
    if (submitDisabled) return;
    setSubmitting(true);
    setError('');
    try {
      await onConfirm(targetTeamId, { moveThreads });
      onClose();
    } catch (err) {
      setError(formatTeamError(err, `Failed to move ${resourceLabel}.`));
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-label={`Move ${resourceLabel} to team`}
      className="fixed inset-0 z-[100] flex items-center justify-center bg-stone-950/50 p-4"
      onClick={event => {
        if (event.target === event.currentTarget && !submitting) onClose();
      }}
    >
      <div className="max-h-[90vh] w-full max-w-md overflow-y-auto rounded-2xl border-[3px] border-ink bg-white p-6 shadow-2xl">
        <div className="mb-4 flex items-start justify-between gap-4">
          <div className="flex items-center gap-2.5">
            <div className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border-2 border-ink bg-mint/40 text-ink">
              <ArrowRightLeft className="h-5 w-5" />
            </div>
            <div>
              <h2 className="text-lg font-semibold tracking-tight text-stone-900">{title}</h2>
              <p className="text-xs text-stone-500">
                Reassign <span className="font-mono font-semibold text-stone-800">{resourceName}</span> to another team.
              </p>
            </div>
          </div>
          <button
            type="button"
            disabled={submitting}
            onClick={onClose}
            aria-label={`Close move ${resourceLabel} dialog`}
            className="rounded-lg p-1 text-stone-400 hover:bg-stone-100 hover:text-stone-700 disabled:opacity-50"
          >
            <X className="h-5 w-5" />
          </button>
        </div>

        <form onSubmit={handleSubmit} className="space-y-4">
          <div>
            <label htmlFor={selectId} className="block text-xs font-semibold uppercase tracking-wide text-stone-600">
              Destination team
            </label>
            <TeamSelect
              id={selectId}
              teams={teams}
              excludeId={currentTeamId}
              value={targetTeamId}
              onChange={setTargetTeamId}
              loading={teamsLoading}
              disabled={submitting}
              emptyLabel="No other active teams available"
              className="mt-2 block w-full rounded-lg border-2 border-ink bg-white px-3 py-2 text-sm text-stone-900 outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark disabled:bg-stone-100 disabled:text-stone-600"
            />
            {!teamsLoading && eligibleTeams.length === 0 && (
              <p className="mt-1.5 text-xs text-stone-500">
                Create another active team in Settings &rarr; Teams before moving this {resourceLabel}.
              </p>
            )}
          </div>

          {showMoveThreadsOption && (
            <label className="flex cursor-pointer items-start gap-2.5 rounded-xl border-2 border-ink bg-mint/40 p-3 text-sm">
              <input
                type="checkbox"
                checked={moveThreads}
                disabled={submitting}
                onChange={event => setMoveThreads(event.target.checked)}
                className="mt-0.5 h-4 w-4 shrink-0 rounded border-2 border-ink accent-ink"
              />
              <span>
                <span className="block font-semibold text-stone-900">Also move rulebook threads</span>
                <span className="block text-xs text-stone-600">
                  Reassigns threads attached via this rulebook (
                  <code className="rounded bg-white/70 px-1 font-mono text-[11px]">source = &apos;rulebook&apos;</code>
                  ) to the destination team.
                </span>
              </span>
            </label>
          )}

          {error && (
            <div role="alert" className="rounded-xl border-2 border-ink bg-red-50 p-3 text-sm text-red-800">
              {error}
            </div>
          )}

          <div className="flex flex-wrap justify-end gap-3 border-t border-stone-100 pt-4">
            <button
              type="button"
              disabled={submitting}
              onClick={onClose}
              className="rounded-lg border-2 border-ink bg-white px-4 py-2 text-sm font-extrabold text-ink hover:bg-stone-100 disabled:opacity-50 press"
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={submitDisabled}
              className="inline-flex items-center gap-2 rounded-lg border-[2.5px] border-ink bg-pitch px-4 py-2 text-sm font-extrabold text-ink shadow-sm disabled:cursor-not-allowed disabled:opacity-50 press"
            >
              {submitting ? (
                <>
                  <Loader2 className="h-4 w-4 animate-spin" />
                  Moving&hellip;
                </>
              ) : (
                resolvedSubmitLabel
              )}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}
