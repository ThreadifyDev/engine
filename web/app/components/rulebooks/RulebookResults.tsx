import { Link, useSearchParams } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { AlertTriangle, CheckCircle2, Clock3, ShieldCheck } from 'lucide-react';
import { api } from '~/lib/api';
import { graphqlClient } from '~/lib/graphql';
import type { DisplayStatus } from '~/components/rulebooks/rulebook';
import {
  RESULT_WINDOWS, noThreadsReason, resultParts, resultWindow, resultsHeadline, threadName, timeAgo,
  type ResultPart, type RulebookResults as Results,
} from '~/components/rulebooks/results';

const card = 'rounded-xl border border-stone-200 bg-white text-sm text-stone-700';
const focus = 'focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark';

// Status colours: a broken rule is critical, a clean thread is good, a running one is undecided.
const partStyle: Record<ResultPart['key'], { bar: string; icon: typeof AlertTriangle; iconClass: string }> = {
  violated: { bar: 'bg-coral', icon: AlertTriangle, iconClass: 'text-red-600' },
  clean: { bar: 'bg-pitch', icon: CheckCircle2, iconClass: 'text-pitch-dark' },
  running: { bar: 'bg-stone-300', icon: Clock3, iconClass: 'text-stone-500' },
};

const severityClass: Record<string, string> = {
  critical: 'bg-red-200 text-ink ring-ink ring-2 ring-inset',
  major: 'bg-amber-200 text-ink ring-ink ring-2 ring-inset',
  minor: 'bg-sky-200 text-ink ring-ink ring-2 ring-inset',
  warning: 'bg-yellow-200 text-ink ring-ink ring-2 ring-inset',
  info: 'bg-stone-100 text-stone-600 ring-stone-200',
};

function Severity({ value }: { value?: string }) {
  if (!value) return null;
  return <span className={`rounded-md px-2 py-0.5 text-[10px] font-extrabold uppercase tracking-wide ${severityClass[value] ?? severityClass.info}`}>{value}</span>;
}

/** One whole split into three parts: a thin bar, with the numbers in the legend below it. */
function Breakdown({ results }: { results: Results }) {
  const parts = resultParts(results.threads);
  const shown = parts.filter(part => part.count > 0);
  const summary = parts.map(part => `${part.label}: ${part.count} (${part.percent}%)`).join(', ');
  return (
    <div>
      <div role="img" aria-label={summary} className="flex h-2 w-full gap-[2px] overflow-hidden rounded-full bg-stone-100">
        {shown.map(part => (
          <div key={part.key} title={`${part.label}: ${part.count.toLocaleString()} (${part.percent}%)`}
            className={`h-full first:rounded-l-full last:rounded-r-full ${partStyle[part.key].bar}`}
            style={{ flexGrow: part.count, flexBasis: 0, minWidth: 4 }} />
        ))}
      </div>
      <dl className="mt-4 grid gap-3 sm:grid-cols-3">
        {parts.map(part => {
          const Icon = partStyle[part.key].icon;
          return (
            <div key={part.key} className="rounded-lg bg-stone-50 px-4 py-3">
              <dt className="flex items-center gap-1.5 text-xs font-medium text-stone-600">
                <Icon className={`h-3.5 w-3.5 ${partStyle[part.key].iconClass}`} aria-hidden="true" /> {part.label}
              </dt>
              <dd className="mt-1 flex flex-wrap items-baseline gap-x-2 tabular-nums">
                <span className="font-bold text-ink">{part.count.toLocaleString()}</span>
                <span className="text-xs text-stone-500">{part.percent}%</span>
              </dd>
            </div>
          );
        })}
      </dl>
    </div>
  );
}

function RulesBroken({ results }: { results: Results }) {
  const total = results.threads.total || 1;
  return (
    <section aria-labelledby="rules-broken-heading" className={card}>
      <div className="border-b border-stone-200 px-5 py-4 sm:px-6">
        <h3 id="rules-broken-heading" className="font-sans text-sm font-bold text-ink">Rules broken most</h3>
        <p className="mt-1 text-xs text-stone-500">By how many threads broke each one.</p>
      </div>
      <ul className="divide-y divide-stone-100">
        {results.rules.map(rule => {
          const share = Math.round((rule.threads / total) * 100);
          return (
            <li key={rule.rule} className="px-5 py-4 sm:px-6">
              <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
                <Link to={`?tab=source&rule=${encodeURIComponent(rule.rule)}`} className={`min-w-0 break-all text-sm font-semibold text-stone-900 underline decoration-stone-400 underline-offset-2 hover:decoration-ink ${focus}`}>
                  {rule.rule}
                </Link>
                <Severity value={rule.severity} />
                <span className="ml-auto text-sm text-stone-700">{rule.threads.toLocaleString()} {rule.threads === 1 ? 'thread' : 'threads'} <span className="text-stone-500">· {share}%</span></span>
              </div>
              <div className="mt-2 h-2 w-full overflow-hidden rounded-full bg-stone-100" aria-hidden="true">
                <div className="h-full rounded-full bg-coral" style={{ width: `${Math.max(share, 1)}%` }} />
              </div>
              <p className="mt-1.5 text-xs text-stone-500">
                {rule.violations.toLocaleString()} {rule.violations === 1 ? 'violation' : 'violations'} · last broken {timeAgo(rule.lastAt)}
              </p>
            </li>
          );
        })}
      </ul>
    </section>
  );
}

