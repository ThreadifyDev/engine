import { lazy, Suspense } from 'react';
import RuleList from './RuleList';
import { Link, useSearchParams } from 'react-router';
import { useQueries, useQuery } from '@tanstack/react-query';
import { ArrowDownToLine, BarChart2, BookOpen, Code2 } from 'lucide-react';
import { api } from '~/lib/api';
import { graphqlClient } from '~/lib/graphql';
import { TabBar } from '~/components/TabBar';
import RulebookLifecycle from '~/components/rulebooks/RulebookLifecycle';
import RulebookResults from '~/components/rulebooks/RulebookResults';
import {
  codeRules, defaultVersion, displayDate, displayStatus, findRuleLine, rulebookLink,
  type RulebookImport, type RulebookVersion, type RulebookVersionsInfo,
} from '~/components/rulebooks/rulebook';
import { actorIds, actorName, importedVersion, versionTab, type VersionTab } from '~/components/rulebooks/results';

const RulebookEditor = lazy(() => import('~/components/RulebookEditor'));

/** What the version view needs to show a rulebook's status, imports and reach. */
export type LifecycleProps = {
  name: string;
  info?: RulebookVersionsInfo;
  onChanged: () => Promise<void>;
  canManage?: boolean;
  onOpenDeprecate?: () => void;
};

/** One imported rulebook's rules at the version this one runs, read-only. */
function ImportedRulebook({ item, info, loading, failed }: { item: RulebookImport; info?: RulebookVersionsInfo; loading: boolean; failed?: string }) {
  const target = importedVersion(item, info);
  const versionData = target.version ? info?.versions.find(entry => entry.version === target.version) : undefined;
  const rules = codeRules(versionData);
  const nested = versionData?.imports ?? [];
  return (
    <div className="border-t border-stone-200 first:border-t-0">
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1 bg-stone-50 px-5 py-3 sm:px-6">
        <ArrowDownToLine className="h-3.5 w-3.5 text-stone-400" aria-hidden="true" />
        <Link to={rulebookLink(item.name, target.version)} className="break-all text-sm font-semibold text-stone-800 underline-offset-2 hover:underline focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark">{item.name}</Link>
        <span className="text-xs text-stone-500">{loading ? 'loading…' : target.label}</span>
      </div>
      {loading ? (
        <div role="status" className="px-5 py-4 sm:px-6"><div className="h-10 animate-pulse rounded-lg bg-stone-100" /><span className="sr-only">Loading {item.name}</span></div>
      ) : failed ? (
        <p role="alert" className="px-5 py-4 text-sm text-red-700 sm:px-6">Couldn&apos;t load {item.name}: {failed}</p>
      ) : !target.version ? (
        <p className="px-5 py-4 text-sm text-stone-500 sm:px-6">{item.name} has no live version yet. Threads can&apos;t run on this version until it has one.</p>
      ) : !versionData ? (
        <p className="px-5 py-4 text-sm text-stone-500 sm:px-6">Version {target.version} of {item.name} isn&apos;t available.</p>
      ) : (
        <>
          {rules.length ? <RuleList rules={rules} muted sourceLinkFor={ruleName => rulebookLink(item.name, target.version, ruleName)} /> : <p className="px-5 py-4 text-sm text-stone-500 sm:px-6">This version has no rules.</p>}
          {nested.length > 0 && (
            <p className="border-t border-stone-100 px-5 py-3 text-xs text-stone-500 sm:px-6">
              It imports {nested.map((child, index) => (
                <span key={child.name}>{index > 0 && ', '}<Link to={rulebookLink(child.name, child.version)} className="font-medium text-stone-700 underline underline-offset-2">{child.name}</Link></span>
              ))} too, and those rules run as well.
            </p>
          )}
        </>
      )}
    </div>
  );
}

