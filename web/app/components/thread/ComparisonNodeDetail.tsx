import { Link } from 'react-router';
import {
  AlertTriangle,
  ArrowRight,
  Ban,
  BookOpen,
  CheckCircle2,
  Clock,
  EyeOff,
  ExternalLink,
  GitBranch,
  Play,
  ShieldAlert,
  Sparkles,
  Timer,
  Workflow,
  XCircle,
} from 'lucide-react';
import { rulebookLink } from '~/components/contracts/rulebook';
import type {
  ComparisonFlowNode,
  ComparisonRulebookInfo,
  ComparisonTimer,
  StepDenial,
  WorkflowRunInfo,
} from '~/lib/graphql';
import { formatStepDuration, formatTimerDelta } from './comparison-layout';

const STATUS_BADGE: Record<string, { label: string; cls: string }> = {
  passed: { label: 'Passed', cls: 'bg-green-200 text-ink border-ink' },
  completed: { label: 'Completed', cls: 'bg-green-200 text-ink border-ink' },
  hit: { label: 'Fired', cls: 'bg-green-200 text-ink border-ink' },
  violated: { label: 'Violated', cls: 'bg-peach text-ink border-ink' },
  failed: { label: 'Failed', cls: 'bg-red-200 text-ink border-ink' },
  denied: { label: 'Denied', cls: 'bg-coral/40 text-ink border-ink' },
  unexpected: { label: 'Unexpected', cls: 'bg-grape text-ink border-ink' },
  pending_next: { label: 'Expected next', cls: 'bg-sun text-ink border-ink' },
  timer_pending: { label: 'Timer ticking', cls: 'bg-cloud-light text-ink border-ink' },
  timer_cancelled: { label: 'Cancelled early', cls: 'bg-stone-200 text-stone-700 border-ink/50' },
  running: { label: 'Running', cls: 'bg-cloud-light text-ink border-ink' },
  in_progress: { label: 'In progress', cls: 'bg-cloud-light text-ink border-ink' },
  skipped: { label: 'Skipped', cls: 'bg-stone-200 text-stone-700 border-ink/60' },
  missing: { label: 'Missing workflow', cls: 'bg-red-200 text-ink border-ink' },
  unpublished: { label: 'Draft only', cls: 'bg-sun-light text-ink border-ink' },
  unreached: { label: 'Not reached', cls: 'bg-stone-100 text-stone-600 border-ink/40' },
  pending: { label: 'Pending', cls: 'bg-sun-light text-ink border-ink' },
};

const SEVERITY_BADGE: Record<string, string> = {
  critical: 'bg-red-200 text-ink border-ink',
  major: 'bg-peach text-ink border-ink',
  warning: 'bg-sun-light text-ink border-ink',
  minor: 'bg-cloud-light text-ink border-ink',
  info: 'bg-stone-100 text-stone-700 border-ink/40',
};

function fmtTime(iso?: string): string {
  if (!iso) return '—';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString();
}

export interface ComparisonNodeDetailProps {
  node: ComparisonFlowNode;
  workflowRuns: WorkflowRunInfo[];
  timers: ComparisonTimer[];
  onOpenActualStep?: (stepName: string, idempotencyKey?: string) => void;
}

