import { useEffect, useState } from 'react';
import { Link, useSearchParams } from 'react-router';
import { ChevronDown } from 'lucide-react';
import { api, type NangoConnectionStatus, type NangoConnectionInput } from '~/lib/api';
import { useTeams } from '~/hooks/useTeams';

const initialInput: NangoConnectionInput = {
  baseUrl: 'https://api.nango.dev', secretKey: '', webhookSigningKey: '', webhooksEnabled: false,
};
const fieldClass = 'w-full rounded-lg border-2 border-stone-300 bg-white px-3 py-2 text-sm disabled:bg-stone-100';
const buttonClass = 'rounded-lg border-2 border-ink bg-white px-3 py-2 text-xs font-bold disabled:opacity-50';

export function NangoConnectorView({ status, input, busy, onChange, onSave, onTest, onDisconnect }: {
  status: NangoConnectionStatus;
  input: NangoConnectionInput;
  busy: boolean;
  onChange: (value: NangoConnectionInput) => void;
  onSave: () => void;
  onTest: () => void;
  onDisconnect: () => void;
}) {
  const canManage = status.can_manage;
  return (
    <div className="space-y-5">
      <form onSubmit={e => { e.preventDefault(); onSave(); }} className="space-y-4 rounded-2xl border-[3px] border-ink bg-white p-5">
        <div className="flex items-center justify-between gap-3">
          <h2 className="font-extrabold text-ink">Nango environment</h2>
          <span className="text-xs font-bold">{status.connected ? 'Connected' : 'Not connected'}</span>
        </div>
        <p className="text-sm text-stone-600">Connect this team to a Nango environment using its API key.</p>
        <fieldset disabled={!canManage || busy} className="space-y-4">
          <label className="block space-y-1 text-sm font-semibold">
            <span>Base URL</span>
            <input type="url" required className={fieldClass} value={input.baseUrl} onChange={e => onChange({ ...input, baseUrl: e.target.value })} />
          </label>
          {canManage && <label className="block space-y-1 text-sm font-semibold">
            <span>Environment API key</span>
            <input type="password" autoComplete="new-password" className={fieldClass} value={input.secretKey}
              placeholder={status.hasSecretKey ? 'Saved — leave blank to keep' : 'Nango environment API key'}
              onChange={e => onChange({ ...input, secretKey: e.target.value })} />
          </label>}
          <label className="flex items-center gap-2 text-sm font-semibold">
            <input type="checkbox" checked={input.webhooksEnabled} onChange={e => onChange({ ...input, webhooksEnabled: e.target.checked })} />
            Enable inbound webhooks
          </label>
          {canManage && <label className="block space-y-1 text-sm font-semibold">
            <span>Webhook signing key</span>
            <input type="password" autoComplete="new-password" className={fieldClass} value={input.webhookSigningKey}
              placeholder={status.hasWebhookSigningKey ? 'Saved — leave blank to keep' : 'Nango webhook signing key'}
              onChange={e => onChange({ ...input, webhookSigningKey: e.target.value })} />
            <span className="block text-xs font-normal text-stone-500">Find this separate key in Nango Environment Settings → Webhooks → Signing key.</span>
          </label>}
          {canManage && <button type="submit" className={buttonClass}>{busy ? 'Working…' : 'Save configuration'}</button>}
        </fieldset>
        {!canManage && <p className="text-xs text-stone-500">An administrator can update these credentials.</p>}
        {status.connected && <div className="flex gap-2">
          <button type="button" disabled={busy} className={buttonClass} onClick={onTest}>Test saved connection</button>
          {canManage && <button type="button" disabled={busy} className={buttonClass} onClick={onDisconnect}>Disconnect</button>}
        </div>}
      </form>
      <details className="group rounded-2xl border-[3px] border-ink bg-white">
        <summary className="flex cursor-pointer list-none items-center justify-between gap-3 rounded-xl p-5 text-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-cloud-dark [&::-webkit-details-marker]:hidden">
          <h2 className="font-extrabold">Inbound webhooks</h2>
          <ChevronDown className="h-4 w-4 shrink-0 transition-transform group-open:rotate-180" aria-hidden="true" />
        </summary>
        <div className="space-y-3 px-5 pb-5">
          <p className="text-sm text-stone-600">Add this URL to your Nango environment’s Webhook URLs, then enable the events you want to receive.</p>
          <code className="block break-all rounded-lg bg-stone-100 p-3 text-xs">{status.webhookUrl}</code>
          <p className="text-xs text-stone-600">Handlers subscribe to <code>nango.forward</code>, <code>nango.auth</code>, <code>nango.sync</code>, or <code>nango.async_action</code>. The complete Nango event is available as <code>event.body</code>, including its connection ID and forwarded payload.</p>
          <Link className="text-xs font-bold underline" to={`/u/connectors/webhooks?team=${encodeURIComponent(status.team.slug)}`}>Manage inbound handlers</Link>
        </div>
      </details>
      <details className="group rounded-2xl border-[3px] border-ink bg-white">
        <summary className="flex cursor-pointer list-none items-center justify-between gap-3 rounded-xl p-5 text-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-cloud-dark [&::-webkit-details-marker]:hidden">
          <h2 className="font-extrabold">Call an action from a job</h2>
          <ChevronDown className="h-4 w-4 shrink-0 transition-transform group-open:rotate-180" aria-hidden="true" />
        </summary>
        <div className="px-5 pb-5">
          <pre className="overflow-x-auto rounded-lg bg-stone-100 p-3 text-xs">{`await ctx.step('create_issue', async () => {
  const response = await ctx.nango('create-issue', {
    title: 'Order needs attention'
  }, {
    providerConfigKey: 'github',
    connectionId: String(ctx.input.connectionId)
  });
  if (!response.ok) throw new Error('Nango action failed');
  return response.data;
});`}</pre>
        </div>
      </details>
    </div>
  );
}

