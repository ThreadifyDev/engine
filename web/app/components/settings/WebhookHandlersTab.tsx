import { useCallback, useEffect, useState } from 'react';
import {
  AlertCircle,
  Check,
  Copy,
  Loader2,
  Pause,
  Play,
  RefreshCw,
  Webhook,
} from 'lucide-react';
import { api, type FusedWebhookHandlerSummary } from '~/lib/api';
import { useTeams } from '~/hooks/useTeams';
import { usePermissions } from '~/components/SessionProvider';

const rowIconButton =
  'inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-md border border-stone-200 bg-white text-stone-600 transition hover:border-ink hover:text-stone-950 disabled:cursor-not-allowed disabled:opacity-40';

export interface WebhookHandlersViewProps {
  handlers: FusedWebhookHandlerSummary[];
  availableEvents: string[];
  sources: string[];
  teams: Array<{ id: string; name: string; slug: string; isDefault: boolean }>;
  selectedTeam: string;
  onSelectTeam: (slug: string) => void;
  hideTeamSelector?: boolean;
  canManage: boolean;
  busy?: boolean;
  error?: string;
  message?: string;
  onToggleEnabled: (handler: FusedWebhookHandlerSummary, enabled: boolean) => void | Promise<void>;
  onReload: () => void | Promise<void>;
}

