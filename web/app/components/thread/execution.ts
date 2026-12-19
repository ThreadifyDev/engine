import type { AttachedRuleCheck, NextStepExpectation, StepStateInfo, Thread, ThreadComparisonFlow, ValidationResultInfo } from '~/lib/graphql';

export const stepKey = (step: StepStateInfo) => JSON.stringify([step.stepName, step.idempotencyKey]);

export type ThreadView = 'sequence' | 'comparison';

export function threadView(params: URLSearchParams, active: boolean) {
  const view = params.get('view');
  const tab: ThreadView = view === 'comparison' ? 'comparison' : 'sequence';
  // Status decides the default. Keep an explicit pause and legacy history links.
  const follow = params.get('live');
  const live = active && (follow === null ? view !== 'history' : follow === '1');
  return { tab, live };
}

// Parallel steps can finish out of start order. Keep every occurrence at the
// latest finish time, and never infer current activity from historical overlap.
export function currentSteps(steps: StepStateInfo[]) {
  const running: StepStateInfo[] = [];
  const pending: StepStateInfo[] = [];
  const latest: StepStateInfo[] = [];
  let last: bigint | undefined;
  for (const step of steps) {
    const end = instant(step.finishedAt);
    if (step.status === 'in_progress' || step.status === 'pending') {
      if (end == null) (step.status === 'pending' ? pending : running).push(step);
      continue;
    }
    const time = end ?? instant(step.lastUpdatedAt);
    if (time == null || (last != null && time < last)) continue;
    if (time !== last) latest.length = 0;
    latest.push(step);
    last = time;
  }
  return { running, pending, latest };
}

// A timer, a before rule or a rule attached to multiple hosts does not
// identify a unique predecessor. Never assume the most recent step set a rule.
export function nextSource(next: NextStepExpectation, flow?: ThreadComparisonFlow) {
  if (!flow || !next.rule) return;
  const hosts = flow.nodes.filter(node => node.actual && Array.isArray(node.metadata?.rules) &&
    node.metadata.rules.some((check: AttachedRuleCheck) =>
      check.name === next.rule && (!next.rulebook || check.rulebook === next.rulebook) &&
      check.trigger === 'on' && check.status !== 'unreached'));
  if (hosts.length === 1 && hosts[0].kind === 'step') return hosts[0].label;
}

// Date alone truncates the fractional seconds returned by the engine. A tie
// must be real at the recorded precision, independent of display rounding.
export function instant(iso?: string | null): bigint | undefined {
  if (!iso) return;
  const ms = Date.parse(iso);
  if (!Number.isFinite(ms)) return;
  const fraction = iso.match(/\.(\d+)/)?.[1] ?? '';
  return BigInt(ms) * 1_000_000n + BigInt(fraction.slice(3, 9).padEnd(6, '0'));
}

export function elapsed(ns: bigint): string {
  if (ns < 1_000_000_000n) return `${Number(ns) / 1e6} ms`;
  const sec = ns / 1_000_000_000n;
  const prefix = sec >= 3600n ? `${sec / 3600n}h ` : '';
  const minutes = sec >= 60n ? `${(sec / 60n) % 60n}m ` : '';
  return prefix + minutes + Number(ns % 60_000_000_000n) / 1e9 + 's';
}

export interface StartGroup {
  time?: bigint;
  observed: boolean;
  steps: StepStateInfo[];
  running: StepStateInfo[];
  runningCount: number;
}

export function buildSequence(steps: StepStateInfo[], live: boolean) {
  const entries = steps.map(step => {
    const start = instant(step.startedAt);
    const time = start ?? instant(step.firstSeenAt);
    const end = instant(step.finishedAt);
    return { step, time, end, observed: start == null };
  });
  entries.sort((a, b) => {
    if (a.time !== b.time) return a.time == null || (b.time != null && a.time > b.time) ? 1 : -1;
    return Number(a.observed) - Number(b.observed);
  });

  // Sweep sorted ends once. Keep only a small preview per row, even on
  // threads with thousands of overlapping steps.
  const ends = entries.filter(e => e.end != null && e.time != null && e.end > e.time)
    .sort((a, b) => Number(a.end! - b.end!));
  let cursor = 0;
  const active = new Set<StepStateInfo>();
  const groups: StartGroup[] = [];
  for (const { step, time, end, observed } of entries) {
    let group = groups.at(-1);
    if (!group || group.time !== time || observed || group.observed) {
      const running: StepStateInfo[] = [];
      if (time != null) {
        while (cursor < ends.length && ends[cursor].end! <= time) active.delete(ends[cursor++].step);
        for (const other of active) {
          running.push(other);
          if (running.length === 3) break;
        }
      }
      group = { time, observed, steps: [], running, runningCount: time == null ? 0 : active.size };
      groups.push(group);
    }
    group.steps.push(step);
    if (!observed && time != null && (end != null ? end > time : live && step.status === 'in_progress')) {
      active.add(step);
    }
  }
  return groups;
}