function ImportedRules({ imports }: { imports: RulebookImport[] }) {
  const results = useQueries({
    queries: imports.map(item => ({
      queryKey: ['rulebook', item.name, 'versions'],
      queryFn: () => graphqlClient.getRulebookVersions({ name: item.name }),
      enabled: api.isAuthenticated(),
      staleTime: 30 * 1000,
    })),
  });
  return (
    <section aria-labelledby="imported-heading" className="overflow-hidden rounded-xl border border-stone-200 bg-white">
      <div className="flex flex-wrap items-start gap-2 border-b border-stone-200 px-5 py-4 sm:px-6">
        <div className="min-w-0">
          <h2 id="imported-heading" className="font-sans text-sm font-bold text-ink">Imported rules</h2>
          <p className="mt-1 text-xs text-stone-500">These run on every thread alongside the rules above. Change them in their own rulebook.</p>
        </div>
        <span className="ml-auto rounded-md bg-cream px-2 py-0.5 text-[10px] font-extrabold uppercase tracking-wide text-ink ring-2 ring-inset ring-ink">Read-only</span>
      </div>
      {imports.map((item, index) => (
        <ImportedRulebook key={item.name} item={item} info={results[index]?.data}
          loading={results[index]?.isLoading ?? false}
          failed={results[index]?.error instanceof Error ? results[index].error.message : undefined} />
      ))}
    </section>
  );
}

function CodeRulebookBody({ versionData }: { versionData: RulebookVersion }) {
  const rules = codeRules(versionData);
  const imports = versionData.imports ?? [];
  return (
    <div className="min-w-0 space-y-5">
      <section aria-label="Rules in this version" className="overflow-hidden rounded-xl border border-stone-200 bg-white">
        {rules.length ? <RuleList rules={rules} expandable sourceLinkFor={ruleName => `?tab=source&rule=${encodeURIComponent(ruleName)}`} /> : (
          <p className="px-5 py-4 text-sm text-stone-500">This version has no local rules.</p>
        )}
      </section>
      {imports.length > 0 && <ImportedRules imports={imports} />}
    </div>
  );
}

function RulebookSource({ versionData, uploadedBy, sharedFromOtherTeam, highlightRule }: {
  versionData: RulebookVersion;
  uploadedBy?: string | null;
  sharedFromOtherTeam?: boolean;
  highlightRule?: string;
}) {
  const highlightLine = findRuleLine(versionData.source, highlightRule);
  return (
    <section aria-label="Rulebook source" className="min-w-0 space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <p className="text-sm font-semibold text-ink [overflow-wrap:anywhere]">
          Uploaded {displayDate(versionData.createdAt)}{uploadedBy && ` by ${uploadedBy}`}
        </p>
        {highlightRule && highlightLine && (
          <span className="inline-flex items-center gap-1.5 rounded-md border border-amber-400 bg-amber-100 px-2 py-0.5 text-xs font-bold text-amber-950">
            {highlightRule} · line {highlightLine}
          </span>
        )}
      </div>
      <p className="text-sm text-stone-600">
        {sharedFromOtherTeam
          ? 'This shared rulebook is read-only. You can import it into your team’s rulebooks.'
          : 'Read-only. Edit the code in your repository and upload it to create a new version.'}
      </p>
      {versionData.source ? (
        <div className="overflow-hidden rounded-xl border border-stone-200">
          <Suspense fallback={<p role="status" className="p-4 text-sm">Loading source…</p>}>
            <RulebookEditor value={versionData.source} readOnly appearance="soft" height="min(60vh, 36rem)" highlightLine={highlightLine} onChange={() => {}} />
          </Suspense>
        </div>
      ) : <p className="text-sm text-stone-500">No source available.</p>}
    </section>
  );
}

