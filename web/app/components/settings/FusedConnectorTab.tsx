import { useEffect, useMemo, useRef, useState } from 'react';
import { useSearchParams } from 'react-router';
import {
  ArrowRight,
  ArrowUpDown,
  Check,
  ChevronDown,
  Copy,
  KeyRound,
  Layers,
  Link2,
  PlugZap,
  Radio,
  RefreshCw,
  Search,
  ShieldCheck,
  Terminal,
  Trash2,
  Webhook,
} from 'lucide-react';
import {
  api,
  type FusedAppFamilyItem,
  type FusedAppServiceSummary,
  type FusedAppVersionItem,
  type FusedConnectionStatus,
  type FusedOperationSummary,
  type FusedWebhookHandlerSummary,
} from '~/lib/api';
import RightSidebar from '~/components/RightSidebar';
import { SearchableSelect } from '~/components/SearchableSelect';
import { useTeams } from '~/hooks/useTeams';

const primaryButton =
  'inline-flex items-center justify-center gap-2 rounded-lg border-[2.5px] border-ink bg-pitch px-4 py-2 text-sm font-extrabold text-ink shadow-sm transition press focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark focus-visible:ring-offset-2 disabled:opacity-40';
const secondaryButton =
  'inline-flex items-center justify-center gap-2 rounded-lg border-2 border-ink bg-white px-3 py-1.5 text-xs font-extrabold text-ink shadow-sm transition hover:bg-stone-50 press focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark disabled:opacity-40';
const rowIconButton =
  'inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-md border border-stone-300 bg-white text-stone-600 transition hover:border-ink hover:bg-stone-50 hover:text-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark disabled:opacity-40';
const textInput =
  'block w-full rounded-lg border-2 border-ink bg-white px-3 py-2 text-sm text-stone-900 placeholder:text-stone-400 focus:border-ink focus:outline-none focus:ring-[3px] focus:ring-cloud-dark disabled:opacity-60';

export type ConnectMode = 'oauth' | 'direct';

const MAX_COLLAPSED_INPUT_FIELDS = 5;

function visibleInputFields(fields?: string[]): string[] {
  if (!fields || fields.length === 0) return [];
  return fields.filter(f => !f.startsWith('_'));
}

function buildOperationCallSnippet(op: FusedOperationSummary): string {
  const fields = visibleInputFields(op.inputFields).slice(0, 2);
  const argsBody =
    fields.length > 0
      ? `{\n  ${fields.map(k => `${JSON.stringify(k)}: ctx.input.${k} ?? ""`).join(',\n  ')},\n}`
      : `{}`;
  return `const res = await ctx.fused(${JSON.stringify(op.name)}, ${argsBody});`;
}

function deriveAppServices(status: FusedConnectionStatus): FusedAppServiceSummary[] {
  if (status.services && status.services.length > 0) {
    return [...status.services].sort((a, b) => a.service.localeCompare(b.service));
  }
  const bySlug = new Map<string, FusedAppServiceSummary>();
  for (const wh of status.webhooks ?? []) {
    let entry = bySlug.get(wh.service);
    if (!entry) {
      entry = {
        serviceId: wh.serviceId,
        service: wh.service,
        serviceName: wh.serviceName,
        endpointCount: 0,
        webhookCount: 0,
        webhookSelectAll: false,
        webhooks: [],
      };
      bySlug.set(wh.service, entry);
    }
    if (wh.selectAll || wh.event === '*') {
      entry.webhookSelectAll = true;
    } else if (wh.event && !entry.webhooks.includes(wh.event)) {
      entry.webhooks.push(wh.event);
      entry.webhookCount += 1;
    }
  }
  return Array.from(bySlug.values());
}

export interface FusedConnectorViewProps {
  status: FusedConnectionStatus;
  teams?: Array<{ id: string; name: string; slug: string; isDefault: boolean }>;
  selectedTeam?: string;
  onSelectTeam?: (slug: string) => void;
  connectMode: ConnectMode;
  onConnectModeChange: (mode: ConnectMode) => void;
  busy?: boolean;
  error?: string;
  message?: string;
  webhookSecret?: { teamId: string; value: string };
  onDismissWebhookSecret?: () => void;
  // OAuth fields
  oauthEngineUrl: string;
  onOauthEngineUrlChange: (val: string) => void;
  oauthClientId: string;
  onOauthClientIdChange: (val: string) => void;
  oauthClientSecret: string;
  onOauthClientSecretChange: (val: string) => void;
  onStartOAuth: () => void;
  // OAuth App & Version selection
  availableApps: FusedAppFamilyItem[];
  availableVersions: FusedAppVersionItem[];
  selectedFamilyId: string;
  onSelectFamilyId: (id: string) => void;
  selectedVersionId: string;
  onSelectVersionId: (id: string) => void;
  onConfirmAppSelection: () => void;
  onLoadRemoteVersions?: () => void;
  onReauthenticateOAuth?: () => void;
  // Direct Connect fields
  directEngineUrl: string;
  onDirectEngineUrlChange: (val: string) => void;
  directAppName: string;
  onDirectAppNameChange: (val: string) => void;
  directVersionId: string;
  onDirectVersionIdChange: (val: string) => void;
  directVersionLabel: string;
  onDirectVersionLabelChange: (val: string) => void;
  directExecutionToken: string;
  onDirectExecutionTokenChange: (val: string) => void;
  directGrpcUrl: string;
  onDirectGrpcUrlChange: (val: string) => void;
  directWebhooksEnabled: boolean;
  onDirectWebhooksEnabledChange: (val: boolean) => void;
  onSaveDirect: () => void;
  // Connected actions
  switchVersionId: string;
  onSwitchVersionIdChange: (val: string) => void;
  switchVersionLabel: string;
  onSwitchVersionLabelChange: (val: string) => void;
  onSwitchVersion: () => Promise<boolean | void> | boolean | void;
  onToggleWebhooks: (enabled: boolean) => void;
  onTestConnection: () => void;
  onDisconnect: () => void;
  // Read-only @threadify/webhooks runtime toggle
  onToggleWebhookHandler?: (handler: FusedWebhookHandlerSummary, enabled: boolean) => void;
}

