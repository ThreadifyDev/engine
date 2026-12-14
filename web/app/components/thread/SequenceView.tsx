import { useMemo, useState } from 'react';
import { AlertTriangle, Check, ChevronDown, Clock, RefreshCw, Search, Timer, X } from 'lucide-react';
import type { StepStateInfo, Thread, ThreadComparisonFlow } from '~/lib/graphql';
import { buildSequence, currentSteps, elapsed, filterSequence, instant, stepKey, type StartGroup, type StepRules } from './execution';
import { RuleBadge } from './ExecutionRules';
import { SequenceExpectations } from './SequenceExpectations';
import { formatStepDuration, summarizeComparisonFlow } from './comparison-layout';

interface SequenceProps {
  thread: Thread;
  live: boolean;
  onLiveChange: (enabled: boolean) => void;
  flow?: ThreadComparisonFlow;
  rules: Map<StepStateInfo, StepRules>;
  showRules: boolean;
  selectedService: string | null;
  onServiceSelect: (name: string | null) => void;
  onStepClick: (step: StepStateInfo) => void;
}

function Status({ status }: { status: string }) {
  const [Icon, style] = status === 'success' ? [Check, 'bg-mint'] as const
    : status === 'failed' || status === 'error' ? [X, 'bg-coral-light'] as const
    : status === 'violated' ? [AlertTriangle, 'bg-peach'] as const
    : [Clock, 'bg-cloud-light'] as const;
  return (
    <span className={`grid h-[22px] w-[22px] shrink-0 place-items-center rounded-full border-2 border-ink ${style}`} title={status.replaceAll('_', ' ')}>
      <Icon className="h-3.5 w-3.5" strokeWidth={3} /><span className="sr-only">{status.replaceAll('_', ' ')}</span>
    </span>
  );
}

function SequenceStep({ step, rules, selectedService, onStepClick, showRules, live, showKey }: {
  step: StepStateInfo;
  rules?: StepRules;
  selectedService?: string | null;
  onStepClick: (step: StepStateInfo) => void;
  showRules: boolean;
  live: boolean;
  showKey: boolean;
}) {
  const duration = formatStepDuration(step.startedAt, step.finishedAt);
  const matches = !selectedService || step.actorService === selectedService;
  const current = step.status === 'in_progress' || step.status === 'pending';
  const label = step.status === 'in_progress' ? 'Running now' : step.status === 'pending' ? 'Pending' : 'Last result';
  const details = [step.actorService, duration, step.status !== 'success' && !(live && current) && step.status.replaceAll('_', ' ')]
    .filter(Boolean).join(' · ');
  return (
    <button type="button" onClick={() => onStepClick(step)}
      className={`sequence-step flex w-full min-w-0 items-center gap-2 rounded-xl border-2 border-ink px-3 py-2.5 text-left shadow-sm transition-colors hover:bg-cloud-light focus-visible:outline-cloud-dark ${!matches ? 'opacity-50 hover:opacity-100' : ''} ${selectedService && matches ? 'bg-cloud-light' : 'bg-white'}`}>
      <Status status={step.status} />
      <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">
        <span className="block text-sm font-extrabold">{step.stepName}</span>
        <span className="mt-0.5 flex flex-wrap items-center gap-x-1 text-xs font-semibold text-stone-600">
          {live && <strong className="w-full text-ink sm:w-auto">{label}</strong>}
          {details && <span>{details}</span>}
          {showKey && step.idempotencyKey && <span className="font-mono">{step.idempotencyKey}</span>}
          {step.retryCount > 0 && (
            <span className="inline-flex items-center gap-1">
              <RefreshCw className="h-3 w-3" />{step.retryCount} {step.retryCount === 1 ? 'retry' : 'retries'}
            </span>
          )}
        </span>
      </span>
      {showRules && <span className="sequence-check shrink-0"><RuleBadge rules={rules} history={!live} /></span>}
    </button>
  );
}

