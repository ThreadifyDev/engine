import type { ActorInfo } from '~/lib/graphql';
import { defaultVersion, type DisplayStatus, type RulebookImport, type RulebookVersionsInfo } from '~/components/rulebooks/rulebook';

/** What the rulebookResults GraphQL query returns for one version. */
export type RulebookResults = {
  name: string;
  version: number;
  days: number;
  since: string;
  threads: { total: number; violated: number; clean: number; running: number; failed: number };
  rules: { rule: string; severity?: string; violations: number; threads: number; lastAt: string }[];
  recent: { threadId: string; threadLabel?: string; stepName: string; rule: string; severity?: string; message: string; at: string }[];
};

/** The windows offered on the Results tab, in days. */
export const RESULT_WINDOWS = [7, 30, 90] as const;
export const DEFAULT_RESULT_WINDOW = 30;

/** The window from `?days=`, falling back to 30 for anything not offered. */
export function resultWindow(raw: string | null | undefined): number {
  const days = Number(raw);
  return (RESULT_WINDOWS as readonly number[]).includes(days) ? days : DEFAULT_RESULT_WINDOW;
}

/** The version page tab from `?tab=`. */
export type VersionTab = 'rules' | 'results' | 'source';
export function versionTab(raw: string | null | undefined): VersionTab {
  return raw === 'results' || raw === 'source' ? raw : 'rules';
}

export type ResultPart = { key: 'violated' | 'clean' | 'running'; label: string; count: number; percent: number };

/**
 * The three groups threads fall into, with whole-number shares that add up to
 * 100 (largest remainder), so the legend never reads 33 + 33 + 33.
 */
export function resultParts(threads: RulebookResults['threads']): ResultPart[] {
  const parts: Omit<ResultPart, 'percent'>[] = [
    { key: 'violated', label: 'Broke a rule', count: threads.violated },
    { key: 'clean', label: 'Passed every rule', count: threads.clean },
    { key: 'running', label: 'Still running', count: threads.running },
  ];
  const total = parts.reduce((sum, part) => sum + part.count, 0);
  if (!total) return parts.map(part => ({ ...part, percent: 0 }));
  const exact = parts.map(part => (part.count * 100) / total);
  const percents = exact.map(Math.floor);
  let left = 100 - percents.reduce((sum, value) => sum + value, 0);
  const order = exact.map((value, index) => ({ index, rest: value - Math.floor(value) })).sort((a, b) => b.rest - a.rest);
  for (const { index } of order) {
    if (left <= 0) break;
    percents[index] += 1;
    left -= 1;
  }
  return parts.map((part, index) => ({ ...part, percent: percents[index] }));
}

function plural(count: number, one: string, many: string) {
  return `${count.toLocaleString()} ${count === 1 ? one : many}`;
}

/** One line on what the version caught. */
export function resultsHeadline(results: RulebookResults): string {
  const { total, violated } = results.threads;
  if (!total) return `No threads used version ${results.version} in the last ${results.days} days.`;
  if (!violated) return `None of the ${plural(total, 'thread', 'threads')} broke a rule.`;
  return `${violated.toLocaleString()} of ${plural(total, 'thread', 'threads')} broke a rule.`;
}

/** Why a version has no threads yet, given where it is in the lifecycle. */
export function noThreadsReason(status: DisplayStatus, defaultVersion?: number): string {
  switch (status) {
    case 'live':
      return 'Threads that don’t name a version use this one, so they’ll show up here as they run.';
    case 'draft':
    case 'testing':
      return 'Threads only use a draft or testing version when they name it. Publish it to check every thread.';
    default:
      return defaultVersion
        ? `Threads that don’t name a version use version ${defaultVersion} now.`
        : 'No version is live, so threads that don’t name one are rejected.';
  }
}

/** "5 min ago", "3 h ago", "2 days ago", then a date. */
export function timeAgo(value: string, now: Date = new Date()): string {
  const at = new Date(value);
  if (Number.isNaN(at.getTime())) return 'Time unavailable';
  const minutes = Math.max(0, Math.round((now.getTime() - at.getTime()) / 60000));
  if (minutes < 1) return 'just now';
  if (minutes < 60) return `${minutes} min ago`;
  const hours = Math.round(minutes / 60);
  if (hours < 24) return `${hours} h ago`;
  const days = Math.round(hours / 24);
  if (days < 14) return `${days} ${days === 1 ? 'day' : 'days'} ago`;
  return at.toLocaleDateString(undefined, { month: 'short', day: 'numeric', year: 'numeric' });
}

/** The name to show for a thread: its label, else the start of its ID. */
export function threadName(threadId: string, label?: string): string {
  return label?.trim() || `Thread ${threadId.slice(0, 8)}`;
}

/** Who did something: a team member's or service account's name, or a short ID if it's gone. */
export function actorName(id: string | undefined | null, actors: ActorInfo[] | undefined): string | null {
  if (!id) return null;
  const actor = actors?.find(item => item.id === id);
  if (actor?.name) return actor.type === 'service_account' ? `${actor.name} (service account)` : actor.name;
  return actors ? `an unknown user (${id.slice(0, 8)})` : null;
}

/** IDs to look up for a version's uploader and publisher, without repeats. */
export function actorIds(...ids: (string | undefined | null)[]): string[] {
  return [...new Set(ids.filter((id): id is string => !!id && id.trim() !== ''))].sort();
}

/**
 * Which version of an imported rulebook this version runs: the pinned one, or
 * the one threads get without naming a version (its live version).
 */
export function importedVersion(item: RulebookImport, info?: RulebookVersionsInfo): { version?: number; label: string } {
  if (item.version) return { version: item.version, label: `pinned to v${item.version}` };
  const version = defaultVersion(info);
  return { version, label: version ? `live version, v${version}` : 'no live version yet' };
}
