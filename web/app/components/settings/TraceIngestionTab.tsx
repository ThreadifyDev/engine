import { useCallback, useEffect, useMemo, useState } from 'react';
import { Link } from 'react-router';
import {
  AlertTriangle,
  ArrowRight,
  Check,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  FlaskConical,
  Info,
  RefreshCw,
  Search,
  SlidersHorizontal,
} from 'lucide-react';
import {
  api,
  type OTelOperationView,
  type OTelPreviewResponse,
  type OTelRulebookRef,
  type OTelTeamOperationsResponse,
} from '~/lib/api';
import { useTeams } from '~/hooks/useTeams';
import {
  buildDraftMap,
  buildSaveRows,
  computeLiveRulebookLinks,
  estimateDraftDailyVolume,
  formatThreadKeyExample,
  formatTraceFilters,
  isDraftDirty,
  operationRowKey,
  parseTraceFilters,
  toAdvancedPatterns,
  type RowDraft,
} from '~/lib/trace-ingestion';

// The editor's placeholder carries the syntax help, so there's no separate panel.
const SPAN_PATTERN_HELP = `# One pattern per line: an exact name (case-sensitive), a trailing * prefix,
# or regex: with Go RE2, e.g. regex:(?i)^POST /api/(payments|refunds)
# Ticked rows above always win, [drop spans] beats [keep spans],
# and an empty [keep spans] keeps no extra spans.`;

const EXAMPLE_SPAN_PATTERNS = `[keep spans]
POST /orders/*
checkout.completed
regex:(?i)^POST /api/(payments|refunds)

[drop spans]
GET /health*
regex:(?i)heartbeat|metrics`;

const EXAMPLE_SAMPLE_SPANS = `POST /orders/:id
POST /api/payments/charge
GET /healthz
checkout.completed
background.heartbeat`;

const PAGE_SIZE = 25;

type StatusFilter = 'all' | 'ticked' | 'unticked';
type SortOrder = 'frequent' | 'recent' | 'name';

const lines = (value: string) => value.split(/\r?\n/).map(v => v.trim()).filter(Boolean);
const secondaryButton =
  'inline-flex items-center justify-center gap-2 rounded-lg border-2 border-ink bg-white px-3 py-2 text-sm font-extrabold text-ink transition hover:bg-gray-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark disabled:opacity-40 shadow-sm press';

export interface TraceIngestionViewProps {
  saved: OTelTeamOperationsResponse | null;
  drafts: Record<string, RowDraft>;
  advancedText: string;
  samples: string;
  preview: OTelPreviewResponse | null;
  search: string;
  serviceFilter: string;
  statusFilter?: StatusFilter;
  sortOrder?: SortOrder;
  page?: number;
  expandedKey?: string | null;
  advancedOpen: boolean;
  busy: boolean;
  loading: boolean;
  error: string;
  message: string;
  teams: Array<{ id: string; name: string; slug: string; isDefault: boolean }>;
  selectedTeam: string;
  onSelectTeam: (slug: string) => void;
  onSearchChange: (value: string) => void;
  onServiceFilterChange: (value: string) => void;
  onStatusFilterChange?: (value: StatusFilter) => void;
  onSortOrderChange?: (value: SortOrder) => void;
  onPageChange?: (page: number) => void;
  onToggleExpandRow?: (rowKey: string) => void;
  onToggleRow: (op: OTelOperationView, ticked: boolean) => void;
  onUpdateRow: (op: OTelOperationView, patch: Partial<RowDraft>) => void;
  onAdvancedTextChange: (value: string) => void;
  onToggleAdvanced: () => void;
  onSamplesChange: (value: string) => void;
  onRunPreview: () => void;
  onReload: () => void;
  onDiscard: () => void;
  onSave: () => void;
}