export function WebhookHandlersView(props: WebhookHandlersViewProps) {
  const [copiedKey, setCopiedKey] = useState<string | null>(null);

  const copyText = (key: string, text: string) => {
    if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
      void navigator.clipboard.writeText(text);
    }
    setCopiedKey(key);
    window.setTimeout(() => {
      setCopiedKey(prev => (prev === key ? null : prev));
    }, 1500);
  };

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-3">
          {!props.hideTeamSelector && props.teams.length > 1 && (
            <label className="flex items-center gap-2 text-xs font-semibold text-stone-600">
              <span>Team</span>
              <select
                aria-label="Team scope"
                value={props.selectedTeam}
                onChange={e => props.onSelectTeam(e.target.value)}
                disabled={props.busy}
                className="rounded-lg border-2 border-ink bg-white px-2.5 py-1.5 text-xs font-semibold text-stone-900 shadow-sm"
              >
                {props.teams.map(t => (
                  <option key={t.id} value={t.slug}>
                    {t.name}{t.isDefault ? ' (Default)' : ''}
                  </option>
                ))}
              </select>
            </label>
          )}
          {props.sources.length > 0 && (
            <div className="flex flex-wrap items-center gap-1.5 text-xs text-stone-500">
              <span>Sources:</span>
              {props.sources.map(src => (
                <span
                  key={src}
                  className="rounded-md border border-stone-200 bg-white px-2 py-0.5 font-mono text-[11px] font-semibold text-stone-700"
                >
                  {src}
                </span>
              ))}
            </div>
          )}
        </div>
        <button
          type="button"
          disabled={props.busy}
          onClick={props.onReload}
          aria-label="Refresh webhook handlers"
          title="Refresh webhook handlers"
          className={rowIconButton}
        >
          <RefreshCw size={13} aria-hidden="true" />
        </button>
      </div>

      {props.error && (
        <div role="alert" className="flex items-start gap-2 rounded-xl border-2 border-rose-700 bg-rose-50 px-4 py-3 text-sm text-rose-900">
          <AlertCircle size={16} className="mt-0.5 shrink-0" aria-hidden="true" />
          <span>{props.error}</span>
        </div>
      )}
      {props.message && (
        <div role="status" className="flex items-start gap-2 rounded-xl border-2 border-emerald-700 bg-emerald-50 px-4 py-3 text-sm text-emerald-950">
          <Check size={16} className="mt-0.5 shrink-0" aria-hidden="true" />
          <span>{props.message}</span>
        </div>
      )}

      <div className="overflow-hidden rounded-2xl border-[3px] border-ink bg-white p-5 shadow-md space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h3 className="text-sm font-bold flex items-center gap-2 text-ink">
            <Webhook size={16} aria-hidden="true" />
            Webhook Handlers ({props.handlers.length})
          </h3>
          <span className="font-mono text-[11px] font-semibold text-stone-500">
            @threadify/webhooks
          </span>
        </div>

        {props.handlers.length === 0 ? (
          <div className="rounded-xl border-2 border-dashed border-stone-200 bg-stone-50/70 p-5 space-y-3 text-xs text-stone-600">
            <p className="leading-5">
              Author inbound webhook handlers in TypeScript with <code>@threadify/webhooks</code> to map one or more <code>&lt;service&gt;.&lt;event&gt;</code> paths onto Threadify thread steps:
            </p>
            <div className="space-y-1.5 font-mono text-[11px] text-stone-800">
              {[
                { key: 'init', cmd: 'threadify webhook init stripe-charges' },
                { key: 'test', cmd: 'threadify webhook test threadify/webhooks/stripe-charges.webhook.ts' },
                { key: 'sync', cmd: 'threadify webhook sync --publish' },
              ].map(item => (
                <div
                  key={item.key}
                  className="flex items-center justify-between gap-2 rounded-lg border border-stone-200 bg-white px-3 py-1.5"
                >
                  <code className="truncate">{item.cmd}</code>
                  <button
                    type="button"
                    onClick={() => copyText(item.key, item.cmd)}
                    aria-label={`Copy ${item.cmd}`}
                    title="Copy command"
                    className={rowIconButton}
                  >
                    {copiedKey === item.key ? (
                      <Check size={12} aria-hidden="true" className="text-emerald-700" />
                    ) : (
                      <Copy size={12} aria-hidden="true" />
                    )}
                  </button>
                </div>
              ))}
            </div>
          </div>
        ) : (
          <ul className="divide-y divide-stone-100 rounded-xl border-2 border-ink overflow-hidden">
            {props.handlers.map(wh => {
              const isLive = Boolean(wh.liveVersion && wh.liveVersion > 0);
              return (
                <li
                  key={wh.id || wh.name}
                  className={`flex items-start justify-between gap-3 p-4 text-xs ${
                    !wh.enabled ? 'bg-stone-50/70 opacity-75' : ''
                  }`}
                >
                  <div className="min-w-0 space-y-2">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-mono text-sm font-bold text-stone-900">{wh.name}</span>
                      {isLive ? (
                        <span className="rounded border border-emerald-300 bg-emerald-50 px-1.5 py-0.5 font-mono text-[10px] font-bold text-emerald-900">
                          live v{wh.liveVersion}
                        </span>
                      ) : (
                        <span className="rounded border border-stone-300 bg-stone-100 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-stone-600">
                          draft v{wh.latestVersion}
                        </span>
                      )}
                      {!wh.enabled && (
                        <span className="rounded bg-amber-100 px-1.5 py-0.5 text-[10px] font-bold text-amber-900">
                          Paused
                        </span>
                      )}
                    </div>

                    {wh.description && (
                      <p className="text-xs text-stone-600">{wh.description}</p>
                    )}

                    <div className="flex flex-wrap gap-1.5">
                      {(wh.events ?? []).map(ev => (
                        <code
                          key={ev}
                          className="rounded border border-stone-200 bg-stone-50 px-1.5 py-0.5 font-mono text-[11px] text-stone-700"
                        >
                          {ev}
                        </code>
                      ))}
                    </div>

                    {wh.declaredSteps && wh.declaredSteps.length > 0 && (
                      <p className="text-[11px] text-stone-500">
                        Steps: <code>{wh.declaredSteps.join(', ')}</code>
                      </p>
                    )}
                  </div>

                  {props.canManage && (
                    <button
                      type="button"
                      disabled={props.busy}
                      onClick={() => props.onToggleEnabled(wh, !wh.enabled)}
                      aria-label={
                        wh.enabled
                          ? `Pause webhook handler ${wh.name}`
                          : `Resume webhook handler ${wh.name}`
                      }
                      title={wh.enabled ? 'Pause handler' : 'Resume handler'}
                      className={rowIconButton}
                    >
                      {wh.enabled ? (
                        <Pause size={13} aria-hidden="true" />
                      ) : (
                        <Play size={13} aria-hidden="true" />
                      )}
                    </button>
                  )}
                </li>
              );
            })}
          </ul>
        )}

        {props.availableEvents.length > 0 && (
          <div className="border-t border-stone-100 pt-3 space-y-2">
            <p className="text-[11px] font-semibold text-stone-500">
              Available provider events ({props.availableEvents.length}) — pulled into <code>.threadify/types/webhook-events.d.ts</code>:
            </p>
            <div className="flex flex-wrap gap-1.5">
              {props.availableEvents.map(ev => (
                <code
                  key={ev}
                  className="rounded border border-stone-200 bg-stone-50 px-1.5 py-0.5 font-mono text-[11px] text-stone-700"
                >
                  {ev}
                </code>
              ))}
            </div>
          </div>
        )}
      </div>
    </div>
  );
}

