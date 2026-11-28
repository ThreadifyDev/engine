// Types and helpers for drafting a rulebook from threads. The Engine does the
// work (the rulebookPaths and rulebookDraft GraphQL queries); these shape the
// requests and read the answers.

export type PathScore = 'right' | 'wrong' | 'unsure';
export type Decision = 'right' | 'wrong';

export type ThreadSelectors = {
  contract?: string;
  refs?: { key: string; value: string }[];
  step?: string;
  tag?: string;
  status?: string;
  since?: string;
  limit?: number;
};

export type GeneratedPath = {
  id: string;
  steps: string[];
  threads: number;
  share: number;
  clean: number;
  failing: number;
  avgRetries: number;
  endsOnUsualStep: boolean;
  breaksLive?: number;
  score: PathScore;
  reasons: string[];
  examples: string[];
};

export type PathsResult = {
  threadsMatched: number;
  threadsFinished: number;
  threadsActive: number;
  usualEnd?: string;
  steps: { name: string; threads: number; share: number }[];
  paths: GeneratedPath[];
  rulebooks?: string[];
  processes?: string[][];
  liveVersion?: number;
  warnings?: string[];
};

export type DraftRule = { name: string; description: string; kind: string; step?: string; trigger: string; evidence: string };

export type BacktestViolation = { step: string; rule: string; message: string; severity: string };
export type BacktestExample = { threadId: string; status: string; added?: BacktestViolation[]; unchanged?: BacktestViolation[]; wouldPass: boolean };

export type DraftResult = {
  name: string;
  source: string;
  compiled: string;
  rules: DraftRule[];
  suggestions: { text: string; soon: boolean }[];
  basedOn: { threads: number; rightPaths: number; rightThreads: number; wrongPaths: number };
  exists: boolean;
  backtest?: {
    threadsEvaluated: number;
    wouldPass: number;
    wouldFail: number;
    baselineVersion?: number;
    newViolations: number;
    examples: BacktestExample[];
  };
};

export type FilterForm = {
  contract: string;
  step: string;
  tag: string;
  refKey: string;
  refValue: string;
  status: string;
  since: string;
  limit: string;
  privateKeys: string;
};

export const emptyFilters: FilterForm = {
  contract: '', step: '', tag: '', refKey: '', refValue: '', status: '', since: '30d', limit: '500', privateKeys: '',
};

const DAY = 24 * 60 * 60 * 1000;
export const sinceOptions = [
  { value: '1d', label: 'Last 24 hours', ms: DAY },
  { value: '7d', label: 'Last 7 days', ms: 7 * DAY },
  { value: '30d', label: 'Last 30 days', ms: 30 * DAY },
  { value: '90d', label: 'Last 90 days', ms: 90 * DAY },
  { value: '', label: 'Any time', ms: 0 },
];

/** The thread selectors the Engine expects, from the filter form. */
export function selectorsFromForm(form: FilterForm, now: number = Date.now()): ThreadSelectors {
  const sel: ThreadSelectors = {};
  const trim = (v: string) => v.trim();
  if (trim(form.contract)) sel.contract = trim(form.contract);
  if (trim(form.step)) sel.step = trim(form.step);
  if (trim(form.tag)) sel.tag = trim(form.tag);
  if (trim(form.refKey) && trim(form.refValue)) sel.refs = [{ key: trim(form.refKey), value: trim(form.refValue) }];
  if (form.status) sel.status = form.status;
  const since = sinceOptions.find(o => o.value === form.since);
  if (since?.ms) sel.since = new Date(now - since.ms).toISOString();
  const limit = Number(form.limit);
  if (Number.isFinite(limit) && limit > 0) sel.limit = Math.min(500, Math.round(limit));
  return sel;
}

/** Context fields the user wants kept out of the draft, from a comma-separated list. */
export function privateKeysFromForm(form: FilterForm): string[] {
  return [...new Set(form.privateKeys.split(',').map(k => k.trim()).filter(Boolean))];
}

/** Starting decisions: right and wrong paths keep their score; unsure ones wait for the user. */
export function initialDecisions(paths: GeneratedPath[]): Record<string, Decision> {
  const out: Record<string, Decision> = {};
  for (const p of paths) if (p.score !== 'unsure') out[p.id] = p.score;
  return out;
}

export function undecided(paths: GeneratedPath[], decisions: Record<string, Decision>): GeneratedPath[] {
  return paths.filter(p => !decisions[p.id]);
}

/** Only the decisions that differ from the Engine's score need sending. */
export function decisionOverrides(paths: GeneratedPath[], decisions: Record<string, Decision>): Record<string, Decision> {
  const out: Record<string, Decision> = {};
  for (const p of paths) {
    const d = decisions[p.id];
    if (d && d !== p.score) out[p.id] = d;
  }
  return out;
}

export const RULEBOOK_NAME = /^[a-z][a-z0-9_-]{0,63}$/;

/** A sensible rulebook name: the filtered rulebook, else one made from the most common step. */
export function suggestedName(form: FilterForm, result?: PathsResult): string {
  const fromContract = form.contract.trim().toLowerCase().replace(/[^a-z0-9_-]+/g, '_').replace(/^[^a-z]+/, '');
  if (RULEBOOK_NAME.test(fromContract)) return fromContract;
  const step = result?.steps[0]?.name.toLowerCase().replace(/[^a-z0-9_-]+/g, '_').replace(/^[^a-z]+/, '');
  return step && RULEBOOK_NAME.test(step + '_rules') ? step + '_rules' : '';
}

export const scoreLabel: Record<PathScore, string> = { right: 'Most likely right', wrong: 'Most likely wrong', unsure: 'Unsure' };

export function sharePercent(share: number): string {
  const p = share * 100;
  return p > 0 && p < 1 ? '<1%' : `${Math.round(p)}%`;
}
