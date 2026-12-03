import { useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { Link, useSearchParams } from 'react-router';
import { useQueries, useQuery } from '@tanstack/react-query';
import { ArrowDownToLine, CalendarDays, Code2, MousePointerClick, X } from 'lucide-react';
import { api } from '~/lib/api';
import { graphqlClient } from '~/lib/graphql';
import { BrowserActionMappings } from '~/components/contracts/BrowserActionMappings';
import RulebookLifecycle from '~/components/contracts/RulebookLifecycle';
import RulebookResults from '~/components/contracts/RulebookResults';
import {
  codeRules, defaultVersion, displayDate, displayStatus, rulebookLink, rulebookSteps, ruleTiming,
  type CodeRule, type RulebookImport, type RulebookVersion, type RulebookVersionsInfo,
} from '~/components/contracts/rulebook';
import { actorIds, actorName, importedVersion, versionTab, type VersionTab } from '~/components/contracts/results';
import { usePermissions } from '~/components/SessionProvider';

/** What the version view needs to show a rulebook's status, imports and reach. */
export type LifecycleProps = { name: string; info?: RulebookVersionsInfo; onChanged: () => Promise<void> };

const severityClass: Record<string, string> = {
  critical: 'bg-red-200 text-ink ring-ink ring-2 ring-inset',
  major: 'bg-amber-200 text-ink ring-ink ring-2 ring-inset',
  minor: 'bg-sky-200 text-ink ring-ink ring-2 ring-inset',
  warning: 'bg-yellow-200 text-ink ring-ink ring-2 ring-inset',
  info: 'bg-stone-100 text-stone-600 ring-stone-200',
};

function ActionLinksSidebar({ contractName, version, steps, onClose }: { contractName: string; version: number; steps: string[]; onClose: () => void }) {
  const dialogRef = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const dialog = dialogRef.current;
    dialog?.showModal();
    return () => { if (dialog?.open) dialog.close(); };
  }, []);
  return createPortal(
    <dialog ref={dialogRef} aria-labelledby="action-links-sidebar-title" onClose={onClose} className="fixed inset-y-0 right-0 left-auto m-0 ml-auto h-dvh max-h-dvh w-full max-w-xl border-0 border-l-[3px] border-ink bg-cream p-0 backdrop:bg-stone-950/35">
      <div className="flex h-full flex-col">
        <header className="flex items-start justify-between gap-4 border-b border-stone-200 bg-white px-5 py-5 sm:px-6">
          <div>
            <p className="eyebrow mb-1">{contractName} · Version {version}</p>
            <h2 id="action-links-sidebar-title" className="text-xl font-semibold text-stone-950">Input config</h2>
            <p className="mt-1 text-sm text-stone-500">OTel spans and auto-captured browser actions.</p>
          </div>
          <button type="button" onClick={() => dialogRef.current?.close()} aria-label="Close input config" className="rounded-lg p-2 text-stone-500 hover:bg-stone-100 focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark"><X className="h-5 w-5" /></button>
        </header>
        <div className="min-h-0 flex-1 overflow-y-auto p-4 sm:p-6">
          <BrowserActionMappings contractName={contractName} version={version} steps={steps} />
        </div>
      </div>
    </dialog>, document.body,
  );
}

function RuleList({ rules, muted = false }: { rules: CodeRule[]; muted?: boolean }) {
  return (
    <ul className="divide-y divide-stone-100">
      {rules.map(rule => (
        <li key={rule.name} className="px-5 py-4 sm:px-6">
          <div className="flex flex-wrap items-center gap-2">
            <span className={`break-all text-sm font-semibold ${muted ? 'text-stone-700' : 'text-stone-900'}`}>{rule.name}</span>
            <span className={`rounded-md px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide ring-1 ${severityClass[rule.severity] ?? severityClass.info}`}>{rule.severity}</span>
          </div>
          {rule.description && <p className="mt-1 text-sm text-stone-600">{rule.description}</p>}
          <p className="mt-1.5 text-xs text-stone-500">{ruleTiming(rule)}</p>
        </li>
      ))}
    </ul>
  );
}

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
          {rules.length ? <RuleList rules={rules} muted /> : <p className="px-5 py-4 text-sm text-stone-500 sm:px-6">This version has no rules.</p>}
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
    <section aria-labelledby="imported-heading" className="overflow-hidden rounded-2xl border-2 border-dashed border-ink/40 bg-white">
      <div className="flex flex-wrap items-start gap-2 border-b border-stone-200 px-5 py-4 sm:px-6">
        <div className="min-w-0">
          <h2 id="imported-heading" className="text-sm font-semibold text-stone-900">Imported rules</h2>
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
      <section aria-labelledby="rules-heading" className="overflow-hidden rounded-2xl border-[3px] border-ink bg-white shadow-md">
        <div className="border-b border-stone-200 px-5 py-4 sm:px-6">
          <h2 id="rules-heading" className="text-sm font-semibold text-stone-900">Rules</h2>
          <p className="mt-1 text-xs text-stone-500">
            {rules.length} {rules.length === 1 ? 'rule' : 'rules'} in this version
            {imports.length > 0 && `, plus the rules of ${imports.length} imported ${imports.length === 1 ? 'rulebook' : 'rulebooks'} below`}.
          </p>
        </div>
        <RuleList rules={rules} />
      </section>
      {imports.length > 0 && <ImportedRules imports={imports} />}
      <section aria-labelledby="code-heading" className="overflow-hidden rounded-2xl border-[3px] border-ink bg-white shadow-md">
        <div className="flex items-center gap-2 border-b border-stone-200 px-5 py-4 sm:px-6">
          <Code2 className="h-4 w-4 text-stone-500" />
          <h2 id="code-heading" className="text-sm font-semibold text-stone-900">Code</h2>
          <span className="ml-auto rounded-md bg-cream px-2 py-0.5 text-[10px] font-extrabold uppercase tracking-wide text-ink ring-2 ring-inset ring-ink">Read-only</span>
        </div>
        <pre className="max-h-[32rem] overflow-auto whitespace-pre-wrap break-words bg-ink p-5 font-mono text-xs leading-6 text-cream">{versionData?.source ?? ''}</pre>
      </section>
    </div>
  );
}

