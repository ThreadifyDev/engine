import { useEffect } from 'react';
import { Link, useNavigate, useParams, useSearchParams } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { ArrowLeft } from 'lucide-react';
import { api } from '~/lib/api';
import AppLayout from '~/components/AppLayout';
import CodeDiff from '~/components/contracts/CodeDiff';
import { comparedWith, displayDate, displayStatus, statusLabel, type RulebookVersion, type RulebookVersionsInfo } from '~/components/contracts/rulebook';

type ContractVersions = { name?: string; latestVersion?: number; versions?: { version: number; createdAt?: string }[] };

const select = 'w-full rounded-lg border border-stone-200 bg-white px-3 py-2.5 text-sm font-medium text-stone-900 shadow-sm focus-visible:outline focus-visible:outline-2 focus-visible:outline-emerald-700';

function useVersionSource(id: string | undefined, version: number) {
  return useQuery({
    queryKey: ['contract', id, 'version', version],
    queryFn: (): Promise<RulebookVersion> => api.getContractVersion(id!, String(version)),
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

  const { data: contract, isLoading, error } = useQuery({
    queryKey: ['contract', id, 'versions'],
    queryFn: (): Promise<ContractVersions> => api.getContractVersions(id!),
    enabled: !!id && api.isAuthenticated(),
    staleTime: 5 * 60 * 1000,
  });
  const name = contract?.name;
  const { data: info } = useQuery({
    queryKey: ['rulebook', name, 'versions'],
    queryFn: () => api.getRulebookVersions(name!) as Promise<RulebookVersionsInfo>,
    enabled: !!name && api.isAuthenticated(),
    staleTime: 30 * 1000,
  });

  const versions = (contract?.versions ?? []).map(v => v.version).sort((a, b) => b - a);
  const latest = contract?.latestVersion || versions[0] || 0;
  const to = Number(params.get('to')) || latest;
  const from = Number(params.get('from')) || comparedWith(versions, to);
  const older = useVersionSource(id, from);
  const newer = useVersionSource(id, to);

  const label = (version: number) => {
    const meta = contract?.versions?.find(v => v.version === version);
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
      <div className="min-h-screen bg-[#f8f8f6] px-4 py-7 sm:px-7 sm:py-10 lg:px-10">
        <div className="mx-auto max-w-7xl">
          <Link to={`/u/rulebooks/${id}/versions/${to}`} className="mb-8 inline-flex items-center gap-2 text-sm font-medium text-stone-500 hover:text-stone-900 focus-visible:outline focus-visible:outline-2 focus-visible:outline-emerald-700">
            <ArrowLeft className="h-4 w-4" /> {name ?? 'Rulebook'}
          </Link>
          <header className="mb-6">
            <p className="mb-2 text-[11px] font-semibold uppercase tracking-[0.18em] text-emerald-700">{name ?? 'Rulebook'}</p>
            <h1 className="text-3xl font-semibold tracking-tight text-stone-950 sm:text-4xl">Compare versions</h1>
          </header>

          {isLoading ? (
            <div role="status" className="h-72 animate-pulse rounded-2xl bg-stone-200"><span className="sr-only">Loading versions</span></div>
          ) : failed ? (
            <p role="alert" className="rounded-xl border border-red-200 bg-white p-6 text-sm text-red-700">{failed instanceof Error ? failed.message : 'Could not load these versions.'}</p>
          ) : versions.length < 2 ? (
            <p className="rounded-2xl border border-stone-200 bg-white px-6 py-10 text-sm text-stone-500">This rulebook has one version, so there&apos;s nothing to compare yet.</p>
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
