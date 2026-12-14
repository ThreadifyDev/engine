import { AlertTriangle, Ban, BookOpen, ChevronRight, ShieldCheck, Timer } from 'lucide-react';
import type { Thread } from '~/lib/graphql';
import type { StepRules } from './execution';
import { ThreadRulebookLink } from './ThreadRulebookLink';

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

export function RuleBadge({ rules, history = false }: { rules?: StepRules; history?: boolean }) {
  if (!rules) return null;
  const { checks, issueCount, warningOnly } = rules;
  const pending = checks.some(c => c.status === 'timer_pending');
  const passed = checks.filter(c => c.status === 'passed').length;
  if (!issueCount && !pending && !passed) return null;
  const issue = warningOnly ? 'warning' : 'violation';
  const label = issueCount ? `${issueCount} ${issue}${issueCount === 1 ? '' : 's'}` : pending ? (history ? 'Timer set' : 'Timer active') : `${passed} passed`;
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

export function RuleDetails({ rules, thread }: { rules?: StepRules; thread: Thread }) {
  if (!rules?.checks.length && !rules?.shared) return null;
  return (
    <section className="mb-4 rounded-xl border-2 border-ink bg-cream p-3 text-xs">
      <h3 className="mb-2 flex items-center gap-2 text-sm font-extrabold"><BookOpen className="h-4 w-4" />Rule checks</h3>
      {rules.shared && <p>Compare groups checks by step name. Only validations matched to this occurrence appear here.</p>}
      {rules.checks.map((check, i) => (
        <div key={i} className="flex flex-wrap items-baseline justify-between gap-1 border-t border-stone-200 py-2 last:pb-0">
          <span className="min-w-0 font-bold [overflow-wrap:anywhere]">
            {check.name}
            {check.rulebook && <> · <ThreadRulebookLink name={check.rulebook} version={check.rulebookVersion} thread={thread} /></>}
          </span>
          <span className="font-extrabold capitalize">{check.status.replaceAll('_', ' ')}</span>
          {check.message && <p className="w-full text-stone-700 [overflow-wrap:anywhere]">{check.message}</p>}
        </div>
      ))}
    </section>
  );
}

export function SequenceRuleStatus({ thread, live, loading, error, onDenials }: {
  thread: Thread;
  live: boolean;
  loading: boolean;
  error: boolean;
  onDenials: () => void;
}) {
  const denied = live ? 0 : (thread.denials ?? []).reduce((sum, d) => sum + (d.count || 1), 0);
  if (!denied && !error && !loading) return null;
  return (
    <div className="mt-3 space-y-3 text-ink [overflow-wrap:anywhere]">
      {denied > 0 && (
        <button type="button" onClick={onDenials} className="flex min-h-10 items-center gap-2 rounded-lg px-2 text-left text-sm font-extrabold text-red-800 hover:bg-red-50">
          <Ban className="h-4 w-4 shrink-0" />
          {denied} denied {denied === 1 ? 'attempt' : 'attempts'}
          {thread.denials?.length === 1 && ` · ${thread.denials[0].step}`}
          <ChevronRight className="h-4 w-4 shrink-0" />
        </button>
      )}
      {(error || loading) && <p role="status" className="text-xs text-stone-600">{error ? 'Additional rule checks and timers are unavailable.' : 'Loading rule checks…'}</p>}
    </div>
  );
}
