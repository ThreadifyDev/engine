import { useEffect, useState } from 'react';
import { AlertTriangle, Ban, BookOpen, ChevronRight, LockKeyhole, ShieldCheck, Sparkles, Timer } from 'lucide-react';
import type { ComparisonTimer, NextStepExpectation, Thread } from '~/lib/graphql';
import { formatTimerDelta } from './comparison-layout';
import type { StepRules } from './execution';

export function RulesToggle({ enabled, onChange }: { enabled: boolean; onChange: () => void }) {
  return (
    <button type="button" role="switch" aria-checked={enabled} onClick={onChange}
      title="Show or hide rule details. Enforcement stays active."
      className="flex min-h-11 shrink-0 items-center justify-center gap-2 rounded-lg px-2 text-sm font-extrabold text-ink hover:bg-stone-100">
      <BookOpen className="h-4 w-4" /> Show rules
      <span className={`flex h-6 w-10 items-center rounded-full border-2 border-ink p-0.5 ${enabled ? 'justify-end bg-mint' : 'bg-stone-200'}`}>
        <span className="h-4 w-4 rounded-full border-2 border-ink bg-white" />
      </span>
    </button>
  );
}

export function RuleBadge({ rules }: { rules?: StepRules }) {
  if (!rules) return null;
  const { checks, issueCount, warningOnly } = rules;
  const pending = checks.some(c => c.status === 'timer_pending');
  const passed = checks.filter(c => c.status === 'passed').length;
  if (!issueCount && !pending && !passed) return null;
  const issue = warningOnly ? 'warning' : 'violation';
  const label = issueCount ? `${issueCount} ${issue}${issueCount === 1 ? '' : 's'}` : pending ? 'Timer active' : `${passed} passed`;
  const Icon = issueCount ? AlertTriangle : pending ? Timer : ShieldCheck;
  const colors = issueCount ? (warningOnly ? 'bg-amber-100 text-amber-900' : 'bg-orange-100 text-orange-900')
    : pending ? 'bg-cloud-light text-blue-900' : 'bg-pitch-100 text-pitch-900';
  return (
    <span title={rules.message || label} className={`inline-flex w-fit shrink-0 items-center gap-1 rounded-md px-1.5 py-1 text-[11px] font-extrabold leading-none ${colors}`}>
      <Icon className="h-3.5 w-3.5" />
      <span>{label}</span>
    </span>
  );
}

export function RuleDetails({ rules }: { rules?: StepRules }) {
  if (!rules?.checks.length && !rules?.shared) return null;
  return (
    <section className="mb-4 rounded-xl border-2 border-ink bg-cream p-3 text-xs">
      <h3 className="mb-2 flex items-center gap-2 text-sm font-extrabold"><BookOpen className="h-4 w-4" />Rule checks</h3>
      {rules.shared && <p>Compare groups checks by step name. Only validations matched to this occurrence appear here.</p>}
      {rules.checks.map((check, i) => (
        <div key={i} className="flex flex-wrap items-baseline justify-between gap-1 border-t border-stone-200 py-2 last:pb-0">
          <span className="min-w-0 font-bold [overflow-wrap:anywhere]">{check.name} · {check.rulebook}</span>
          <span className="font-extrabold capitalize">{check.status.replaceAll('_', ' ')}</span>
          {check.message && <p className="w-full text-stone-700 [overflow-wrap:anywhere]">{check.message}</p>}
        </div>
      ))}
    </section>
  );
}

