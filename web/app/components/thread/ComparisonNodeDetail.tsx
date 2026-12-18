import {
  AlertTriangle, ArrowRight, Ban, BookOpen, CheckCircle2, Clock,
  EyeOff, Shield, ShieldAlert, Sparkles, Timer, Workflow as JobIcon, XCircle,
} from 'lucide-react';
import { ThreadRulebookLink } from './ThreadRulebookLink';
import type {
  AttachedRuleCheck, ComparisonFlowNode, ComparisonRulebookInfo, ComparisonTimer, StepDenial, JobRunInfo, Thread,
} from '~/lib/graphql';
import { attachedRulesOf, formatStepDuration, formatTimerDelta, nodeMeta } from './comparison-layout';

const STATUS_BADGE: Record<string, [string, string]> = {
  passed: ['Passed', 'bg-green-200 text-ink border-ink'],
  triggered: ['Triggered', 'bg-cloud-light text-ink border-ink'],
  completed: ['Completed', 'bg-green-200 text-ink border-ink'],
  hit: ['Fired', 'bg-green-200 text-ink border-ink'],
  violated: ['Violated', 'bg-peach text-ink border-ink'],
  failed: ['Failed', 'bg-red-200 text-ink border-ink'],
  denied: ['Denied', 'bg-coral/40 text-ink border-ink'],
  unexpected: ['Unexpected', 'bg-grape text-ink border-ink'],
  pending_next: ['Expected next', 'bg-sun text-ink border-ink'],
  timer_pending: ['Timer ticking', 'bg-cloud-light text-ink border-ink'],
  timer_cancelled: ['Cancelled early', 'bg-stone-200 text-stone-700 border-ink/50'],
  running: ['Running', 'bg-cloud-light text-ink border-ink'],
  in_progress: ['In progress', 'bg-cloud-light text-ink border-ink'],
  missing: ['Missing job', 'bg-red-200 text-ink border-ink'],
  unpublished: ['Draft only', 'bg-sun-light text-ink border-ink'],
  unreached: ['Not reached', 'bg-stone-100 text-stone-600 border-ink/40'],
  pending: ['Pending', 'bg-sun-light text-ink border-ink'],
};

const SEV_CLS: Record<string, string> = {
  critical: 'bg-red-200 text-ink border-ink',
  major: 'bg-peach text-ink border-ink',
  warning: 'bg-sun-light text-ink border-ink',
  minor: 'bg-cloud-light text-ink border-ink',
  info: 'bg-stone-100 text-stone-700 border-ink/40',
};

const fmtTime = (iso?: string) => {
  if (!iso) return '—';
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? iso : d.toLocaleString();
};

