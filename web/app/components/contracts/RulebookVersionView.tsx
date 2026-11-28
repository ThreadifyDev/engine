import { useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { useQuery } from '@tanstack/react-query';
import { CalendarDays, Code2, MousePointerClick, X } from 'lucide-react';
import { api } from '~/lib/api';
import { BrowserActionMappings } from '~/components/contracts/BrowserActionMappings';
import RulebookLifecycle from '~/components/contracts/RulebookLifecycle';
import { codeRules, displayDate, rulebookSteps, ruleTiming, type RulebookVersion, type RulebookVersionsInfo } from '~/components/contracts/rulebook';

/** What the version view needs to show a rulebook's status, imports and reach. */
export type LifecycleProps = { name: string; info?: RulebookVersionsInfo; onChanged: () => Promise<void> };

const severityClass: Record<string, string> = {
  critical: 'bg-red-50 text-red-700 ring-red-100',
  major: 'bg-amber-50 text-amber-800 ring-amber-100',
  minor: 'bg-sky-50 text-sky-700 ring-sky-100',
  warning: 'bg-yellow-50 text-yellow-800 ring-yellow-100',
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
    <dialog ref={dialogRef} aria-labelledby="action-links-sidebar-title" onClose={onClose} className="fixed inset-y-0 right-0 left-auto m-0 ml-auto h-dvh max-h-dvh w-full max-w-xl border-0 border-l border-stone-200 bg-[#f8f8f6] p-0 shadow-2xl backdrop:bg-stone-950/35">
      <div className="flex h-full flex-col">
        <header className="flex items-start justify-between gap-4 border-b border-stone-200 bg-white px-5 py-5 sm:px-6">
          <div>
            <p className="mb-1 text-[11px] font-semibold uppercase tracking-[0.16em] text-emerald-700">{contractName} · Version {version}</p>
            <h2 id="action-links-sidebar-title" className="text-xl font-semibold text-stone-950">Input config</h2>
            <p className="mt-1 text-sm text-stone-500">OTel spans and auto-captured browser actions.</p>
          </div>
          <button type="button" onClick={() => dialogRef.current?.close()} aria-label="Close input config" className="rounded-lg p-2 text-stone-500 hover:bg-stone-100 focus-visible:outline focus-visible:outline-2 focus-visible:outline-emerald-700"><X className="h-5 w-5" /></button>
        </header>
        <div className="min-h-0 flex-1 overflow-y-auto p-4 sm:p-6">
          <BrowserActionMappings contractName={contractName} version={version} steps={steps} />
        </div>
      </div>
    </dialog>, document.body,
  );
}

function CodeRulebookBody({ versionData }: { versionData: RulebookVersion }) {
  const rules = codeRules(versionData);
  return (
    <div className="min-w-0 space-y-5">
      <section aria-labelledby="rules-heading" className="overflow-hidden rounded-2xl border border-stone-200 bg-white shadow-sm shadow-stone-200/40">
        <div className="border-b border-stone-200 px-5 py-4 sm:px-6">
          <h2 id="rules-heading" className="text-sm font-semibold text-stone-900">Rules</h2>
          <p className="mt-1 text-xs text-stone-500">{rules.length} {rules.length === 1 ? 'rule' : 'rules'} in this version.</p>
        </div>
        <ul className="divide-y divide-stone-100">
          {rules.map(rule => (
            <li key={rule.name} className="px-5 py-4 sm:px-6">
              <div className="flex flex-wrap items-center gap-2">
                <span className="text-sm font-semibold text-stone-900">{rule.name}</span>
                <span className={`rounded-md px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide ring-1 ${severityClass[rule.severity] ?? severityClass.info}`}>{rule.severity}</span>
              </div>
              {rule.description && <p className="mt-1 text-sm text-stone-600">{rule.description}</p>}
              <p className="mt-1.5 text-xs text-stone-500">{ruleTiming(rule)}</p>
            </li>
          ))}
        </ul>
      </section>
      <section aria-labelledby="code-heading" className="overflow-hidden rounded-2xl border border-stone-200 bg-white shadow-sm shadow-stone-200/40">
        <div className="flex items-center gap-2 border-b border-stone-200 px-5 py-4 sm:px-6">
          <Code2 className="h-4 w-4 text-stone-500" />
          <h2 id="code-heading" className="text-sm font-semibold text-stone-900">Code</h2>
          <span className="ml-auto rounded-md bg-stone-100 px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-stone-600">Read-only</span>
        </div>
        <pre className="max-h-[32rem] overflow-auto whitespace-pre-wrap break-words bg-stone-950 p-5 font-mono text-xs leading-6 text-stone-100">{versionData?.source ?? ''}</pre>
      </section>
    </div>
  );
}

/** One version of a code rulebook: its rules, code, and lifecycle controls. */
export default function RulebookVersionView({ id, version, lifecycle }: { id: string; version: number; lifecycle?: LifecycleProps }) {
  const [actionLinksOpen, setActionLinksOpen] = useState(false);
  const { data: versionData, isLoading, error } = useQuery({
    queryKey: ['contract', id, 'version', version],
    queryFn: (): Promise<RulebookVersion> => api.getContractVersion(id, String(version)),
    staleTime: 5 * 60 * 1000,
  });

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
    return <div role="alert" className="rounded-xl border border-red-200 bg-white p-6 text-sm text-red-700">{error instanceof Error ? error.message : 'Failed to load this version'}</div>;
  }

  return (
    <>
      <div className="mb-5 flex flex-wrap items-center gap-2 text-xs text-stone-600">
        <span className="inline-flex items-center gap-1.5 rounded-md border border-stone-200 bg-white px-2.5 py-1.5"><CalendarDays className="h-3.5 w-3.5" /> Uploaded {displayDate(versionData?.createdAt)}</span>
        <span className="inline-flex items-center gap-1.5 rounded-md border border-stone-200 bg-white px-2.5 py-1.5">Code rulebook</span>
        {versionData?.contractName && (
          <button type="button" onClick={() => setActionLinksOpen(true)} className="ml-auto inline-flex items-center gap-2 rounded-lg border border-stone-200 bg-white px-3 py-2 text-sm font-medium text-stone-700 shadow-sm hover:bg-stone-50 focus-visible:outline focus-visible:outline-2 focus-visible:outline-emerald-700">
            <MousePointerClick className="h-4 w-4" /> Input config
          </button>
        )}
      </div>

      {lifecycle ? (
        <div className="grid items-start gap-5 lg:grid-cols-[minmax(0,1fr)_280px]">
          <CodeRulebookBody versionData={versionData ?? {}} />
          <RulebookLifecycle id={id} version={version} versionData={versionData ?? {}} {...lifecycle} />
        </div>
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
