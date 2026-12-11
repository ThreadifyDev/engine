import { useEffect } from 'react';
import { Link, useNavigate, useParams, useSearchParams } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { ArrowLeft } from 'lucide-react';
import { api } from '~/lib/api';
import { graphqlClient } from '~/lib/graphql';
import AppLayout from '~/components/AppLayout';
import CodeDiff from '~/components/rulebooks/CodeDiff';
import { comparedWith, displayDate, displayStatus, statusLabel, type RulebookVersion } from '~/components/rulebooks/rulebook';

type RulebookVersions = { name?: string; latestVersion?: number; versions?: { version: number; createdAt?: string }[] };

const select = 'w-full rounded-lg border-2 border-ink bg-white px-3 py-2.5 text-sm font-medium text-stone-900 shadow-sm focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark';

function useVersionSource(id: string | undefined, version: number) {
  return useQuery({
    queryKey: ['rulebook', id, 'version', version],
    queryFn: (): Promise<RulebookVersion> => graphqlClient.getRulebookVersion({ id: id!, version }).then(res => res.version),
    enabled: !!id && version > 0 && api.isAuthenticated(),
    staleTime: 5 * 60 * 1000,
  });
}

/** Two versions of a rulebook's code side by side, with what changed between them. */
export default function CompareVersions() {
  const navigate = useNavigate();
  const { id } = useParams();
  const [params, setParams] = useSearchParams();

  useEffect(() => {
    if (!api.isAuthenticated()) navigate('/login');
  }, [navigate]);

  const { data: rulebook, isLoading, error } = useQuery({
    queryKey: ['rulebook', id, 'versions'],
    queryFn: (): Promise<RulebookVersions> => graphqlClient.getRulebookVersions({ id: id! }, { light: true })
      .then(info => ({ ...info.rulebook, versions: info.versions as { version: number; createdAt?: string }[] })),
    enabled: !!id && api.isAuthenticated(),
    staleTime: 5 * 60 * 1000,
  });
  const name = rulebook?.name;
  const { data: info } = useQuery({
    queryKey: ['rulebook', name, 'versions'],
    queryFn: () => graphqlClient.getRulebookVersions({ name: name! }),
    enabled: !!name && api.isAuthenticated(),
    staleTime: 30 * 1000,
  });

  const versions = (rulebook?.versions ?? []).map(v => v.version).sort((a, b) => b - a);
  const latest = rulebook?.latestVersion || versions[0] || 0;
  const to = Number(params.get('to')) || latest;
  const from = Number(params.get('from')) || comparedWith(versions, to);
  const older = useVersionSource(id, from);
  const newer = useVersionSource(id, to);

  const label = (version: number) => {
    const meta = rulebook?.versions?.find(v => v.version === version);
    const found = info?.versions.find(v => v.version === version);
    const status = found ? ` · ${statusLabel(displayStatus(version, found.status, info))}` : '';
    return `Version ${version}${status}${meta?.createdAt ? ` · ${displayDate(meta.createdAt)}` : ''}`;
  };
  const choose = (key: 'from' | 'to') => (event: React.ChangeEvent<HTMLSelectElement>) => {
    setParams({ from: String(key === 'from' ? event.target.value : from), to: String(key === 'to' ? event.target.value : to) }, { replace: true });
  };
  const text = (v?: RulebookVersion) => v?.source ?? v?.content ?? '';
  const failed = error ?? older.error ?? newer.error;

  return (
    <AppLayout>
      <div className="min-h-screen bg-cream px-4 py-7 sm:px-7 sm:py-10 lg:px-10">
        <div className="mx-auto max-w-7xl">
          <Link to={`/u/rulebooks/${id}/versions/${to}`} className="mb-8 inline-flex items-center gap-2 text-sm font-medium text-stone-500 hover:text-stone-900 focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark">
            <ArrowLeft className="h-4 w-4" /> {name ?? 'Rulebook'}
          </Link>
          <header className="mb-6">
            <p className="eyebrow mb-4">{name ?? 'Rulebook'}</p>
            <h1 className="text-4xl leading-[1.05] text-ink sm:text-5xl">Compare versions</h1>
          </header>

          {isLoading ? (
            <div role="status" className="h-72 animate-pulse rounded-2xl bg-stone-200"><span className="sr-only">Loading versions</span></div>
          ) : failed ? (
            <p role="alert" className="rounded-xl border-2 border-ink bg-white p-6 text-sm text-red-700">{failed instanceof Error ? failed.message : 'Could not load these versions.'}</p>
          ) : versions.length < 2 ? (
            <p className="rounded-2xl border-[3px] border-ink bg-white px-6 py-10 text-sm text-stone-500">This rulebook has one version, so there&apos;s nothing to compare yet.</p>
          ) : (
            <div className="space-y-5">
              <div className="grid gap-3 sm:grid-cols-2">
                <label className="text-xs font-semibold text-stone-700">
                  Older
                  <select className={`${select} mt-1.5`} value={from} onChange={choose('from')}>
                    {versions.map(v => <option key={v} value={v}>{label(v)}</option>)}
                  </select>
                </label>
                <label className="text-xs font-semibold text-stone-700">
                  Newer
                  <select className={`${select} mt-1.5`} value={to} onChange={choose('to')}>
                    {versions.map(v => <option key={v} value={v}>{label(v)}</option>)}
                  </select>
                </label>
              </div>
              {from === to && <p className="text-sm text-stone-500">Pick two different versions to see what changed.</p>}
              {older.isLoading || newer.isLoading ? (
                <div role="status" className="h-96 animate-pulse rounded-xl bg-stone-200"><span className="sr-only">Loading code</span></div>
              ) : (
                <CodeDiff oldText={text(older.data)} newText={text(newer.data)} oldLabel={`Version ${from}`} newLabel={`Version ${to}`} />
              )}
            </div>
          )}
        </div>
      </div>
    </AppLayout>
  );
}