/** Pure presentational view for the Fused Connector tab (also rendered directly in unit tests). */
export function FusedConnectorView(props: FusedConnectorViewProps) {
  const { status, teams = [], webhookSecret } = props;
  const canManage = status.can_manage;
  const needsAppSelection = status.oauthLinked && !status.activeVersionId;
  const appServices = useMemo(() => deriveAppServices(status), [status]);
  const discoveredWebhooks = status.webhooks ?? [];
  const webhookHandlers = status.webhookHandlers ?? [];

  const [opSearch, setOpSearch] = useState('');
  const [expandedOps, setExpandedOps] = useState<Record<string, boolean>>({});
  const [copiedKey, setCopiedKey] = useState<string>('');

  const [actionsMenuOpen, setActionsMenuOpen] = useState(false);
  const actionsMenuRef = useRef<HTMLDivElement>(null);
  const [versionDrawerOpen, setVersionDrawerOpen] = useState(false);

  useEffect(() => {
    if (!actionsMenuOpen) return;
    const handleMouseDown = (event: MouseEvent) => {
      if (actionsMenuRef.current && !actionsMenuRef.current.contains(event.target as Node)) {
        setActionsMenuOpen(false);
      }
    };
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        setActionsMenuOpen(false);
      }
    };
    document.addEventListener('mousedown', handleMouseDown);
    document.addEventListener('keydown', handleKeyDown);
    return () => {
      document.removeEventListener('mousedown', handleMouseDown);
      document.removeEventListener('keydown', handleKeyDown);
    };
  }, [actionsMenuOpen]);

  const filteredOperations = useMemo(() => {
    const q = opSearch.trim().toLowerCase();
    if (!q) return status.operations;
    return status.operations.filter(
      op =>
        op.name.toLowerCase().includes(q) ||
        op.kind.toLowerCase().includes(q) ||
        visibleInputFields(op.inputFields).some(f => f.toLowerCase().includes(q)),
    );
  }, [status.operations, opSearch]);

  const copyText = async (key: string, value: string) => {
    try {
      await navigator.clipboard.writeText(value);
      setCopiedKey(key);
      if (typeof window !== 'undefined') {
        window.setTimeout(() => setCopiedKey(prev => (prev === key ? '' : prev)), 1800);
      }
    } catch {
      if (key === 'webhook-secret') setCopiedKey('webhook-copy-failed');
    }
  };

  const openVersionDrawer = () => {
    if (status.oauthLinked && props.availableVersions.length === 0) {
      props.onLoadRemoteVersions?.();
    }
    setVersionDrawerOpen(true);
  };

  return (
    <section className="w-full space-y-5 text-stone-900" aria-label="Fused connector settings">
      {teams.length > 1 && props.onSelectTeam && (
        <div className="flex flex-wrap items-center gap-2 text-sm font-semibold">
          <span>Team</span>
          <SearchableSelect
            aria-label="Team scope"
            value={props.selectedTeam || status.team.slug}
            onChange={val => props.onSelectTeam?.(val)}
            placeholder="Select team…"
            searchPlaceholder="Search teams…"
            options={teams.map(t => ({
              value: t.slug,
              label: t.name,
              badge: t.slug,
            }))}
            className="min-w-[180px]"
          />
        </div>
      )}

      {props.error && (
        <div role="alert" className="rounded-lg border-2 border-ink bg-red-50 px-4 py-2.5 text-sm text-red-700">
          {props.error}
        </div>
      )}

      {props.message && (
        <div role="status" className="flex items-center gap-2 rounded-lg border-2 border-ink bg-emerald-50 px-4 py-2.5 text-sm font-medium text-emerald-900">
          <Check size={15} aria-hidden="true" className="text-emerald-700" />
          <span>{props.message}</span>
        </div>
      )}

      {canManage && webhookSecret && webhookSecret.teamId === status.team.id && (
        <div className="rounded-lg border-2 border-ink bg-amber-50 p-4 text-sm">
          <h4 className="font-bold">Webhook signing secret for {status.team.name}</h4>
          <p className="mt-1">Save this secret now if you use signed HTTP webhooks. You can’t retrieve it after leaving this page.</p>
          <div className="mt-3 flex flex-wrap gap-2">
            <button type="button" className={secondaryButton} onClick={() => copyText('webhook-secret', webhookSecret.value)}>
              <Copy size={14} aria-hidden="true" />
              {copiedKey === 'webhook-secret' ? 'Copied' : 'Copy signing secret'}
            </button>
            <button type="button" className={secondaryButton} onClick={props.onDismissWebhookSecret}>Dismiss</button>
          </div>
          {copiedKey === 'webhook-copy-failed' && (
            <label className="mt-2 block">
              Clipboard unavailable. Copy the signing secret manually.
              <input className={textInput} readOnly value={webhookSecret.value} onFocus={event => event.currentTarget.select()} />
            </label>
          )}
        </div>
      )}

      {/* OAuth App & Version Picker Step (right after OAuth sign-in) */}
      {(needsAppSelection || (status.oauthLinked && props.availableApps.length > 0 && !status.activeVersionId)) && canManage && (
        <div className="overflow-hidden rounded-2xl border-[3px] border-ink bg-white p-5 sm:p-6 shadow-md space-y-4">
          <div className="flex flex-wrap items-start justify-between gap-3">
            <div>
              <div className="flex items-center gap-2">
                <PlugZap size={18} aria-hidden="true" />
                <h4 className="text-base font-bold">Select your Fused App &amp; Version</h4>
              </div>
              <p className="mt-1 text-xs text-stone-500">
                Signed in to <code>{status.engineUrl}</code>. Choose an App to mint a permanent App-family execution token.
              </p>
            </div>
            <div className="flex items-center gap-2">
              {props.onReauthenticateOAuth && (
                <button
                  type="button"
                  disabled={props.busy}
                  onClick={props.onReauthenticateOAuth}
                  aria-label="Sign in again to Fused"
                  title="Sign in again to Fused"
                  className={secondaryButton}
                >
                  <Link2 size={13} aria-hidden="true" />
                  Sign in Again
                </button>
              )}
              <button
                type="button"
                disabled={props.busy}
                onClick={props.onDisconnect}
                className={secondaryButton}
              >
                Cancel
              </button>
            </div>
          </div>

          {!props.busy && props.availableApps.length === 0 && (
            <div className="rounded-xl border-2 border-ink bg-amber-50 px-4 py-3 text-xs text-stone-800">
              No SDK, REST API, or Unified Apps were found in <code>{status.engineUrl}</code>. Deploy an App in Fused or click <strong>Sign in Again</strong> if your temporary OAuth session expired.
            </div>
          )}

          <div className="grid gap-4 sm:grid-cols-2">
            <div className="space-y-1.5 text-sm">
              <label htmlFor="fused-app-select" className="block font-semibold">
                Fused App
              </label>
              <SearchableSelect
                id="fused-app-select"
                value={props.selectedFamilyId}
                onChange={props.onSelectFamilyId}
                disabled={props.busy}
                placeholder="Select a Fused App…"
                searchPlaceholder="Search Fused Apps…"
                emptyMessage="No matching Fused Apps"
                options={props.availableApps.map(app => ({
                  value: app.app_family_id,
                  label: app.name,
                  badge: app.kind,
                  description: app.latest_version ? `latest v${app.latest_version}` : app.app_family_id,
                  keywords: [app.app_family_id, app.kind, app.delivery_mode ?? ''],
                }))}
              />
            </div>
            <div className="space-y-1.5 text-sm">
              <label htmlFor="fused-version-select" className="block font-semibold">
                Immutable App Version
              </label>
              <SearchableSelect
                id="fused-version-select"
                value={props.selectedVersionId}
                onChange={props.onSelectVersionId}
                disabled={props.busy || !props.selectedFamilyId}
                placeholder="Select version…"
                searchPlaceholder="Search version or UUID…"
                emptyMessage="No matching versions"
                options={props.availableVersions.map(ver => ({
                  value: ver.app_id,
                  label: `v${ver.version}`,
                  badge: ver.status,
                  description: `${ver.app_id.slice(0, 8)}…`,
                  keywords: [ver.app_id, ver.version, ver.status],
                }))}
              />
            </div>
          </div>
          <div className="flex justify-end">
            <button
              type="button"
              disabled={props.busy || !props.selectedFamilyId || !props.selectedVersionId}
              onClick={props.onConfirmAppSelection}
              className={primaryButton}
            >
              Connect App
              <ArrowRight size={15} aria-hidden="true" />
            </button>
          </div>
        </div>
      )}

      {/* Connected State — Clean, Read-Only Code-First Overview */}
      {status.connected && status.activeVersionId ? (
        <div className="space-y-5">
          {/* Compact Connected Bar with Standard Actions Menu Dropdown */}
          <div className="rounded-2xl border-[3px] border-ink bg-white shadow-md">
            <div className="flex flex-wrap items-center justify-between gap-4 p-4 sm:px-5">
              <div className="min-w-0 space-y-1">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="inline-flex items-center gap-1 rounded-md bg-emerald-200 px-2 py-0.5 text-[11px] font-extrabold text-ink ring-2 ring-inset ring-ink">
                    Connected
                  </span>
                  <span className="font-bold text-base text-stone-900 truncate">
                    {status.appName || 'Fused App'}
                  </span>
                  {status.activeVersionLabel && (
                    <span className="rounded-md border border-stone-300 bg-stone-100 px-1.5 py-0.5 font-mono text-xs font-semibold text-stone-700">
                      v{status.activeVersionLabel}
                    </span>
                  )}
                  {status.lastHealthStatus && (
                    <span
                      className={`inline-flex items-center gap-1 rounded-md px-2 py-0.5 text-[11px] font-semibold ${
                        status.lastHealthStatus === 'healthy'
                          ? 'bg-emerald-50 text-emerald-800'
                          : 'bg-red-50 text-red-700'
                      }`}
                    >
                      <span
                        aria-hidden="true"
                        className={`h-1.5 w-1.5 rounded-full ${
                          status.lastHealthStatus === 'healthy' ? 'bg-emerald-600' : 'bg-red-600'
                        }`}
                      />
                      {status.lastHealthStatus === 'healthy' ? 'Healthy' : 'Unhealthy'}
                    </span>
                  )}
                  <span
                    className={`inline-flex items-center gap-1 rounded-md px-2 py-0.5 text-[11px] font-semibold ${
                      status.webhooksEnabled ? 'bg-stone-100 text-stone-700' : 'bg-amber-50 text-amber-800'
                    }`}
                  >
                    {status.webhooksEnabled ? 'Stream live' : 'Stream paused'}
                  </span>
                </div>
                <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-stone-500">
                  <span className="font-mono break-all">{status.engineUrl}</span>
                  {status.executionTokenPreview && (
                    <span className="font-mono text-stone-400">Token {status.executionTokenPreview}</span>
                  )}
                  {appServices.length > 0 && (
                    <span>
                      Services:{' '}
                      <strong className="font-medium text-stone-700">
                        {appServices.map(s => s.serviceName || s.service).join(', ')}
                      </strong>
                    </span>
                  )}
                </div>
              </div>

              {/* Standard Menu Dropdown Button */}
              <div ref={actionsMenuRef} className="relative">
                <button
                  type="button"
                  disabled={props.busy}
                  onClick={() => setActionsMenuOpen(open => !open)}
                  aria-expanded={actionsMenuOpen}
                  aria-haspopup="menu"
                  aria-label="Fused connection actions"
                  className={secondaryButton}
                >
                  Actions
                  <ChevronDown
                    size={14}
                    aria-hidden="true"
                    className={`transition-transform ${actionsMenuOpen ? 'rotate-180' : ''}`}
                  />
                </button>

                {actionsMenuOpen && (
                  <div
                    role="menu"
                    aria-label="Fused connection actions"
                    className="absolute left-0 sm:left-auto sm:right-0 top-full z-50 mt-2 w-52 rounded-xl border-[2.5px] border-ink bg-white p-1.5 shadow-md"
                  >
                    <button
                      type="button"
                      role="menuitem"
                      onClick={() => {
                        setActionsMenuOpen(false);
                        props.onTestConnection();
                      }}
                      className="flex w-full items-center gap-2 rounded-lg px-3 py-2 text-left text-xs font-extrabold text-ink transition-colors hover:bg-sun-light focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark"
                    >
                      <ShieldCheck size={14} aria-hidden="true" className="shrink-0" />
                      Verify connection
                    </button>

                    {canManage && (
                      <>
                        <button
                          type="button"
                          role="menuitem"
                          onClick={() => {
                            setActionsMenuOpen(false);
                            openVersionDrawer();
                          }}
                          className="flex w-full items-center gap-2 rounded-lg px-3 py-2 text-left text-xs font-extrabold text-ink transition-colors hover:bg-sun-light focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark"
                        >
                          <ArrowUpDown size={14} aria-hidden="true" className="shrink-0" />
                          Switch app version
                        </button>

                        <button
                          type="button"
                          role="menuitem"
                          onClick={() => {
                            setActionsMenuOpen(false);
                            props.onToggleWebhooks(!status.webhooksEnabled);
                          }}
                          className="flex w-full items-center gap-2 rounded-lg px-3 py-2 text-left text-xs font-extrabold text-ink transition-colors hover:bg-sun-light focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark"
                        >
                          <Radio size={14} aria-hidden="true" className="shrink-0" />
                          {status.webhooksEnabled ? 'Pause webhook stream' : 'Enable webhook stream'}
                        </button>

                        {props.onReauthenticateOAuth && (
                          <button
                            type="button"
                            role="menuitem"
                            onClick={() => {
                              setActionsMenuOpen(false);
                              props.onReauthenticateOAuth?.();
                            }}
                            className="flex w-full items-center gap-2 rounded-lg px-3 py-2 text-left text-xs font-extrabold text-ink transition-colors hover:bg-sun-light focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark"
                          >
                            <Link2 size={14} aria-hidden="true" className="shrink-0" />
                            Sync from Fused
                          </button>
                        )}

                        <div className="my-1 border-t border-stone-200" role="separator" />

                        <button
                          type="button"
                          role="menuitem"
                          onClick={() => {
                            setActionsMenuOpen(false);
                            props.onDisconnect();
                          }}
                          className="flex w-full items-center gap-2 rounded-lg px-3 py-2 text-left text-xs font-extrabold text-red-700 transition-colors hover:bg-red-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-red-500"
                        >
                          <Trash2 size={14} aria-hidden="true" className="shrink-0" />
                          Disconnect
                        </button>
                      </>
                    )}
                  </div>
                )}
              </div>
            </div>

            {/* Minimal 1-line CLI hint bar for TypeScript SDKs */}
            <div className="flex flex-wrap items-center justify-between gap-2 rounded-b-[13px] border-t-2 border-stone-100 bg-stone-50/80 px-4 py-2 sm:px-5 text-xs text-stone-600">
              <span className="flex items-center gap-2">
                <Terminal size={13} aria-hidden="true" className="text-stone-400" />
                <span>Pull connected Fused TypeScript types in your repo:</span>
              </span>
              <div className="flex flex-wrap items-center gap-2">
                <span className="inline-flex items-center gap-1.5 rounded-md border border-stone-300 bg-white px-2 py-0.5 font-mono text-[11px] text-stone-800">
                  <span>threadify job init</span>
                  <button
                    type="button"
                    onClick={() => copyText('cli:wf-init', 'threadify job init')}
                    aria-label="Copy threadify job init command"
                    title="Copy job init command"
                    className="rounded p-0.5 text-stone-500 hover:bg-stone-100 hover:text-ink"
                  >
                    {copiedKey === 'cli:wf-init' ? (
                      <Check size={12} aria-hidden="true" className="text-emerald-700" />
                    ) : (
                      <Copy size={12} aria-hidden="true" />
                    )}
                  </button>
                </span>
                <span className="inline-flex items-center gap-1.5 rounded-md border border-stone-300 bg-white px-2 py-0.5 font-mono text-[11px] text-stone-800">
                  <span>threadify webhook init</span>
                  <button
                    type="button"
                    onClick={() => copyText('cli:wh-init', 'threadify webhook init')}
                    aria-label="Copy threadify webhook init command"
                    title="Copy webhook init command"
                    className="rounded p-0.5 text-stone-500 hover:bg-stone-100 hover:text-ink"
                  >
                    {copiedKey === 'cli:wh-init' ? (
                      <Check size={12} aria-hidden="true" className="text-emerald-700" />
                    ) : (
                      <Copy size={12} aria-hidden="true" />
                    )}
                  </button>
                </span>
              </div>
            </div>
          </div>

          {/* Full-width Callable Operations (@threadify/jobs) */}
          <details className="group rounded-2xl border-[3px] border-ink bg-white">
            <summary className="flex cursor-pointer list-none items-center justify-between gap-3 rounded-xl p-5 text-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-cloud-dark [&::-webkit-details-marker]:hidden">
              <h2 className="font-extrabold flex items-center gap-2">
                <Layers size={15} aria-hidden="true" />
                Callable Operations ({status.operations.length})
              </h2>
              <ChevronDown className="h-4 w-4 shrink-0 transition-transform group-open:rotate-180" aria-hidden="true" />
            </summary>
            <div className="space-y-3 px-5 pb-5">
              <span className="text-[11px] font-medium text-stone-400">
                <code>ctx.fused(...)</code>
              </span>

              {status.operations.length > 4 && (
                <div className="relative">
                  <Search size={14} aria-hidden="true" className="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-stone-400" />
                  <input
                    type="search"
                    value={opSearch}
                    onChange={e => setOpSearch(e.target.value)}
                    placeholder="Filter operations…"
                    aria-label="Filter Fused operations"
                    className={`${textInput} pl-8 py-1.5 text-xs`}
                  />
                </div>
              )}

              {status.operations.length === 0 ? (
                <p className="text-xs text-stone-500 py-3">
                  No cached OpenAPI operations yet. Call operations dynamically via <code>ctx.fused(&quot;operationName&quot;, input)</code>.
                </p>
              ) : filteredOperations.length === 0 ? (
                <p className="text-xs text-stone-500 py-4 text-center">
                  No operations match &ldquo;{opSearch}&rdquo;.
                </p>
              ) : (
                <ul className="max-h-96 divide-y divide-stone-100 overflow-y-auto rounded-xl border-2 border-ink">
                  {filteredOperations.map(op => {
                    const cleanInputs = visibleInputFields(op.inputFields);
                    const isExpanded = Boolean(expandedOps[op.name]);
                    const shownInputs = isExpanded
                      ? cleanInputs
                      : cleanInputs.slice(0, MAX_COLLAPSED_INPUT_FIELDS);
                    const hiddenCount = cleanInputs.length - shownInputs.length;
                    const copyId = `op:${op.name}`;

                    return (
                      <li key={op.name} className="p-3 space-y-1.5 text-xs">
                        <div className="flex items-center justify-between gap-2">
                          <div className="flex min-w-0 flex-wrap items-center gap-2">
                            <span className="font-mono font-bold text-stone-900 break-all">{op.name}</span>
                            <span className="shrink-0 rounded border border-stone-200 bg-stone-50 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-stone-600">
                              {op.kind}
                            </span>
                          </div>
                          <button
                            type="button"
                            onClick={() => copyText(copyId, buildOperationCallSnippet(op))}
                            aria-label={`Copy ctx.fused("${op.name}") call`}
                            title={`Copy ctx.fused("${op.name}") call`}
                            className={rowIconButton}
                          >
                            {copiedKey === copyId ? (
                              <Check size={13} aria-hidden="true" className="text-emerald-700" />
                            ) : (
                              <Copy size={13} aria-hidden="true" />
                            )}
                          </button>
                        </div>

                        {cleanInputs.length > 0 && (
                          <div className="flex flex-wrap items-center gap-1">
                            {shownInputs.map(field => (
                              <code
                                key={field}
                                className="rounded border border-stone-200 bg-stone-50 px-1.5 py-0.5 font-mono text-[11px] text-stone-600"
                              >
                                {field}
                              </code>
                            ))}
                            {hiddenCount > 0 && (
                              <button
                                type="button"
                                onClick={() => setExpandedOps(prev => ({ ...prev, [op.name]: true }))}
                                className="rounded border border-ink/30 bg-cream px-1.5 py-0.5 text-[11px] font-bold text-stone-800 hover:bg-stone-200"
                              >
                                +{hiddenCount} more
                              </button>
                            )}
                            {isExpanded && cleanInputs.length > MAX_COLLAPSED_INPUT_FIELDS && (
                              <button
                                type="button"
                                onClick={() => setExpandedOps(prev => ({ ...prev, [op.name]: false }))}
                                className="rounded border border-stone-200 bg-white px-1.5 py-0.5 text-[11px] text-stone-500 hover:bg-stone-50"
                              >
                                Less
                              </button>
                            )}
                          </div>
                        )}
                      </li>
                    );
                  })}
                </ul>
              )}
            </div>
          </details>

          {/* Inbound webhook details and handler management */}
          <details className="group rounded-2xl border-[3px] border-ink bg-white">
            <summary className="flex cursor-pointer list-none items-center justify-between gap-3 rounded-xl p-5 text-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-cloud-dark [&::-webkit-details-marker]:hidden">
              <h2 className="font-extrabold flex items-center gap-2">
                <Webhook size={15} aria-hidden="true" className="shrink-0" />
                Inbound Webhooks ({webhookHandlers.length} synced)
              </h2>
              <ChevronDown className="h-4 w-4 shrink-0 transition-transform group-open:rotate-180" aria-hidden="true" />
            </summary>
            <div className="space-y-3 px-5 pb-5 text-xs">
              {discoveredWebhooks.length > 0 && (
                <p className="text-stone-500">
                  {discoveredWebhooks.length} available on this Fused App
                </p>
              )}
              <a
                href={`/u/connectors/webhooks${props.selectedTeam ? `?team=${encodeURIComponent(props.selectedTeam)}` : ''}`}
                className="inline-flex items-center gap-1 font-bold text-ink hover:underline"
              >
                Manage inbound webhooks
                <ArrowRight size={13} aria-hidden="true" />
              </a>
            </div>
          </details>

          {/* RIGHT SIDEBAR: Switch Active App Version */}
          <RightSidebar
            isOpen={versionDrawerOpen}
            onClose={() => setVersionDrawerOpen(false)}
            title="Switch App Version"
            width="md"
          >
            <div className="space-y-4 text-sm">
              <p className="text-xs text-stone-500 leading-5">
                Switch <strong>{status.appName || 'Fused App'}</strong> to a newer immutable version while keeping your existing App-family execution token.
              </p>

              <div className="rounded-xl border-2 border-stone-200 bg-stone-50 p-3 text-xs space-y-1">
                <span className="font-semibold text-stone-500">Current Version</span>
                <p className="font-mono text-stone-900 break-all">
                  {status.activeVersionLabel ? `v${status.activeVersionLabel} · ` : ''}
                  {status.activeVersionId}
                </p>
              </div>

              {status.oauthLinked && props.availableVersions.length > 0 ? (
                <div className="space-y-1.5">
                  <div className="flex items-center justify-between">
                    <label htmlFor="drawer-switch-version-select" className="text-xs font-semibold text-stone-700">
                      Target Version
                    </label>
                    {props.onLoadRemoteVersions && (
                      <button
                        type="button"
                        disabled={props.busy}
                        onClick={props.onLoadRemoteVersions}
                        aria-label="Refresh Fused versions"
                        title="Refresh versions"
                        className={rowIconButton}
                      >
                        <RefreshCw size={12} aria-hidden="true" />
                      </button>
                    )}
                  </div>
                  <SearchableSelect
                    id="drawer-switch-version-select"
                    value={props.switchVersionId}
                    onChange={vId => {
                      props.onSwitchVersionIdChange(vId);
                      const found = props.availableVersions.find(v => v.app_id === vId);
                      if (found) props.onSwitchVersionLabelChange(found.version);
                    }}
                    placeholder="Choose version…"
                    searchPlaceholder="Search version or UUID…"
                    options={props.availableVersions.map(ver => ({
                      value: ver.app_id,
                      label: `v${ver.version}`,
                      badge: ver.status,
                      description: ver.app_id,
                      keywords: [ver.app_id, ver.version, ver.status],
                    }))}
                  />
                </div>
              ) : (
                <div className="space-y-3">
                  {props.onReauthenticateOAuth && (
                    <button
                      type="button"
                      disabled={props.busy}
                      onClick={props.onReauthenticateOAuth}
                      className={`${secondaryButton} w-full`}
                    >
                      <Link2 size={13} aria-hidden="true" />
                      Browse Versions via Fused OAuth
                    </button>
                  )}
                  <label className="block space-y-1 text-xs">
                    <span className="font-semibold text-stone-700">App Version UUID (<code>app_id</code>)</span>
                    <input
                      type="text"
                      value={props.switchVersionId}
                      onChange={e => props.onSwitchVersionIdChange(e.target.value)}
                      placeholder="00000000-0000-0000-0000-000000000000"
                      className={`${textInput} font-mono text-xs`}
                    />
                  </label>
                  <label className="block space-y-1 text-xs">
                    <span className="font-semibold text-stone-700">Version Label (optional)</span>
                    <input
                      type="text"
                      value={props.switchVersionLabel}
                      onChange={e => props.onSwitchVersionLabelChange(e.target.value)}
                      placeholder="1.2.0"
                      className={`${textInput} text-xs`}
                    />
                  </label>
                </div>
              )}

              <div className="flex justify-end pt-2">
                <button
                  type="button"
                  disabled={
                    props.busy ||
                    !props.switchVersionId.trim() ||
                    props.switchVersionId.trim() === status.activeVersionId
                  }
                  onClick={async () => {
                    const ok = await props.onSwitchVersion();
                    if (ok !== false) {
                      setVersionDrawerOpen(false);
                    }
                  }}
                  className={primaryButton}
                >
                  Switch Version
                </button>
              </div>
            </div>
          </RightSidebar>
        </div>
      ) : (
        /* Disconnected State: Connect via Fused OAuth OR Direct App ID & Execution Token */
        !needsAppSelection && (
          <div className="overflow-hidden rounded-2xl border-[3px] border-ink bg-white shadow-md">
            <div className="flex border-b-2 border-ink bg-stone-50" role="tablist" aria-label="Fused connection method">
              <button
                type="button"
                role="tab"
                aria-selected={props.connectMode === 'oauth'}
                onClick={() => props.onConnectModeChange('oauth')}
                className={`flex-1 flex items-center justify-center gap-2 px-4 py-3 text-sm font-extrabold transition ${
                  props.connectMode === 'oauth'
                    ? 'bg-white text-ink border-b-[3px] border-ink'
                    : 'text-stone-500 hover:text-stone-900'
                }`}
              >
                <Link2 size={16} aria-hidden="true" />
                Connect with Fused OAuth
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={props.connectMode === 'direct'}
                onClick={() => props.onConnectModeChange('direct')}
                className={`flex-1 flex items-center justify-center gap-2 px-4 py-3 text-sm font-extrabold border-l-2 border-ink transition ${
                  props.connectMode === 'direct'
                    ? 'bg-white text-ink border-b-[3px] border-b-ink'
                    : 'text-stone-500 hover:text-stone-900'
                }`}
              >
                <KeyRound size={16} aria-hidden="true" />
                Connect with App ID &amp; Execution Token
              </button>
            </div>

            {!canManage ? (
              <div className="p-6 text-sm text-stone-600">
                No Fused App is connected for team <strong>{status.team.name}</strong>. Ask an administrator to connect your Fused Engine.
              </div>
            ) : props.connectMode === 'oauth' ? (
              <div className="p-5 sm:p-6 space-y-4">
                <p className="text-xs text-stone-500 leading-5">
                  Enter your Fused Engine URL and click <strong>Sign in to Fused</strong>. Threadify dynamically registers itself via OAuth 2.0 PKCE (<code>POST /oauth/register</code>) and mints an App-family execution token for your selected App.
                </p>
                <div className="space-y-3">
                  <label className="block space-y-1.5 text-sm">
                    <span className="font-semibold">Fused Engine URL</span>
                    <input
                      type="url"
                      value={props.oauthEngineUrl}
                      onChange={e => props.onOauthEngineUrlChange(e.target.value)}
                      placeholder="https://eng.usefused.com"
                      disabled={props.busy}
                      className={textInput}
                    />
                  </label>
                  <details className="rounded-xl border-2 border-stone-200 bg-stone-50 px-4 py-2.5 text-xs text-stone-600">
                    <summary className="cursor-pointer font-semibold text-stone-700 select-none">
                      Advanced: Static OAuth Client (optional)
                    </summary>
                    <div className="mt-3 grid gap-3 sm:grid-cols-2">
                      <label className="block space-y-1 text-xs">
                        <span className="font-semibold text-stone-700">OAuth Client ID</span>
                        <input
                          type="text"
                          value={props.oauthClientId}
                          onChange={e => props.onOauthClientIdChange(e.target.value)}
                          placeholder="Auto-generated when blank"
                          disabled={props.busy}
                          className={`${textInput} font-mono`}
                        />
                      </label>
                      <label className="block space-y-1 text-xs">
                        <span className="font-semibold text-stone-700">Client Secret</span>
                        <input
                          type="password"
                          value={props.oauthClientSecret}
                          onChange={e => props.onOauthClientSecretChange(e.target.value)}
                          placeholder="Auto-generated when blank"
                          disabled={props.busy}
                          className={`${textInput} font-mono`}
                        />
                      </label>
                    </div>
                  </details>
                </div>
                <div className="flex justify-end pt-1">
                  <button
                    type="button"
                    disabled={props.busy || !props.oauthEngineUrl.trim()}
                    onClick={props.onStartOAuth}
                    className={primaryButton}
                  >
                    Sign in to Fused
                    <ArrowRight size={15} aria-hidden="true" />
                  </button>
                </div>
              </div>
            ) : (
              <div className="p-5 sm:p-6 space-y-4">
                <p className="text-xs text-stone-500 leading-5">
                  Connect directly using an immutable App Version UUID (<code>app_id</code>) and execution token.
                </p>
                <div className="grid gap-4 sm:grid-cols-2">
                  <label className="block space-y-1.5 text-sm">
                    <span className="font-semibold">Fused Engine URL</span>
                    <input
                      type="url"
                      value={props.directEngineUrl}
                      onChange={e => props.onDirectEngineUrlChange(e.target.value)}
                      placeholder="https://eng.usefused.com"
                      disabled={props.busy}
                      className={textInput}
                    />
                  </label>
                  <label className="block space-y-1.5 text-sm">
                    <span className="font-semibold">App Version UUID (<code>app_id</code>)</span>
                    <input
                      type="text"
                      value={props.directVersionId}
                      onChange={e => props.onDirectVersionIdChange(e.target.value)}
                      placeholder="00000000-0000-0000-0000-000000000000"
                      disabled={props.busy}
                      className={`${textInput} font-mono`}
                    />
                  </label>
                  <label className="block space-y-1.5 text-sm sm:col-span-2">
                    <span className="font-semibold">Fused Execution Token</span>
                    <input
                      type="password"
                      value={props.directExecutionToken}
                      onChange={e => props.onDirectExecutionTokenChange(e.target.value)}
                      placeholder="Paste one-time token from `fused-cli app token generate`"
                      disabled={props.busy}
                      className={`${textInput} font-mono`}
                    />
                  </label>
                  <details className="rounded-xl border-2 border-stone-200 bg-stone-50 px-4 py-2.5 text-xs text-stone-600 sm:col-span-2">
                    <summary className="cursor-pointer font-semibold text-stone-700 select-none">
                      Optional labels &amp; gRPC endpoint
                    </summary>
                    <div className="mt-3 grid gap-3 sm:grid-cols-2">
                      <label className="block space-y-1 text-xs">
                        <span className="font-semibold text-stone-700">App Name</span>
                        <input
                          type="text"
                          value={props.directAppName}
                          onChange={e => props.onDirectAppNameChange(e.target.value)}
                          placeholder="billing-sdk"
                          disabled={props.busy}
                          className={textInput}
                        />
                      </label>
                      <label className="block space-y-1 text-xs">
                        <span className="font-semibold text-stone-700">Version Label</span>
                        <input
                          type="text"
                          value={props.directVersionLabel}
                          onChange={e => props.onDirectVersionLabelChange(e.target.value)}
                          placeholder="1.0.0"
                          disabled={props.busy}
                          className={textInput}
                        />
                      </label>
                      <label className="block space-y-1 text-xs sm:col-span-2">
                        <span className="font-semibold text-stone-700">gRPC URL</span>
                        <input
                          type="text"
                          value={props.directGrpcUrl}
                          onChange={e => props.onDirectGrpcUrlChange(e.target.value)}
                          placeholder="grpcs://eng.usefused.com:443"
                          disabled={props.busy}
                          className={`${textInput} font-mono`}
                        />
                      </label>
                    </div>
                  </details>
                </div>
                <div className="flex justify-end pt-1">
                  <button
                    type="button"
                    disabled={
                      props.busy ||
                      !props.directEngineUrl.trim() ||
                      !props.directVersionId.trim() ||
                      !props.directExecutionToken.trim()
                    }
                    onClick={props.onSaveDirect}
                    className={primaryButton}
                  >
                    Save Fused Connection
                  </button>
                </div>
              </div>
            )}
          </div>
        )
      )}
    </section>
  );
}

