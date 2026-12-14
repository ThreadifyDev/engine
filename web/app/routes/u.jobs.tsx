import { useEffect, useMemo, useState } from 'react';
import { Link, useNavigate } from 'react-router';
import {
  AlertTriangle,
  Briefcase,
  CheckCircle2,
  Clock,
  Cloud,
  Cpu,
  RefreshCw,
  RotateCcw,
  Search,
  Server,
  XCircle,
} from 'lucide-react';
import WorkspacePage from '~/components/WorkspacePage';
import { TriggerOnlyStepGuide } from '~/components/thread/ThreadsSdkGuide';
import { TeamChip } from '~/components/TeamChip';
import { api } from '~/lib/api';
import { graphqlClient, type JobDef, type JobRunInfo } from '~/lib/graphql';

type KindFilter = 'all' | 'hosted' | 'app';

function formatTime(value?: string) {
  if (!value) return '—';
  const d = new Date(value);
  if (Number.isNaN(d.getTime())) return '—';
  return d.toLocaleString(undefined, {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
  });
}

function runStatusBadge(status: string) {
  switch (status) {
    case 'completed':
      return {
        label: 'Completed',
        className: 'bg-emerald-100 text-emerald-900 border-emerald-800/25',
        icon: CheckCircle2,
      };
    case 'failed':
      return {
        label: 'Failed',
        className: 'bg-rose-100 text-rose-900 border-rose-800/25',
        icon: XCircle,
      };
    case 'running':
      return {
        label: 'Running',
        className: 'bg-sky-100 text-sky-900 border-sky-800/25',
        icon: RefreshCw,
      };
    case 'skipped':
      return {
        label: 'Skipped',
        className: 'bg-amber-100 text-amber-900 border-amber-800/25',
        icon: AlertTriangle,
      };
    default:
      return {
        label: status || 'Queued',
        className: 'bg-stone-200 text-stone-800 border-stone-500/25',
        icon: Clock,
      };
  }
}

