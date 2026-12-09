import { useEffect, useState } from 'react';
import { Link } from 'react-router';
import { ArrowRight, CheckCircle2, Layers, Plug, Webhook } from 'lucide-react';
import { api, type FusedConnectionStatus } from '~/lib/api';
import { useTeams } from '~/hooks/useTeams';

export interface ConnectorProvidersViewProps {
  fusedStatus: FusedConnectionStatus | null;
  fusedLoading?: boolean;
  teams: Array<{ id: string; name: string; slug: string; isDefault: boolean }>;
  selectedTeam: string;
  onSelectTeam: (slug: string) => void;
}

export function ConnectorProvidersView({
  fusedStatus,
  fusedLoading,
  teams,
  selectedTeam,
  onSelectTeam,
}: ConnectorProvidersViewProps) {
  const teamQuery = selectedTeam ? `?team=${encodeURIComponent(selectedTeam)}` : '';
  const fusedConnected = Boolean(fusedStatus?.connected && fusedStatus?.activeVersionId);
  const fusedPendingApp = Boolean(fusedStatus?.oauthLinked && !fusedStatus?.activeVersionId);

  return (
    <div className="space-y-5">
      {teams.length > 1 && (
        <div className="flex items-center justify-between gap-3">
          <label className="flex items-center gap-2 text-xs font-semibold text-stone-600">
            <span>Team</span>
            <select
              aria-label="Team scope"
              value={selectedTeam}
              onChange={e => onSelectTeam(e.target.value)}
              className="rounded-lg border-2 border-ink bg-white px-2.5 py-1.5 text-xs font-semibold text-stone-900 shadow-sm"
            >
              {teams.map(t => (
                <option key={t.id} value={t.slug}>
                  {t.name}{t.isDefault ? ' (Default)' : ''}
                </option>
              ))}
            </select>
          </label>
        </div>
      )}

      <div className="grid gap-4 sm:grid-cols-2">
        {/* Fused Provider Card */}
        <Link
          to={`/u/connectors/providers/fused${teamQuery}`}
          className="group flex flex-col justify-between rounded-2xl border-[3px] border-ink bg-white p-5 shadow-md transition hover:-translate-y-0.5 hover:shadow-lg focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark"
        >
          <div className="space-y-3">
            <div className="flex items-start justify-between gap-3">
              <div className="flex items-center gap-3">
                <span className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border-2 border-ink bg-cream text-ink">
                  <Plug size={18} aria-hidden="true" />
                </span>
                <div>
                  <h3 className="text-base font-extrabold text-ink">Fused</h3>
                  <p className="text-xs text-stone-500">API gateway, OAuth apps &amp; webhooks</p>
                </div>
              </div>
              {fusedLoading ? (
                <span className="rounded-full border border-stone-200 bg-stone-50 px-2.5 py-0.5 text-[11px] font-semibold text-stone-500">
                  Checking…
                </span>
              ) : fusedConnected ? (
                <span className="inline-flex items-center gap-1 rounded-full border border-emerald-300 bg-emerald-50 px-2.5 py-0.5 text-[11px] font-bold text-emerald-900">
                  <CheckCircle2 size={12} aria-hidden="true" />
                  Connected
                </span>
              ) : fusedPendingApp ? (
                <span className="rounded-full border border-amber-300 bg-amber-50 px-2.5 py-0.5 text-[11px] font-bold text-amber-900">
                  Select App
                </span>
              ) : (
                <span className="rounded-full border border-stone-200 bg-stone-50 px-2.5 py-0.5 text-[11px] font-semibold text-stone-500">
                  Not connected
                </span>
              )}
            </div>

            <p className="text-xs leading-5 text-stone-600">
              Connect a Fused App via OAuth or execution token to invoke typed <code>ctx.fused(...)</code> operations in workflows and stream subscribed webhooks onto threads.
            </p>

            {fusedConnected && fusedStatus && (
              <div className="flex flex-wrap items-center gap-2 pt-1 text-[11px] font-mono text-stone-700">
                <span className="rounded border border-stone-200 bg-stone-50 px-2 py-0.5 font-semibold">
                  {fusedStatus.appName || 'Fused App'}
                  {fusedStatus.activeVersionLabel ? ` v${fusedStatus.activeVersionLabel}` : ''}
                </span>
                <span className="rounded border border-stone-200 bg-stone-50 px-2 py-0.5">
                  {fusedStatus.operationCount} ops
                </span>
              </div>
            )}
          </div>

          <div className="mt-5 flex items-center justify-between border-t border-stone-100 pt-3 text-xs font-bold text-ink">
            <span>{fusedConnected ? 'Manage Fused' : 'Configure Fused'}</span>
            <ArrowRight size={15} aria-hidden="true" className="transition group-hover:translate-x-0.5" />
          </div>
        </Link>

        {/* Nango Provider Card (Planned) */}
        <div
          aria-disabled="true"
          className="flex flex-col justify-between rounded-2xl border-[3px] border-dashed border-stone-300 bg-stone-50/70 p-5 text-stone-600"
        >
          <div className="space-y-3">
            <div className="flex items-start justify-between gap-3">
              <div className="flex items-center gap-3">
                <span className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border-2 border-stone-300 bg-white text-stone-500">
                  <Layers size={18} aria-hidden="true" />
                </span>
                <div>
                  <h3 className="text-base font-extrabold text-stone-800">Nango</h3>
                  <p className="text-xs text-stone-500">Managed OAuth, actions &amp; syncs</p>
                </div>
              </div>
              <span className="rounded-full border border-stone-300 bg-white px-2.5 py-0.5 text-[11px] font-semibold text-stone-500">
                Coming soon
              </span>
            </div>

            <p className="text-xs leading-5 text-stone-500">
              Connect your Nango environment to trigger Nango actions from workflows and route forwarded provider webhooks into <code>@threadify/webhooks</code>.
            </p>
          </div>

          <div className="mt-5 flex items-center justify-between border-t border-stone-200/70 pt-3 text-xs font-semibold text-stone-400">
            <span>Provider details coming soon</span>
          </div>
        </div>
      </div>
    </div>
  );
}