// TraceIngestionView renders the per-team OTel operation selector, live daily estimate, rulebook warnings, and advanced pattern editor.
export function TraceIngestionView(props: TraceIngestionViewProps) {
  const { saved, drafts, advancedText, preview } = props;
  const operations = saved?.operations ?? [];
  const statusFilter: StatusFilter = props.statusFilter ?? 'all';
  const sortOrder: SortOrder = props.sortOrder ?? 'frequent';
  const [localExpandedKey, setLocalExpandedKey] = useState<string | null>(null);
  const expandedKey = props.expandedKey !== undefined ? props.expandedKey : localExpandedKey;
  const toggleExpandRow = (rowKey: string) => {
    if (props.onToggleExpandRow) {
      props.onToggleExpandRow(rowKey);
    } else {
      setLocalExpandedKey(prev => (prev === rowKey ? null : rowKey));
    }
  };

  const dirty = useMemo(
    () => (saved ? isDraftDirty(saved, drafts, advancedText) : false),
    [saved, drafts, advancedText],
  );
  const liveVolume = useMemo(
    () => (saved ? estimateDraftDailyVolume(saved, drafts) : { threadsPerDay: 0, spansPerDay: 0 }),
    [saved, drafts],
  );
  const liveLinks = useMemo(
    () =>
      saved
        ? computeLiveRulebookLinks(saved, drafts)
        : { stepToRulebooks: new Map<string, OTelRulebookRef[]>(), unproducedSteps: [] },
    [saved, drafts],
  );
  const services = useMemo(
    () => Array.from(new Set(operations.map(op => op.service).filter(Boolean))).sort(),
    [operations],
  );
  const activeCount = useMemo(
    () => operations.filter(op => drafts[operationRowKey(op.service, op.operation)]?.ticked ?? op.ticked).length,
    [operations, drafts],
  );
  const displayThreadsPerDay = preview ? preview.estimated_threads_per_day : liveVolume.threadsPerDay;
  const displaySpansPerDay = preview ? preview.estimated_spans_per_day : liveVolume.spansPerDay;

  // Filter rows by selected service and free-text query across service, operation, and step name.
  const advancedSyntaxError = useMemo(() => {
    try {
      parseTraceFilters(advancedText);
      return '';
    } catch (e: unknown) {
      return e instanceof Error ? e.message : 'Invalid span pattern syntax.';
    }
  }, [advancedText]);

  const filteredOperations = useMemo(() => {
    const query = props.search.trim().toLowerCase();
    const list = operations.filter(op => {
      if (props.serviceFilter && op.service !== props.serviceFilter) return false;
      const key = operationRowKey(op.service, op.operation);
      const ticked = drafts[key]?.ticked ?? op.ticked;
      if (statusFilter === 'ticked' && !ticked) return false;
      if (statusFilter === 'unticked' && ticked) return false;
      if (!query) return true;
      const customStep = drafts[key]?.step_name ?? op.step_name ?? '';
      return (
        op.service.toLowerCase().includes(query) ||
        op.operation.toLowerCase().includes(query) ||
        op.default_step_name.toLowerCase().includes(query) ||
        customStep.toLowerCase().includes(query)
      );
    });
    const sorted = [...list];
    sorted.sort((a, b) => {
      if (sortOrder === 'recent') {
        const at = a.last_seen_at ? Date.parse(a.last_seen_at) : 0;
        const bt = b.last_seen_at ? Date.parse(b.last_seen_at) : 0;
        if (bt !== at) return bt - at;
      }
      if (sortOrder === 'frequent' || sortOrder === 'recent') {
        if (b.span_count !== a.span_count) return b.span_count - a.span_count;
      }
      if (a.service !== b.service) return a.service.localeCompare(b.service);
      return a.operation.localeCompare(b.operation);
    });
    return sorted;
  }, [operations, drafts, props.search, props.serviceFilter, statusFilter, sortOrder]);

  const totalPages = Math.max(1, Math.ceil(filteredOperations.length / PAGE_SIZE));
  const currentPage = Math.min(Math.max(1, props.page ?? 1), totalPages);
  const pageStart = (currentPage - 1) * PAGE_SIZE;
  const pageOperations = filteredOperations.slice(pageStart, pageStart + PAGE_SIZE);
  const untickedCount = Math.max(0, operations.length - activeCount);

  return (
    <section className="w-full space-y-5 text-stone-900" aria-labelledby="trace-ingestion-title">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div>
          <h3 id="trace-ingestion-title" className="text-xl font-semibold tracking-tight">Trace ingestion</h3>
          <p className="mt-1 text-sm text-stone-500">
            Choose which OpenTelemetry operations create thread steps for general threads.
          </p>
        </div>
        <div className="flex items-center gap-3">
          {props.teams.length > 1 && (
            <label className="flex items-center gap-2 text-xs font-semibold text-stone-600">
              <span>Team</span>
              <select
                aria-label="Team scope"
                value={props.selectedTeam}
                disabled={props.busy}
                onChange={e => props.onSelectTeam(e.target.value)}
                className="rounded-lg border-2 border-ink bg-white px-2.5 py-1.5 text-xs font-semibold text-stone-900 shadow-sm"
              >
                {props.teams.map(t => (
                  <option key={t.id} value={t.slug}>
                    {t.name}{t.isDefault ? ' (Default)' : ''}
                  </option>
                ))}
              </select>
            </label>
          )}
          <button
            type="button"
            onClick={props.onReload}
            disabled={props.busy}
            aria-label="Reload saved rules and counts"
            title="Reload saved rules and counts"
            className={`${secondaryButton} !p-2`}
          >
            <RefreshCw size={16} aria-hidden="true" className={props.busy ? 'animate-spin' : ''} />
          </button>
        </div>
      </header>

      {props.error && (
        <div role="alert" className="rounded-xl border-2 border-ink bg-red-50 px-4 py-3 text-sm text-red-700">
          {props.error}
        </div>
      )}

      {props.loading && !saved && !props.error && (
        <p role="status" className="py-8 text-sm text-stone-500">Loading OpenTelemetry operations…</p>
      )}

      {saved && (
        <>
          {/* Live summary bar */}
          <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border-2 border-ink bg-cream/60 px-4 py-3 text-sm text-stone-700">
            {activeCount === 0 && operations.length > 0 ? (
              <p className="font-semibold text-ink">
                Your collector is sending {operations.length.toLocaleString()} {operations.length === 1 ? 'operation' : 'operations'}. Tick the ones that matter.
              </p>
            ) : (
              <p
                className="font-semibold text-ink"
                title="An upper bound. A thread key groups traces into fewer threads, and a trace that hits several ticked operations becomes one thread."
              >
                This will create up to about <strong className="tabular-nums">{displayThreadsPerDay.toLocaleString()}</strong> threads a day.
              </p>
            )}
            <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-stone-500">
              <span>
                <strong className="font-semibold tabular-nums text-stone-900">
                  {activeCount.toLocaleString()} / {operations.length.toLocaleString()}
                </strong>{' '}
                active
              </span>
              <span>
                <strong className="font-semibold tabular-nums text-stone-900">
                  ~{displaySpansPerDay.toLocaleString()}
                </strong>{' '}
                spans/day
              </span>
              <span>last {saved.window_hours || 24}h</span>
            </div>
          </div>

          {/* Unproduced rulebook steps warning */}
          {liveLinks.unproducedSteps.length > 0 && (
            <div
              role="status"
              className="flex items-start gap-3 rounded-xl border-2 border-amber-500 bg-amber-50 px-4 py-3 text-xs text-amber-950"
            >
              <AlertTriangle size={16} className="mt-0.5 shrink-0 text-amber-700" aria-hidden="true" />
              <div className="space-y-1.5">
                <p className="font-bold">
                  {liveLinks.unproducedSteps.length} rulebook {liveLinks.unproducedSteps.length === 1 ? 'step has' : 'steps have'} no active OTel operation
                </p>
                <div className="flex flex-wrap gap-1.5">
                  {liveLinks.unproducedSteps.map(step => (
                    <span
                      key={step.step_name}
                      className="inline-flex items-center gap-1 rounded border border-amber-300 bg-white px-2 py-0.5 text-[11px] text-amber-950"
                    >
                      <code className="font-mono font-semibold">{step.step_name}</code>
                      {step.rulebooks.length > 0 && (
                        <span className="text-amber-700">
                          ({step.rulebooks.map(r => r.name).join(', ')})
                        </span>
                      )}
                    </span>
                  ))}
                </div>
              </div>
            </div>
          )}

          {/* Operations card */}
          <div className="rounded-2xl border-[3px] border-ink bg-white shadow-md">
            <div className="flex flex-wrap items-center justify-between gap-2.5 border-b border-stone-100 px-4 py-3 sm:px-5">
              <div className="flex flex-wrap items-center gap-2">
                <div role="group" aria-label="Filter by capture status" className="inline-flex rounded-lg border-2 border-ink bg-stone-100 p-0.5 text-xs font-bold">
                  {(
                    [
                      ['all', `All (${operations.length})`],
                      ['ticked', `Ticked (${activeCount})`],
                      ['unticked', `Unticked (${untickedCount})`],
                    ] as const
                  ).map(([val, label]) => (
                    <button
                      key={val}
                      type="button"
                      onClick={() => props.onStatusFilterChange?.(val)}
                      aria-pressed={statusFilter === val}
                      className={`rounded-md px-2.5 py-1 transition ${
                        statusFilter === val
                          ? 'bg-sun text-ink shadow-sm'
                          : 'text-stone-600 hover:text-ink'
                      }`}
                    >
                      {label}
                    </button>
                  ))}
                </div>
                <div className="relative min-w-[190px] sm:w-56">
                  <Search size={14} className="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-stone-400" aria-hidden="true" />
                  <input
                    type="search"
                    value={props.search}
                    onChange={e => props.onSearchChange(e.target.value)}
                    placeholder="Filter operations…"
                    aria-label="Filter OpenTelemetry operations"
                    className="w-full rounded-lg border-2 border-ink bg-stone-50 py-1.5 pl-8 pr-2.5 text-xs font-medium text-stone-900 placeholder:text-stone-400 focus:bg-white focus:outline-none focus:ring-2 focus:ring-cloud-dark"
                  />
                </div>
              </div>
              <div className="flex flex-wrap items-center gap-2">
                {services.length > 1 && (
                  <label className="flex items-center gap-1.5 text-xs font-semibold text-stone-600">
                    <span className="sr-only">Service</span>
                    <select
                      aria-label="Filter by service"
                      value={props.serviceFilter}
                      onChange={e => props.onServiceFilterChange(e.target.value)}
                      className="rounded-lg border-2 border-ink bg-white px-2.5 py-1.5 text-xs font-semibold text-stone-900 shadow-sm"
                    >
                      <option value="">All services</option>
                      {services.map(svc => (
                        <option key={svc} value={svc}>{svc}</option>
                      ))}
                    </select>
                  </label>
                )}
                <label className="flex items-center gap-1.5 text-xs font-semibold text-stone-600">
                  <span className="sr-only">Sort operations</span>
                  <select
                    aria-label="Sort operations"
                    value={sortOrder}
                    onChange={e => props.onSortOrderChange?.(e.target.value as SortOrder)}
                    className="rounded-lg border-2 border-ink bg-white px-2.5 py-1.5 text-xs font-semibold text-stone-900 shadow-sm"
                  >
                    <option value="frequent">Most seen</option>
                    <option value="recent">Recently seen</option>
                    <option value="name">Name (A–Z)</option>
                  </select>
                </label>
              </div>
            </div>

            {operations.length === 0 ? (
              <div className="p-6 text-center text-sm text-stone-500">
                <p className="font-semibold text-stone-700">No OpenTelemetry operations observed yet.</p>
                <p className="mt-1 text-xs text-stone-500">
                  Send OTLP traces to this Engine and discovered operations will appear here, or add pattern rules under Advanced below.
                </p>
              </div>
            ) : filteredOperations.length === 0 ? (
              <div className="p-6 text-center text-xs text-stone-500">
                No operations match your current filter.
              </div>
            ) : (
              <>
                <ul className="divide-y divide-stone-100">
                  {pageOperations.map(op => {
                    const key = operationRowKey(op.service, op.operation);
                    const draft = drafts[key];
                    const ticked = draft?.ticked ?? op.ticked;
                    const stepValue = draft?.step_name ?? op.step_name ?? '';
                    const keyAttrValue = draft?.thread_key_attribute ?? op.thread_key_attribute ?? '';
                    const effectiveStep = (stepValue || op.default_step_name || op.operation).trim();
                    const linkedRulebooks: OTelRulebookRef[] =
                      liveLinks.stepToRulebooks.get(effectiveStep) ?? op.used_by_rulebooks ?? [];
                    const keyExample = formatThreadKeyExample(keyAttrValue);
                    const attrs = op.attributes ?? [];
                    const isExpanded = ticked && expandedKey === key;
                    const hasCustomMapping = Boolean(stepValue.trim() || keyAttrValue.trim());

                    return (
                      <li
                        key={key}
                        className={`px-4 py-2.5 transition-colors sm:px-5 ${
                          ticked ? 'bg-emerald-50/35' : 'bg-white hover:bg-stone-50/70'
                        }`}
                      >
                        <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5">
                          <label className="flex min-w-0 flex-1 basis-full cursor-pointer items-center gap-2.5 sm:basis-0">
                            <input
                              type="checkbox"
                              checked={ticked}
                              disabled={props.busy || !saved.can_manage}
                              onChange={e => props.onToggleRow(op, e.target.checked)}
                              className="h-4 w-4 shrink-0 rounded border-2 border-ink accent-ink"
                            />
                            <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
                              <span className="rounded border border-stone-200 bg-stone-100 px-1.5 py-0.5 font-mono text-[11px] font-semibold text-stone-700">
                                {op.service || 'default'}
                              </span>
                              <span className="break-all font-mono text-xs font-bold text-stone-900">
                                {op.operation}
                              </span>
                              {op.marked && (
                                <span className="rounded-full border border-emerald-300 bg-emerald-50 px-2 py-0.5 text-[10px] font-bold text-emerald-900">
                                  marked
                                </span>
                              )}
                              {op.matched_by_advanced && (
                                <span className="rounded-full border border-sky-300 bg-sky-50 px-2 py-0.5 font-mono text-[10px] font-semibold text-sky-900">
                                  pattern: {op.matched_by_advanced}
                                </span>
                              )}
                              {ticked && stepValue.trim() && (
                                <span className="rounded bg-stone-100 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-stone-700">
                                  → {stepValue.trim()}
                                </span>
                              )}
                              {ticked && keyAttrValue.trim() && (
                                <span className="rounded bg-amber-100/80 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-amber-950">
                                  key: {keyAttrValue.trim()}
                                </span>
                              )}
                              {linkedRulebooks.length > 0 && (
                                <span className="inline-flex flex-wrap items-center gap-1 text-[11px] text-stone-500">
                                  <span>used by</span>
                                  {linkedRulebooks.map((rb: OTelRulebookRef) => (
                                    <Link
                                      key={rb.id}
                                      to={`/u/contracts/${rb.id}`}
                                      onClick={e => e.stopPropagation()}
                                      className="rounded border border-stone-200 bg-cream px-1.5 py-0.5 font-semibold text-ink hover:underline"
                                    >
                                      {rb.name}
                                    </Link>
                                  ))}
                                </span>
                              )}
                            </div>
                          </label>

                          <div className="ml-[26px] flex shrink-0 items-center gap-2.5 text-[11px] text-stone-500 sm:ml-0">
                            <span className="tabular-nums">
                              <strong className="font-semibold text-stone-700">{op.span_count.toLocaleString()}</strong> spans ·{' '}
                              {op.trace_count.toLocaleString()} traces
                            </span>
                            {ticked && (
                              <button
                                type="button"
                                onClick={() => toggleExpandRow(key)}
                                aria-expanded={isExpanded}
                                aria-label={`Configure ${op.service} ${op.operation}`}
                                className={`inline-flex items-center gap-1 rounded-md border px-2 py-1 text-[11px] font-bold transition focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark ${
                                  isExpanded || hasCustomMapping
                                    ? 'border-ink bg-cream text-ink'
                                    : 'border-stone-200 bg-white text-stone-600 hover:border-ink hover:text-ink'
                                }`}
                              >
                                <SlidersHorizontal size={11} aria-hidden="true" />
                                {isExpanded ? 'Done' : 'Edit'}
                              </button>
                            )}
                          </div>
                        </div>

                        {/* Compact on-demand step name & thread key editor (only when user clicks Edit) */}
                        {isExpanded && (
                          <div className="mt-2.5 ml-6 grid gap-2.5 rounded-xl border border-stone-200 bg-white p-3 sm:grid-cols-2">
                            <label className="block space-y-1 text-xs">
                              <span className="font-semibold text-stone-700">Step name (optional)</span>
                              <input
                                type="text"
                                value={stepValue}
                                disabled={props.busy || !saved.can_manage}
                                placeholder={op.default_step_name || op.operation}
                                onChange={e => props.onUpdateRow(op, { step_name: e.target.value })}
                                className="w-full rounded-lg border border-stone-300 bg-white px-2.5 py-1.5 font-mono text-xs text-stone-900 focus:border-ink focus:outline-none disabled:opacity-60"
                              />
                            </label>
                            <label className="block space-y-1 text-xs">
                              <span className="font-semibold text-stone-700">Thread key attribute (optional)</span>
                              {attrs.length > 0 ? (
                                <select
                                  value={keyAttrValue}
                                  disabled={props.busy || !saved.can_manage}
                                  onChange={e => props.onUpdateRow(op, { thread_key_attribute: e.target.value })}
                                  className="w-full rounded-lg border border-stone-300 bg-white px-2.5 py-1.5 font-mono text-xs text-stone-900 focus:border-ink focus:outline-none disabled:opacity-60"
                                >
                                  <option value="">Default trace correlation</option>
                                  {keyAttrValue && !attrs.some(a => a.name === keyAttrValue) && (
                                    <option value={keyAttrValue}>{keyAttrValue}</option>
                                  )}
                                  {attrs.map(attr => (
                                    <option key={attr.name} value={attr.name}>
                                      {attr.name} — on {Math.round(attr.percent)}% of these spans
                                    </option>
                                  ))}
                                </select>
                              ) : (
                                <input
                                  type="text"
                                  value={keyAttrValue}
                                  disabled={props.busy || !saved.can_manage}
                                  placeholder="e.g. order.id or user.id"
                                  onChange={e => props.onUpdateRow(op, { thread_key_attribute: e.target.value })}
                                  className="w-full rounded-lg border border-stone-300 bg-white px-2.5 py-1.5 font-mono text-xs text-stone-900 focus:border-ink focus:outline-none disabled:opacity-60"
                                />
                              )}
                              {keyExample && (
                                <p className="text-[11px] text-stone-500">
                                  Thread key: <code className="font-mono text-stone-700">{keyExample}</code>
                                </p>
                              )}
                            </label>
                          </div>
                        )}
                      </li>
                    );
                  })}
                </ul>

                {totalPages > 1 && (
                  <div className="flex flex-wrap items-center justify-between gap-2 border-t border-stone-100 bg-stone-50/40 px-4 py-2.5 text-xs text-stone-600 sm:px-5">
                    <span className="tabular-nums">
                      Showing {pageStart + 1}–{Math.min(pageStart + PAGE_SIZE, filteredOperations.length)} of{' '}
                      {filteredOperations.length.toLocaleString()}
                    </span>
                    <div className="flex items-center gap-1.5">
                      <button
                        type="button"
                        disabled={currentPage <= 1}
                        onClick={() => props.onPageChange?.(currentPage - 1)}
                        className="inline-flex items-center gap-1 rounded-md border border-stone-300 bg-white px-2 py-1 font-bold text-stone-700 hover:border-ink hover:text-ink disabled:opacity-40"
                      >
                        <ChevronLeft size={13} aria-hidden="true" />
                        Prev
                      </button>
                      <span className="px-1.5 font-semibold tabular-nums">
                        Page {currentPage} of {totalPages}
                      </span>
                      <button
                        type="button"
                        disabled={currentPage >= totalPages}
                        onClick={() => props.onPageChange?.(currentPage + 1)}
                        className="inline-flex items-center gap-1 rounded-md border border-stone-300 bg-white px-2 py-1 font-bold text-stone-700 hover:border-ink hover:text-ink disabled:opacity-40"
                      >
                        Next
                        <ChevronRight size={13} aria-hidden="true" />
                      </button>
                    </div>
                  </div>
                )}
              </>
            )}

            {/* Advanced patterns & preview disclosure */}
            <div className="border-t border-stone-100">
              <button
                type="button"
                onClick={props.onToggleAdvanced}
                aria-expanded={props.advancedOpen}
                aria-controls="trace-advanced"
                className="flex w-full items-center gap-2.5 px-5 py-4 text-left text-sm font-semibold text-stone-700 transition hover:bg-stone-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-cloud-dark sm:px-6"
              >
                <FlaskConical size={16} aria-hidden="true" />
                Advanced
                <ChevronDown
                  size={16}
                  aria-hidden="true"
                  className={`ml-auto transition-transform ${props.advancedOpen ? 'rotate-180' : ''}`}
                />
              </button>
              <div id="trace-advanced" hidden={!props.advancedOpen} className="space-y-5 px-5 pb-5 sm:px-6 sm:pb-6">
                <div className="space-y-3">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <label htmlFor="trace-filters" className="block text-xs font-extrabold uppercase tracking-wide text-stone-700">
                      Span pattern overrides
                    </label>
                    {saved.can_manage && (
                      <button
                        type="button"
                        disabled={props.busy}
                        onClick={() => {
                          props.onAdvancedTextChange(EXAMPLE_SPAN_PATTERNS);
                          if (!props.samples.trim()) {
                            props.onSamplesChange(EXAMPLE_SAMPLE_SPANS);
                          }
                        }}
                        className="rounded-md border border-stone-300 bg-white px-2.5 py-1 text-[11px] font-bold text-stone-700 transition hover:border-ink hover:text-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark disabled:opacity-40"
                      >
                        Insert example
                      </button>
                    )}
                  </div>

                  <p id="trace-filter-hint" className="text-xs leading-5 text-stone-600">
                    Optional fallback rules for unmarked operations that don&apos;t have a ticked or unticked row above. Put one pattern per line under{' '}
                    <code className="rounded bg-stone-100 px-1 py-0.5 font-mono text-[11px] text-ink">[keep spans]</code> or{' '}
                    <code className="rounded bg-stone-100 px-1 py-0.5 font-mono text-[11px] text-ink">[drop spans]</code>. Patterns match normalised operation names (e.g.{' '}
                    <code className="font-mono text-[11px]">POST /orders/:id</code> or <code className="font-mono text-[11px]">checkout.completed</code>).
                  </p>

                  <textarea
                    id="trace-filters"
                    aria-describedby="trace-filter-hint"
                    aria-invalid={Boolean(advancedSyntaxError)}
                    value={advancedText}
                    disabled={props.busy || !saved.can_manage}
                    onChange={e => props.onAdvancedTextChange(e.target.value)}
                    rows={12}
                    placeholder={`${SPAN_PATTERN_HELP}\n\n${EXAMPLE_SPAN_PATTERNS}`}
                    spellCheck={false}
                    autoCapitalize="none"
                    className={`block w-full resize-y rounded-lg border-2 bg-stone-50/70 p-3.5 font-mono text-xs leading-6 text-stone-800 placeholder:text-stone-400 focus:bg-white focus:outline-none focus:ring-[3px] focus:ring-cloud-dark disabled:opacity-60 ${
                      advancedSyntaxError ? 'border-red-600' : 'border-ink focus:border-ink'
                    }`}
                  />

                  {advancedSyntaxError && (
                    <p role="alert" className="text-xs font-semibold text-red-700">
                      {advancedSyntaxError}
                    </p>
                  )}

                </div>

                <div className="space-y-3 border-t border-stone-100 pt-4">
                  <label htmlFor="trace-samples" className="block text-xs font-semibold text-stone-700">
                    Test sample span names
                  </label>
                  <textarea
                    id="trace-samples"
                    value={props.samples}
                    disabled={props.busy}
                    onChange={e => props.onSamplesChange(e.target.value)}
                    rows={3}
                    placeholder={'POST /graphql\ncheckout.completed'}
                    spellCheck={false}
                    className="block w-full rounded-lg border-2 border-ink p-3 font-mono text-xs leading-6 placeholder:text-stone-400 focus:border-ink focus:outline-none focus:ring-[3px] focus:ring-cloud-dark"
                  />
                  <button
                    type="button"
                    disabled={props.busy}
                    onClick={props.onRunPreview}
                    className={secondaryButton}
                  >
                    Run preview
                    <ArrowRight size={14} aria-hidden="true" />
                  </button>
                  {preview && (preview.sample_results?.length ?? 0) > 0 && (
                    <div aria-live="polite" className="overflow-hidden rounded-lg border-2 border-ink">
                      <ul className="max-h-64 divide-y divide-stone-100 overflow-y-auto">
                        {preview.sample_results!.map((span, i) => (
                          <li key={i} className="flex items-start justify-between gap-4 px-3 py-2.5 text-sm">
                            <div className="min-w-0">
                              <p className="break-all font-mono text-xs leading-5">{span.name || 'JSON sample'}</p>
                              {span.drop_pattern ? (
                                <p className="mt-0.5 text-xs text-stone-500">
                                  [drop spans] <code>{span.drop_pattern}</code>
                                </p>
                              ) : span.drop ? (
                                <p className="mt-0.5 text-xs text-stone-500">Not matched</p>
                              ) : (
                                span.pattern && (
                                  <p className="mt-0.5 break-all text-xs text-stone-400">
                                    Matches <code>{span.pattern}</code>
                                  </p>
                                )
                              )}
                            </div>
                            <span
                              className={`shrink-0 rounded-md px-2 py-0.5 text-xs font-medium ${
                                span.drop
                                  ? 'bg-stone-100 text-stone-600'
                                  : 'bg-emerald-200 text-ink ring-2 ring-inset ring-ink'
                              }`}
                            >
                              {span.drop ? 'Excluded' : 'Kept'}
                            </span>
                          </li>
                        ))}
                      </ul>
                    </div>
                  )}
                </div>
              </div>
            </div>

            <footer className="sticky bottom-0 z-10 flex flex-wrap items-center justify-between gap-3 rounded-b-[13px] border-t-2 border-stone-200 bg-stone-50/95 px-5 py-3.5 backdrop-blur-sm sm:px-6">
              <div className="space-y-0.5">
                <p role="status" className="flex items-center gap-1.5 text-xs text-stone-600">
                  {props.message ? (
                    <>
                      <Check size={14} className="text-emerald-600" aria-hidden="true" />
                      <span className="font-semibold text-emerald-800">{props.message}</span>
                    </>
                  ) : !saved.can_manage ? (
                    'Only administrators can edit trace ingestion rules.'
                  ) : dirty ? (
                    <span className="font-semibold text-ink">
                      Unsaved changes · up to ~{displayThreadsPerDay.toLocaleString()} threads/day
                    </span>
                  ) : (
                    'Up to date'
                  )}
                </p>
              </div>
              {saved.can_manage && (
                <div className="flex items-center gap-3">
                  {dirty && (
                    <button
                      type="button"
                      disabled={props.busy}
                      onClick={props.onDiscard}
                      className="rounded px-2 py-2 text-sm text-stone-500 hover:text-stone-900 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark disabled:opacity-40"
                    >
                      Discard
                    </button>
                  )}
                  <button
                    type="button"
                    disabled={props.busy || !dirty}
                    onClick={props.onSave}
                    className="rounded-lg border-[2.5px] border-ink bg-pitch px-4 py-2 text-sm font-extrabold text-ink shadow-sm press focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark focus-visible:ring-offset-2 disabled:opacity-40"
                  >
                    Save changes
                  </button>
                </div>
              )}
            </footer>
          </div>

          <div className="space-y-3 text-xs text-stone-500">
            <p>Direct SDK events bypass these filters.</p>
            <details className="group">
              <summary className="flex w-fit cursor-pointer list-none items-center gap-1.5 rounded text-stone-500 hover:text-stone-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark [&::-webkit-details-marker]:hidden">
                <Info size={13} aria-hidden="true" />
                How filtering works
                <ChevronDown size={13} aria-hidden="true" className="transition-transform group-open:rotate-180" />
              </summary>
              <ul className="mt-3 list-disc space-y-2 pl-5 leading-5">
                <li>Tick observed operations above or mark spans explicitly with Threadify OTel attributes to ingest them as steps.</li>
                <li>Use step name overrides to align span names with rulebook step names, and thread key attributes to correlate spans into threads.</li>
                <li>Advanced patterns match normalised operation names with exact strings, a single trailing <code>*</code>, or Go/RE2 <code>regex:</code> expressions. Explicit rows above always win, and <code>[drop spans]</code> overrides <code>[keep spans]</code>.</li>
                <li>Changes apply to subsequent OTLP batches on every replica.</li>
              </ul>
            </details>
          </div>
        </>
      )}
    </section>
  );
}

