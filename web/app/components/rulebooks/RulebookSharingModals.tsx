import { useEffect, useState, type FormEvent } from 'react';
import { AlertTriangle, Ban, Loader2, ShieldAlert, X } from 'lucide-react';
import { TeamChip } from '~/components/TeamChip';
import { useDialogDismiss } from '~/hooks/useDialogDismiss';
import type { TeamRef } from '~/lib/graphql';
import { statusLabel, type DisplayStatus, type RulebookDeprecation, type RulebookImporter, type RulebookSharing } from '~/components/rulebooks/rulebook';

function importerTeam(item: RulebookImporter): TeamRef | null {
  if (item.team) return item.team;
  if (item.teamId && (item.teamName || item.teamSlug)) {
    return {
      id: item.teamId,
      name: item.teamName || item.teamSlug || item.teamId,
      slug: item.teamSlug || item.teamId,
      isDefault: Boolean(item.teamIsDefault),
      deleted: Boolean(item.teamDeleted),
    };
  }
  return null;
}

/** Fixed-height scrolling list of active importers used in unshare and delete-blocked modals. */
export function ImporterImpactList({ importers }: { importers: RulebookImporter[] }) {
  return (
    <div className="max-h-64 overflow-y-auto rounded-xl border-2 border-ink bg-stone-50 divide-y divide-stone-200">
      {importers.map(item => {
        const team = importerTeam(item);
        const status = statusLabel((item.status || 'live') as DisplayStatus);
        return (
          <div key={`${item.name}:${item.version}:${item.team?.id ?? item.teamId ?? ''}`} className="flex flex-wrap items-center justify-between gap-2 px-3.5 py-2.5 text-xs">
            <div className="min-w-0 flex flex-wrap items-center gap-2">
              <span className="break-all font-semibold text-stone-900">{item.name}</span>
              {team && <TeamChip team={team} compact />}
            </div>
            <div className="flex shrink-0 flex-wrap items-center gap-2 text-stone-600">
              <span className="rounded bg-white px-1.5 py-0.5 font-mono text-[11px] font-semibold text-stone-800 ring-1 ring-stone-200">
                v{item.version} · {status}
              </span>
              <span className="text-stone-500">
                {item.pinnedVersion ? `pinned to v${item.pinnedVersion}` : 'follows live'}
              </span>
            </div>
          </div>
        );
      })}
    </div>
  );
}