function NextCard({ next, now }: { next: NextStepExpectation; now: number }) {
  const strict = next.mode === '$threadify.strict';
  const Icon = strict ? LockKeyhole : Sparkles;
  const setAt = next.setAt && Number.isFinite(Date.parse(next.setAt)) ? next.setAt : undefined;
  return (
    <section className={`rounded-xl border-2 border-dashed px-4 py-3 ${strict ? 'border-amber-800 bg-amber-50' : 'border-blue-700 bg-cloud-light/50'}`}>
      <div className="flex flex-wrap items-center gap-2">
        <span className={`inline-flex items-center gap-1.5 rounded-md px-2 py-1 text-xs font-extrabold ${strict ? 'bg-sun' : 'bg-cloud-light text-blue-900'}`}>
          <Icon className="h-4 w-4" /> {strict ? 'Strict next' : 'Suggested next'}
        </span>
        {next.steps.map((name, i) => (
          <span key={i} className="inline-flex min-w-0 items-center gap-2 text-sm font-extrabold [overflow-wrap:anywhere]">
            {i > 0 && <span className="text-xs text-stone-500">OR</span>}{name}
          </span>
        ))}
      </div>
      <p className="mt-1.5 text-sm">{next.reason || (strict ? 'Other steps are blocked until a matching step succeeds.' : 'This suggestion does not block other steps.')}</p>
      <div className="mt-1 text-xs font-semibold text-stone-600">
        {[next.rulebook, next.rule].filter(Boolean).join(' · ')}
        {setAt && <time dateTime={setAt} title={new Date(setAt).toLocaleString()}>
          {(next.rulebook || next.rule) && ' · '}Set {formatTimerDelta(setAt, Math.max(now, Date.parse(setAt)))}
        </time>}
      </div>
    </section>
  );
}

function LiveRules({ next, timers }: { next: NextStepExpectation[]; timers: ComparisonTimer[] }) {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const tick = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(tick);
  }, []);
  return (
    <>
      {next.filter(n => n.mode === '$threadify.strict').length > 1 && (
        <p className="text-xs font-bold">The next step must satisfy every strict rule below.</p>
      )}
      {next.map((item, i) => <NextCard key={i} next={item} now={now} />)}
      {timers.map((timer, i) => (
        <div key={i} className="flex flex-wrap items-center gap-2 text-xs font-bold text-blue-900">
          <Timer className="h-4 w-4" />{timer.rulebook} · {timer.rule}
          {timer.deadlineAt && Number.isFinite(Date.parse(timer.deadlineAt)) && (
            <time dateTime={timer.deadlineAt}>
              {new Date(timer.deadlineAt).toLocaleString()} · {Date.parse(timer.deadlineAt) <= now ? 'Deadline reached' : formatTimerDelta(timer.deadlineAt, now)}
            </time>
          )}
        </div>
      ))}
    </>
  );
}

export function ThreadRules({ thread, show, timers, loading, error, onDenials }: {
  thread: Thread;
  show: boolean;
  timers?: ComparisonTimer[];
  loading: boolean;
  error: boolean;
  onDenials: () => void;
}) {
  const active = thread.status === 'active';
  const next = active ? (thread.nextSteps ?? []).filter(item => item.steps.length) : [];
  const pending = active ? (timers ?? []).filter(t => t.status === 'pending') : [];
  const strict = next.filter(n => n.mode === '$threadify.strict');
  const denied = (thread.denials ?? []).reduce((sum, d) => sum + (d.count || 1), 0);
  if (!show && !strict.length) return null;
  if (show && !next.length && !pending.length && !denied && !error && !loading) return null;
  return (
    <div className="mt-3 space-y-3 text-ink [overflow-wrap:anywhere]">
      {!show && (
        <div className="flex items-center gap-2 rounded-xl bg-amber-100 px-4 py-3 text-sm font-bold text-amber-950">
          <LockKeyhole className="h-4 w-4 shrink-0" />
          {strict.length === 1 ? `Waiting for ${strict[0].steps.join(' or ')}` : `Waiting for a step matching all ${strict.length} strict rules`}
        </div>
      )}
      {show && (next.length > 0 || pending.length > 0) && <LiveRules next={next} timers={pending} />}
      {show && denied > 0 && (
        <button type="button" onClick={onDenials} className="flex min-h-10 items-center gap-2 rounded-lg px-2 text-left text-sm font-extrabold text-red-800 hover:bg-red-50">
          <Ban className="h-4 w-4 shrink-0" />
          {denied} denied {denied === 1 ? 'attempt' : 'attempts'}
          {thread.denials?.length === 1 && ` · ${thread.denials[0].step}`}
          <ChevronRight className="h-4 w-4 shrink-0" />
        </button>
      )}
      {show && (error || loading) && <p role="status" className="text-xs text-stone-600">{error ? 'Additional rule checks and timers are unavailable.' : 'Loading rule checks…'}</p>}
    </div>
  );
}
