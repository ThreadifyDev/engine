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
  searchQuery?: string;
  contract: string;
  step: string;
  tag: string;
  refKey: string;
  refValue: string;
  refs?: { key: string; value: string }[];
  status: string;
  since: string;
  startedAfter?: string;
  limit: string;
  privateKeys: string;
};

export const emptyFilters: FilterForm = {
  searchQuery: '', contract: '', step: '', tag: '', refKey: '', refValue: '', refs: [{ key: '', value: '' }], status: '', since: '30d', startedAfter: '', limit: '500', privateKeys: '',
};

const DAY = 24 * 60 * 60 * 1000;
export const sinceOptions = [
  { value: '1d', label: 'Last 24 hours', ms: DAY },
  { value: '24h', label: 'Last 24 hours', ms: DAY },
  { value: '7d', label: 'Last 7 days', ms: 7 * DAY },
  { value: '30d', label: 'Last 30 days', ms: 30 * DAY },
  { value: '90d', label: 'Last 90 days', ms: 90 * DAY },
  { value: '', label: 'Any time', ms: 0 },
  { value: 'all', label: 'All time', ms: 0 },
];

/** The thread selectors the Engine expects, from the filter form (including quick search syntax). */
export function selectorsFromForm(form: FilterForm, now: number = Date.now()): ThreadSelectors {
  const sel: ThreadSelectors = {};
  const trim = (v?: string) => (v ?? '').trim();

  let contract = trim(form.contract);
  let step = trim(form.step);
  let tag = trim(form.tag);
  const refs: { key: string; value: string }[] = [];

  if (Array.isArray(form.refs)) {
    for (const r of form.refs) {
      const k = trim(r.key);
      const v = trim(r.value);
      if (k && v) refs.push({ key: k, value: v });
    }
  }
  if (trim(form.refKey) && trim(form.refValue)) {
    const k = trim(form.refKey);
    const v = trim(form.refValue);
    if (!refs.some(r => r.key === k && r.value === v)) refs.push({ key: k, value: v });
  }

  const q = trim(form.searchQuery);
  if (q) {
    if (q.startsWith('contract:')) {
      const v = q.slice('contract:'.length).trim();
      if (v) contract = v;
    } else if (q.startsWith('tag:')) {
      const v = q.slice('tag:'.length).trim();
      if (v) tag = v;
    } else if (q.startsWith('step:')) {
      const v = q.slice('step:'.length).trim();
      if (v) step = v;
    } else if (q.startsWith('ref:')) {
      const rest = q.slice('ref:'.length).trim();
      const eq = rest.indexOf('=');
      if (eq > 0) {
        const k = rest.slice(0, eq).trim();
        const v = rest.slice(eq + 1).trim();
        if (k && v && !refs.some(r => r.key === k && r.value === v)) refs.push({ key: k, value: v });
      }
    } else if (!contract) {
      contract = q;
    }
  }

  if (contract) sel.contract = contract;
  if (step) sel.step = step;
  if (tag) sel.tag = tag;
  if (refs.length > 0) sel.refs = refs;
  if (form.status) sel.status = form.status;
  if (form.since === 'custom') {
    const raw = trim(form.startedAfter);
    if (raw) {
      const parsed = Date.parse(raw);
      if (!Number.isNaN(parsed)) sel.since = new Date(parsed).toISOString();
    }
  } else {
    const since = sinceOptions.find(o => o.value === form.since);
    if (since?.ms) sel.since = new Date(now - since.ms).toISOString();
  }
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
