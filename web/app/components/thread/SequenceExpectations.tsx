import { useEffect, useMemo, useState, type ReactNode } from 'react';
import { LockKeyhole, Sparkles, Timer, type LucideIcon } from 'lucide-react';
import type { NextStepExpectation, Thread, ThreadComparisonFlow } from '~/lib/graphql';
import { formatTimerDelta } from './comparison-layout';
import { nextSource } from './execution';
import { ThreadRulebookLink } from './ThreadRulebookLink';

interface ExpectationProps {
  thread: Thread;
  flow?: ThreadComparisonFlow;
}

function ExpectationRow({ label, icon: Icon, children }: { label: string; icon: LucideIcon; children: ReactNode }) {
  return (
    <li className="sequence-group">
      <h3 className="self-center text-right text-xs font-extrabold">{label}</h3>
      <span aria-hidden="true" className="sequence-rail relative grid place-items-center">
        <Icon className="relative h-5 w-5 bg-stone-50 p-0.5" />
      </span>
      <div className="min-w-0 space-y-2 px-1 py-2 [overflow-wrap:anywhere]">{children}</div>
    </li>
  );
}

function NextCard({ next, source, thread, flow, now }: ExpectationProps & {
  next: NextStepExpectation; source?: string; now: number;
}) {
  const strict = next.mode === '$threadify.strict';
  const setAt = next.setAt && Number.isFinite(Date.parse(next.setAt)) ? next.setAt : undefined;
  const version = flow?.rulebooks?.find(book => book.name === next.rulebook)?.version;
  return (
    <div className={`rounded-xl border-2 border-dashed px-4 py-3 ${strict ? 'border-amber-700 bg-amber-50' : 'border-blue-700 bg-cloud-light/50'}`}>
      <div className="flex flex-wrap items-center gap-x-2 text-base font-extrabold">
        {next.steps.map((name, i) => (
          <span key={i} className="inline-flex min-w-0 items-center gap-2">
            {i > 0 && <span className="text-xs text-stone-500">OR</span>}{name}
          </span>
        ))}
      </div>
      {next.reason && <p className="mt-1 text-sm">{next.reason}</p>}
      <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs font-semibold text-stone-600">
        {source && <span>After <strong>{source}</strong></span>}
        {next.rulebook ? (
          <ThreadRulebookLink name={next.rulebook} version={version} rule={next.rule || undefined} thread={thread}>
            <span>{next.rule || next.rulebook}</span>
          </ThreadRulebookLink>
        ) : next.rule}
        {setAt && <time dateTime={setAt} title={new Date(setAt).toLocaleString()}>
          {Date.parse(setAt) >= now ? 'Just set' : `Set ${formatTimerDelta(setAt, now)}`}
        </time>}
      </div>
    </div>
  );
}

export function SequenceExpectations({ thread, flow, showRules }: ExpectationProps & { showRules: boolean }) {
  // The thread subscription clears nextSteps before the comparison refresh
  // arrives. Use the comparison only for context, never to restore an old gate.
  const next = useMemo(() => (thread.nextSteps ?? []).filter(n => n.steps.length)
    .map(item => ({ item, source: nextSource(item, flow) })), [thread.nextSteps, flow]);
  const required = next.filter(n => n.item.mode === '$threadify.strict');
  const suggested = next.filter(n => n.item.mode !== '$threadify.strict');
  const timers = (flow?.timers ?? []).filter(timer => timer.status === 'pending');
  const [now, setNow] = useState(Date.now);
  const ticking = showRules && (next.some(n => n.item.setAt) || timers.some(t => t.deadlineAt));
  useEffect(() => {
    if (!ticking) return;
    const tick = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(tick);
  }, [ticking]);
  if (!showRules) {
    if (!required.length) return null;
    return (
      <ExpectationRow label="Required next" icon={LockKeyhole}>
        <p className="rounded-lg bg-amber-100 px-3 py-2 text-sm font-bold">
          {required.length === 1 ? `Waiting for ${required[0].item.steps.join(' or ')}` : `Waiting for a step matching all ${required.length} strict rules`}
        </p>
      </ExpectationRow>
    );
  }
  const card = ({ item, source }: typeof next[number], index: number) => (
    <NextCard key={index} next={item} source={source} thread={thread} flow={flow} now={now} />
  );
  return (
    <>
      {required.length > 0 && (
        <ExpectationRow label="Required next" icon={LockKeyhole}>
          {required.map(card)}
          <p className="text-xs font-semibold text-stone-600">
            {required.length > 1 ? 'The next step must satisfy every strict rule above.' : 'Other steps are blocked until this requirement is met.'}
          </p>
        </ExpectationRow>
      )}
      {suggested.length > 0 && (
        <ExpectationRow label="Suggested next" icon={Sparkles}>
          {suggested.map(card)}
          <p className="text-xs font-semibold text-stone-600">Suggestions are optional.</p>
        </ExpectationRow>
      )}
      {timers.length > 0 && (
        <ExpectationRow label="Active timers" icon={Timer}>
          {timers.map((timer, i) => (
            <div key={i} className="flex flex-wrap items-baseline gap-x-3 rounded-lg bg-cloud-light px-3 py-2 text-sm font-bold">
              {timer.rulebook ? (
                <ThreadRulebookLink name={timer.rulebook} rule={timer.rule || undefined} thread={thread}
                  version={flow?.rulebooks?.find(book => book.name === timer.rulebook)?.version}>
                  <span>{timer.rule}</span>
                </ThreadRulebookLink>
              ) : timer.rule}
              {timer.triggerStep && <span className="text-xs font-semibold">After {timer.triggerStep}</span>}
              {timer.deadlineAt && Number.isFinite(Date.parse(timer.deadlineAt)) && (
                <time dateTime={timer.deadlineAt} title={new Date(timer.deadlineAt).toLocaleString()}>
                  {Date.parse(timer.deadlineAt) <= now ? 'Deadline reached' : formatTimerDelta(timer.deadlineAt, now)}
                </time>
              )}
            </div>
          ))}
        </ExpectationRow>
      )}
      {!next.length && (thread.rulebookName || thread.rulebookId) && (
        <ExpectationRow label="Next step" icon={LockKeyhole}>
          <p className="py-2 text-sm text-stone-600">The rulebook has no pending next step.</p>
        </ExpectationRow>
      )}
    </>
  );
}
