import { useEffect, useState } from 'react';
import { AlertTriangle, Loader2, Trash2, X } from 'lucide-react';
import {
  api,
  type DeleteThreadsFilter,
  type DeleteThreadsResponse,
} from '~/lib/api';
import { usePermissions } from '~/components/SessionProvider';

export interface DeleteThreadsModalProps {
  open: boolean;
  onClose: () => void;
  mode: 'ids' | 'filter';
  ids?: string[];
  filter?: DeleteThreadsFilter;
  onDeleted: (summary: DeleteThreadsResponse) => void;
  defaultIncludeRunning?: boolean;
}

interface DeleteProgress {
  deleted: number;
  deletedRunning: number;
  remaining: number;
  total: number;
}

export function DeleteThreadsModal(props: DeleteThreadsModalProps) {
  if (!props.open) return null;
  return <DeleteThreadsModalContent {...props} />;
}

function DeleteThreadsModalContent({
  onClose,
  mode,
  ids,
  filter,
  onDeleted,
  defaultIncludeRunning = false,
}: DeleteThreadsModalProps) {
  const { can } = usePermissions();
  const canDeleteRunning = can('thread.delete.running');

  const [includeRunning, setIncludeRunning] = useState<boolean>(
    () => Boolean(defaultIncludeRunning) && canDeleteRunning,
  );
  const [preview, setPreview] = useState<DeleteThreadsResponse | null>(null);
  const [loadingPreview, setLoadingPreview] = useState(true);
  const [previewError, setPreviewError] = useState<string | null>(null);
  const [confirmText, setConfirmText] = useState('');
  const [deleting, setDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const [progress, setProgress] = useState<DeleteProgress | null>(null);

  const targetPayloadKey = JSON.stringify(mode === 'ids' ? { ids: ids ?? [] } : { filter: filter ?? {} });

  useEffect(() => {
    if (!canDeleteRunning && includeRunning) {
      setIncludeRunning(false);
    }
  }, [canDeleteRunning, includeRunning]);

  useEffect(() => {
    let cancelled = false;
    const parsedTarget = JSON.parse(targetPayloadKey) as {
      ids?: string[];
      filter?: DeleteThreadsFilter;
    };

    if (mode === 'ids' && (!parsedTarget.ids || parsedTarget.ids.length === 0)) {
      setPreview({ matched: 0, deleted: 0, deletedRunning: 0, skippedRunning: 0, remaining: 0 });
      setLoadingPreview(false);
      return;
    }

    setLoadingPreview(true);
    setPreviewError(null);

    api
      .deleteThreads({
        ...(mode === 'ids' ? { ids: parsedTarget.ids } : { filter: parsedTarget.filter }),
        includeRunning,
        dryRun: true,
      })
      .then((res) => {
        if (!cancelled) {
          setPreview(res);
        }
      })
      .catch((err) => {
        if (!cancelled) {
          setPreviewError(err instanceof Error ? err.message : 'Failed to preview thread deletion');
          setPreview(null);
        }
      })
      .finally(() => {
        if (!cancelled) {
          setLoadingPreview(false);
        }
      });

    return () => {
      cancelled = true;
    };
  }, [mode, targetPayloadKey, includeRunning]);

  const trimmedConfirm = confirmText.trim();
  const requiresTypedConfirm = mode === 'filter' && (preview?.remaining ?? 0) > 0;
  const confirmValid =
    !requiresTypedConfirm ||
    (preview !== null &&
      (trimmedConfirm.toLowerCase() === 'delete' || trimmedConfirm === String(preview.remaining)));

  const canSubmit =
    !loadingPreview &&
    !deleting &&
    !previewError &&
    preview !== null &&
    preview.remaining > 0 &&
    confirmValid;

  const handleConfirm = async () => {
    if (!canSubmit || !preview) return;
    setDeleting(true);
    setDeleteError(null);
    setProgress({
      deleted: 0,
      deletedRunning: 0,
      remaining: preview.remaining,
      total: preview.remaining,
    });

    const target = mode === 'ids' ? { ids } : { filter };
    const initialMatched = preview.matched;
    const initialTotal = preview.remaining;
    let totalDeleted = 0;
    let totalDeletedRunning = 0;
    let lastRes: DeleteThreadsResponse | null = null;

    try {
      while (true) {
        const res = await api.deleteThreads({
          ...target,
          includeRunning,
          dryRun: false,
        });
        totalDeleted += res.deleted;
        totalDeletedRunning += res.deletedRunning;
        lastRes = res;

        setProgress({
          deleted: totalDeleted,
          deletedRunning: totalDeletedRunning,
          remaining: res.remaining,
          total: Math.max(initialTotal, totalDeleted + res.remaining),
        });

        if (res.remaining <= 0) {
          break;
        }
        if (res.deleted === 0) {
          throw new Error('Deletion stalled before all remaining threads were removed. Please retry.');
        }
      }

      const accumulated: DeleteThreadsResponse = {
        matched: initialMatched || lastRes?.matched || totalDeleted,
        deleted: totalDeleted,
        deletedRunning: totalDeletedRunning,
        skippedRunning: lastRes?.skippedRunning ?? preview.skippedRunning,
        remaining: lastRes?.remaining ?? 0,
      };
      onDeleted(accumulated);
    } catch (err) {
      const msg = err instanceof Error ? err.message : 'Failed to delete threads';
      setDeleteError(
        totalDeleted > 0
          ? `Deleted ${totalDeleted.toLocaleString()} thread${totalDeleted === 1 ? '' : 's'} before error: ${msg}`
          : msg,
      );
      setDeleting(false);
    }
  };

  const progressPct =
    progress && progress.total > 0
      ? Math.min(100, Math.round((progress.deleted / progress.total) * 100))
      : 0;

  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-label={mode === 'filter' ? 'Delete all matching threads' : 'Delete selected threads'}
      className="fixed inset-0 z-[100] flex items-center justify-center bg-stone-950/50 p-4"
      onClick={(e) => {
        if (e.target === e.currentTarget && !deleting) {
          onClose();
        }
      }}
    >
      <div className="max-h-[90vh] w-full max-w-lg overflow-y-auto rounded-2xl border-[3px] border-ink bg-white p-6 shadow-2xl">
        <div className="mb-4 flex items-start justify-between gap-4">
          <div className="flex items-center gap-2.5">
            <div className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border-2 border-ink bg-red-100 text-red-700">
              <Trash2 className="h-5 w-5" />
            </div>
            <div>
              <h2 className="text-lg font-semibold tracking-tight text-stone-900">
                {mode === 'filter' ? 'Delete all matching threads' : 'Delete threads'}
              </h2>
              <p className="text-xs text-stone-500">
                This action permanently deletes threads and cannot be undone.
              </p>
            </div>
          </div>
          <button
            type="button"
            disabled={deleting}
            onClick={onClose}
            aria-label="Close delete confirmation"
            className="rounded-lg p-1 text-stone-400 hover:bg-stone-100 hover:text-stone-700 disabled:opacity-50"
          >
            <X className="h-5 w-5" />
          </button>
        </div>

        <div className="space-y-4">
          {loadingPreview ? (
            <div role="status" className="flex items-center gap-2.5 rounded-xl border-2 border-ink bg-stone-50 p-4 text-sm text-stone-600">
              <Loader2 className="h-4 w-4 animate-spin text-ink" />
              <span>Calculating affected threads…</span>
            </div>
          ) : previewError ? (
            <div role="alert" className="rounded-xl border-2 border-ink bg-red-50 p-4 text-sm text-red-800">
              {previewError}
            </div>
          ) : preview ? (
            <div className="space-y-3">
              <div className="grid grid-cols-2 gap-3 sm:grid-cols-3">
                <div className="rounded-xl border-2 border-ink bg-stone-50 p-3">
                  <div className="text-xs font-semibold uppercase tracking-wide text-stone-500">Matched</div>
                  <div className="mt-1 text-xl font-extrabold text-ink">{preview.matched.toLocaleString()}</div>
                </div>
                <div className="rounded-xl border-2 border-ink bg-red-50 p-3">
                  <div className="text-xs font-semibold uppercase tracking-wide text-red-700">To delete</div>
                  <div className="mt-1 text-xl font-extrabold text-red-800">{preview.remaining.toLocaleString()}</div>
                </div>
                {!includeRunning && (
                  <div className="col-span-2 rounded-xl border-2 border-ink bg-amber-50 p-3 sm:col-span-1">
                    <div className="text-xs font-semibold uppercase tracking-wide text-amber-800">Skipped running</div>
                    <div className="mt-1 text-xl font-extrabold text-amber-900">{preview.skippedRunning.toLocaleString()}</div>
                  </div>
                )}
              </div>

              {!includeRunning && preview.skippedRunning > 0 && (
                <p className="text-xs text-stone-600">
                  {preview.skippedRunning.toLocaleString()} active/running thread{preview.skippedRunning === 1 ? '' : 's'} will be skipped and left untouched.
                </p>
              )}

              {includeRunning && (preview.running === undefined || preview.running > 0) && (
                <div className="flex items-start gap-2.5 rounded-xl border-2 border-ink bg-amber-100 p-3 text-xs font-medium text-ink">
                  <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-amber-800" />
                  <span>
                    {preview.running !== undefined && preview.running > 0
                      ? `${preview.running.toLocaleString()} running thread${preview.running === 1 ? '' : 's'} matching this selection will be cancelled first and then permanently deleted.`
                      : 'Running threads matching this selection will be cancelled first and then permanently deleted.'}
                  </span>
                </div>
              )}

              {preview.remaining === 0 && (
                <p className="rounded-xl border-2 border-ink bg-stone-50 px-4 py-3 text-sm text-stone-600">
                  No eligible threads to delete with the current options.
                </p>
              )}
            </div>
          ) : null}

          {canDeleteRunning && (
            <label className="flex cursor-pointer items-start gap-2.5 rounded-xl border-2 border-ink bg-white p-3 text-sm">
              <input
                type="checkbox"
                checked={includeRunning}
                disabled={deleting}
                onChange={(e) => setIncludeRunning(e.target.checked)}
                className="mt-0.5 h-4 w-4 shrink-0 rounded border-2 border-ink accent-ink"
              />
              <span>
                <span className="block font-semibold text-stone-900">Include running threads</span>
                <span className="block text-xs text-stone-500">
                  Cancel active threads before deleting them.
                </span>
              </span>
            </label>
          )}

          {requiresTypedConfirm && preview && (
            <div>
              <label htmlFor="delete-threads-confirm-input" className="block text-xs font-semibold uppercase tracking-wide text-stone-600">
                Type <code className="rounded bg-stone-100 px-1 py-0.5 font-mono text-ink">delete</code> or{' '}
                <code className="rounded bg-stone-100 px-1 py-0.5 font-mono text-ink">{preview.remaining}</code> to confirm
              </label>
              <input
                id="delete-threads-confirm-input"
                type="text"
                value={confirmText}
                disabled={deleting}
                onChange={(e) => setConfirmText(e.target.value)}
                placeholder={`delete or ${preview.remaining}`}
                className="mt-2 block w-full rounded-lg border-2 border-ink bg-white px-3 py-2 text-sm text-stone-900 outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark disabled:bg-stone-100"
              />
            </div>
          )}

          {deleting && progress && (
            <div role="status" className="space-y-2 rounded-xl border-2 border-ink bg-stone-50 p-3">
              <div className="flex items-center justify-between text-xs font-semibold text-stone-700">
                <span className="flex items-center gap-1.5">
                  <Loader2 className="h-3.5 w-3.5 animate-spin" />
                  Deleting threads…
                </span>
                <span>
                  {progress.deleted.toLocaleString()} / {progress.total.toLocaleString()} deleted
                  {progress.remaining > 0 ? ` (${progress.remaining.toLocaleString()} remaining)` : ''}
                </span>
              </div>
              <div className="h-2 w-full overflow-hidden rounded-full border border-ink bg-white">
                <div
                  className="h-full bg-red-600 transition-all duration-200"
                  style={{ width: `${progressPct}%` }}
                />
              </div>
            </div>
          )}

          {deleteError && (
            <div role="alert" className="rounded-xl border-2 border-ink bg-red-50 p-3 text-sm text-red-800">
              {deleteError}
            </div>
          )}
        </div>

        <div className="mt-6 flex flex-wrap justify-end gap-3 border-t border-stone-100 pt-4">
          <button
            type="button"
            disabled={deleting}
            onClick={onClose}
            className="rounded-lg border-2 border-ink bg-white px-4 py-2 text-sm font-extrabold text-ink hover:bg-stone-100 disabled:opacity-50 press"
          >
            Cancel
          </button>
          <button
            type="button"
            disabled={!canSubmit}
            onClick={handleConfirm}
            className="inline-flex items-center gap-2 rounded-lg border-[2.5px] border-ink bg-red-600 px-4 py-2 text-sm font-extrabold text-white shadow-sm hover:bg-red-700 disabled:cursor-not-allowed disabled:opacity-50 press"
          >
            {deleting ? (
              <>
                <Loader2 className="h-4 w-4 animate-spin" />
                Deleting…
              </>
            ) : (
              <>
                <Trash2 className="h-4 w-4" />
                Delete{preview && preview.remaining > 0 ? ` (${preview.remaining.toLocaleString()})` : ''}
              </>
            )}
          </button>
        </div>
      </div>
    </div>
  );
}