function NangoSettings({ team }: { team: string }) {
  const [status, setStatus] = useState<NangoConnectionStatus | null>(null);
  const [input, setInput] = useState(initialInput);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [reload, setReload] = useState(0);

  function accept(value: NangoConnectionStatus) {
    setStatus(value);
    setInput({ ...initialInput, baseUrl: value.baseUrl, webhooksEnabled: value.webhooksEnabled });
  }

  useEffect(() => {
    let active = true;
    setError('');
    void api.getNangoConnectorStatus(team).then(value => {
      if (active) accept(value);
    }).catch(err => {
      if (active) setError(err instanceof Error ? err.message : 'Failed to load Nango configuration');
    });
    return () => { active = false; };
  }, [team, reload]);

  async function run(action: () => Promise<void>) {
    setBusy(true); setError(''); setNotice('');
    try { await action(); }
    catch (err) { setError(err instanceof Error ? err.message : 'Nango request failed'); }
    finally { setBusy(false); }
  }

  return <div className="space-y-4">
    {error && <p role="alert" className="rounded-lg border border-red-300 bg-red-50 p-3 text-sm text-red-800">{error}</p>}
    {notice && <p role="status" className="text-sm text-emerald-800">{notice}</p>}
    {status ? <NangoConnectorView status={status} input={input} busy={busy} onChange={setInput}
      onSave={() => void run(async () => { accept(await api.saveNangoConnection({ ...input, team })); setNotice('Nango configuration saved.'); })}
      onTest={() => void run(async () => { await api.testNangoConnection(team); setNotice('Nango connection verified.'); })}
      onDisconnect={() => void run(async () => {
        await api.disconnectNango(team);
        accept(await api.getNangoConnectorStatus(team));
        setNotice('Nango disconnected.');
      })}
    /> : error ? <button className={buttonClass} onClick={() => setReload(value => value + 1)}>Retry</button> : <p role="status" className="text-sm text-stone-500">Loading Nango configuration…</p>}
  </div>;
}

export function NangoConnectorTab() {
  const { activeTeams } = useTeams();
  const [params, setParams] = useSearchParams();
  const team = params.get('team') || activeTeams.find(t => t.isDefault)?.slug || activeTeams[0]?.slug || '';
  return <div className="space-y-5">
    {activeTeams.length > 1 && <label className="flex items-center gap-2 text-sm font-semibold">
      <span>Team</span>
      <select aria-label="Team scope" className="rounded-lg border-2 border-ink px-3 py-2" value={team}
        onChange={e => setParams({ team: e.target.value }, { replace: true })}>
        {activeTeams.map(t => <option key={t.id} value={t.slug}>{t.name}</option>)}
      </select>
    </label>}
    <NangoSettings key={team} team={team} />
  </div>;
}
