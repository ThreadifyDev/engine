const UUID_REGEX = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const PREFIX_REGEX = /^(tag|rulebook|ref|thread|team):/i;

type SearchPrefix = 'tag' | 'rulebook' | 'ref' | 'thread' | 'team';

export interface ParsedThreadSearch {
  threadId?: string;
  rulebook?: string;
  reference?: string;
  tag?: string;
  team?: string;
}

interface PrefixMatch {
  key: SearchPrefix;
  start: number;
  valueStart: number;
}

function findPrefixMatches(input: string): PrefixMatch[] {
  const matches: PrefixMatch[] = [];
  let inQuotes = false;

  for (let i = 0; i < input.length; i++) {
    const ch = input[i];
    if (ch === '"') {
      inQuotes = !inQuotes;
      continue;
    }
    if (inQuotes) continue;
    if (i > 0 && !/\s/.test(input[i - 1])) continue;

    const m = PREFIX_REGEX.exec(input.slice(i));
    if (m) {
      matches.push({
        key: m[1].toLowerCase() as SearchPrefix,
        start: i,
        valueStart: i + m[0].length,
      });
      i += m[0].length - 1;
    }
  }

  return matches;
}

function applyBareValue(result: ParsedThreadSearch, raw: string) {
  const value = raw.trim();
  if (!value) return;
  if (UUID_REGEX.test(value)) {
    result.threadId ??= value;
  } else {
    result.reference ??= value;
  }
}

function assignPrefixValue(result: ParsedThreadSearch, key: SearchPrefix, value: string) {
  if (!value) return;
  switch (key) {
    case 'tag':
      result.tag = value;
      break;
    case 'rulebook':
      result.rulebook = value;
      break;
    case 'ref':
      result.reference = value;
      break;
    case 'thread':
      result.threadId = value;
      break;
    case 'team':
      result.team = value;
      break;
  }
}

export function parseThreadSearchQuery(query: string): ParsedThreadSearch {
  const trimmed = query.trim();
  if (!trimmed) return {};

  const matches = findPrefixMatches(trimmed);
  if (matches.length === 0) {
    const result: ParsedThreadSearch = {};
    applyBareValue(result, trimmed);
    return result;
  }

  const result: ParsedThreadSearch = {};
  if (matches[0].start > 0) {
    applyBareValue(result, trimmed.slice(0, matches[0].start));
  }

  for (let i = 0; i < matches.length; i++) {
    const current = matches[i];
    const end = i + 1 < matches.length ? matches[i + 1].start : trimmed.length;
    const raw = trimmed.slice(current.valueStart, end).trim();
    if (!raw) continue;

    if (raw.startsWith('"')) {
      const closeIdx = raw.indexOf('"', 1);
      if (closeIdx > 0) {
        const value = raw.slice(1, closeIdx).trim();
        assignPrefixValue(result, current.key, value);
        const trailing = raw.slice(closeIdx + 1).trim();
        if (trailing) applyBareValue(result, trailing);
        continue;
      }
      assignPrefixValue(result, current.key, raw.slice(1).trim());
      continue;
    }

    assignPrefixValue(result, current.key, raw);
  }

  return result;
}

export function matchesThreadTeam(
  teams: Array<{ id: string; slug: string; name: string }> | undefined,
  teamQuery?: string,
): boolean {
  const needle = teamQuery?.trim();
  if (!needle) return true;
  const lower = needle.toLowerCase();
  return Boolean(
    teams?.some(
      (t) =>
        t.id === needle ||
        t.slug.toLowerCase() === lower ||
        t.name.toLowerCase() === lower,
    ),
  );
}