// TraceIngestionTab loads per-team OpenTelemetry operations and coordinates saves and previews.
export function TraceIngestionTab() {
  const { activeTeams } = useTeams();
  const defaultSlug = activeTeams.find(t => t.isDefault)?.slug ?? activeTeams[0]?.slug ?? '';

  const [selectedTeam, setSelectedTeam] = useState('');
  const [saved, setSaved] = useState<OTelTeamOperationsResponse | null>(null);
  const [drafts, setDrafts] = useState<Record<string, RowDraft>>({});
  const [advancedText, setAdvancedText] = useState('');
  const [search, setSearch] = useState('');
  const [serviceFilter, setServiceFilter] = useState('');
  const [statusFilter, setStatusFilter] = useState<StatusFilter>('all');
  const [sortOrder, setSortOrder] = useState<SortOrder>('frequent');
  const [page, setPage] = useState(1);
  const [expandedKey, setExpandedKey] = useState<string | null>(null);
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const [samples, setSamples] = useState('');
  const [preview, setPreview] = useState<OTelPreviewResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [message, setMessage] = useState('');

  const effectiveTeam = selectedTeam || defaultSlug;

  // Hydrate draft rows and pattern editor from the latest server snapshot.
  const applySnapshot = useCallback((result: OTelTeamOperationsResponse) => {
    setSaved(result);
    setDrafts(buildDraftMap(result.operations ?? []));
    setAdvancedText(formatTraceFilters(result.advanced ?? { include: [], exclude: [] }));
    setPreview(null);
  }, []);

  const load = useCallback(async (teamSlug: string) => {
    setBusy(true);
    setError('');
    setMessage('');
    try {
      const result = await api.getOTelOperations(teamSlug || undefined);
      applySnapshot(result);
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : 'Failed to load OpenTelemetry operations.');
    } finally {
      setLoading(false);
      setBusy(false);
    }
  }, [applySnapshot]);

  useEffect(() => {
    void load(effectiveTeam);
  }, [effectiveTeam, load]);

  // Update one operation row's draft state while clearing stale preview results.
  const updateRow = useCallback((op: OTelOperationView, patch: Partial<RowDraft>) => {
    const key = operationRowKey(op.service, op.operation);
    setDrafts(prev => {
      const current = prev[key] ?? {
        service: op.service,
        operation: op.operation,
        ticked: op.ticked,
        step_name: op.step_name ?? '',
        thread_key_attribute: op.thread_key_attribute ?? '',
      };
      return { ...prev, [key]: { ...current, ...patch } };
    });
    setPreview(null);
    setMessage('');
  }, []);

  // Persist explicit row rules and advanced span patterns for the active team.
  const save = useCallback(async () => {
    if (!saved) return;
    setBusy(true);
    setError('');
    setMessage('');
    try {
      const rows = buildSaveRows(saved.operations ?? [], drafts);
      const advanced = toAdvancedPatterns(advancedText);
      const updated = await api.saveOTelOperations({
        team: effectiveTeam || undefined,
        revision: saved.revision,
        rows,
        advanced,
      });
      applySnapshot(updated);
      setMessage('Changes saved');
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : 'Failed to save OpenTelemetry operations.');
    } finally {
      setBusy(false);
    }
  }, [saved, drafts, advancedText, effectiveTeam, applySnapshot]);

  // Preview estimated daily volume and sample span matches against current draft rules.
  const runPreview = useCallback(async () => {
    if (!saved) return;
    setBusy(true);
    setError('');
    setMessage('');
    setPreview(null);
    try {
      const rows = buildSaveRows(saved.operations ?? [], drafts);
      const advanced = toAdvancedPatterns(advancedText);
      const result = await api.previewOTelOperations({
        team: effectiveTeam || undefined,
        rows,
        advanced,
        sample_spans: lines(samples),
      });
      setPreview(result);
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : 'Failed to preview OpenTelemetry rules.');
    } finally {
      setBusy(false);
    }
  }, [saved, drafts, advancedText, effectiveTeam, samples]);

  return (
    <TraceIngestionView
      saved={saved}
      drafts={drafts}
      advancedText={advancedText}
      samples={samples}
      preview={preview}
      search={search}
      serviceFilter={serviceFilter}
      statusFilter={statusFilter}
      sortOrder={sortOrder}
      page={page}
      expandedKey={expandedKey}
      advancedOpen={advancedOpen}
      busy={busy}
      loading={loading}
      error={error}
      message={message}
      teams={activeTeams}
      selectedTeam={effectiveTeam}
      onSelectTeam={slug => {
        setSelectedTeam(slug);
        setServiceFilter('');
        setStatusFilter('all');
        setPage(1);
        setExpandedKey(null);
        setMessage('');
        setError('');
      }}
      onSearchChange={val => {
        setSearch(val);
        setPage(1);
      }}
      onServiceFilterChange={val => {
        setServiceFilter(val);
        setPage(1);
      }}
      onStatusFilterChange={val => {
        setStatusFilter(val);
        setPage(1);
      }}
      onSortOrderChange={val => {
        setSortOrder(val);
        setPage(1);
      }}
      onPageChange={setPage}
      onToggleExpandRow={key => setExpandedKey(prev => (prev === key ? null : key))}
      onToggleRow={(op, ticked) => {
        updateRow(op, { ticked });
        if (!ticked) {
          const k = operationRowKey(op.service, op.operation);
          setExpandedKey(prev => (prev === k ? null : prev));
        }
      }}
      onUpdateRow={updateRow}
      onAdvancedTextChange={value => {
        setAdvancedText(value);
        setPreview(null);
        setMessage('');
      }}
      onToggleAdvanced={() => setAdvancedOpen(prev => !prev)}
      onSamplesChange={value => {
        setSamples(value);
        setPreview(null);
      }}
      onRunPreview={() => void runPreview()}
      onReload={() => void load(effectiveTeam)}
      onDiscard={() => {
        if (saved) applySnapshot(saved);
        setError('');
        setMessage('');
      }}
      onSave={() => void save()}
    />
  );
}