// ConnectorProvidersTab combines external provider integrations with the inbound webhook handlers they deliver to Threadify.
export function ConnectorProvidersTab({
  showProviders = true,
  showWebhooks = true,
}: {
  showProviders?: boolean;
  showWebhooks?: boolean;
} = {}) {
  const { activeTeams } = useTeams();
  const defaultSlug = activeTeams.find(t => t.isDefault)?.slug ?? activeTeams[0]?.slug ?? '';

  const [selectedTeam, setSelectedTeam] = useState<string>('');
  const [fusedStatus, setFusedStatus] = useState<FusedConnectionStatus | null>(null);
  const [loading, setLoading] = useState(showProviders);

  const effectiveTeam = selectedTeam || defaultSlug;

  useEffect(() => {
    // Skip provider status requests when the actor can only inspect webhook handlers.
    if (!showProviders) {
      setLoading(false);
      return;
    }
    let active = true;
    setLoading(true);
    api
      .getFusedConnectorStatus(effectiveTeam || undefined)
      .then(res => {
        if (active) setFusedStatus(res);
      })
      .catch(() => {
        if (active) setFusedStatus(null);
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
    };
  }, [effectiveTeam, showProviders]);

  return (
    <div className="space-y-8">
      {showProviders && (
        <ConnectorProvidersView
          fusedStatus={fusedStatus}
          fusedLoading={loading}
          teams={activeTeams}
          selectedTeam={effectiveTeam}
          onSelectTeam={setSelectedTeam}
        />
      )}
      {showWebhooks && (
        <Link
          to={`/u/connectors/webhooks${effectiveTeam ? `?team=${encodeURIComponent(effectiveTeam)}` : ''}`}
          className="group flex items-center gap-3 rounded-2xl border-[3px] border-ink bg-white p-5 shadow-md transition hover:-translate-y-0.5 hover:shadow-lg focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark"
        >
          <span className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border-2 border-ink bg-cream text-ink">
            <Webhook size={18} aria-hidden="true" />
          </span>
          <span className="min-w-0 flex-1">
            <span className="block text-sm font-extrabold text-ink">Inbound webhooks</span>
            <span className="mt-0.5 block text-xs text-stone-500">How connected providers reach Threadify and route events onto threads.</span>
          </span>
          <ArrowRight size={16} className="shrink-0 text-ink transition-transform group-hover:translate-x-0.5" aria-hidden="true" />
        </Link>
      )}
    </div>
  );
}
