import type {
  OTelAdvancedPatterns,
  OTelOperationRule,
  OTelOperationView,
  OTelRulebookRef,
  OTelTeamOperationsResponse,
  OTelUnproducedStep,
} from './api';

export interface TraceFilters {
  filters: string[];
  exclude: string[];
}

export interface RowDraft {
  service: string;
  operation: string;
  ticked: boolean;
  step_name: string;
  thread_key_attribute: string;
}

const sections = ['keep spans', 'drop spans'] as const;
type Section = typeof sections[number];

export function operationRowKey(service: string, operation: string): string {
  return `${service}\u0000${operation}`;
}

export function formatThreadKeyExample(attrName: string): string {
  const name = attrName.trim();
  if (!name) return '';
  let prefix = name;
  if (prefix.endsWith('.id') && prefix.length > 3) prefix = prefix.slice(0, -3);
  else if (prefix.endsWith('_id') && prefix.length > 3) prefix = prefix.slice(0, -3);
  return `${prefix}:<value>`;
}

export function parseTraceFilters(text: string): TraceFilters {
  const result: TraceFilters = { filters: [], exclude: [] };
  let section: Section = 'keep spans';
  for (const [index, raw] of text.split(/\r?\n/).entries()) {
    const line = raw.trim();
    // Blank lines and # comments (as in the editor's placeholder) are ignored.
    if (!line || line.startsWith('#')) continue;
    if (line.startsWith('[')) {
      const header = /^\[(.*)\]$/.exec(line)?.[1]?.toLowerCase();
      if (!sections.includes(header as Section)) throw new Error(`Line ${index + 1}: use [keep spans] or [drop spans].`);
      section = header as Section;
      continue;
    }
    const isRegex = line.startsWith('regex:');
    if (isRegex && line === 'regex:') throw new Error(`Line ${index + 1}: regex expression is empty.`);
    // Go validates regex syntax on save and preview; JavaScript uses a different dialect.
    if ((!isRegex && line.slice(0, -1).includes('*')) || /[\u0000-\u001f\u007f-\u009f]/.test(line) || new TextEncoder().encode(line).length > 256) {
      throw new Error(`Line ${index + 1}: use an exact name, trailing *, or regex: expression. Maximum 256 bytes.`);
    }
    const list = section === 'keep spans' ? result.filters : result.exclude;
    if (!list.includes(line)) list.push(line);
    if (list.length > 100) throw new Error(`[${section}] allows up to 100 patterns.`);
  }
  return result;
}

// formatTraceFilters formats advanced include/exclude pattern lists into editor sections.
export function formatTraceFilters(rules: { filters?: string[]; include?: string[]; exclude?: string[] }): string {
  const values = {
    'keep spans': rules.include ?? rules.filters ?? [],
    'drop spans': rules.exclude ?? [],
  };
  return sections.map(section => `[${section}]\n${values[section].join('\n')}`).join('\n\n');
}

export function buildDraftMap(operations: OTelOperationView[]): Record<string, RowDraft> {
  const map: Record<string, RowDraft> = {};
  for (const op of operations) {
    map[operationRowKey(op.service, op.operation)] = {
      service: op.service,
      operation: op.operation,
      ticked: op.ticked,
      step_name: op.step_name ?? '',
      thread_key_attribute: op.thread_key_attribute ?? '',
    };
  }
  return map;
}

/**
 * Build the minimal set of explicit row rules to persist for a team:
 * - Any row explicitly saved before, OR
 * - Any row currently ticked (unless it's an unmodified marked span with no custom step/key), OR
 * - Any marked span explicitly unticked (so unticking a marked span is persisted!), OR
 * - Any row with a custom step name or thread key attribute.
 */
export function buildSaveRows(
  operations: OTelOperationView[],
  drafts: Record<string, RowDraft>,
): OTelOperationRule[] {
  const rows: OTelOperationRule[] = [];
  for (const op of operations) {
    const key = operationRowKey(op.service, op.operation);
    const d = drafts[key];
    if (!d) continue;
    const stepName = d.step_name.trim();
    const keyAttr = d.thread_key_attribute.trim();
    const hasCustom = stepName !== '' || keyAttr !== '';
    const changedFromDefault = op.marked ? !d.ticked : d.ticked;
    if (op.explicit || changedFromDefault || hasCustom) {
      const rule: OTelOperationRule = {
        service: op.service,
        operation: op.operation,
        ticked: d.ticked,
      };
      if (stepName) rule.step_name = stepName;
      if (keyAttr) rule.thread_key_attribute = keyAttr;
      rows.push(rule);
    }
  }
  return rows;
}