const tabs: { key: VersionTab; label: string }[] = [{ key: 'rules', label: 'Rules' }, { key: 'results', label: 'Results' }];

/** Rules and Results, as links so each view has its own URL. */
function VersionTabs({ current }: { current: VersionTab }) {
  const [searchParams] = useSearchParams();
  const hrefFor = (key: VersionTab) => {
    const next = new URLSearchParams(searchParams);
    if (key === 'rules') { next.delete('tab'); next.delete('days'); } else next.set('tab', key);
    const query = next.toString();
    return query ? `?${query}` : '?';
  };
  return (
    <nav aria-label="Version views" className="scrollbar-hide mb-5 flex w-fit max-w-full gap-1 overflow-x-auto rounded-2xl border-[3px] border-ink bg-white p-1.5 shadow-md">
      {tabs.map(tab => (
        <Link key={tab.key} to={hrefFor(tab.key)} replace aria-current={current === tab.key ? 'page' : undefined}
          className={`shrink-0 whitespace-nowrap rounded-xl border-[2.5px] px-4 py-1.5 text-sm font-extrabold focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark ${current === tab.key ? 'border-ink bg-sun text-ink shadow-sm' : 'border-transparent text-stone-600 hover:border-ink hover:bg-cream hover:text-ink'}`}>
          {tab.label}
        </Link>
      ))}
    </nav>
  );
}

/** One version of a code rulebook: its rules, code, and lifecycle controls. */
export default function RulebookVersionView({ id, version, lifecycle }: { id: string; version: number; lifecycle?: LifecycleProps }) {
  const { can } = usePermissions();
  const canReadMappings = can('action_mappings.read');
  const [actionLinksOpen, setActionLinksOpen] = useState(false);
  const { data: versionData, isLoading, error } = useQuery({
    queryKey: ['contract', id, 'version', version],
    queryFn: (): Promise<RulebookVersion> => graphqlClient.getRulebookVersion({ id, version }).then(res => res.version),
    staleTime: 5 * 60 * 1000,
  });
  const [searchParams] = useSearchParams();
  const tab = lifecycle ? versionTab(searchParams.get('tab')) : 'rules';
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

  return (
    <>
      <div className="mb-5 flex flex-wrap items-center gap-2 text-xs text-stone-600">
        <span className="inline-flex items-center gap-1.5 rounded-md border-2 border-ink bg-white px-2.5 py-1.5"><CalendarDays className="h-3.5 w-3.5" aria-hidden="true" /> Uploaded {displayDate(versionData?.createdAt)}{uploadedBy && <> by <span className="font-medium text-stone-800">{uploadedBy}</span></>}</span>
        <span className="inline-flex items-center gap-1.5 rounded-md border-2 border-ink bg-white px-2.5 py-1.5">Code rulebook</span>
        {canReadMappings && versionData?.contractName && (
          <button type="button" onClick={() => setActionLinksOpen(true)} className="ml-auto inline-flex items-center gap-2 rounded-lg border-2 border-ink bg-white px-3 py-2 text-sm font-extrabold text-ink shadow-sm hover:bg-stone-50 focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark press">
            <MousePointerClick className="h-4 w-4" /> Input config
          </button>
        )}
      </div>

      {lifecycle ? (
        <>
          <VersionTabs current={tab} />
          <div className="grid items-start gap-5 lg:grid-cols-[minmax(0,1fr)_280px]">
            {tab === 'results'
              ? <RulebookResults name={lifecycle.name} version={version}
                  status={displayStatus(version, versionData?.status, lifecycle.info)} defaultVersion={defaultVersion(lifecycle.info)} />
              : <CodeRulebookBody versionData={versionData ?? {}} />}
            <RulebookLifecycle id={id} version={version} versionData={versionData ?? {}} publishedBy={publishedBy} {...lifecycle} />
          </div>
        </>
      ) : (
        <CodeRulebookBody versionData={versionData ?? {}} />
      )}

      {actionLinksOpen && versionData?.contractName && <ActionLinksSidebar
        contractName={versionData.contractName}
        version={version}
        steps={rulebookSteps(versionData)}
        onClose={() => setActionLinksOpen(false)} />}
    </>
  );
}