export function UnshareConfirmModal({
  open,
  onClose,
  rulebookName,
  targetSharing,
  importers,
  isDeprecated,
  onDeprecateInstead,
  onConfirm,
}: {
  open: boolean;
  onClose: () => void;
  rulebookName: string;
  targetSharing: RulebookSharing;
  importers: RulebookImporter[];
  isDeprecated: boolean;
  onDeprecateInstead?: () => void;
  onConfirm: () => Promise<void>;
}) {
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    if (!open) {
      setError('');
      setSubmitting(false);
    }
  }, [open]);

  useDialogDismiss(open, onClose, submitting);

  if (!open) return null;

  const isStop = targetSharing === 'private';
  const hasImporters = importers.length > 0;
  const heading = isStop ? `Stop sharing ${rulebookName}?` : `Narrow sharing for ${rulebookName}?`;
  const confirmLabel = hasImporters
    ? (isStop ? 'Stop sharing and block new threads' : 'Narrow sharing and block new threads')
    : (isStop ? 'Stop sharing' : 'Save sharing');

  const handleConfirm = async () => {
    setSubmitting(true);
    setError('');
    try {
      await onConfirm();
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to update sharing.');
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-label={heading}
      className="fixed inset-0 z-[100] flex items-center justify-center bg-stone-950/50 p-4"
      onClick={event => {
        if (event.target === event.currentTarget && !submitting) onClose();
      }}
    >
      <div className="flex w-full max-w-lg flex-col rounded-2xl border-[3px] border-ink bg-white p-6 shadow-2xl">
        <div className="flex items-start justify-between gap-4">
          <div className="flex items-center gap-2.5">
            <div className={`flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border-2 border-ink shadow-sm ${hasImporters ? 'bg-amber-200 text-ink' : 'bg-cream text-ink'}`}>
              <AlertTriangle className="h-5 w-5" />
            </div>
            <h2 className="text-lg font-semibold tracking-tight text-stone-900">{heading}</h2>
          </div>
          <button
            type="button"
            disabled={submitting}
            onClick={onClose}
            aria-label="Close sharing confirmation dialog"
            className="rounded-lg p-1 text-stone-400 hover:bg-stone-100 hover:text-stone-700 disabled:opacity-50"
          >
            <X className="h-5 w-5" />
          </button>
        </div>

        <div className="mt-4 space-y-3">
          {hasImporters ? (
            <>
              <p className="text-sm leading-6 text-stone-700">
                Threads already running will finish. New threads under these rulebooks will be refused, and their teams can&apos;t publish until they remove the import.
              </p>
              {!isDeprecated && (
                <p className="rounded-xl border-2 border-ink bg-amber-50 px-3.5 py-2.5 text-xs font-medium text-amber-950">
                  Deprecate it first to give these teams notice.{' '}
                  {onDeprecateInstead && (
                    <button
                      type="button"
                      onClick={() => { onClose(); onDeprecateInstead(); }}
                      className="font-bold underline underline-offset-2 hover:text-amber-800"
                    >
                      Deprecate instead
                    </button>
                  )}
                </p>
              )}
              <ImporterImpactList importers={importers} />
            </>
          ) : (
            <p className="text-sm leading-6 text-stone-600">
              No active rulebooks from affected teams import <span className="font-mono font-semibold text-stone-800">{rulebookName}</span> right now.
            </p>
          )}
          {error && (
            <p role="alert" className="rounded-lg border-2 border-ink bg-red-50 px-3 py-2 text-xs font-medium text-red-800">{error}</p>
          )}
        </div>

        <div className="mt-6 flex flex-wrap justify-end gap-2">
          <button
            type="button"
            disabled={submitting}
            onClick={onClose}
            className="rounded-lg border-2 border-ink bg-white px-4 py-2 text-sm font-extrabold text-ink shadow-sm hover:bg-stone-50 disabled:opacity-50 press"
          >
            Cancel
          </button>
          <button
            type="button"
            disabled={submitting}
            onClick={handleConfirm}
            className={`inline-flex items-center gap-2 rounded-lg border-[2.5px] border-ink px-4 py-2 text-sm font-extrabold text-ink shadow-sm disabled:opacity-50 press ${hasImporters ? 'bg-amber-300 hover:bg-amber-400' : 'bg-pitch'}`}
          >
            {submitting && <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" />}
            {confirmLabel}
          </button>
        </div>
      </div>
    </div>
  );
}

export function DeleteBlockedModal({
  open,
  onClose,
  rulebookName,
  importers,
}: {
  open: boolean;
  onClose: () => void;
  rulebookName: string;
  importers: RulebookImporter[];
}) {
  useDialogDismiss(open, onClose, false);
  if (!open) return null;

  const heading = `Can't delete ${rulebookName} yet`;
  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-label={heading}
      className="fixed inset-0 z-[100] flex items-center justify-center bg-stone-950/50 p-4"
      onClick={event => {
        if (event.target === event.currentTarget) onClose();
      }}
    >
      <div className="flex w-full max-w-lg flex-col rounded-2xl border-[3px] border-ink bg-white p-6 shadow-2xl">
        <div className="flex items-start justify-between gap-4">
          <div className="flex items-center gap-2.5">
            <div className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border-2 border-ink bg-red-200 text-ink shadow-sm">
              <Ban className="h-5 w-5" />
            </div>
            <div>
              <h2 className="text-lg font-semibold tracking-tight text-stone-900">{heading}</h2>
              <p className="mt-0.5 text-sm text-stone-600">Remove these imports first.</p>
            </div>
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label="Close delete blocked dialog"
            className="rounded-lg p-1 text-stone-400 hover:bg-stone-100 hover:text-stone-700"
          >
            <X className="h-5 w-5" />
          </button>
        </div>

        <div className="mt-4">
          <ImporterImpactList importers={importers} />
        </div>

        <div className="mt-6 flex justify-end">
          <button
            type="button"
            onClick={onClose}
            className="rounded-lg border-2 border-ink bg-white px-4 py-2 text-sm font-extrabold text-ink shadow-sm hover:bg-stone-50 press"
          >
            Close
          </button>
        </div>
      </div>
    </div>
  );
}

