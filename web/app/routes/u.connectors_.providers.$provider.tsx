import { useEffect } from 'react';
import { Link, useNavigate, useParams } from 'react-router';
import { ArrowLeft } from 'lucide-react';
import { api } from '~/lib/api';
import WorkspacePage from '~/components/WorkspacePage';
import { NangoConnectorTab } from '~/components/settings/NangoConnectorTab';
import { FusedConnectorTab } from '~/components/settings/FusedConnectorTab';
import { usePermissions } from '~/components/SessionProvider';

const providerMeta: Record<string, { title: string; description: string }> = {
  fused: {
    title: 'Fused',
    description: 'Connect to your organization’s Fused to link threads with third-party services and trigger actions.',
  },
  nango: {
    title: 'Nango',
    description: 'Connect to your organization’s Nango to link threads with third-party services and trigger actions.',
  },
};

export function providerTitle(provider?: string): string {
  if (!provider) return 'Provider';
  return providerMeta[provider.toLowerCase()]?.title ?? provider;
}

export default function ConnectorProviderDetails() {
  const { provider } = useParams();
  const navigate = useNavigate();
  const { can, loading: permsLoading } = usePermissions();

  useEffect(() => {
    if (!api.isAuthenticated()) navigate('/login');
  }, [navigate]);

  const slug = (provider ?? '').toLowerCase();
  const meta = providerMeta[slug] ?? {
    title: provider || 'Provider',
    description: 'External integration provider details.',
  };

  return (
    <WorkspacePage
      eyebrow="Workspace / Connectors / Providers"
      title={meta.title}
      description={meta.description}
      actions={
        <Link
          to="/u/connectors?tab=providers"
          className="inline-flex items-center gap-2 rounded-xl border-2 border-ink bg-white px-3.5 py-2 text-xs font-bold text-ink shadow-sm transition hover:bg-cream"
        >
          <ArrowLeft size={14} aria-hidden="true" />
          Back to Providers
        </Link>
      }
    >
      {permsLoading ? (
        <div role="status" className="h-40 animate-pulse rounded-2xl bg-stone-200">
          <span className="sr-only">Loading provider</span>
        </div>
      ) : slug === 'fused' ? (
        can('fused_connector.read') ? (
          <FusedConnectorTab />
        ) : (
          <p className="rounded-2xl border-[3px] border-ink bg-white px-6 py-10 text-sm text-stone-600">
            You don&apos;t have permission to view Fused connector settings.
          </p>
        )
      ) : slug === 'nango' ? (
        can('nango_connector.read') ? <NangoConnectorTab /> : (
          <p className="rounded-2xl border-[3px] border-ink bg-white px-6 py-10 text-sm text-stone-600">
            You don&apos;t have permission to view Nango connector settings.
          </p>
        )
      ) : (
        <p className="rounded-2xl border-[3px] border-ink bg-white px-6 py-10 text-sm text-stone-600">
          Unknown provider &ldquo;{provider}&rdquo;.
        </p>
      )}
    </WorkspacePage>
  );
}