function SequenceGroup({ group, origin, selectedService, onStepClick, rules, showRules, live, repeated }: Pick<SequenceProps, 'live' | 'selectedService' | 'onStepClick' | 'rules' | 'showRules'> & {
  group: StartGroup; origin?: bigint; repeated?: Set<string>;
}) {
  const [expanded, setExpanded] = useState(false);
  const { steps, time, observed, running, runningCount } = group;
  const together = steps.length > 1;
  const shown = expanded || steps.length <= 4 || selectedService ? steps : steps.slice(0, 4);
  const start = time != null && origin != null ? (time === origin ? '0 ms' : '+' + elapsed(time - origin)) : 'Unknown';
  return (
    <li className="sequence-group">
      <div className="flex flex-col items-end justify-center gap-1 text-right">
        <span title={(observed ? steps[0].firstSeenAt : steps[0].startedAt) ?? undefined}
          className="max-w-full font-mono text-[11px] font-bold tabular-nums [overflow-wrap:anywhere] sm:text-xs">{start}</span>
        {observed && <span className="text-[11px] font-bold text-stone-600">First seen</span>}
        {together && <span className="rounded-md bg-sun px-1.5 py-0.5 text-[11px] font-extrabold">Same start</span>}
      </div>
      <div aria-hidden="true" className="sequence-rail relative grid place-items-center">
        <span className={`relative rounded-full border-2 border-ink ${together ? 'h-3.5 w-3.5 bg-sun' : 'h-3 w-3 bg-white'}`} />
      </div>
      <div className="sequence-steps">
        {shown.map(step => (
          <SequenceStep key={stepKey(step)} step={step} rules={rules.get(step)} selectedService={selectedService}
            showRules={showRules} onStepClick={onStepClick} live={live} showKey={!!repeated?.has(step.stepName)} />
        ))}
        {steps.length > 4 && !selectedService && (
          <button type="button" className="col-span-full flex items-center gap-1 py-1 text-left text-xs font-extrabold hover:underline"
            aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>
            <ChevronDown className={`h-4 w-4 ${expanded ? 'rotate-180' : ''}`} />
            {expanded ? 'Show fewer' : `Show ${steps.length - shown.length} more with the same start`}
          </button>
        )}
        {!live && runningCount > 0 && (
          <div className={`min-w-0 self-center px-2 text-xs font-semibold text-stone-600 [overflow-wrap:anywhere] ${together ? 'col-span-full' : ''}`}>
            <span className="mb-1 flex items-center gap-1 font-extrabold text-ink"><Timer className="h-4 w-4" />{observed ? 'In progress when first seen' : 'Overlapped with'}</span>
            {running.map(s => s.stepName).join(' · ')}
            {runningCount > running.length && ` · +${runningCount - running.length} more`}
          </div>
        )}
      </div>
    </li>
  );
}