export function DeprecateRulebookModal({
  open,
  onClose,
  rulebookName,
  existing,
  onSave,
  onRemove,
}: {
  open: boolean;
  onClose: () => void;
  rulebookName: string;
  existing?: RulebookDeprecation;
  onSave: (message: string, date?: string) => Promise<void>;
  onRemove?: () => Promise<void>;
}) {
  const [message, setMessage] = useState(existing?.message ?? '');
  const [date, setDate] = useState(existing?.date ?? '');
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    if (open) {
      setMessage(existing?.message ?? '');
      setDate(existing?.date ?? '');
      setError('');
      setSubmitting(false);
    }
  }, [open, existing]);

  useDialogDismiss(open, onClose, submitting);
  if (!open) return null;

  const handleSubmit = async (event: FormEvent) => {
    event.preventDefault();
    const trimmed = message.trim();
    if (!trimmed) {
      setError('A deprecation message is required.');
      return;
    }
    setSubmitting(true);
    setError('');
    try {
      await onSave(trimmed, date.trim() || undefined);
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to deprecate rulebook.');
    } finally {
      setSubmitting(false);
    }
  };

  const handleRemove = async () => {
    if (!onRemove) return;
    setSubmitting(true);
    setError('');
    try {
      await onRemove();
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to remove deprecation.');
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-label={`Deprecate ${rulebookName}`}
      className="fixed inset-0 z-[100] flex items-center justify-center bg-stone-950/50 p-4"
      onClick={event => {
        if (event.target === event.currentTarget && !submitting) onClose();
      }}
    >
      <div className="flex w-full max-w-md flex-col rounded-2xl border-[3px] border-ink bg-white p-6 shadow-2xl">
        <div className="flex items-start justify-between gap-4">
          <div className="flex items-center gap-2.5">
            <div className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border-2 border-ink bg-amber-200 text-ink shadow-sm">
              <ShieldAlert className="h-5 w-5" />
            </div>
            <div>
              <h2 className="text-lg font-semibold tracking-tight text-stone-900">
                {existing ? `Update deprecation for ${rulebookName}` : `Deprecate ${rulebookName}`}
              </h2>
              <p className="text-xs text-stone-500">Notice only — does not block imports, publishing, or threads.</p>
            </div>
          </div>
          <button
            type="button"
            disabled={submitting}
            onClick={onClose}
            aria-label="Close deprecate dialog"
            className="rounded-lg p-1 text-stone-400 hover:bg-stone-100 hover:text-stone-700 disabled:opacity-50"
          >
            <X className="h-5 w-5" />
          </button>
        </div>

        <form onSubmit={handleSubmit} className="mt-4 space-y-4">
          <div>
            <label htmlFor="deprecation-message" className="block text-xs font-semibold uppercase tracking-wide text-stone-600">
              Message (required)
            </label>
            <textarea
              id="deprecation-message"
              rows={3}
              required
              disabled={submitting}
              value={message}
              onChange={event => setMessage(event.target.value)}
              placeholder='e.g. Use refunds-v2; this stops being shared on 31 Jan'
              className="mt-1.5 block w-full rounded-lg border-2 border-ink bg-white px-3 py-2 text-sm text-stone-900 placeholder:text-stone-400 focus:outline-none focus:ring-[3px] focus:ring-cloud-dark disabled:bg-stone-100"
            />
          </div>

          <div>
            <label htmlFor="deprecation-date" className="block text-xs font-semibold uppercase tracking-wide text-stone-600">
              Target date (optional)
            </label>
            <input
              id="deprecation-date"
              type="date"
              disabled={submitting}
              value={date}
              onChange={event => setDate(event.target.value)}
              className="mt-1.5 block w-full rounded-lg border-2 border-ink bg-white px-3 py-2 text-sm text-stone-900 focus:outline-none focus:ring-[3px] focus:ring-cloud-dark disabled:bg-stone-100"
            />
          </div>

          {error && (
            <p role="alert" className="rounded-lg border-2 border-ink bg-red-50 px-3 py-2 text-xs font-medium text-red-800">{error}</p>
          )}

          <div className="flex flex-wrap items-center justify-between gap-2 pt-2">
            <div>
              {existing && onRemove && (
                <button
                  type="button"
                  disabled={submitting}
                  onClick={handleRemove}
                  className="rounded-lg border-2 border-ink bg-white px-3 py-2 text-xs font-extrabold text-red-700 hover:bg-red-50 disabled:opacity-50 press"
                >
                  Remove deprecation
                </button>
              )}
            </div>
            <div className="flex gap-2">
              <button
                type="button"
                disabled={submitting}
                onClick={onClose}
                className="rounded-lg border-2 border-ink bg-white px-4 py-2 text-sm font-extrabold text-ink hover:bg-stone-50 disabled:opacity-50 press"
              >
                Cancel
              </button>
              <button
                type="submit"
                disabled={submitting || !message.trim()}
                className="inline-flex items-center gap-2 rounded-lg border-[2.5px] border-ink bg-pitch px-4 py-2 text-sm font-extrabold text-ink shadow-sm disabled:opacity-50 press"
              >
                {submitting && <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" />}
                {existing ? 'Save' : 'Deprecate'}
              </button>
            </div>
          </div>
        </form>
      </div>
    </div>
  );
}