export function ComparisonNodeDetail({
  node,
  workflowRuns,
  timers,
  onOpenActualStep,
}: ComparisonNodeDetailProps) {
  const badge = STATUS_BADGE[node.status] ?? {
    label: node.status,
    cls: 'bg-stone-100 text-ink border-ink/50',
  };
  const meta = node.metadata ?? {};
  const violations = Array.isArray(meta.violations) ? meta.violations : [];
  const denials = Array.isArray(meta.denials) ? (meta.denials as StepDenial[]) : [];
  const matchingRuns =
    node.kind === 'workflow'
      ? workflowRuns.filter(run => run.workflowName === node.label)
      : [];
  const matchingTimer =
    node.kind === 'rule'
      ? timers.find(t => t.rule === node.label && (!node.rulebook || t.rulebook === node.rulebook))
      : undefined;

  return (
    <div className="space-y-5">
      {/* Header card */}
      <div className="rounded-xl border-2 border-ink bg-cream/60 p-4 shadow-sm">
        <div className="flex flex-wrap items-center gap-2">
          <span className="rounded-md border border-ink bg-white px-2 py-0.5 text-[10px] font-extrabold uppercase tracking-wider text-ink">
            {node.kind}
          </span>
          <span className={`rounded-full border-2 px-2.5 py-0.5 text-xs font-extrabold ${badge.cls}`}>
            {badge.label}
          </span>
          {node.severity && (
            <span
              className={`rounded-md border px-2 py-0.5 text-[10px] font-extrabold uppercase tracking-wide ${
                SEVERITY_BADGE[node.severity] ?? SEVERITY_BADGE.info
              }`}
            >
              {node.severity}
            </span>
          )}
          {!node.expected && node.actual && node.kind === 'step' && (
            <span className="rounded-md border border-ink bg-grape px-2 py-0.5 text-[10px] font-extrabold uppercase tracking-wide text-ink">
              Off-spec
            </span>
          )}
        </div>

        <h3 className="mt-2.5 break-words font-mono text-base font-bold text-ink">{node.label}</h3>
        {node.subtitle && <p className="mt-1 text-xs text-stone-600">{node.subtitle}</p>}

        {/* Expected vs Actual comparison pills */}
        <div className="mt-3 grid grid-cols-2 gap-2 text-xs">
          <div className="rounded-lg border border-ink/30 bg-white px-3 py-2">
            <div className="text-[10px] font-bold uppercase tracking-wider text-stone-500">Rulebook expected</div>
            <div className="mt-0.5 font-bold text-ink">
              {node.expected ? 'Yes · Declared' : 'No · Undeclared'}
            </div>
          </div>
          <div className="rounded-lg border border-ink/30 bg-white px-3 py-2">
            <div className="text-[10px] font-bold uppercase tracking-wider text-stone-500">Thread did</div>
            <div className="mt-0.5 font-bold text-ink">
              {node.actual
                ? node.kind === 'workflow'
                  ? `Triggered (${node.runCount}×)`
                  : node.kind === 'rule'
                    ? 'Evaluated'
                    : 'Executed'
                : node.denialCount > 0
                  ? `Blocked (${node.denialCount}×)`
                  : 'Never happened'}
            </div>
          </div>
        </div>

        {node.kind === 'step' && node.actual && onOpenActualStep && node.stepName && (
          <button
            type="button"
            onClick={() => onOpenActualStep(node.stepName!, node.idempotencyKey)}
            className="mt-3 inline-flex items-center gap-1.5 rounded-lg border-2 border-ink bg-sun px-3 py-1.5 text-xs font-extrabold text-ink shadow-sm press"
          >
            Open full step details &amp; context
            <ArrowRight className="h-3.5 w-3.5" />
          </button>
        )}
      </div>

      {/* Rule-specific details */}
      {node.kind === 'rule' && (
        <div className="space-y-4">
          {node.rulebook && (
            <div className="flex items-center justify-between rounded-xl border-2 border-ink/20 bg-white px-3.5 py-2.5 text-xs">
              <div className="flex items-center gap-2">
                <BookOpen className="h-4 w-4 text-stone-500" />
                <span className="font-semibold text-stone-600">Rulebook</span>
                <span className="font-mono font-bold text-ink">
                  {node.rulebook}
                  {node.rulebookVersion ? ` v${node.rulebookVersion}` : ''}
                </span>
              </div>
              <Link
                to={rulebookLink(node.rulebook, node.rulebookVersion)}
                className="inline-flex items-center gap-1 font-bold text-ink underline underline-offset-2 hover:text-pitch-dark"
              >
                View
                <ExternalLink className="h-3 w-3" />
              </Link>
            </div>
          )}

          {typeof meta.description === 'string' && meta.description && (
            <div className="rounded-xl border border-stone-200 bg-white p-3.5 text-sm text-stone-700">
              {meta.description}
            </div>
          )}

          {/* Triggers */}
          <div className="rounded-xl border border-stone-200 bg-white p-3.5 space-y-2 text-xs">
            <div className="text-[11px] font-extrabold uppercase tracking-wider text-stone-500">
              When this rule runs
            </div>
            {Array.isArray(meta.on) && meta.on.length > 0 && (
              <div className="flex flex-wrap items-center gap-1.5">
                <span className="rounded bg-stone-100 px-1.5 py-0.5 font-mono font-bold text-stone-700">on</span>
                {(meta.on as string[]).map(item => (
                  <code key={item} className="rounded border border-stone-200 bg-cream px-1.5 py-0.5 text-ink">
                    {item}
                  </code>
                ))}
              </div>
            )}
            {Array.isArray(meta.before) && meta.before.length > 0 && (
              <div className="flex flex-wrap items-center gap-1.5">
                <span className="rounded bg-stone-100 px-1.5 py-0.5 font-mono font-bold text-stone-700">before</span>
                {(meta.before as string[]).map(item => (
                  <code key={item} className="rounded border border-stone-200 bg-cream px-1.5 py-0.5 text-ink">
                    {item}
                  </code>
                ))}
              </div>
            )}
            {node.timerWait && (
              <div className="flex flex-wrap items-center gap-1.5">
                <span className="rounded bg-cloud-light px-1.5 py-0.5 font-mono font-bold text-ink">
                  after {node.timerWait}
                </span>
                {matchingTimer?.triggerStep && (
                  <span className="text-stone-600">
                    from <code className="font-mono text-ink">{matchingTimer.triggerStep}</code>
                  </span>
                )}
              </div>
            )}
            {Array.isArray(meta.triggers) && meta.triggers.length > 0 && (
              <div className="flex flex-wrap items-center gap-1.5 pt-1">
                <span className="rounded bg-grape/50 px-1.5 py-0.5 font-mono font-bold text-ink">
                  triggerWorkflow
                </span>
                {(meta.triggers as string[]).map(wf => (
                  <code key={wf} className="rounded border border-ink/20 bg-white px-1.5 py-0.5 text-ink">
                    {wf}
                  </code>
                ))}
              </div>
            )}
          </div>

          {/* Timer state */}
          {matchingTimer && (
            <div className="rounded-xl border-2 border-ink/30 bg-cloud-light/40 p-3.5 text-xs space-y-1">
              <div className="flex items-center gap-1.5 font-extrabold text-ink">
                <Timer className="h-4 w-4" />
                Timer status: <span className="capitalize">{matchingTimer.status.replace('_', ' ')}</span>
              </div>
              {matchingTimer.deadlineAt && (
                <div className="text-stone-700">
                  Deadline: <span className="font-mono">{fmtTime(matchingTimer.deadlineAt)}</span>
                  {matchingTimer.status === 'pending' && (
                    <span className="ml-2 rounded-full border border-ink bg-sun px-2 py-0.5 font-bold text-ink">
                      {formatTimerDelta(matchingTimer.deadlineAt)}
                    </span>
                  )}
                </div>
              )}
              {matchingTimer.message && <p className="text-stone-600">{matchingTimer.message}</p>}
            </div>
          )}
        </div>
      )}

      {/* Pending next-step expectation details */}
      {node.nextMode && (
        <div className="rounded-xl border-2 border-ink bg-sun-light/70 p-3.5 text-xs space-y-1">
          <div className="flex items-center gap-1.5 font-extrabold text-ink">
            <Sparkles className="h-4 w-4" />
            {node.nextMode === '$threadify.strict' ? 'Strict next-step gate' : 'Guided next-step suggestion'}
          </div>
          {node.nextReason ? (
            <p className="text-stone-800">{node.nextReason}</p>
          ) : (
            <p className="text-stone-700">
              {node.nextMode === '$threadify.strict'
                ? 'Other steps will be blocked until this step succeeds.'
                : 'Advisory expectation surfaced to callers and agents.'}
            </p>
          )}
        </div>
      )}

      {/* Workflow runs details */}
      {node.kind === 'workflow' && (
        <div className="space-y-3">
          {Array.isArray(meta.declaredSteps) && meta.declaredSteps.length > 0 && (
            <div className="rounded-xl border border-stone-200 bg-white p-3.5 text-xs">
              <div className="mb-2 text-[11px] font-extrabold uppercase tracking-wider text-stone-500">
                Declared workflow steps
              </div>
              <div className="flex flex-wrap gap-1.5">
                {(meta.declaredSteps as string[]).map(st => (
                  <code key={st} className="rounded-md border border-stone-200 bg-cream px-2 py-0.5 text-ink">
                    {st}
                  </code>
                ))}
              </div>
            </div>
          )}

          {Array.isArray(meta.fusedOperations) && meta.fusedOperations.length > 0 && (
            <div className="rounded-xl border border-stone-200 bg-white p-3.5 text-xs">
              <div className="mb-2 text-[11px] font-extrabold uppercase tracking-wider text-stone-500">
                Fused operations
              </div>
              <div className="flex flex-wrap gap-1.5">
                {(meta.fusedOperations as string[]).map(op => (
                  <code key={op} className="rounded-md border border-stone-200 bg-cloud-light/60 px-2 py-0.5 text-ink">
                    {op}
                  </code>
                ))}
              </div>
            </div>
          )}

          <div className="space-y-2">
            <div className="text-[11px] font-extrabold uppercase tracking-wider text-stone-500">
              Triggered runs ({matchingRuns.length})
            </div>
            {matchingRuns.length === 0 ? (
              <div className="rounded-xl border border-dashed border-stone-300 bg-stone-50 p-4 text-xs text-stone-600">
                This workflow is referenced by the rulebook, but no run was triggered on this thread.
              </div>
            ) : (
              matchingRuns.map(run => (
                <div key={run.id} className="rounded-xl border-2 border-ink bg-white p-3.5 text-xs space-y-2 shadow-sm">
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-1.5 font-mono font-bold text-ink">
                      <Workflow className="h-3.5 w-3.5" />
                      v{run.workflowVersion} · {run.id.slice(0, 8)}
                    </div>
                    <span
                      className={`rounded-full border px-2 py-0.5 text-[10px] font-extrabold uppercase ${
                        run.status === 'completed'
                          ? 'border-ink bg-green-200 text-ink'
                          : run.status === 'failed'
                            ? 'border-ink bg-red-200 text-ink'
                            : 'border-ink bg-cloud-light text-ink'
                      }`}
                    >
                      {run.status}
                    </span>
                  </div>
                  <div className="flex flex-wrap gap-x-4 gap-y-1 text-stone-600">
                    <span>Trigger: {run.triggerType}</span>
                    <span>Attempts: {run.attemptCount}</span>
                    {run.startedAt && run.completedAt && (
                      <span>Duration: {formatStepDuration(run.startedAt, run.completedAt)}</span>
                    )}
                  </div>
                  {run.error && (
                    <div className="rounded-lg border border-red-300 bg-red-50 p-2 font-mono text-[11px] text-red-800">
                      {run.error}
                    </div>
                  )}
                  {run.steps && run.steps.length > 0 && (
                    <div className="border-t border-stone-200 pt-2 space-y-1">
                      <div className="text-[10px] font-extrabold uppercase tracking-wider text-stone-500">
                        Checkpointed steps
                      </div>
                      {run.steps.map(ws => (
                        <div
                          key={`${ws.runId}-${ws.seq}`}
                          className="flex items-center justify-between rounded-md bg-stone-50 px-2 py-1"
                        >
                          <div className="flex items-center gap-1.5 font-mono text-ink">
                            {ws.status === 'completed' ? (
                              <CheckCircle2 className="h-3.5 w-3.5 text-pitch-dark" />
                            ) : (
                              <XCircle className="h-3.5 w-3.5 text-red-600" />
                            )}
                            <span>{ws.stepName}</span>
                          </div>
                          <span className="text-[10px] font-semibold uppercase text-stone-500">{ws.status}</span>
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              ))
            )}
          </div>
        </div>
      )}

      {/* Violations list */}
      {violations.length > 0 && (
        <div className="space-y-2">
          <div className="flex items-center gap-1.5 text-[11px] font-extrabold uppercase tracking-wider text-red-700">
            <AlertTriangle className="h-3.5 w-3.5" />
            Violations ({violations.length})
          </div>
          {violations.map((v: any, idx: number) => (
            <div key={idx} className="rounded-xl border-2 border-ink bg-red-50 p-3 text-xs space-y-1.5">
              <div className="flex items-center justify-between gap-2">
                <span className="font-bold text-ink">{v.Rule || v.rule || 'Rule violation'}</span>
                {v.Severity && (
                  <span
                    className={`rounded border px-1.5 py-0.5 text-[10px] font-extrabold uppercase ${
                      SEVERITY_BADGE[v.Severity] ?? SEVERITY_BADGE.major
                    }`}
                  >
                    {v.Severity}
                  </span>
                )}
              </div>
              <p className="text-stone-800">{v.Message || v.message}</p>
              {(v.StepName || v.Timestamp) && (
                <div className="flex flex-wrap gap-3 text-[11px] text-stone-500">
                  {v.StepName && <span>Step: <code className="font-mono text-ink">{v.StepName}</code></span>}
                  {v.Timestamp && <span>{fmtTime(v.Timestamp)}</span>}
                </div>
              )}
              {v.Evidence !== undefined && v.Evidence !== null && (
                <pre className="mt-1 max-h-36 overflow-auto rounded-lg bg-ink p-2 font-mono text-[11px] text-cream">
                  {JSON.stringify(v.Evidence, null, 2)}
                </pre>
              )}
            </div>
          ))}
        </div>
      )}

      {/* Denials list */}
      {denials.length > 0 && (
        <div className="space-y-2">
          <div className="flex items-center gap-1.5 text-[11px] font-extrabold uppercase tracking-wider text-coral">
            <Ban className="h-3.5 w-3.5" />
            Denied attempts ({denials.reduce((sum, d) => sum + (d.count || 1), 0)})
          </div>
          {denials.map((d, idx) => (
            <div key={`${d.step}-${d.rule}-${idx}`} className="rounded-xl border-2 border-ink bg-coral/15 p-3 text-xs space-y-1">
              <div className="flex items-center justify-between gap-2">
                <span className="font-mono font-bold text-ink">{d.step}</span>
                <span className="rounded-full border border-ink bg-white px-2 py-0.5 text-[10px] font-extrabold text-ink">
                  {d.count}× blocked
                </span>
              </div>
              <p className="text-stone-800">{d.message}</p>
              <div className="flex flex-wrap gap-x-3 gap-y-0.5 text-[11px] text-stone-600">
                <span>Rule: <code className="font-mono text-ink">{d.rule}</code></span>
                {d.actor && <span>Actor: <code className="font-mono text-ink">{d.actor}</code></span>}
                <span>Last: {fmtTime(d.lastAt)}</span>
              </div>
            </div>
          ))}
        </div>
      )}

      {/* Event timestamps */}
      {node.kind === 'event' && (node.startedAt || node.finishedAt) && (
        <div className="rounded-xl border border-stone-200 bg-white p-3.5 text-xs space-y-1">
          <div className="flex items-center gap-1.5 font-bold text-stone-700">
            <Clock className="h-3.5 w-3.5" />
            Timestamp
          </div>
          <div className="font-mono text-ink">{fmtTime(node.startedAt ?? node.finishedAt)}</div>
        </div>
      )}
    </div>
  );
}

/** Sidebar content for reviewing Omitted/Ignored steps and Step Scope policies. */
export function OmittedStepsDetail({
  omittedSteps,
  rulebooks,
}: {
  omittedSteps?: Record<string, number>;
  rulebooks: ComparisonRulebookInfo[];
}) {
  const entries = Object.entries(omittedSteps ?? {}).sort((a, b) => b[1] - a[1]);
  const scopedRulebooks = rulebooks.filter(rb => rb.stepScope);

  return (
    <div className="space-y-5">
      <div className="rounded-xl border-2 border-ink bg-cream/70 p-4 text-xs text-stone-700">
        <div className="flex items-center gap-2 font-extrabold text-ink">
          <EyeOff className="h-4 w-4" />
          Steps dropped by rulebook step scope
        </div>
        <p className="mt-1">
          Ignored steps are dropped at ingest and counted here so high-volume noise does not bloat the thread ledger.
        </p>
      </div>

      {scopedRulebooks.length > 0 && (
        <div className="space-y-2">
          <div className="text-[11px] font-extrabold uppercase tracking-wider text-stone-500">
            Configured step scope
          </div>
          {scopedRulebooks.map(rb => (
            <div key={rb.name} className="rounded-xl border border-stone-200 bg-white p-3.5 text-xs space-y-1.5">
              <div className="font-mono font-bold text-ink">
                {rb.name} v{rb.version}
              </div>
              <div className="text-stone-600">
                Allow mode: <code className="font-mono text-ink">{rb.stepScope?.allowMode}</code>
                {rb.stepScope?.onUnknown && (
                  <> · Unknown policy: <code className="font-mono text-ink">{rb.stepScope.onUnknown}</code></>
                )}
              </div>
              {rb.stepScope?.ignore && rb.stepScope.ignore.length > 0 && (
                <div className="flex flex-wrap gap-1">
                  <span className="text-stone-500">Ignore:</span>
                  {rb.stepScope.ignore.map(pat => (
                    <code key={pat} className="rounded bg-stone-100 px-1.5 py-0.5 text-ink">
                      {pat}
                    </code>
                  ))}
                </div>
              )}
            </div>
          ))}
        </div>
      )}

      <div className="space-y-2">
        <div className="text-[11px] font-extrabold uppercase tracking-wider text-stone-500">
          Omitted step counts ({entries.reduce((s, [, c]) => s + c, 0)} total)
        </div>
        {entries.length === 0 ? (
          <p className="text-xs text-stone-500">No steps were omitted on this thread.</p>
        ) : (
          <div className="divide-y divide-stone-200 overflow-hidden rounded-xl border-2 border-ink bg-white">
            {entries.map(([name, count]) => (
              <div key={name} className="flex items-center justify-between px-3.5 py-2.5 text-xs">
                <code className="font-mono font-semibold text-ink">{name}</code>
                <span className="rounded-full border border-ink bg-stone-100 px-2 py-0.5 font-extrabold text-ink">
                  {count}×
                </span>
              </div>
            ))}
          </div>
        )}
      </div>
    </div>
  );
}

/** Sidebar content listing all denials across the thread. */
export function DenialsListDetail({ denials }: { denials: StepDenial[] }) {
  return (
    <div className="space-y-3">
      <div className="rounded-xl border-2 border-ink bg-coral/15 p-4 text-xs text-stone-700">
        <div className="flex items-center gap-2 font-extrabold text-ink">
          <ShieldAlert className="h-4 w-4" />
          Blocked step attempts
        </div>
        <p className="mt-1">
          Coalesced <code className="font-mono">can()</code> denials, <code className="font-mono">$next.strict</code> blocks, and disallowed step attempts recorded on this thread.
        </p>
      </div>
      {denials.length === 0 ? (
        <p className="text-xs text-stone-500">No steps were denied on this thread.</p>
      ) : (
        denials.map((d, idx) => (
          <div key={`${d.step}-${d.rule}-${idx}`} className="rounded-xl border-2 border-ink bg-white p-3.5 text-xs space-y-1.5 shadow-sm">
            <div className="flex items-center justify-between gap-2">
              <span className="font-mono font-bold text-ink">{d.step}</span>
              <span className="rounded-full border border-ink bg-coral/30 px-2 py-0.5 text-[10px] font-extrabold text-ink">
                {d.count}× denied
              </span>
            </div>
            <p className="text-stone-800">{d.message}</p>
            <div className="flex flex-wrap gap-x-3 gap-y-0.5 text-[11px] text-stone-500">
              <span>Rule: <code className="font-mono text-ink">{d.rule}</code></span>
              {d.actor && <span>Actor: <code className="font-mono text-ink">{d.actor}</code></span>}
              <span>Last: {fmtTime(d.lastAt)}</span>
            </div>
          </div>
        ))
      )}
    </div>
  );
}

export { GitBranch, Play };
