import type { RulebookSummary, TeamRef } from '~/lib/graphql';

export type CodeRuleAfter = {
  steps?: string[];
  stepStatus?: string;
  wait: string;
  waitMs?: number;
};

/** A rule as the Engine describes a code rulebook version. */
export type CodeRule = {
  name: string;
  description?: string;
  /** Step names, and thread events such as "$thread.completed". */
  on?: string[];
  before?: string[];
  after?: CodeRuleAfter;
  severity: string;
};

export type VersionStatus = 'draft' | 'testing' | 'live' | 'archived' | 'replaced';
export type RulebookSharing = 'private' | 'teams' | 'engine';
export type RulebookDeprecation = {
  message: string;
  date?: string;
  deprecatedAt: string;
  deprecatedBy?: string;
};
export type RulebookImport = { name: string; version?: number; deprecation?: RulebookDeprecation };
export type RulebookImporter = {
  name: string;
  version: number;
  status: string;
  pinnedVersion?: number;
  team?: TeamRef;
  teamId?: string;
  teamName?: string;
  teamSlug?: string;
  teamIsDefault?: boolean;
  teamDeleted?: boolean;
};
export type RulebookReach = { followingLatest?: RulebookImporter[]; pinned?: RulebookImporter[]; hiddenImporters?: number };

/** A published version as the Engine returns it. */
export type RulebookVersion = {
  version?: number;
  rulebookName?: string;
  createdAt?: string;
  source?: string;
  /** The compiled code the Engine runs, when no source was uploaded. */
  content?: string;
  sourceFormat?: string;
  status?: string;
  origin?: string;
  gitCommit?: string;
  publishedAt?: string;
  publishedBy?: string;
  createdBy?: string;
  imports?: RulebookImport[];
  graph?: {
    format?: string;
    rules?: CodeRule[];
  };
};

type VersionData = RulebookVersion | null | undefined;

export function displayDate(value?: string) {
  if (!value) return 'Date unavailable';
  const date = new Date(value);
  return Number.isNaN(date.getTime())
    ? 'Date unavailable'
    : date.toLocaleDateString(undefined, { month: 'short', day: 'numeric', year: 'numeric' });
}

export function codeRules(version: VersionData): CodeRule[] {
  return Array.isArray(version?.graph?.rules) ? version!.graph!.rules! : [];
}

/** Thread events a rule can run `on`: the SDK's thread events, with a "$". */
const threadEventLabels: Record<string, string> = {
  '$thread.completed': 'When the thread completes',
  '$thread.cancelled': 'When the thread is cancelled',
  '$thread.*': 'When the thread ends',
};

/** True for "$…" names in `on`, which are events rather than steps. */
export function isThreadEvent(name: string): boolean {
  return name.startsWith('$');
}

/** Plain description of when a rule runs. */
export function ruleTiming(rule: CodeRule): string {
  const parts: string[] = [];
  const steps = (rule.on ?? []).filter(name => !isThreadEvent(name));
  const events = (rule.on ?? []).filter(isThreadEvent);
  if (steps.length) parts.push('When ' + steps.join(' or ') + ' lands');
  if (rule.before?.length) parts.push('Before ' + rule.before.join(' or ') + ' runs');
  if (rule.after?.wait) {
    if (rule.after.steps?.length) {
      parts.push(`${rule.after.wait} after ${rule.after.steps.join(' or ')}`);
    } else {
      parts.push(`${rule.after.wait} after thread starts`);
    }
  }
  for (const event of events) parts.push(threadEventLabels[event] ?? 'On ' + event);
  return parts.join(' · ');
}

/** What GET /rulebooks/:name/versions returns. */
export type RulebookVersionsInfo = {
  rulebook: RulebookSummary;
  versions: RulebookVersion[];
  reach?: RulebookReach;
};

export type DisplayStatus = VersionStatus;

const statusLabels: Record<DisplayStatus, string> = { draft: 'Draft', testing: 'Testing', live: 'Live', archived: 'Archived', replaced: 'Replaced' };

export function statusLabel(status: DisplayStatus): string {
  return statusLabels[status] ?? 'Draft';
}

/** The version threads get when they don't name one: the live version, or for
 * rulebooks from before the lifecycle, the latest unless it's a draft or archived. */
