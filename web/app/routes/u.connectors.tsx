import { useEffect, useState } from 'react';
import { useLocation, useNavigate, useSearchParams } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { api } from '~/lib/api';
import { graphqlClient, type RulebookSummary } from '~/lib/graphql';
import WorkspacePage from '~/components/WorkspacePage';
import { TabBar } from '~/components/TabBar';
import { TraceIngestionTab } from '~/components/settings/TraceIngestionTab';
import { ConnectorProvidersTab } from '~/components/settings/ConnectorProvidersTab';
import { WebhookHandlersTab } from '~/components/settings/WebhookHandlersTab';
import { BrowserActionMappings } from '~/components/contracts/BrowserActionMappings';
import { rulebookSteps } from '~/components/contracts/rulebook';
import { usePermissions } from '~/components/SessionProvider';

const tabs = ['opentelemetry', 'browser', 'providers', 'webhooks'] as const;
type ConnectorTab = typeof tabs[number];

/** Browser actions map onto the steps of one rulebook version. */
function BrowserConnector() {
  const [rulebookId, setRulebookId] = useState('');
  const { data: rulebooks = [], isLoading } = useQuery<RulebookSummary[]>({
    queryKey: ['contracts', 'all-for-connectors'],
    queryFn: () => graphqlClient.getRulebooks({ limit: 200 }).then(r => r.items),
  });
  const selected = rulebooks.find(r => r.id === rulebookId) ?? rulebooks[0];
  const version = selected?.latestVersion || 0;
  const { data: versionData } = useQuery({
    queryKey: ['contract', selected?.id, 'version', version],
    queryFn: () => graphqlClient.getRulebookVersion({ id: selected!.id, version }).then(res => res.version),
    enabled: !!selected && version > 0,
  });

  if (isLoading) return <div role="status" className="h-40 animate-pulse rounded-2xl bg-stone-200"><span className="sr-only">Loading rulebooks</span></div>;
  if (!selected) {
    return <p className="rounded-2xl border-[3px] border-ink bg-white px-6 py-10 text-sm text-stone-500">Browser actions map onto a rulebook&apos;s steps. Add a rulebook first.</p>;
  }
  return (
    <div className="space-y-4">
      <label className="flex flex-wrap items-center gap-3 text-sm text-stone-600">
        Rulebook
        <select value={selected.id} onChange={event => setRulebookId(event.target.value)}
          className="rounded-lg border-2 border-ink bg-white px-3 py-2.5 text-sm font-medium text-stone-900 shadow-sm focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark">
          {rulebooks.map(r => <option key={r.id} value={r.id}>{r.name}{r.latestVersion ? ` (v${r.latestVersion})` : ''}</option>)}
        </select>
      </label>
      {versionData
        ? <BrowserActionMappings key={selected.id + ':' + version} contractName={selected.name} version={version} steps={rulebookSteps(versionData)} />
        : <div role="status" className="h-40 animate-pulse rounded-2xl bg-stone-200"><span className="sr-only">Loading steps</span></div>}
    </div>
  );
}

/** Connectors: how steps get into Threadify from outside your code. */
export default function Connectors() {
  const navigate = useNavigate();
  const location = useLocation();
  const [searchParams] = useSearchParams();
  const { can, loading: permsLoading } = usePermissions();
  const canOTel = can('ingestion_rules.read');
  const canBrowser = can('action_mappings.read');
  const canProviders = can('fused_connector.read');
  const canWebhooks = can('fused_connector.read') || can('contract.read.*');
  const visibleTabs = [
    ...(canOTel ? [{ value: 'opentelemetry' as const, label: 'OpenTelemetry' }] : []),
    ...(canBrowser ? [{ value: 'browser' as const, label: 'Browser' }] : []),
    ...(canProviders ? [{ value: 'providers' as const, label: 'Providers' }] : []),
    ...(canWebhooks ? [{ value: 'webhooks' as const, label: 'Webhooks' }] : []),
  ];
  const hasOAuthReturn = Boolean((searchParams.get('code') || searchParams.get('error')) && searchParams.get('state'));
  const requested = searchParams.get('tab');
  const active: ConnectorTab | null =
    visibleTabs.find(t => t.value === requested)?.value ?? visibleTabs[0]?.value ?? null;

  useEffect(() => {
    if (!api.isAuthenticated()) navigate('/login');
  }, [navigate]);

  // Preserve bookmarks and OAuth callbacks aimed at `/u/connectors?tab=fused` or `/u/connectors?code=...&state=...`.
  useEffect(() => {
    if (hasOAuthReturn) {
      navigate(`/u/connectors/providers/fused${location.search}`, { replace: true });
      return;
    }
    if (requested === 'fused') {
      const team = searchParams.get('team');
      navigate(`/u/connectors/providers/fused${team ? `?team=${encodeURIComponent(team)}` : ''}`, { replace: true });
    }
  }, [hasOAuthReturn, location.search, navigate, requested, searchParams]);

  return (
    <WorkspacePage eyebrow="Workspace / Connectors" title="Connectors"
      description="Bring steps in from outside your code.">
      {permsLoading ? (
        <div role="status" className="h-40 animate-pulse rounded-2xl bg-stone-200"><span className="sr-only">Loading connectors</span></div>
      ) : visibleTabs.length === 0 ? (
        <p className="rounded-2xl border-[3px] border-ink bg-white px-6 py-10 text-sm text-stone-600">
          You don&apos;t have permission to view connector settings.
        </p>
      ) : (
        <>
          <TabBar label="Connectors" value={active!} onChange={tab => navigate(`?tab=${tab}`, { replace: true })} panelId="connectors-panel" className="mb-6"
            items={visibleTabs} />
          <div id="connectors-panel" role="tabpanel" aria-label="Connectors content">
            {active === 'opentelemetry' && <TraceIngestionTab />}
            {active === 'browser' && <BrowserConnector />}
            {active === 'providers' && <ConnectorProvidersTab />}
            {active === 'webhooks' && <WebhookHandlersTab />}
          </div>
        </>
      )}
    </WorkspacePage>
  );
}