function VersionTabs({ current, count, showResults }: { current: VersionTab; count: number; showResults: boolean }) {
  const [, setSearchParams] = useSearchParams();
  const selectTab = (key: VersionTab) => {
    setSearchParams(
      prev => {
        const next = new URLSearchParams(prev);
        if (key === 'rules') next.delete('tab');
        else next.set('tab', key);
        if (key !== 'results') next.delete('days');
        if (key !== 'source') next.delete('rule');
        return next;
      },
      { replace: true },
    );
  };
  const items = [
    {
      value: 'rules' as VersionTab,
      text: `Rules (${count})`,
      label: (
        <>
          <BookOpen className="h-4 w-4" aria-hidden="true" />
          <span>Rules</span>
          <span className="rounded-full bg-white/80 px-1.5 py-0.5 text-xs font-bold tabular-nums text-ink ring-1 ring-ink/30">
            {count}
          </span>
        </>
      ),
    },
    ...(showResults
      ? [
          {
            value: 'results' as VersionTab,
            text: 'Results',
            label: (
              <>
                <BarChart2 className="h-4 w-4" aria-hidden="true" />
                <span>Results</span>
              </>
            ),
          },
        ]
      : []),
    {
      value: 'source' as VersionTab,
      text: 'Source',
      label: (
        <>
          <Code2 className="h-4 w-4" aria-hidden="true" />
          <span>Source</span>
        </>
      ),
    },
  ];
  return (
    <TabBar
      label="Version views"
      value={current}
      onChange={selectTab}
      panelId="rulebook-version-panel"
      className="mb-6 sm:!w-fit"
      selectOnMobile
      items={items}
    />
  );
}

/** One version of a code rulebook: its rules, code, and lifecycle controls. */
export default function RulebookVersionView({ id, version, lifecycle, sharedFromOtherTeam }: {
  id: string; version: number; lifecycle?: LifecycleProps; sharedFromOtherTeam?: boolean;
}) {
  const { data: versionData, isLoading, error } = useQuery({
    queryKey: ['rulebook', id, 'version', version],
    queryFn: (): Promise<RulebookVersion> => graphqlClient.getRulebookVersion({ id, version }).then(res => res.version),
    staleTime: 5 * 60 * 1000,
  });
  const [searchParams] = useSearchParams();
  const highlightRule = searchParams.get('rule') || undefined;
  const requested = versionTab(searchParams.get('tab') ?? (highlightRule ? 'source' : null));
  const tab = requested === 'results' && !lifecycle ? 'rules' : requested;
  const ids = actorIds(versionData?.createdBy, versionData?.publishedBy);
  // Team members and service accounts, by ID; a missing name falls back to a short ID.
  const { data: actors } = useQuery({
    queryKey: ['resolveActors', ids],
    queryFn: () => graphqlClient.resolveActors(ids),
    enabled: ids.length > 0 && api.isAuthenticated(),
    staleTime: 10 * 60 * 1000,
  });
  const uploadedBy = actorName(versionData?.createdBy, actors);
  const publishedBy = actorName(versionData?.publishedBy, actors);

  if (isLoading) {
    return (
      <div role="status" className="space-y-4">
        <div className="h-24 animate-pulse rounded-2xl bg-stone-200" />
        <div className="h-96 animate-pulse rounded-2xl bg-stone-200" />
        <span className="sr-only">Loading version {version}</span>
      </div>
    );
  }
  if (error) {
    return <div role="alert" className="rounded-xl border-2 border-ink bg-white p-6 text-sm text-red-700">{error instanceof Error ? error.message : 'Failed to load this version'}</div>;
  }

  const data = versionData ?? {};
  return (
    <>
      <VersionTabs current={tab} count={codeRules(data).length} showResults={Boolean(lifecycle)} />
      <div id="rulebook-version-panel" role="tabpanel" aria-label="Rulebook version content" className={lifecycle ? 'grid items-start gap-5 lg:grid-cols-[minmax(0,1fr)_280px]' : undefined}>
        {tab === 'results' && lifecycle ? (
          <RulebookResults name={lifecycle.name} version={version}
            status={displayStatus(version, data.status, lifecycle.info)} defaultVersion={defaultVersion(lifecycle.info)} />
        ) : tab === 'source' ? (
          <RulebookSource versionData={data} uploadedBy={uploadedBy} sharedFromOtherTeam={sharedFromOtherTeam} highlightRule={highlightRule} />
        ) : (
          <CodeRulebookBody versionData={data} />
        )}
        {lifecycle && <RulebookLifecycle id={id} version={version} versionData={data} publishedBy={publishedBy} {...lifecycle} />}
      </div>
    </>
  );
}