export function ComparisonNodeDetail({
  node, thread, jobRuns, timers, rulebooks, onOpenActualStep,
}: {
  node: ComparisonFlowNode;
  thread?: Pick<Thread, 'rulebookName' | 'rulebookVersion' | 'rulebookId'>;
  jobRuns: JobRunInfo[];
  timers: ComparisonTimer[];
  rulebooks?: ComparisonRulebookInfo[];
  onOpenActualStep?: (stepName: string, idempotencyKey?: string) => void;
}) {
  const m = nodeMeta(node);
  const defaultBadge: [string, string] =
    node.status === 'missing' && node.kind === 'step'
      ? ['Missing prerequisite', 'bg-red-200 text-ink border-ink']
      : STATUS_BADGE[node.status] ?? [node.status, 'bg-stone-100 text-ink border-ink/50'];
  const [statusLabel, statusCls] = defaultBadge;
  const attachedRules: AttachedRuleCheck[] = attachedRulesOf(node);
  const violations: any[] = Array.isArray(m.violations) ? m.violations : [];
  const denials: StepDenial[] = Array.isArray(m.denials) ? m.denials : [];
  const denialCount = Number(m.denialCount ?? 0);
  const runCount = Number(m.runCount ?? 0);
  const matchingRuns = node.kind === 'job' ? jobRuns.filter(r => r.jobName === node.label) : [];
  const matchingTimer = node.kind === 'rule'
    ? timers.find(t => t.rule === node.label && (!m.rulebook || t.rulebook === m.rulebook))
    : undefined;
  const attachedRuleNames = new Set(attachedRules.map(r => r.name));
  const extraViolations = violations.filter(v => !v.rule || !attachedRuleNames.has(v.rule));

  return (
    <div className="space-y-4">
      <div className="rounded-xl border-2 border-ink bg-cream/60 p-4 shadow-sm">
        <div className="flex flex-wrap items-center gap-2">
          <span className="rounded-md border border-ink bg-white px-2 py-0.5 text-[10px] font-extrabold uppercase text-ink">{node.kind}</span>
          <span className={`rounded-full border-2 px-2.5 py-0.5 text-xs font-extrabold ${statusCls}`}>{statusLabel}</span>
          {m.severity && <span className={`rounded-md border px-2 py-0.5 text-[10px] font-extrabold uppercase ${SEV_CLS[m.severity] ?? SEV_CLS.info}`}>{m.severity}</span>}
          {!node.expected && node.actual && node.kind === 'step' && (
            <span className="rounded-md border border-ink bg-grape px-2 py-0.5 text-[10px] font-extrabold uppercase text-ink">Off-spec</span>
          )}
        </div>
        <h3 className="mt-2 break-words font-mono text-base font-bold text-ink">{node.label}</h3>
        {node.subtitle && <p className="mt-1 text-xs text-stone-600">{node.subtitle}</p>}

        <div className="mt-3 grid grid-cols-2 gap-2 text-xs">
          <div className="rounded-lg border border-ink/30 bg-white px-3 py-2">
            <div className="text-[10px] font-bold uppercase text-stone-500">Rulebook expected</div>
            <div className="mt-0.5 font-bold text-ink">{node.expected ? 'Yes · Declared' : m.referenced ? 'Referenced by a check' : 'No · Undeclared'}</div>
          </div>
          <div className="rounded-lg border border-ink/30 bg-white px-3 py-2">
            <div className="text-[10px] font-bold uppercase text-stone-500">Thread did</div>
            <div className="mt-0.5 font-bold text-ink">
              {node.actual
                ? node.kind === 'job' ? `Triggered (${runCount}×)` : node.kind === 'rule' ? 'Evaluated' : 'Executed'
                : denialCount > 0 ? `Blocked (${denialCount}×)` : 'Never happened'}
            </div>
          </div>
        </div>

        {node.kind === 'step' && node.actual && onOpenActualStep && m.stepName && (
          <button
            type="button"
            onClick={() => onOpenActualStep(m.stepName, m.idempotencyKey)}
            className="mt-3 inline-flex items-center gap-1.5 rounded-lg border-2 border-ink bg-sun px-3 py-1.5 text-xs font-extrabold text-ink shadow-sm press"
          >
            Open full step details &amp; context <ArrowRight className="h-3.5 w-3.5" />
          </button>
        )}
      </div>

      {node.kind === 'rule' && (
        <div className="space-y-3 text-xs">
          {m.rulebook && (
            <div className="flex items-center gap-2 rounded-xl border-2 border-ink/20 bg-white px-3.5 py-2.5">
              <BookOpen className="h-4 w-4 shrink-0 text-stone-500" />
              <ThreadRulebookLink name={m.rulebook} version={m.rulebookVersion} rule={node.label} thread={thread} />
            </div>
          )}
          {m.description && <p className="rounded-xl border border-stone-200 bg-white p-3.5 text-sm text-stone-700">{m.description}</p>}
          <div className="rounded-xl border border-stone-200 bg-white p-3.5 space-y-2">
            <div className="text-[11px] font-extrabold uppercase text-stone-500">Triggers</div>
            {(['on', 'before', 'triggers'] as const).map(key => Array.isArray(m[key]) && m[key].length > 0 && (
              <div key={key} className="flex flex-wrap items-center gap-1.5">
                <span className="rounded bg-stone-100 px-1.5 py-0.5 font-mono font-bold text-stone-700">{key === 'triggers' ? 'triggerStep' : key}</span>
                {(m[key] as string[]).map(item => <code key={item} className="rounded border border-stone-200 bg-cream px-1.5 py-0.5 text-ink">{item}</code>)}
              </div>
            ))}
            {m.timerWait && (
              <div className="flex flex-wrap items-center gap-1.5">
                <span className="rounded bg-cloud-light px-1.5 py-0.5 font-mono font-bold text-ink">after {m.timerWait}</span>
                {matchingTimer?.triggerStep && <span className="text-stone-600">from <code className="font-mono text-ink">{matchingTimer.triggerStep}</code></span>}
              </div>
            )}
          </div>
          {matchingTimer && (
            <div className="rounded-xl border-2 border-ink/30 bg-cloud-light/40 p-3.5 space-y-1">
              <div className="flex items-center gap-1.5 font-extrabold text-ink">
                <Timer className="h-4 w-4" /> Timer: <span className="capitalize">{matchingTimer.status}</span>
              </div>
              {matchingTimer.deadlineAt && (
                <div className="text-stone-700">
                  Deadline: <span className="font-mono">{fmtTime(matchingTimer.deadlineAt)}</span>
                  {matchingTimer.status === 'pending' && (
                    <span className="ml-2 rounded-full border border-ink bg-sun px-2 py-0.5 font-bold text-ink">{formatTimerDelta(matchingTimer.deadlineAt)}</span>
                  )}
                </div>
              )}
              {matchingTimer.message && <p className="text-stone-600">{matchingTimer.message}</p>}
            </div>
          )}
        </div>
      )}

      {attachedRules.length > 0 && (
        <div className="space-y-2.5 text-xs">
          <div className="flex items-center gap-1.5 text-[11px] font-extrabold uppercase text-stone-600">
            <Shield className="h-3.5 w-3.5" /> Rule checks on this {node.kind} ({attachedRules.length})
          </div>
          {attachedRules.map(rule => {
            const [rLabel, rCls] = STATUS_BADGE[rule.status] ?? [rule.status, 'bg-stone-100 text-ink border-ink/50'];
            const ruleTimer = timers.find(t => t.rule === rule.name && t.rulebook === rule.rulebook);
            return (
              <div
                key={`${rule.rulebook}:${rule.name}`}
                className={`rounded-xl border-2 border-ink p-3.5 space-y-2 shadow-sm ${
                  rule.status === 'violated'
                    ? 'bg-red-50/80'
                    : rule.status === 'denied'
                      ? 'bg-rose-50/80'
                      : rule.status === 'timer_pending'
                        ? 'bg-cloud-light/40'
                        : 'bg-white'
                }`}
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="font-extrabold text-ink">{rule.name}</span>
                  <div className="flex flex-wrap items-center gap-1">
                    <span className={`rounded-full border px-2 py-0.5 text-[10px] font-extrabold ${rCls}`}>{rLabel}</span>
                    {rule.severity && (
                      <span className={`rounded border px-1.5 py-0.5 text-[10px] font-extrabold uppercase ${SEV_CLS[rule.severity] ?? SEV_CLS.info}`}>
                        {rule.severity}
                      </span>
                    )}
                  </div>
                </div>

                {rule.description && <p className="text-stone-700">{rule.description}</p>}

                <div className="flex flex-wrap items-center justify-between gap-2 text-[11px] text-stone-600">
                  <div className="flex flex-wrap items-center gap-1.5">
                    {rule.trigger && (
                      <span className="rounded bg-stone-100 px-1.5 py-0.5 font-mono font-bold text-stone-700">{rule.trigger}</span>
                    )}
                    {rule.rulebook && <ThreadRulebookLink name={rule.rulebook} version={rule.rulebookVersion} rule={rule.name} />}
                  </div>
                </div>

                {rule.stepReferences && rule.stepReferences.length > 0 && (
                  <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                    <span className="font-bold text-stone-500">References:</span>
                    {rule.stepReferences.map(req => (
                      <code key={req} className="rounded border border-stone-200 bg-cream px-1.5 py-0.5 font-mono text-ink">
                        {req}
                      </code>
                    ))}
                  </div>
                )}

                {rule.violations && rule.violations.length > 0 ? (
                  <div className="space-y-1.5">
                    {rule.violations.map((v, idx) => (
                      <div key={idx} className="rounded-lg border border-red-300 bg-white/90 p-2.5 space-y-1">
                        <p className="font-semibold text-red-900">{v.message}</p>
                        {v.evidence != null && (
                          <pre className="max-h-32 overflow-auto rounded bg-ink p-2 font-mono text-[10.5px] text-cream">
                            {JSON.stringify(v.evidence, null, 2)}
                          </pre>
                        )}
                      </div>
                    ))}
                  </div>
                ) : rule.message && (rule.status === 'violated' || rule.status === 'denied') ? (
                  <p className="rounded-lg border border-red-300 bg-white/90 p-2.5 font-semibold text-red-900">{rule.message}</p>
                ) : null}

                {ruleTimer && (
                  <div className="rounded-lg border border-ink/25 bg-white/80 p-2.5 space-y-1">
                    <div className="flex items-center gap-1.5 font-bold text-ink">
                      <Timer className="h-3.5 w-3.5" /> Timer ({ruleTimer.wait}): <span className="capitalize">{ruleTimer.status}</span>
                    </div>
                    {ruleTimer.deadlineAt && (
                      <div className="text-stone-700">
                        Deadline: <span className="font-mono">{fmtTime(ruleTimer.deadlineAt)}</span>
                        {ruleTimer.status === 'pending' && (
                          <span className="ml-2 rounded-full border border-ink bg-sun px-2 py-0.5 font-bold text-ink">
                            {formatTimerDelta(ruleTimer.deadlineAt)}
                          </span>
                        )}
                      </div>
                    )}
                    {ruleTimer.message && <p className="text-stone-600">{ruleTimer.message}</p>}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}

      {m.nextMode && (
        <div className="rounded-xl border-2 border-ink bg-sun-light/70 p-3.5 text-xs space-y-1">
          <div className="flex items-center gap-1.5 font-extrabold text-ink">
            <Sparkles className="h-4 w-4" />
            {m.nextMode === '$threadify.strict' ? 'Strict next-step gate' : 'Guided next-step suggestion'}
          </div>
          <p className="text-stone-800">{m.nextReason || (m.nextMode === '$threadify.strict' ? 'Other steps are blocked until this step succeeds.' : 'Advisory expectation surfaced to callers and agents.')}</p>
        </div>
      )}

      {node.kind === 'job' && (
        <div className="space-y-3 text-xs">
          {(['declaredSteps', 'fusedOperations'] as const).map(key => Array.isArray(m[key]) && m[key].length > 0 && (
            <div key={key} className="rounded-xl border border-stone-200 bg-white p-3.5">
              <div className="mb-1.5 text-[11px] font-extrabold uppercase text-stone-500">
                {key === 'declaredSteps' ? 'Declared job steps' : 'Fused operations'}
              </div>
              <div className="flex flex-wrap gap-1.5">
                {(m[key] as string[]).map(item => <code key={item} className="rounded-md border border-stone-200 bg-cream px-2 py-0.5 text-ink">{item}</code>)}
              </div>
            </div>
          ))}
          <div className="space-y-2">
            <div className="text-[11px] font-extrabold uppercase text-stone-500">Triggered runs ({matchingRuns.length})</div>
            {matchingRuns.length === 0 ? (
              <div className="rounded-xl border border-dashed border-stone-300 bg-stone-50 p-3.5 text-stone-600">
                Referenced by the rulebook, but no run was triggered on this thread.
              </div>
            ) : matchingRuns.map(run => (
              <div key={run.id} className="rounded-xl border-2 border-ink bg-white p-3 space-y-2 shadow-sm">
                <div className="flex items-center justify-between gap-2">
                  <span className="flex items-center gap-1.5 font-mono font-bold text-ink">
                    <JobIcon className="h-3.5 w-3.5" /> v{run.jobVersion} · {run.id.slice(0, 8)}
                  </span>
                  <span className={`rounded-full border border-ink px-2 py-0.5 text-[10px] font-extrabold uppercase ${
                    run.status === 'completed' ? 'bg-green-200' : run.status === 'failed' ? 'bg-red-200' : 'bg-cloud-light'
                  }`}>{run.status}</span>
                </div>
                <div className="flex flex-wrap gap-x-3 text-stone-600">
                  <span>Trigger: {run.triggerType}</span>
                  <span>Attempts: {run.attemptCount}</span>
                  {run.startedAt && run.completedAt && <span>Duration: {formatStepDuration(run.startedAt, run.completedAt)}</span>}
                </div>
                {run.error && <div className="rounded-lg border border-red-300 bg-red-50 p-2 font-mono text-[11px] text-red-800">{run.error}</div>}
                {run.steps.length > 0 && (
                  <div className="border-t border-stone-200 pt-2 space-y-1">
                    {run.steps.map(ws => (
                      <div key={`${ws.runId}-${ws.seq}`} className="flex items-center justify-between rounded bg-stone-50 px-2 py-1">
                        <span className="flex items-center gap-1.5 font-mono text-ink">
                          {ws.status === 'completed' ? <CheckCircle2 className="h-3.5 w-3.5 text-pitch-dark" /> : <XCircle className="h-3.5 w-3.5 text-red-600" />}
                          {ws.stepName}
                        </span>
                        <span className="text-[10px] font-semibold uppercase text-stone-500">{ws.status}</span>
                      </div>
                    ))}
                  </div>
                )}
              </div>
            ))}
          </div>
        </div>
      )}

      {extraViolations.length > 0 && (
        <div className="space-y-2">
          <div className="flex items-center gap-1.5 text-[11px] font-extrabold uppercase text-red-700">
            <AlertTriangle className="h-3.5 w-3.5" /> Violations ({extraViolations.length})
          </div>
          {extraViolations.map((v, idx) => (
            <div key={idx} className="rounded-xl border-2 border-ink bg-red-50 p-3 text-xs space-y-1.5">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="font-bold text-ink">{v.rule || 'Rule violation'}</span>
                {v.rulebook && <ThreadRulebookLink name={v.rulebook} version={v.rulebookVersion ?? rulebooks?.find(book => book.name === v.rulebook)?.version} rule={v.rule || undefined} />}
                {v.severity && <span className={`rounded border px-1.5 py-0.5 text-[10px] font-extrabold uppercase ${SEV_CLS[v.severity] ?? SEV_CLS.major}`}>{v.severity}</span>}
              </div>
              <p className="text-stone-800">{v.message}</p>
              {v.evidence != null && (
                <pre className="max-h-36 overflow-auto rounded-lg bg-ink p-2 font-mono text-[11px] text-cream">{JSON.stringify(v.evidence, null, 2)}</pre>
              )}
            </div>
          ))}
        </div>
      )}

      {denials.length > 0 && (
        <div className="space-y-2">
          <div className="flex items-center gap-1.5 text-[11px] font-extrabold uppercase text-coral">
            <Ban className="h-3.5 w-3.5" /> Denied attempts ({denials.reduce((s, d) => s + (d.count || 1), 0)})
          </div>
          {denials.map((d, i) => <DenialCard key={`${d.step}-${d.rule}-${i}`} denial={d} thread={thread} />)}
        </div>
      )}

      {node.kind === 'event' && (m.startedAt || m.finishedAt) && (
        <div className="rounded-xl border border-stone-200 bg-white p-3.5 text-xs">
          <div className="flex items-center gap-1.5 font-bold text-stone-700"><Clock className="h-3.5 w-3.5" /> Timestamp</div>
          <div className="mt-1 font-mono text-ink">{fmtTime(m.startedAt ?? m.finishedAt)}</div>
        </div>
      )}
    </div>
  );
}

function DenialCard({ denial: d, thread }: { denial: StepDenial; thread?: Pick<Thread, 'rulebookName' | 'rulebookVersion' | 'rulebookId'> }) {
  const linkableRule = d.rule && !d.rule.startsWith('$') && thread?.rulebookName;
  return (
    <div className="rounded-xl border-2 border-ink bg-white p-3 text-xs space-y-1 shadow-sm">
      <div className="flex items-center justify-between gap-2">
        <span className="font-mono font-bold text-ink">{d.step}</span>
        <span className="rounded-full border border-ink bg-coral/30 px-2 py-0.5 text-[10px] font-extrabold text-ink">{d.count}× denied</span>
      </div>
      <p className="text-stone-800">{d.message}</p>
      <div className="flex flex-wrap items-center gap-x-3 text-[11px] text-stone-500">
        <span className="inline-flex items-center gap-1">
          Rule:{' '}
          {linkableRule ? (
            <ThreadRulebookLink name={thread.rulebookName!} rule={d.rule} thread={thread} className="inline-flex items-center gap-1 font-mono font-bold text-ink underline decoration-stone-400 underline-offset-2 hover:decoration-ink">
              <code>{d.rule}</code>
            </ThreadRulebookLink>
          ) : (
            <code className="font-mono text-ink">{d.rule}</code>
          )}
        </span>
        {d.actor && <span>Actor: <code className="font-mono text-ink">{d.actor}</code></span>}
        <span>Last: {fmtTime(d.lastAt)}</span>
      </div>
    </div>
  );
}

export function OmittedStepsDetail({
  omittedSteps, rulebooks,
}: {
  omittedSteps?: Record<string, number>;
  rulebooks: ComparisonRulebookInfo[];
}) {
  const entries = Object.entries(omittedSteps ?? {}).sort((a, b) => b[1] - a[1]);
  const scoped = rulebooks.filter(rb => rb.stepScope);
  return (
    <div className="space-y-4 text-xs">
      <div className="rounded-xl border-2 border-ink bg-cream/70 p-4 text-stone-700">
        <div className="flex items-center gap-2 font-extrabold text-ink"><EyeOff className="h-4 w-4" /> Steps dropped by step scope</div>
        <p className="mt-1">Ignored steps are dropped at ingest and counted here so noise doesn&apos;t bloat the ledger.</p>
      </div>
      {scoped.map(rb => (
        <div key={rb.name} className="rounded-xl border border-stone-200 bg-white p-3 space-y-1">
          <div className="font-mono font-bold text-ink">{rb.name} v{rb.version}</div>
          <div className="text-stone-600">
            Allow: <code className="font-mono text-ink">{rb.stepScope?.allowMode}</code>
            {rb.stepScope?.onUnknown && <> · Unknown: <code className="font-mono text-ink">{rb.stepScope.onUnknown}</code></>}
          </div>
          {rb.stepScope?.ignore?.length ? (
            <div className="flex flex-wrap gap-1">{rb.stepScope.ignore.map(p => <code key={p} className="rounded bg-stone-100 px-1.5 py-0.5 text-ink">{p}</code>)}</div>
          ) : null}
        </div>
      ))}
      <div className="divide-y divide-stone-200 overflow-hidden rounded-xl border-2 border-ink bg-white">
        {entries.length === 0 ? (
          <p className="p-3 text-stone-500">No steps were omitted on this thread.</p>
        ) : entries.map(([name, count]) => (
          <div key={name} className="flex items-center justify-between px-3.5 py-2.5">
            <code className="font-mono font-semibold text-ink">{name}</code>
            <span className="rounded-full border border-ink bg-stone-100 px-2 py-0.5 font-extrabold text-ink">{count}×</span>
          </div>
        ))}
      </div>
    </div>
  );
}

export function DenialsListDetail({ denials, thread }: { denials: StepDenial[]; thread?: Pick<Thread, 'rulebookName' | 'rulebookVersion' | 'rulebookId'> }) {
  return (
    <div className="space-y-3 text-xs">
      <div className="rounded-xl border-2 border-ink bg-coral/15 p-4 text-stone-700">
        <div className="flex items-center gap-2 font-extrabold text-ink"><ShieldAlert className="h-4 w-4" /> Blocked step attempts</div>
        <p className="mt-1">Coalesced <code className="font-mono">can()</code> denials, <code className="font-mono">$next.strict</code> blocks, and disallowed step attempts.</p>
      </div>
      {denials.length === 0 ? <p className="text-stone-500">No steps were denied on this thread.</p> : denials.map((d, i) => <DenialCard key={`${d.step}-${d.rule}-${i}`} denial={d} thread={thread} />)}
    </div>
  );
}