export function WebhookHandlersTab({ team, hideTeamSelector, initialTeam }: { team?: string; hideTeamSelector?: boolean; initialTeam?: string } = {}) {
  const { activeTeams } = useTeams();
  const { can } = usePermissions();
  const defaultSlug = activeTeams.find(t => t.isDefault)?.slug ?? activeTeams[0]?.slug ?? '';

  const [selectedTeam, setSelectedTeam] = useState<string>(initialTeam ?? '');
  const [handlers, setHandlers] = useState<FusedWebhookHandlerSummary[]>([]);
  const [availableEvents, setAvailableEvents] = useState<string[]>([]);
  const [sources, setSources] = useState<string[]>([]);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [message, setMessage] = useState('');

  // Prefer the parent-controlled team when embedded inside the Providers tab.
  const effectiveTeam = team !== undefined ? team : (selectedTeam || defaultSlug);
  const canManage = can('fused_connector.update') || can('nango_connector.update') || can('rulebook.update.*');

  const load = useCallback(async (teamSlug: string) => {
    setError('');
    try {
      const [listRes, typesRes] = await Promise.all([
        api.listWebhookHandlers(teamSlug || undefined),
        api.getWebhookEventTypes(teamSlug || undefined).catch(() => ({
          connected: false,
          sources: [] as string[],
          events: [] as string[],
          types: '',
        })),
      ]);
      setHandlers(listRes.items ?? []);
      setAvailableEvents(typesRes.events ?? []);
      setSources(typesRes.sources ?? []);
    } catch (e: any) {
      setError(e.message || 'Failed to load webhook handlers');
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load(effectiveTeam);
  }, [effectiveTeam, load]);

  if (loading) {
    return (
      <div className="flex items-center gap-2 rounded-2xl border-[3px] border-ink bg-white px-6 py-10 text-sm text-stone-500">
        <Loader2 size={16} className="animate-spin" aria-hidden="true" />
        Loading webhook handlers…
      </div>
    );
  }

  return (
    <WebhookHandlersView
      handlers={handlers}
      availableEvents={availableEvents}
      sources={sources}
      teams={activeTeams}
      selectedTeam={effectiveTeam}
      onSelectTeam={slug => {
        setSelectedTeam(slug);
        setMessage('');
        setError('');
      }}
      hideTeamSelector={hideTeamSelector}
      canManage={canManage}
      busy={busy}
      error={error}
      message={message}
      onToggleEnabled={async (handler, enabled) => {
        setBusy(true);
        setError('');
        setMessage('');
        try {
          await api.setWebhookHandlerEnabled({
            name: handler.name,
            team: effectiveTeam || undefined,
            enabled,
          });
          await load(effectiveTeam);
          setMessage(enabled ? `Resumed "${handler.name}".` : `Paused "${handler.name}".`);
        } catch (e: any) {
          setError(e.message);
        } finally {
          setBusy(false);
        }
      }}
      onReload={() => load(effectiveTeam)}
    />
  );
}
