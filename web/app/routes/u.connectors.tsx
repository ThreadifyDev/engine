import { useEffect } from 'react';
import { useLocation, useNavigate, useSearchParams } from 'react-router';
import { api } from '~/lib/api';
import WorkspacePage from '~/components/WorkspacePage';
import { TabBar } from '~/components/TabBar';
import { ConnectorProvidersTab } from '~/components/settings/ConnectorProvidersTab';
import BrowserSetupGuide from '~/components/connectors/BrowserSetupGuide';
import OpenTelemetrySetupGuide from '~/components/connectors/OpenTelemetrySetupGuide';
import { usePermissions } from '~/components/SessionProvider';

const tabs = ['opentelemetry', 'browser', 'providers'] as const;
type ConnectorTab = typeof tabs[number];

/** Connectors: how steps get into Threadify from outside your code. */
export default function Connectors() {
  const navigate = useNavigate();
  const location = useLocation();
  const [searchParams] = useSearchParams();
  const { can, loading: permsLoading } = usePermissions();
  // OpenTelemetry runs as a standalone local binary (threadify-otel); this tab shows install & setup guidance.
  const canOTel = true;
  // Browser steps are declared in code, so this tab is setup guidance anyone here can read.
  const canBrowser = true;
  const canProviders = can('fused_connector.read') || can('nango_connector.read');
  const canWebhooks = can('fused_connector.read') || can('nango_connector.read') || can('rulebook.read.*');
  const visibleTabs = [
    ...(canOTel ? [{ value: 'opentelemetry' as const, label: 'OpenTelemetry', shortLabel: 'OTel' }] : []),
    ...(canBrowser ? [{ value: 'browser' as const, label: 'Browser' }] : []),
    // Providers lists external provider connections and links to the inbound webhooks page.
    ...((canProviders || canWebhooks) ? [{ value: 'providers' as const, label: 'Providers' }] : []),
  ];
  const hasOAuthReturn = Boolean((searchParams.get('code') || searchParams.get('error')) && searchParams.get('state'));
  const requested = searchParams.get('tab');
  // Legacy ?tab=webhooks bookmarks redirect to the inbound webhooks page below.
  const normalizedRequested = requested === 'webhooks' ? 'providers' : requested;
  const active: ConnectorTab | null =
    visibleTabs.find(t => t.value === normalizedRequested)?.value ?? visibleTabs[0]?.value ?? null;

  useEffect(() => {
    if (!api.isAuthenticated()) navigate('/login');
  }, [navigate]);

  // Preserve bookmarks and OAuth callbacks aimed at `/u/connectors?tab=fused`, `?tab=webhooks`, or `/u/connectors?code=...&state=...`.
  useEffect(() => {
    if (hasOAuthReturn) {
      navigate(`/u/connectors/providers/fused${location.search}`, { replace: true });
      return;
    }
    if (requested === 'fused') {
      const team = searchParams.get('team');
      navigate(`/u/connectors/providers/fused${team ? `?team=${encodeURIComponent(team)}` : ''}`, { replace: true });
      return;
    }
    if (requested === 'webhooks') {
      navigate('/u/connectors/webhooks', { replace: true });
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
            {active === 'opentelemetry' && <OpenTelemetrySetupGuide />}
            {active === 'browser' && <BrowserSetupGuide />}
            {active === 'providers' && (
              <ConnectorProvidersTab showProviders={canProviders} showWebhooks={canWebhooks} />
            )}
          </div>
        </>
      )}
    </WorkspacePage>
  );
}