/** Stateful Fused Connector container wired to Threadify Engine GraphQL + REST endpoints. */
export function FusedConnectorTab() {
  const [searchParams, setSearchParams] = useSearchParams();
  const { activeTeams } = useTeams();

  const [selectedTeam, setSelectedTeam] = useState<string>(() => searchParams.get('team') || '');
  const [status, setStatus] = useState<FusedConnectionStatus | null>(null);
  const [webhookSecret, setWebhookSecret] = useState<FusedConnectorViewProps['webhookSecret']>();
  const [connectMode, setConnectMode] = useState<ConnectMode>('oauth');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [message, setMessage] = useState('');

  // OAuth form state
  const [oauthEngineUrl, setOauthEngineUrl] = useState('');
  const [oauthClientId, setOauthClientId] = useState('');
  const [oauthClientSecret, setOauthClientSecret] = useState('');
  const [availableApps, setAvailableApps] = useState<FusedAppFamilyItem[]>([]);
  const [availableVersions, setAvailableVersions] = useState<FusedAppVersionItem[]>([]);
  const [selectedFamilyId, setSelectedFamilyId] = useState('');
  const [selectedVersionId, setSelectedVersionId] = useState('');

  // Direct form state
  const [directEngineUrl, setDirectEngineUrl] = useState('');
  const [directAppName, setDirectAppName] = useState('');
  const [directVersionId, setDirectVersionId] = useState('');
  const [directVersionLabel, setDirectVersionLabel] = useState('');
  const [directExecutionToken, setDirectExecutionToken] = useState('');
  const [directGrpcUrl, setDirectGrpcUrl] = useState('');
  const [directWebhooksEnabled, setDirectWebhooksEnabled] = useState(true);

  // Switch version state
  const [switchVersionId, setSwitchVersionId] = useState('');
  const [switchVersionLabel, setSwitchVersionLabel] = useState('');

  async function loadAll(teamSlug?: string) {
    const targetTeam = teamSlug ?? selectedTeam;
    const connStatus = await api.getFusedConnectorStatus(targetTeam || undefined);
    setStatus(connStatus);

    if (connStatus.engineUrl) {
      setOauthEngineUrl(prev => prev || connStatus.engineUrl || '');
    }
    if (connStatus.oauthLinked && !connStatus.activeVersionId) {
      try {
        const r = await api.listFusedApps(connStatus.team.slug);
        const items = r.items ?? [];
        setAvailableApps(items);
        if (items.length === 1) {
          setSelectedFamilyId(prev => prev || items[0].app_family_id);
        }
      } catch (e: any) {
        const refreshed = await api.getFusedConnectorStatus(targetTeam || undefined).catch(() => null);
        if (refreshed) {
          setStatus(refreshed);
        }
        setAvailableApps([]);
        setError(e.message || 'Fused OAuth sign-in expired — click Sign in to Fused to continue.');
      }
    }
  }

  // Handle OAuth redirect callback (?code=...&state=...) automatically on mount.
  useEffect(() => {
    const code = searchParams.get('code');
    const state = searchParams.get('state');
    const oauthErr = searchParams.get('error_description') || searchParams.get('error');
    if (oauthErr) {
      setError(`Fused OAuth failed: ${oauthErr}`);
      setSearchParams({}, { replace: true });
      return;
    }
    if (!code || !state) return;

    let mounted = true;
    setBusy(true);
    setError('');
    api
      .exchangeFusedOAuth({ code, state })
      .then(res => {
        if (!mounted) return;
        const { generatedWebhookSecret, ...connection } = res.status;
        setWebhookSecret(generatedWebhookSecret ? { teamId: connection.team.id, value: generatedWebhookSecret } : undefined);
        setStatus(connection);
        setSelectedTeam(connection.team.slug);
        setAvailableApps(res.apps ?? []);
        if (res.status.activeVersionId && res.status.appFamilyId) {
          setMessage('Synced Fused App services, operations, and versions.');
          api
            .listFusedAppVersions(res.status.appFamilyId, res.status.team.slug)
            .then(vRes => {
              if (!mounted) return;
              const items = vRes.items ?? [];
              setAvailableVersions(items);
              if (items[0]) {
                setSwitchVersionId(items[0].app_id);
                setSwitchVersionLabel(items[0].version);
              }
            })
            .catch(() => {});
        } else {
          setMessage('Signed in to Fused. Select an App and version below.');
        }
        setSearchParams(res.status.team.slug ? { team: res.status.team.slug } : {}, { replace: true });
      })
      .catch((e: any) => {
        if (mounted) setError(e.message || 'OAuth code exchange failed');
        setSearchParams({}, { replace: true });
      })
      .finally(() => {
        if (mounted) setBusy(false);
      });
    return () => {
      mounted = false;
    };
  }, []);

  useEffect(() => {
    let mounted = true;
    loadAll(selectedTeam).catch((e: any) => {
      if (mounted) setError(e.message);
    });
    return () => {
      mounted = false;
    };
  }, [selectedTeam]);

  // Load versions whenever selectedFamilyId changes during OAuth app selection.
  useEffect(() => {
    if (!selectedFamilyId || !status?.oauthLinked) {
      setAvailableVersions([]);
      return;
    }
    let mounted = true;
    api
      .listFusedAppVersions(selectedFamilyId, status.team.slug)
      .then(res => {
        if (!mounted) return;
        const items = res.items ?? [];
        setAvailableVersions(items);
        if (items[0]) setSelectedVersionId(items[0].app_id);
      })
      .catch((e: any) => {
        if (mounted) setError(e.message);
      });
    return () => {
      mounted = false;
    };
  }, [selectedFamilyId, status?.oauthLinked, status?.team.slug]);

  if (!status && !error) {
    return (
      <div role="status" className="h-40 animate-pulse rounded-2xl bg-stone-200">
        <span className="sr-only">Loading Fused connector</span>
      </div>
    );
  }

  const effectiveStatus: FusedConnectionStatus = status ?? {
    connected: false,
    can_manage: false,
    team: { id: '', name: 'Default', slug: 'default', isDefault: true },
    hasExecutionToken: false,
    oauthLinked: false,
    webhooksEnabled: false,
    hasWebhookSecret: false,
    operations: [],
    operationCount: 0,
    services: [],
    webhooks: [],
    webhookCount: 0,
    webhookHandlers: [],
    webhookHandlersCount: 0,
    eventMappingsCount: 0,
  };

  return (
    <FusedConnectorView
      status={effectiveStatus}
      teams={activeTeams}
      selectedTeam={selectedTeam || effectiveStatus.team.slug}
      webhookSecret={webhookSecret}
      onDismissWebhookSecret={() => setWebhookSecret(undefined)}
      onSelectTeam={slug => {
        setWebhookSecret(undefined);
        setSelectedTeam(slug);
        setError('');
        setMessage('');
      }}
      connectMode={connectMode}
      onConnectModeChange={setConnectMode}
      busy={busy}
      error={error}
      message={message}
      oauthEngineUrl={oauthEngineUrl}
      onOauthEngineUrlChange={setOauthEngineUrl}
      oauthClientId={oauthClientId}
      onOauthClientIdChange={setOauthClientId}
      oauthClientSecret={oauthClientSecret}
      onOauthClientSecretChange={setOauthClientSecret}
      onStartOAuth={async () => {
        setBusy(true);
        setError('');
        setMessage('');
        try {
          const redirectUri =
            typeof window !== 'undefined' ? `${window.location.origin}/u/connectors/providers/fused` : undefined;
          const res = await api.startFusedOAuth({
            team: selectedTeam || undefined,
            engineUrl: oauthEngineUrl.trim(),
            clientId: oauthClientId.trim() || undefined,
            clientSecret: oauthClientSecret.trim() || undefined,
            redirectUri,
          });
          if (typeof window !== 'undefined') {
            window.location.assign(res.authorizeUrl);
          }
        } catch (e: any) {
          setError(e.message);
          setBusy(false);
        }
      }}
      availableApps={availableApps}
      availableVersions={availableVersions}
      selectedFamilyId={selectedFamilyId}
      onSelectFamilyId={setSelectedFamilyId}
      selectedVersionId={selectedVersionId}
      onSelectVersionId={setSelectedVersionId}
      onConfirmAppSelection={async () => {
        setBusy(true);
        setError('');
        setMessage('');
        try {
          const appObj = availableApps.find(a => a.app_family_id === selectedFamilyId);
          const verObj = availableVersions.find(v => v.app_id === selectedVersionId);
          const next = await api.selectFusedApp({
            team: effectiveStatus.team.slug,
            appFamilyId: selectedFamilyId,
            appName: appObj?.name,
            activeVersionId: selectedVersionId,
            activeVersionLabel: verObj?.version,
          });
          setStatus(next);
          setMessage('Connected Fused App.');
        } catch (e: any) {
          setError(e.message);
        } finally {
          setBusy(false);
        }
      }}
      onLoadRemoteVersions={async () => {
        if (!effectiveStatus.appFamilyId) return;
        setBusy(true);
        setError('');
        try {
          const res = await api.listFusedAppVersions(effectiveStatus.appFamilyId, effectiveStatus.team.slug);
          setAvailableVersions(res.items ?? []);
          if (res.items?.[0]) {
            setSwitchVersionId(res.items[0].app_id);
            setSwitchVersionLabel(res.items[0].version);
          }
        } catch (e: any) {
          setError(e.message);
        } finally {
          setBusy(false);
        }
      }}
      onReauthenticateOAuth={async () => {
        if (!effectiveStatus.engineUrl) return;
        setBusy(true);
        setError('');
        setMessage('');
        try {
          const redirectUri =
            typeof window !== 'undefined' ? `${window.location.origin}/u/connectors/providers/fused` : undefined;
          const res = await api.startFusedOAuth({
            team: effectiveStatus.team.slug,
            engineUrl: effectiveStatus.engineUrl,
            redirectUri,
          });
          if (typeof window !== 'undefined') {
            window.location.assign(res.authorizeUrl);
          }
        } catch (e: any) {
          setError(e.message);
          setBusy(false);
        }
      }}
      directEngineUrl={directEngineUrl}
      onDirectEngineUrlChange={setDirectEngineUrl}
      directAppName={directAppName}
      onDirectAppNameChange={setDirectAppName}
      directVersionId={directVersionId}
      onDirectVersionIdChange={setDirectVersionId}
      directVersionLabel={directVersionLabel}
      onDirectVersionLabelChange={setDirectVersionLabel}
      directExecutionToken={directExecutionToken}
      onDirectExecutionTokenChange={setDirectExecutionToken}
      directGrpcUrl={directGrpcUrl}
      onDirectGrpcUrlChange={setDirectGrpcUrl}
      directWebhooksEnabled={directWebhooksEnabled}
      onDirectWebhooksEnabledChange={setDirectWebhooksEnabled}
      onSaveDirect={async () => {
        setBusy(true);
        setError('');
        setMessage('');
        try {
          const next = await api.saveFusedDirectConnection({
            team: selectedTeam || undefined,
            engineUrl: directEngineUrl.trim(),
            appName: directAppName.trim() || undefined,
            activeVersionId: directVersionId.trim(),
            activeVersionLabel: directVersionLabel.trim() || undefined,
            executionToken: directExecutionToken.trim(),
            grpcUrl: directGrpcUrl.trim() || undefined,
            webhooksEnabled: directWebhooksEnabled,
          });
          setStatus(next);
          setDirectExecutionToken('');
          setMessage('Saved Fused connection.');
        } catch (e: any) {
          setError(e.message);
        } finally {
          setBusy(false);
        }
      }}
      switchVersionId={switchVersionId}
      onSwitchVersionIdChange={setSwitchVersionId}
      switchVersionLabel={switchVersionLabel}
      onSwitchVersionLabelChange={setSwitchVersionLabel}
      onSwitchVersion={async () => {
        setBusy(true);
        setError('');
        setMessage('');
        try {
          const next = await api.switchFusedActiveVersion({
            team: effectiveStatus.team.slug,
            activeVersionId: switchVersionId.trim(),
            activeVersionLabel: switchVersionLabel.trim() || undefined,
          });
          setStatus(next);
          setSwitchVersionId('');
          setSwitchVersionLabel('');
          setMessage('Switched active Fused App version.');
          return true;
        } catch (e: any) {
          setError(e.message);
          return false;
        } finally {
          setBusy(false);
        }
      }}
      onToggleWebhooks={async enabled => {
        if (!effectiveStatus.engineUrl || !effectiveStatus.activeVersionId) return;
        setBusy(true);
        setError('');
        setMessage('');
        try {
          const next = await api.saveFusedDirectConnection({
            team: effectiveStatus.team.slug,
            engineUrl: effectiveStatus.engineUrl,
            activeVersionId: effectiveStatus.activeVersionId,
            webhooksEnabled: enabled,
          });
          setStatus(next);
          setMessage(enabled ? 'Enabled inbound webhook stream.' : 'Paused inbound webhook stream.');
        } catch (e: any) {
          setError(e.message);
        } finally {
          setBusy(false);
        }
      }}
      onTestConnection={async () => {
        setBusy(true);
        setError('');
        setMessage('');
        try {
          const res = await api.testFusedConnection(effectiveStatus.team.slug);
          setStatus(res.status);
          if (res.ok) {
            setMessage('Fused connection verified.');
          } else {
            setError(res.error || 'Fused connection check failed');
          }
        } catch (e: any) {
          setError(e.message);
        } finally {
          setBusy(false);
        }
      }}
      onDisconnect={async () => {
        setBusy(true);
        setError('');
        setMessage('');
        try {
          await api.disconnectFused(effectiveStatus.team.slug);
          setWebhookSecret(undefined);
          await loadAll(effectiveStatus.team.slug);
          setMessage('Disconnected Fused App.');
        } catch (e: any) {
          setError(e.message);
        } finally {
          setBusy(false);
        }
      }}
      onToggleWebhookHandler={async (handler, enabled) => {
        setBusy(true);
        setError('');
        setMessage('');
        try {
          const res = await api.setWebhookHandlerEnabled({
            name: handler.name,
            enabled,
            team: effectiveStatus.team.slug,
          });
          setStatus(prev => {
            if (!prev) return prev;
            return {
              ...prev,
              webhookHandlers: (prev.webhookHandlers ?? []).map(h =>
                h.name === handler.name ? res.handler : h,
              ),
            };
          });
          setMessage(enabled ? `Resumed webhook handler "${handler.name}".` : `Paused webhook handler "${handler.name}".`);
        } catch (e: any) {
          setError(e.message);
        } finally {
          setBusy(false);
        }
      }}
    />
  );
}