export function defaultVersion(info?: RulebookVersionsInfo): number | undefined {
  const rulebook = info?.rulebook;
  if (!rulebook) return undefined;
  if (rulebook.liveVersion && rulebook.liveVersion > 0) return rulebook.liveVersion;
  const latest = info.versions.find(item => item.version === rulebook.latestVersion);
  if (latest?.status === 'draft' || latest?.status === 'archived') return undefined;
  return rulebook.latestVersion || undefined;
}

/** A version's status as people should read it. The Engine marks a version
 * replaced when a newer one is published; versions from before that (and from
 * before the lifecycle, which have no status) are worked out here. */
export function displayStatus(version: number, status: string | undefined, info?: RulebookVersionsInfo): DisplayStatus {
  const raw = (status || 'live') as VersionStatus;
  if (raw !== 'live' || !info) return statusLabels[raw] ? raw : 'draft';
  return defaultVersion(info) === version ? 'live' : 'replaced';
}

/** Status changes offered from a version's displayed status. The live version
 * can't be archived until another one is published; a replaced one can go live again. */
export function nextStatuses(status: DisplayStatus): VersionStatus[] {
  switch (status) {
    case 'draft': return ['testing', 'live', 'archived'];
    case 'testing': return ['live', 'archived'];
    case 'replaced': return ['live', 'archived'];
    default: return [];
  }
}

/** Where a version came from, in words. */
export function originLabel(origin?: string): string | null {
  switch (origin) {
    case 'cli': return 'Synced from the CLI';
    case 'dashboard': return 'Uploaded in the dashboard';
    case 'generated': return 'Generated from threads';
    default: return null;
  }
}

/** Plain summary of which other rulebooks pick up a new live version straight away. */
export function reachSummary(reach?: RulebookReach): string {
  const following = reach?.followingLatest?.length ?? 0;
  const pinned = reach?.pinned?.length ?? 0;
  const hidden = reach?.hiddenImporters ?? 0;
  if (!following && !pinned && !hidden) return 'No other rulebooks import this one.';
  const parts = [];
  if (following) parts.push(`${following} ${following === 1 ? 'rulebook imports' : 'rulebooks import'} it without pinning a version and will switch to this one`);
  if (pinned) parts.push(`${pinned} ${pinned === 1 ? 'is' : 'are'} pinned to a version and won't change`);
  if (hidden) parts.push(`${hidden} in other team(s)`);
  return parts.join('; ') + '.';
}

/** What to compare a version with: the one just below it, or the one above when it's the oldest. */
export function comparedWith(versions: number[], version: number): number {
  const sorted = [...versions].sort((a, b) => a - b);
  const below = sorted.filter(v => v < version);
  if (below.length) return below[below.length - 1];
  return sorted.find(v => v > version) ?? version;
}

/** Opens a rulebook by name, at a version and/or rule source line when given. */
export function rulebookLink(name: string, version?: number, rule?: string) {
  const params = new URLSearchParams();
  if (version) params.set('version', String(version));
  if (rule) {
    params.set('tab', 'source');
    params.set('rule', rule);
  }
  const query = params.toString();
  return '/u/rulebooks/by-name/' + encodeURIComponent(name) + (query ? `?${query}` : '');
}

function escapeRegExp(value: string) {
  return value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

function lineNumberAt(source: string, index: number): number {
  let line = 1;
  for (let i = 0; i < index; i++) {
    if (source.charCodeAt(i) === 10) line++;
  }
  return line;
}

/** Finds the 1-based line number where `ruleName` is declared in a code rulebook's source. */
export function findRuleLine(source?: string | null, ruleName?: string | null): number | undefined {
  const target = ruleName?.trim();
  if (!source || !target) return undefined;
  const escaped = escapeRegExp(target);
  const patterns = [
    new RegExp(`\\bbuildRule\\s*\\(\\s*(['"\`])${escaped}\\1`),
    new RegExp(`\\bname\\s*:\\s*(['"\`])${escaped}\\1`),
    new RegExp(`(['"\`])${escaped}\\1`),
  ];
  for (const pattern of patterns) {
    const match = pattern.exec(source);
    if (match) return lineNumberAt(source, match.index);
  }
  return undefined;
}
