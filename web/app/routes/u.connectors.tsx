import { useEffect, useState } from 'react';
import { useNavigate, useSearchParams } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { api } from '~/lib/api';
import { graphqlClient } from '~/lib/graphql';
import WorkspacePage from '~/components/WorkspacePage';
import { TabBar } from '~/components/TabBar';
import { TraceIngestionTab } from '~/components/settings/TraceIngestionTab';
import { BrowserActionMappings } from '~/components/contracts/BrowserActionMappings';
import { rulebookSteps } from '~/components/contracts/rulebook';

const tabs = ['opentelemetry', 'browser', 'webhooks', 'databases', 'outputs'] as const;
type ConnectorTab = typeof tabs[number];

type RulebookSummary = { id: string; name: string; latestVersion?: number };

/** Browser actions map onto the steps of one rulebook version. */
function BrowserConnector() {
  const [rulebookId, setRulebookId] = useState('');
  const { data: rulebooks = [], isLoading } = useQuery({
    queryKey: ['contracts', 'all-for-connectors'],
    queryFn: () => graphqlClient.getRulebooks({ limit: 200 }).then(r => r.items as RulebookSummary[]),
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

function ComingSoon({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <section className="rounded-2xl border-2 border-dashed border-ink/40 bg-white px-6 py-8">
      <div className="flex flex-wrap items-center gap-2">
        <h2 className="text-base font-semibold text-stone-900">{title}</h2>
        <span className="rounded-md bg-cream px-2 py-0.5 text-[10px] font-extrabold uppercase tracking-wide text-ink ring-2 ring-inset ring-ink">Coming soon</span>
      </div>
      <div className="mt-2 max-w-2xl text-sm leading-6 text-stone-500">{children}</div>
    </section>
  );
}

/** Connectors: how steps get into Threadify from outside your code, and where threads and verdicts go. */
export default function Connectors() {
  const navigate = useNavigate();
  const [searchParams] = useSearchParams();
  const requested = searchParams.get('tab');
  const active: ConnectorTab = (tabs as readonly string[]).includes(requested ?? '') ? requested as ConnectorTab : 'opentelemetry';

  useEffect(() => {
    if (!api.isAuthenticated()) navigate('/login');
  }, [navigate]);

  return (
    <WorkspacePage eyebrow="Workspace / Connectors" title="Connectors"
      description="Bring steps in from outside your code, and send threads and verdicts to your own systems.">
      <TabBar label="Connectors" value={active} onChange={tab => navigate(`?tab=${tab}`, { replace: true })} panelId="connectors-panel" className="mb-6"
        items={[
          { value: 'opentelemetry', label: 'OpenTelemetry' },
          { value: 'browser', label: 'Browser' },
          { value: 'webhooks', label: 'Webhooks' },
          { value: 'databases', label: 'Databases' },
          { value: 'outputs', label: 'Outputs' },
        ]} />
      <div id="connectors-panel" role="tabpanel" aria-label="Connectors content">
        {active === 'opentelemetry' && <TraceIngestionTab />}
        {active === 'browser' && <BrowserConnector />}
        {active === 'webhooks' && (
          <ComingSoon title="Webhooks">
            Map events from systems you don&apos;t instrument onto new or existing threads, with signature checks and a delivery log. Connectors record and flag steps; stopping a step still needs the SDK&apos;s <code>waitFor</code>.
          </ComingSoon>
        )}
        {active === 'databases' && (
          <ComingSoon title="Databases">
            Turn database changes into steps, starting with Postgres.
          </ComingSoon>
        )}
        {active === 'outputs' && (
          <ComingSoon title="Outputs">
            Send threads and verdicts to your own database or warehouse, starting with Postgres.
          </ComingSoon>
        )}
      </div>
    </WorkspacePage>
  );
}