export default function JobsPage() {
  const navigate = useNavigate();
  const [jobs, setJobs] = useState<JobDef[]>([]);
  const [runs, setRuns] = useState<JobRunInfo[]>([]);
  const [loading, setLoading] = useState(true);
  const [runsLoading, setRunsLoading] = useState(true);
  const [error, setError] = useState('');
  const [search, setSearch] = useState('');
  const [debouncedSearch, setDebouncedSearch] = useState('');
  const [kindFilter, setKindFilter] = useState<KindFilter>('all');
  const [selectedJob, setSelectedJob] = useState<string>('');
  const [retryingRunId, setRetryingRunId] = useState<string | null>(null);
  const [refreshTick, setRefreshTick] = useState(0);

  useEffect(() => {
    const t = window.setTimeout(() => setDebouncedSearch(search.trim()), 250);
    return () => window.clearTimeout(t);
  }, [search]);

  useEffect(() => {
    if (!api.isAuthenticated()) {
      navigate('/login');
      return;
    }
    let active = true;
    setLoading(true);
    setError('');
    graphqlClient
      .getJobs({ search: debouncedSearch || undefined, limit: 100, offset: 0 })
      .then((res) => {
        if (!active) return;
        setJobs(res.items || []);
      })
      .catch((err) => {
        if (active) setError(err?.message || 'Failed to load jobs');
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
    };
  }, [debouncedSearch, navigate, refreshTick]);

  useEffect(() => {
    if (!api.isAuthenticated()) return;
    let active = true;
    setRunsLoading(true);
    graphqlClient
      .getJobRuns({ job: selectedJob || undefined, limit: 40 })
      .then((res) => {
        if (!active) return;
        setRuns(res || []);
      })
      .catch(() => {
        if (active) setRuns([]);
      })
      .finally(() => {
        if (active) setRunsLoading(false);
      });
    return () => {
      active = false;
    };
  }, [selectedJob, refreshTick]);

  const filteredJobs = useMemo(() => {
    if (kindFilter === 'all') return jobs;
    return jobs.filter((j) => (j.kind || 'hosted') === kindFilter);
  }, [jobs, kindFilter]);

  const handleRetry = async (runId: string) => {
    setRetryingRunId(runId);
    try {
      await api.retryJobRun(runId);
      setRefreshTick((n) => n + 1);
    } catch (err: any) {
      setError(err?.message || 'Failed to retry job run');
    } finally {
      setRetryingRunId(null);
    }
  };

  return (
    <WorkspacePage
      eyebrow="Execution"
      title="Jobs"
      description="Rules can start hosted jobs inside Threadify or trigger-only steps in your own services."
      wide
      actions={
        <button
          type="button"
          onClick={() => setRefreshTick((n) => n + 1)}
          className="inline-flex items-center gap-2 rounded-lg border-2 border-ink bg-white px-3.5 py-2 text-sm font-bold text-ink shadow-[2px_2px_0_0_#1a1a1a] transition hover:-translate-y-0.5"
        >
          <RefreshCw className="h-4 w-4" />
          Refresh
        </button>
      }
    >
      {error && (
        <div className="mb-6 rounded-xl border-2 border-rose-700 bg-rose-50 px-4 py-3 text-sm font-semibold text-rose-900">
          {error}
        </div>
      )}

      {/* Filter bar */}
      <div className="mb-6 flex flex-wrap items-center justify-between gap-3">
        <div className="inline-flex rounded-xl border-2 border-ink bg-white p-1">
          {(['all', 'hosted', 'app'] as KindFilter[]).map((k) => (
            <button
              key={k}
              type="button"
              onClick={() => setKindFilter(k)}
              className={`rounded-lg px-3 py-1.5 text-xs font-bold uppercase tracking-wide transition ${
                kindFilter === k ? 'bg-ink text-cream' : 'text-stone-700 hover:bg-stone-100'
              }`}
            >
              {k === 'all' ? `All (${jobs.length})` : k === 'hosted' ? 'Hosted' : 'Trigger-only'}
            </button>
          ))}
        </div>

        <div className="relative min-w-[240px] flex-1 max-w-sm">
          <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-stone-500" />
          <input
            type="text"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder="Filter jobs by name or service..."
            className="w-full rounded-xl border-2 border-ink bg-white py-2 pl-9 pr-3 text-sm font-medium text-ink placeholder:text-stone-400 focus:outline-none"
          />
        </div>
      </div>

      {/* Jobs list */}
      <section className="mb-10">
        {loading ? (
          <div className="rounded-2xl border-2 border-ink bg-white p-8 text-center text-sm font-semibold text-stone-500">
            Loading jobs…
          </div>
        ) : filteredJobs.length === 0 ? (
          <div className="rounded-2xl border-2 border-dashed border-stone-400 bg-white/70 p-10 text-center">
            <Briefcase className="mx-auto mb-3 h-8 w-8 text-stone-400" />
            <p className="text-base font-bold text-ink">No jobs found</p>
            {debouncedSearch ? (
              <p className="mt-1 text-sm text-stone-600">Try another name or service.</p>
            ) : (
              <>
                {kindFilter !== 'app' && (
                  <p className="mt-1 text-sm text-stone-600">
                    Sync a hosted job with <code className="rounded bg-stone-100 px-1.5 py-0.5 text-xs">threadify job sync</code>.
                  </p>
                )}
                {kindFilter !== 'hosted' && <TriggerOnlyStepGuide />}
              </>
            )}
          </div>
        ) : (
          <div className="grid gap-4 md:grid-cols-2">
            {filteredJobs.map((j) => {
              const isApp = j.kind === 'app';
              const active = selectedJob === j.name;
              return (
                <button
                  key={`${j.kind}-${j.name}`}
                  type="button"
                  onClick={() => setSelectedJob(active ? '' : j.name)}
                  className={`text-left rounded-2xl border-2 p-5 transition ${
                    active
                      ? 'border-ink bg-amber-50/70 shadow-[4px_4px_0_0_#1a1a1a]'
                      : 'border-ink bg-white shadow-[2px_2px_0_0_#1a1a1a] hover:-translate-y-0.5'
                  }`}
                >
                  <div className="flex items-start justify-between gap-3">
                    <div className="min-w-0">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="font-mono text-base font-bold text-ink break-all">
                          {j.name}
                        </span>
                        <span
                          className={`inline-flex items-center gap-1 rounded-full border px-2.5 py-0.5 text-[11px] font-bold uppercase tracking-wide ${
                            isApp
                              ? 'border-indigo-800/30 bg-indigo-100 text-indigo-950'
                              : 'border-emerald-800/30 bg-emerald-100 text-emerald-950'
                          }`}
                        >
                          {isApp ? <Cpu className="h-3 w-3" /> : <Cloud className="h-3 w-3" />}
                          {isApp ? 'Trigger-only' : 'Hosted'}
                        </span>
                      </div>
                      {j.description && (
                        <p className="mt-1.5 text-sm text-stone-600 line-clamp-2">{j.description}</p>
                      )}
                    </div>
                    {j.team && <TeamChip team={j.team} />}
                  </div>

                  {isApp ? (
                    <div className="mt-4 flex flex-wrap items-center gap-x-4 gap-y-2 border-t border-stone-200 pt-3 text-xs font-semibold text-stone-700">
                      <span className="inline-flex items-center gap-1.5">
                        <span
                          className={`h-2 w-2 rounded-full ${
                            j.onlineWorkers > 0 ? 'bg-emerald-500' : 'bg-stone-400'
                          }`}
                        />
                        {j.onlineWorkers > 0
                          ? `${j.onlineWorkers} online ${j.onlineWorkers === 1 ? 'worker' : 'workers'}`
                          : 'No workers online'}
                      </span>
                      {j.services && j.services.length > 0 && (
                        <span className="inline-flex items-center gap-1 text-stone-600">
                          <Server className="h-3.5 w-3.5" />
                          {j.services.join(', ')}
                        </span>
                      )}
                      {j.workerVersion && (
                        <span className="rounded bg-stone-100 px-1.5 py-0.5 font-mono text-[11px]">
                          v{j.workerVersion}
                        </span>
                      )}
                      <span className="ml-auto text-stone-500">
                        Last seen {formatTime(j.lastSeenAt)}
                      </span>
                    </div>
                  ) : (
                    <div className="mt-4 flex flex-wrap items-center gap-x-4 gap-y-1 border-t border-stone-200 pt-3 text-xs font-semibold text-stone-600">
                      <span>
                        {j.liveVersion ? `Live v${j.liveVersion}` : `Draft v${j.latestVersion}`}
                      </span>
                      <span className="ml-auto text-stone-500">
                        Updated {formatTime(j.updatedAt)}
                      </span>
                    </div>
                  )}
                </button>
              );
            })}
          </div>
        )}
      </section>

      {/* Recent Runs */}
      <section>
        <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
          <h2 className="text-xl font-black text-ink">
            Recent runs {selectedJob ? `· ${selectedJob}` : ''}
          </h2>
          {selectedJob && (
            <button
              type="button"
              onClick={() => setSelectedJob('')}
              className="text-xs font-bold text-stone-600 underline hover:text-ink"
            >
              Show all jobs
            </button>
          )}
        </div>

        {runsLoading ? (
          <div className="rounded-2xl border-2 border-ink bg-white p-6 text-center text-sm font-semibold text-stone-500">
            Loading runs…
          </div>
        ) : runs.length === 0 ? (
          <div className="rounded-2xl border-2 border-stone-300 bg-white p-8 text-center text-sm font-semibold text-stone-500">
            No runs recorded yet.
          </div>
        ) : (
          <div className="space-y-3">
            {runs.map((run) => {
              const badge = runStatusBadge(run.status);
              const BadgeIcon = badge.icon;
              const isApp = run.kind === 'app';
              return (
                <div
                  key={run.id}
                  className="rounded-2xl border-2 border-ink bg-white p-4 shadow-[2px_2px_0_0_#1a1a1a]"
                >
                  <div className="flex flex-wrap items-center justify-between gap-3">
                    <div className="flex flex-wrap items-center gap-2">
                      <span
                        className={`inline-flex items-center gap-1 rounded-full border px-2.5 py-0.5 text-xs font-bold ${badge.className}`}
                      >
                        <BadgeIcon className="h-3.5 w-3.5" />
                        {badge.label}
                      </span>
                      <span className="font-mono text-sm font-bold text-ink">{run.jobName}</span>
                      <span className="rounded bg-stone-100 px-1.5 py-0.5 text-[11px] font-bold uppercase text-stone-600">
                        {isApp ? 'Trigger-only' : 'Hosted'}
                      </span>
                      {run.versionMismatch && (
                        <span className="inline-flex items-center gap-1 rounded-full border border-amber-700/30 bg-amber-100 px-2 py-0.5 text-[11px] font-bold text-amber-950">
                          <AlertTriangle className="h-3 w-3" />
                          Version changed mid-run
                        </span>
                      )}
                    </div>

                    <div className="flex items-center gap-3 text-xs font-semibold text-stone-600">
                      <span>
                        Attempt {run.attemptCount}/{run.maxAttempts || 5}
                      </span>
                      {run.workerService && (
                        <span className="font-mono">
                          {run.workerService}
                          {run.workerVersion ? `@${run.workerVersion}` : ''}
                        </span>
                      )}
                      {!isApp && run.jobVersion > 0 && (
                        <span className="font-mono">v{run.jobVersion}</span>
                      )}
                      <Link
                        to={`/u/threads/${run.triggerThreadId}`}
                        className="font-bold text-ink underline underline-offset-2 hover:text-stone-700"
                      >
                        Thread
                      </Link>
                      {run.status === 'failed' && (
                        <button
                          type="button"
                          disabled={retryingRunId === run.id}
                          onClick={() => handleRetry(run.id)}
                          className="inline-flex items-center gap-1 rounded-lg border border-ink bg-cream px-2 py-1 text-xs font-bold text-ink hover:bg-amber-100 disabled:opacity-50"
                        >
                          <RotateCcw className="h-3 w-3" />
                          Retry
                        </button>
                      )}
                    </div>
                  </div>

                  {run.error && (
                    <p className="mt-2 rounded-lg bg-rose-50 px-3 py-2 font-mono text-xs text-rose-900">
                      {run.error}
                    </p>
                  )}

                  {run.output !== undefined && run.output !== null && (
                    <div className="mt-2">
                      <p className="text-[11px] font-bold uppercase tracking-wide text-stone-500">
                        Result
                      </p>
                      <pre className="mt-1 overflow-x-auto rounded-lg bg-stone-100 p-2.5 font-mono text-xs text-stone-800">
                        {JSON.stringify(run.output, null, 2)}
                      </pre>
                    </div>
                  )}

                  {Array.isArray(run.attemptHistory) && run.attemptHistory.length > 0 && (
                    <div className="mt-2 flex flex-wrap gap-2 text-[11px] text-stone-600">
                      {run.attemptHistory.map((att, idx) => (
                        <span
                          key={`${run.id}-att-${idx}`}
                          className="rounded border border-stone-300 bg-stone-50 px-2 py-0.5 font-mono"
                        >
                          #{att.attempt} {att.service || 'worker'}
                          {att.version ? ` v${att.version}` : ''}
                        </span>
                      ))}
                    </div>
                  )}

                  <div className="mt-2 flex flex-wrap gap-4 text-[11px] text-stone-500">
                    <span>Created {formatTime(run.createdAt)}</span>
                    {run.completedAt && <span>Finished {formatTime(run.completedAt)}</span>}
                    {run.steps && run.steps.length > 0 && (
                      <span>{run.steps.length} checkpointed steps</span>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </section>
    </WorkspacePage>
  );
}