export interface StepRules {
  checks: AttachedRuleCheck[];
  validations: ValidationResultInfo[];
  shared: boolean;
  issueCount: number;
  deniedCount?: number;
  triggeredCount?: number;
  stepFailed?: boolean;
  warningOnly: boolean;
  message?: string;
}

// Filter after ordering so offsets and work already in progress retain their
// original context, even when the first recorded step is hidden.
export function filterSequence(groups: StartGroup[], query: string, status: string, rules: Map<StepStateInfo, StepRules>) {
  const term = query.trim().toLowerCase();
  if (!term && !status) return groups;
  return groups.flatMap(group => {
    const steps = group.steps.filter(step => {
      if (term && ![step.stepName, step.actorService, step.idempotencyKey].some(value => value?.toLowerCase().includes(term))) return false;
      if (!status || status === step.status) return true;
      if (status === 'violated') return !!rules.get(step)?.issueCount;
      if (status === 'failed') return step.status === 'error';
      return status === 'in_progress' && step.status === 'pending';
    });
    return steps.length ? [{ ...group, steps }] : [];
  });
}

/** A step that didn't succeed: a business failure (`failed`) or an unexpected error (`error`). */
export function isFailedStatus(status?: string | null) {
  return status === 'failed' || status === 'error';
}

export function hasIssue(v: ValidationResultInfo) {
  return v.overallStatus === 'violated' || v.hasCriticalViolation || v.criticalCount > 0 ||
    v.warningCount > 0 || (v.validations?.length ?? 0) > 0;
}

// Comparison groups by step name. Never assign a name-level violation,
// denial or pass to a particular occurrence without identifying evidence.
export function executionRules(thread: Thread, flow?: ThreadComparisonFlow) {
  const steps = thread.steps ?? [];
  const counts = new Map<string, number>();
  const byId = new Map<string, StepStateInfo>();
  const byName = new Map<string, StepStateInfo>();
  const byKey = new Map<string, StepStateInfo>();
  for (const step of steps) {
    counts.set(step.stepName, (counts.get(step.stepName) ?? 0) + 1);
    if (step.latestStepID) byId.set(step.latestStepID, step);
    byName.set(step.stepName, step);
    byKey.set(stepKey(step), step);
  }
  const matched = new Map<StepStateInfo, ValidationResultInfo[]>();
  for (const v of thread.validationResults ?? []) {
    const step = v.idempotencyKey ? byKey.get(JSON.stringify([v.stepName, v.idempotencyKey]))
      : byId.get(v.stepId) ?? (counts.get(v.stepName) === 1 ? byName.get(v.stepName) : undefined);
    if (!step || step.stepName !== v.stepName) continue;
    if (!matched.has(step)) matched.set(step, []);
    matched.get(step)!.push(v);
  }
  const stepNodes = new Map((flow?.nodes ?? []).filter(n => n.kind === 'step' && n.actual)
    .map(n => [n.metadata?.stepName ?? n.label, n]));
  const results = new Map<StepStateInfo, StepRules>();
  for (const step of steps) {
    const node = stepNodes.get(step.stepName);
    const meta = node?.metadata;
    const shared = counts.get(step.stepName)! > 1 || meta?.instanceCount > 1 ||
      (meta?.idempotencyKey != null && meta.idempotencyKey !== step.idempotencyKey);
    const checks: AttachedRuleCheck[] = !shared && Array.isArray(meta?.rules)
      ? meta.rules.filter((r: AttachedRuleCheck) => r.status !== 'unreached') : [];
    const validations = matched.get(step) ?? [];
    const issues = validations.filter(hasIssue);
    const violated = checks.filter(c => c.status === 'violated');
    const denied = checks.filter(c => c.status === 'denied');
    const issueCount = issues.reduce((n, v) => n + (v.validations?.length || v.totalValidations || 1), 0)
      || violated.length || (step.status === 'violated' ? 1 : 0);
    const deniedCount = denied.reduce((n, c) => n + (c.denialCount || c.denials?.length || 1), 0);
    const triggeredCount = checks.filter(c => c.status === 'triggered').length;
    const stepFailed = isFailedStatus(step.status);
    const warningOnly = issues.length > 0
      ? issues.every(v => v.warningCount > 0 && !v.hasCriticalViolation && !v.criticalCount && v.warningCount >= (v.validations?.length ?? 0))
      : violated.length > 0 && violated.every(c => c.severity === 'warning');
    results.set(step, { checks, validations, shared, issueCount, deniedCount, triggeredCount, stepFailed, warningOnly,
      message: issues[0]?.validations?.[0]?.message ?? violated[0]?.message ?? denied[0]?.message });
  }
  return results;
}
