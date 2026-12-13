import { useEffect, useRef, useState } from 'react';
import { api, type ThreadifySoftwareState } from '~/lib/api';
import { usePermissions } from '~/components/SessionProvider';

const progressing = (state: ThreadifySoftwareState) => {
  if (['failed', 'deleted', 'retained', 'suspended'].includes(state.status ?? '')) return false;
  return state.reason === 'update_in_progress' ||
    ['upgrading', 'provisioning', 'pending', 'resuming'].includes(state.status ?? '') ||
    (state.desired_generation ?? 0) > (state.observed_generation ?? 0);
};

const complete = (state: ThreadifySoftwareState, target: string) =>
  state.status === 'ready' &&
  (state.desired_generation ?? 0) > 0 &&
  state.desired_generation === state.observed_generation &&
  state.current_image === target;

function unavailableReason(reason: string): string {
  switch (reason) {
    case 'hosting_unavailable': return 'Hosted software updates are unavailable right now.';
    case 'unsupported_backend': return 'This hosted Engine needs an operator-assisted update.';
    case 'release_unpinned': return 'No immutable release is configured for online updates yet.';
    case 'deployment_unavailable': return 'This deployment needs attention before it can be updated.';
    case 'update_in_progress': return 'An Engine update is already in progress.';
    case 'up_to_date': return 'This Engine is on the latest available release.';
    default: return 'An online update is unavailable for this Engine.';
  }
}