function LatestViolations({ results }: { results: Results }) {
  return (
    <section aria-labelledby="latest-violations-heading" className={card}>
      <div className="border-b border-stone-200 px-5 py-4 sm:px-6">
        <h3 id="latest-violations-heading" className="font-sans text-sm font-bold text-ink">Latest violations</h3>
        <p className="mt-1 text-xs text-stone-500">Open a thread to see every step it took.</p>
      </div>
      <ul className="divide-y divide-stone-100">
        {results.recent.map((item, index) => (
          <li key={`${item.threadId}-${item.at}-${index}`} className="px-5 py-4 sm:px-6">
            <div className="flex flex-wrap items-center gap-2">
              <Link to={`?tab=source&rule=${encodeURIComponent(item.rule)}`} className={`min-w-0 break-all text-sm font-semibold text-stone-900 underline decoration-stone-400 underline-offset-2 hover:decoration-ink ${focus}`}>
                {item.rule}
              </Link>
              <Severity value={item.severity} />
            </div>
            <p className="mt-1 break-words text-sm text-stone-600">{item.message}</p>
            <p className="mt-1.5 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-stone-500">
              <Link to={`/u/threads/${encodeURIComponent(item.threadId)}`} className={`break-all font-medium text-stone-800 underline underline-offset-2 hover:text-stone-950 ${focus}`}>
                {threadName(item.threadId, item.threadLabel)}
              </Link>
              {item.stepName && item.stepName !== 'global' && <span>· at {item.stepName}</span>}
              {item.stepName === 'global' && <span>· when the thread ended</span>}
              <span>· {timeAgo(item.at)}</span>
            </p>
          </li>
        ))}
      </ul>
    </section>
  );
}

/**
 * What a version caught on real threads: how they turned out, the rules
 * broken most, and the latest violations with links to the threads.
 */
export default function RulebookResults({ name, version, status, defaultVersion }: {
  name: string; version: number; status: DisplayStatus; defaultVersion?: number;
}) {
  const [searchParams, setSearchParams] = useSearchParams();
  const days = resultWindow(searchParams.get('days'));
  const { data, isLoading, error } = useQuery({
    queryKey: ['rulebook', name, 'results', version, days],
    queryFn: () => graphqlClient.getRulebookResults(name, version, days),
    enabled: api.isAuthenticated(),
    staleTime: 60 * 1000,
  });
  const setDays = (value: string) => {
    const next = new URLSearchParams(searchParams);
    next.set('days', value);
    setSearchParams(next, { replace: true });
  };

  return (
    <div className="min-w-0 space-y-5">
      <section aria-labelledby="results-heading" className={`${card} p-5 sm:p-6`}>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h2 id="results-heading" className="font-sans font-bold text-ink">Thread activity</h2>
          <label>
            <span className="sr-only">Window</span>
            <select value={days} onChange={event => setDays(event.target.value)}
              className={`rounded-lg border border-stone-300 bg-white px-2.5 py-2 font-medium text-ink ${focus}`}>
              {RESULT_WINDOWS.map(value => <option key={value} value={value}>Last {value} days</option>)}
            </select>
          </label>
        </div>

        {isLoading ? (
          <div role="status" className="mt-5 space-y-3">
            <div className="h-6 w-2/3 animate-pulse rounded bg-stone-200" />
            <div className="h-2 animate-pulse rounded-full bg-stone-200" />
            <div className="h-20 animate-pulse rounded-xl bg-stone-100" />
            <span className="sr-only">Loading results</span>
          </div>
        ) : error ? (
          <p role="alert" className="mt-5 rounded-lg border-2 border-ink bg-red-50 px-3 py-2 text-sm text-red-700">
            {error instanceof Error ? error.message : 'Couldn’t load results.'}
          </p>
        ) : data && (
          <>
            <p className="mt-3">{resultsHeadline(data)}</p>
            {data.threads.total > 0 ? (
              <>
                <p className="mt-1 text-xs leading-5 text-stone-500">Includes threads started during this period on version {version}.</p>
                <div className="mt-4"><Breakdown results={data} /></div>
                {data.threads.failed > 0 && (
                  <p className="mt-3 text-xs text-stone-500">
                    {data.threads.failed.toLocaleString()} {data.threads.failed === 1 ? 'thread' : 'threads'} ended failed. A failed thread that broke no rule may need a rule.
                  </p>
                )}
              </>
            ) : <p className="mt-1 text-xs leading-5 text-stone-500">{noThreadsReason(status, defaultVersion)}</p>}
          </>
        )}
      </section>

      {data && data.threads.total > 0 && (data.rules.length > 0 ? (
        <>
          <RulesBroken results={data} />
          {data.recent.length > 0 && <LatestViolations results={data} />}
        </>
      ) : (
        <section className={`${card} flex items-start gap-3 p-5 sm:p-6`}>
          <ShieldCheck className="mt-0.5 h-5 w-5 shrink-0 text-pitch-dark" aria-hidden="true" />
          <div>
            <h3 className="font-sans text-sm font-bold text-ink">No rules broken</h3>
            <p className="mt-1 text-xs leading-5 text-stone-500">Every thread in the window kept to this version&apos;s rules so far.</p>
          </div>
        </section>
      ))}
    </div>
  );
}