export default function SequenceView({ thread, live, onLiveChange, flow, onServiceSelect, ...props }: SequenceProps) {
  const [query, setQuery] = useState('');
  const [status, setStatus] = useState('');
  const active = thread.status === 'active';
  const groups = useMemo(() => buildSequence(thread.steps ?? [], active), [thread.steps, active]);
  const focus = useMemo(() => {
    if (!live) return;
    const { latest, running, pending } = currentSteps(thread.steps ?? []);
    const current = new Set([...latest, ...running, ...pending]);
    const names = new Set<string>();
    const repeated = new Set<string>();
    for (const step of current) {
      if (names.has(step.stepName)) repeated.add(step.stepName);
      names.add(step.stepName);
    }
    const visible = groups.flatMap(group => {
      const steps = group.steps.filter(step => current.has(step));
      return steps.length ? [{ ...group, steps }] : [];
    });
    return { visible, repeated, running: running.length };
  }, [live, thread.steps, groups]);
  const visible = useMemo(() => focus?.visible ?? filterSequence(groups, query, status, props.rules), [focus, groups, query, status, props.rules]);
  const summary = useMemo(() => live && flow?.hasRulebook ? summarizeComparisonFlow(flow) : null, [live, flow]);
  const total = thread.steps?.length ?? 0;
  const filtered = visible !== groups;
  const services = useMemo(() => [...new Set(thread.steps?.flatMap(s => s.actorService ? [s.actorService] : []))].sort(), [thread.steps]);
  const started = instant(thread.startedAt);
  const first = groups[0]?.time;
  const origin = started != null && first != null && started <= first ? started : first;
  const end = instant(thread.completedAt);
  return (
    <section className="sequence-view overflow-hidden rounded-2xl border-2 border-ink bg-stone-50 text-ink shadow-sm" aria-label="Execution sequence">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b-2 border-ink bg-white px-4 py-3">
        <div className="flex flex-wrap items-center gap-x-3">
          <h2 className="text-base sm:text-lg">Execution sequence</h2>
          {active && (
            <button type="button" role="switch" aria-checked={live} onClick={() => onLiveChange(!live)}
              title="Follow current work and upcoming steps. Turn off to see the full sequence."
              className="flex min-h-9 items-center gap-2 rounded-lg px-1.5 text-sm font-extrabold hover:bg-stone-100 focus-visible:outline-cloud-dark">
              Live
              <span className={`flex h-6 w-10 items-center rounded-full border-2 border-ink p-0.5 ${live ? 'justify-end bg-mint' : 'bg-stone-200'}`}>
                <span className="h-4 w-4 rounded-full border-2 border-ink bg-white" />
              </span>
            </button>
          )}
          {!live && <span role="status" className="text-xs font-semibold text-stone-600">
            {filtered && `${visible.reduce((n, g) => n + g.steps.length, 0)} of `}{total} {total === 1 ? 'step' : 'steps'}
          </span>}
        </div>
        {summary && summary.expectedSteps > 0 && (
          <span className="text-xs font-bold text-stone-600" title="Each step name counts once, including repeated calls.">
            {summary.matchedSteps} of {summary.expectedSteps} expected steps reached
          </span>
        )}
        {!live && total > 0 && (
          <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
            <label className="flex min-w-0 grow items-center gap-2 rounded-lg border-2 border-ink px-2 py-1.5 text-xs focus-within:ring-2 focus-within:ring-cloud">
              <Search aria-hidden="true" className="h-4 w-4 shrink-0 text-stone-500" />
              <input type="search" aria-label="Search steps, services or idempotency keys" placeholder="Search steps…"
                value={query} onChange={e => setQuery(e.target.value)} className="w-36 min-w-0 flex-1 font-semibold outline-none" />
            </label>
            <select aria-label="Filter by status" value={status} onChange={e => setStatus(e.target.value)}
              className="grow rounded-lg border-2 border-ink bg-white px-2 py-1.5 text-xs font-bold shadow-sm">
              <option value="">All statuses</option>
              <option value="success">Success</option>
              <option value="failed">Failed</option>
              <option value="in_progress">In progress</option>
              <option value="violated">Violated</option>
            </select>
            {services.length > 1 && (
              <select aria-label="Highlight service" value={props.selectedService ?? ''} onChange={e => onServiceSelect(e.target.value || null)}
                className="max-w-full grow truncate rounded-lg border-2 border-ink bg-white px-2 py-1.5 text-xs font-bold shadow-sm sm:max-w-52">
                <option value="">All services</option>
                {services.map(name => <option key={name} value={name}>{name}</option>)}
              </select>
            )}
          </div>
        )}
      </div>
      {!live && groups.length === 0 ? (
        <p className="p-6 text-center text-sm font-semibold text-stone-600">{active ? 'Waiting for the first step' : 'No steps recorded'}</p>
      ) : !live && visible.length === 0 ? (
        <div className="p-6 text-center text-sm font-semibold text-stone-600">
          No matching steps.{' '}
          <button type="button" onClick={() => { setQuery(''); setStatus(''); }} className="font-bold text-ink underline">Clear filters</button>
        </div>
      ) : (
        <ol className="px-2 py-2 sm:max-h-[65vh] sm:overflow-y-auto sm:px-4">
          {visible.map(group => (
            <SequenceGroup key={group.observed ? stepKey(group.steps[0]) : String(group.time)} group={group} origin={origin}
              {...props} live={live} selectedService={live ? null : props.selectedService} repeated={focus?.repeated} />
          ))}
          {focus && (
            <>
              <li className="sequence-group items-center text-xs font-bold">
                <span className="text-right">Now</span>
                <span aria-hidden="true" className="sequence-rail relative grid h-full place-items-center">
                  <span className="relative h-3 w-3 rounded-full border-2 border-ink bg-mint" />
                </span>
                <span role="status" className="py-3 pl-1 text-stone-600">
                  {focus.running ? `${focus.running} ${focus.running === 1 ? 'step' : 'steps'} running` :
                    total ? 'No steps are running.' : 'Waiting for the first step.'}
                </span>
              </li>
              <SequenceExpectations thread={thread} flow={flow} showRules={props.showRules} />
            </>
          )}
          {!active && (
            <li className="sequence-group items-center text-xs font-bold">
              <span className="text-right font-mono text-[11px] [overflow-wrap:anywhere]">
                {end != null && origin != null && end >= origin && '+' + elapsed(end - origin)}
              </span>
              <span aria-hidden="true" className="sequence-rail relative grid h-full place-items-center">
                <span className="relative h-3 w-3 rounded-full border-2 border-ink bg-stone-300" />
              </span>
              <span className="py-3 pl-1">Thread {thread.status}</span>
            </li>
          )}
        </ol>
      )}
    </section>
  );
}