export function SoftwareUpdateSection() {
  const { can, isServiceAccount } = usePermissions();
  const canRead = !isServiceAccount && can('engine_settings.read');
  const canUpdate = !isServiceAccount && can('engine_settings.update');
  const [state, setState] = useState<ThreadifySoftwareState | null>(null);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [checking, setChecking] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const attempt = useRef<{ key: string; generation: number; image: string } | null>(null);

  async function refresh() {
    const result = await api.getThreadifySoftware();
    setState(result);
    setLoading(false);
    return result;
  }

  useEffect(() => {
    if (!canRead) return;
    let mounted = true;
    api.getThreadifySoftware().then(result => { if (mounted) { setState(result); setLoading(false); } })
      .catch(() => { if (mounted) { setLoading(false); setError('Could not check for Engine updates.'); } });
    return () => { mounted = false; };
  }, [canRead]);

  useEffect(() => {
    if (!canRead || !state?.hosted || (!progressing(state) && !checking)) return;
    const timer = window.setInterval(async () => {
      try {
        const result = await refresh();
        const target = attempt.current?.image || result.desired_image || '';
        if (result.status === 'failed') {
          setChecking(false);
          setError(result.message || 'The hosted update failed. Contact support before retrying.');
        } else if (target && complete(result, target)) {
          setChecking(false);
          attempt.current = null;
          setNotice('Engine software update is ready.');
          setError('');
        } else if (progressing(result)) {
          setError('');
          setNotice('The hosted Engine change is in progress. Checking until it is ready…');
        } else if (checking) {
          setChecking(false);
          setError(result.update_available
            ? 'The update did not start. You can retry with the same request.'
            : 'The update could not be confirmed. Check the deployment status before retrying.');
        }
      } catch {
        setNotice('The Engine is temporarily unreachable. Checking again while it restarts…');
      }
    }, 5000);
    return () => window.clearInterval(timer);
  }, [canRead, state?.status, state?.reason, state?.desired_generation, state?.observed_generation, checking]);

  async function startUpdate() {
    if (!canUpdate || !state?.update_available || !state.target_image || !state.desired_generation) return;
    setBusy(true);
    setError('');
    setNotice('');
    if (!attempt.current || attempt.current.generation !== state.desired_generation || attempt.current.image !== state.target_image) {
      attempt.current = { key: crypto.randomUUID(), generation: state.desired_generation, image: state.target_image };
    }
    try {
      const result = await api.upgradeThreadifySoftware(attempt.current.generation, attempt.current.image, attempt.current.key);
      setState(result);
      setConfirming(false);
      if (result.status === 'failed') {
        setChecking(false);
        setError(result.message || 'The hosted update failed. Contact support before retrying.');
      } else if (complete(result, attempt.current.image)) {
        setChecking(false);
        attempt.current = null;
        setNotice('Engine software update is ready.');
      } else {
        setChecking(true);
        setNotice('Update accepted. The Engine may briefly restart while the new release is applied.');
      }
    } catch {
      setChecking(true);
      setNotice('Checking whether the update started. The Engine may be restarting…');
      setError('');
    } finally {
      setBusy(false);
    }
  }

  if (!canRead) return null;

  return <section className="space-y-4 rounded-2xl border-[3px] border-ink bg-white p-6 text-sm leading-6 shadow-md sm:p-8" aria-labelledby="software-update-heading">
    <h3 id="software-update-heading" className="font-display border-b border-stone-100 pb-4 text-xl text-ink">Engine software</h3>
    {state?.hosted && <p className="text-gray-600">Review and update the hosted Engine release without changing your subscription plan.</p>}
    {state && !state.hosted && <p className="text-gray-600">{state.reason === 'not_hosted'
      ? 'This Engine is self-hosted. Use your deployment tools to update it.'
      : state.reason === 'no_rollout'
        ? 'Registry updates are unavailable for this installation. For self-hosted Engines, use your deployment tools to update.'
        : unavailableReason(state.reason)}</p>}
    {error && <p role="alert" className="rounded border-2 border-ink bg-red-50 p-3 text-red-800">{error} <button type="button" onClick={() => { setError(''); refresh().catch(() => setError('Could not check for Engine updates.')); }} className="underline">Retry status</button></p>}
    {notice && <p role="status" className="rounded border-2 border-ink bg-blue-50 p-3 text-blue-900">{notice}</p>}
    {loading && <p role="status">Loading software version…</p>}
    {state?.hosted && <>
      {state.status && <p><span className="font-bold">Deployment status:</span> <span className="capitalize">{state.status.replaceAll('_', ' ')}</span></p>}
      {state.current_image && <p className="min-w-0"><span className="font-bold">Running release:</span> <code className="break-all">{state.current_image}</code></p>}
      {state.desired_image && state.desired_image !== state.current_image && <p className="min-w-0"><span className="font-bold">Applying release:</span> <code className="break-all">{state.desired_image}</code></p>}
      {state.target_image && state.target_image !== state.current_image && <p className="min-w-0"><span className="font-bold">Available release:</span> <code className="break-all">{state.target_image}</code></p>}
      {state.message && <p className="text-gray-600">{state.message}</p>}
      {state.status === 'failed' && <p role="alert" className="rounded border-2 border-ink bg-red-50 p-3 text-red-800">The hosted Engine needs operator attention before another update.</p>}
      {progressing(state) && <p role="status" className="font-semibold text-blue-900">A hosted Engine change is in progress. This page checks until the Engine is ready.</p>}
      {!state.update_available && !progressing(state) && <p className="text-gray-600">{unavailableReason(state.reason)}</p>}
      {state.update_available && canUpdate && !confirming && <button type="button" onClick={() => setConfirming(true)} className="rounded-lg border-[2.5px] border-ink bg-pitch px-4 py-2.5 font-extrabold text-ink shadow-sm press">Update Engine software</button>}
      {state.update_available && !canUpdate && <p className="text-gray-600">Ask a workspace administrator to update this Engine.</p>}
      {confirming && state.update_available && canUpdate && <div className="space-y-3 rounded-xl border-2 border-ink bg-amber-50 p-4" role="group" aria-label="Confirm Engine software update">
        <h4 className="font-display text-lg text-ink">Confirm software update</h4>
        <p>The hosted Engine may briefly restart. Its data, secrets, URL, and capacity will be retained.</p>
        <p className="break-all"><span className="font-bold">Target release:</span> <code>{state.target_image}</code></p>
        <div className="flex flex-wrap gap-3">
          <button type="button" disabled={busy} onClick={startUpdate} className="rounded-lg border-[2.5px] border-ink bg-pitch px-4 py-2 font-extrabold text-ink disabled:opacity-50">{busy ? 'Starting update…' : 'Start update'}</button>
          <button type="button" disabled={busy} onClick={() => setConfirming(false)} className="rounded-lg border-2 border-ink bg-white px-4 py-2 font-bold text-ink">Cancel</button>
        </div>
      </div>}
    </>}
  </section>;
}