export function isDraftDirty(
  saved: OTelTeamOperationsResponse,
  drafts: Record<string, RowDraft>,
  advancedText: string,
): boolean {
  if (advancedText !== formatTraceFilters(saved.advanced)) {
    return true;
  }
  for (const op of saved.operations) {
    const d = drafts[operationRowKey(op.service, op.operation)];
    if (!d) continue;
    if (
      d.ticked !== op.ticked ||
      d.step_name.trim() !== (op.step_name ?? '').trim() ||
      d.thread_key_attribute.trim() !== (op.thread_key_attribute ?? '').trim()
    ) {
      return true;
    }
  }
  return false;
}

export function estimateDraftDailyVolume(
  saved: OTelTeamOperationsResponse,
  drafts: Record<string, RowDraft>,
  nowMs: number = Date.now(),
): { threadsPerDay: number; spansPerDay: number } {
  let tickedTraces = 0;
  let tickedSpans = 0;
  let earliestMs: number | null = null;

  for (const op of saved.operations) {
    if (op.first_seen_at) {
      const t = Date.parse(op.first_seen_at);
      if (Number.isFinite(t) && (earliestMs === null || t < earliestMs)) {
        earliestMs = t;
      }
    }
    const d = drafts[operationRowKey(op.service, op.operation)];
    const ticked = d ? d.ticked : op.ticked;
    if (!ticked) continue;
    tickedSpans += op.span_count;
    tickedTraces += op.trace_count > 0 ? op.trace_count : op.span_count;
  }

  if (tickedSpans === 0 && tickedTraces === 0) {
    return { threadsPerDay: 0, spansPerDay: 0 };
  }

  const windowHours = saved.window_hours > 0 ? saved.window_hours : 24;
  let observedHours = windowHours;
  if (earliestMs !== null && nowMs > earliestMs) {
    const elapsedHours = (nowMs - earliestMs) / 3_600_000;
    observedHours = Math.min(windowHours, Math.max(1, elapsedHours));
  }
  const scale = 24 / observedHours;
  return {
    threadsPerDay: Math.round(tickedTraces * scale),
    spansPerDay: Math.round(tickedSpans * scale),
  };
}

/**
 * Recompute rulebook step links & unproduced step warnings live as the user ticks or renames rows.
 */
export function computeLiveRulebookLinks(
  saved: OTelTeamOperationsResponse,
  drafts: Record<string, RowDraft>,
): {
  stepToRulebooks: Map<string, OTelRulebookRef[]>;
  unproducedSteps: OTelUnproducedStep[];
} {
  const stepToRulebooks = new Map<string, OTelRulebookRef[]>();
  const mergeRefs = (step: string, refs: OTelRulebookRef[]) => {
    if (!step || refs.length === 0) return;
    const existing = stepToRulebooks.get(step) ?? [];
    const seen = new Set(existing.map(r => r.id));
    for (const r of refs) {
      if (!seen.has(r.id)) {
        seen.add(r.id);
        existing.push(r);
      }
    }
    stepToRulebooks.set(step, existing);
  };

  for (const op of saved.operations) {
    const savedStep = (op.step_name || op.default_step_name || op.operation).trim();
    mergeRefs(savedStep, op.used_by_rulebooks ?? []);
  }
  for (const u of saved.unproduced_rulebook_steps ?? []) {
    mergeRefs(u.step_name, u.rulebooks ?? []);
  }

  const produced = new Set<string>();
  for (const op of saved.operations) {
    const d = drafts[operationRowKey(op.service, op.operation)];
    const ticked = d ? d.ticked : op.ticked;
    if (!ticked) continue;
    const effective = ((d ? d.step_name : op.step_name) || op.default_step_name || op.operation).trim();
    if (effective) produced.add(effective);
  }

  const unproducedSteps: OTelUnproducedStep[] = [];
  for (const [step, rulebooks] of stepToRulebooks.entries()) {
    if (!produced.has(step)) {
      unproducedSteps.push({ step_name: step, rulebooks });
    }
  }
  unproducedSteps.sort((a, b) => a.step_name.localeCompare(b.step_name));
  return { stepToRulebooks, unproducedSteps };
}

export function toAdvancedPatterns(text: string): OTelAdvancedPatterns {
  const parsed = parseTraceFilters(text);
  return { include: parsed.filters, exclude: parsed.exclude };
}
