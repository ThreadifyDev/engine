import { useEffect, useId, useMemo, useState, type FormEvent, type ReactNode } from 'react';
import { ArrowRightLeft, Loader2, X } from 'lucide-react';
import Alert from '~/components/Alert';
import { TeamSelect } from '~/components/TeamSelect';
import { useDialogDismiss } from '~/hooks/useDialogDismiss';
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
  /** Destination to preselect when the dialog opens (for example, picked in a table row). */
  initialTargetTeamId?: string;
  /**
   * What the move will do, shown before confirming. Receives the destination
   * and current team names so the text can name them.
   */
  consequences?: (names: { target: string; current: string }) => ReactNode[];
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
  initialTargetTeamId,
  consequences,
  onConfirm,
}: MoveToTeamModalProps) {
  const selectId = useId();
  const eligibleTeams = useMemo(
    () => teams.filter(team => !team.deleted && team.id !== currentTeamId),
    [teams, currentTeamId],
  );
  const pickInitialTarget = () =>
    initialTargetTeamId && eligibleTeams.some(team => team.id === initialTargetTeamId)
      ? initialTargetTeamId
      : (eligibleTeams[0]?.id ?? '');
  const [targetTeamId, setTargetTeamId] = useState(() => (open ? pickInitialTarget() : ''));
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
    // The resync effect below falls back to the first eligible team if this one isn't.
    if (initialTargetTeamId) setTargetTeamId(initialTargetTeamId);
  }, [open, resourceName, currentTeamId, initialTargetTeamId]);

  // Initialize or resync destination team once activeTeams finishes loading (excluding currentTeamId).
  useEffect(() => {
    if (!open) return;
    setTargetTeamId(prev => {
      if (prev && eligibleTeams.some(team => team.id === prev)) return prev;
      return eligibleTeams[0]?.id ?? '';
    });
  }, [open, eligibleTeams]);

  useDialogDismiss(open, onClose, submitting);

  if (!open) return null;

  const targetName = teams.find(team => team.id === targetTeamId)?.name ?? 'the new team';
  const currentName = teams.find(team => team.id === currentTeamId)?.name ?? 'its current team';
  const consequenceItems = consequences && targetTeamId ? consequences({ target: targetName, current: currentName }) : [];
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
            <div className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border-2 border-ink bg-mint text-ink shadow-sm">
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
            <label className="flex cursor-pointer items-start gap-2.5 rounded-xl border-2 border-ink bg-cream p-3 text-sm">
              <input
                type="checkbox"
                checked={moveThreads}
                disabled={submitting}
                onChange={event => setMoveThreads(event.target.checked)}
                className="mt-0.5 h-4 w-4 shrink-0 rounded border-2 border-ink"
              />
              <span>
                <span className="block font-semibold text-stone-900">Also move threads already run on this rulebook</span>
                <span className="block text-xs text-stone-600">
                  Past threads that belong to {currentName} because of this rulebook move to {targetName}. Teams that
                  started or joined those threads keep their access.
                </span>
              </span>
            </label>
          )}

          {consequenceItems.length > 0 && (
            <Alert
              type="info"
              message={
                <ul className="list-disc space-y-1 pl-4">
                  {consequenceItems.map((item, index) => (
                    <li key={index}>{item}</li>
                  ))}
                </ul>
              }
            />
          )}

          {error && (
            <div role="alert">
              <Alert type="error" message={error} />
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
