import { useEffect } from 'react';
import { Link, useNavigate, useSearchParams } from 'react-router';
import { ArrowLeft } from 'lucide-react';
import { api } from '~/lib/api';
import WorkspacePage from '~/components/WorkspacePage';
import { WebhookHandlersTab } from '~/components/settings/WebhookHandlersTab';
import { usePermissions } from '~/components/SessionProvider';

/** Inbound webhook handlers, on their own page under Connectors. */
export default function InboundWebhooks() {
  const navigate = useNavigate();
  const [searchParams] = useSearchParams();
  const { can, loading: permsLoading } = usePermissions();
  const canView = can('fused_connector.read') || can('nango_connector.read') || can('rulebook.read.*');

  useEffect(() => {
    if (!api.isAuthenticated()) navigate('/login');
  }, [navigate]);

  return (
    <WorkspacePage
      eyebrow="Workspace / Connectors"
      title="Inbound webhooks"
      description="How connected providers reach Threadify and route events onto threads."
      actions={
        <Link
          to="/u/connectors?tab=providers"
          className="inline-flex items-center gap-2 rounded-xl border-2 border-ink bg-white px-3.5 py-2 text-xs font-bold text-ink shadow-sm transition hover:bg-cream"
        >
          <ArrowLeft size={14} aria-hidden="true" />
          Back to Connectors
        </Link>
      }
    >
      {permsLoading ? (
        <div role="status" className="h-40 animate-pulse rounded-2xl bg-stone-200">
          <span className="sr-only">Loading webhooks</span>
        </div>
      ) : canView ? (
        <WebhookHandlersTab initialTeam={searchParams.get('team') ?? undefined} />
      ) : (
        <p className="rounded-2xl border-[3px] border-ink bg-white px-6 py-10 text-sm text-stone-600">
          You don&apos;t have permission to view inbound webhooks.
        </p>
      )}
    </WorkspacePage>
  );
}
