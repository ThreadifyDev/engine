// Line diff for comparing rulebook versions, git style: lines are equal,
// removed (only in the old version) or added (only in the new one).

export type DiffLine =
  | { type: 'same'; text: string; oldNo: number; newNo: number }
  | { type: 'del'; text: string; oldNo: number }
  | { type: 'add'; text: string; newNo: number };

/** Above this many cells, the middle of the files is shown as replaced rather than aligned line by line. */
const MAX_CELLS = 4_000_000;

function splitLines(text: string): string[] {
  if (text === '') return [];
  const lines = text.replace(/\r\n/g, '\n').split('\n');
  if (lines[lines.length - 1] === '') lines.pop();
  return lines;
}

/** Diff two texts line by line (longest common subsequence). */
export function diffLines(oldText: string, newText: string): DiffLine[] {
  const a = splitLines(oldText);
  const b = splitLines(newText);
  let start = 0;
  while (start < a.length && start < b.length && a[start] === b[start]) start++;
  let endA = a.length;
  let endB = b.length;
  // Trimming the common ending is only a speed-up for big files: on normal
  // ones it can pin matches late and split an added block in two.
  if ((endA - start) * (endB - start) > MAX_CELLS) {
    while (endA > start && endB > start && a[endA - 1] === b[endB - 1]) { endA--; endB--; }
  }

  const out: DiffLine[] = [];
  for (let i = 0; i < start; i++) out.push({ type: 'same', text: a[i], oldNo: i + 1, newNo: i + 1 });

  const n = endA - start;
  const m = endB - start;
  if (n * m > MAX_CELLS) {
    for (let i = start; i < endA; i++) out.push({ type: 'del', text: a[i], oldNo: i + 1 });
    for (let j = start; j < endB; j++) out.push({ type: 'add', text: b[j], newNo: j + 1 });
  } else {
    // lcs[i][j] = length of the LCS of a[start+i..endA) and b[start+j..endB).
    const width = m + 1;
    const lcs = new Uint32Array((n + 1) * width);
    for (let i = n - 1; i >= 0; i--) {
      for (let j = m - 1; j >= 0; j--) {
        lcs[i * width + j] = a[start + i] === b[start + j]
          ? lcs[(i + 1) * width + j + 1] + 1
          : Math.max(lcs[(i + 1) * width + j], lcs[i * width + j + 1]);
      }
    }
    let i = 0;
    let j = 0;
    while (i < n || j < m) {
      if (i < n && j < m && a[start + i] === b[start + j]) {
        out.push({ type: 'same', text: a[start + i], oldNo: start + i + 1, newNo: start + j + 1 });
        i++; j++;
      } else if (j < m && (i === n || lcs[i * width + j + 1] > lcs[(i + 1) * width + j])) {
        // On a tie, take the removal first so unchanged lines match as early as
        // possible and an added block stays together, as git shows it.
        out.push({ type: 'add', text: b[start + j], newNo: start + j + 1 });
        j++;
      } else {
        out.push({ type: 'del', text: a[start + i], oldNo: start + i + 1 });
        i++;
      }
    }
  }

  for (let k = 0; endA + k < a.length; k++) {
    out.push({ type: 'same', text: a[endA + k], oldNo: endA + k + 1, newNo: endB + k + 1 });
  }
  return orderChanges(out);
}

/** Within each run of changes, list removed lines before added ones, as git does. */
function orderChanges(lines: DiffLine[]): DiffLine[] {
  const out: DiffLine[] = [];
  let dels: DiffLine[] = [];
  let adds: DiffLine[] = [];
  const flush = () => { out.push(...dels, ...adds); dels = []; adds = []; };
  for (const line of lines) {
    if (line.type === 'same') { flush(); out.push(line); }
    else if (line.type === 'del') dels.push(line);
    else adds.push(line);
  }
  flush();
  return out;
}

export function diffStats(lines: DiffLine[]): { added: number; removed: number } {
  let added = 0;
  let removed = 0;
  for (const l of lines) {
    if (l.type === 'add') added++;
    else if (l.type === 'del') removed++;
  }
  return { added, removed };
}

export type SplitCell = { no: number; text: string; changed: boolean };
/** One row of the side-by-side view: a removed line sits beside the added line that replaced it. */
export type SplitRow = { left?: SplitCell; right?: SplitCell };

export function splitRows(lines: DiffLine[]): SplitRow[] {
  const rows: SplitRow[] = [];
  let i = 0;
  while (i < lines.length) {
    const line = lines[i];
    if (line.type === 'same') {
      rows.push({ left: { no: line.oldNo, text: line.text, changed: false }, right: { no: line.newNo, text: line.text, changed: false } });
      i++;
      continue;
    }
    const dels: SplitCell[] = [];
    const adds: SplitCell[] = [];
    while (i < lines.length && lines[i].type !== 'same') {
      const l = lines[i];
      if (l.type === 'del') dels.push({ no: l.oldNo, text: l.text, changed: true });
      else if (l.type === 'add') adds.push({ no: l.newNo, text: l.text, changed: true });
      i++;
    }
    for (let k = 0; k < Math.max(dels.length, adds.length); k++) rows.push({ left: dels[k], right: adds[k] });
  }
  return rows;
}

export type Segment<T> = { kind: 'shown'; items: T[] } | { kind: 'hidden'; items: T[] };

/**
 * Hides long stretches of unchanged rows, keeping `context` rows around each
 * change, like a git hunk. `isChange` says which rows are changes.
 */
export function collapseUnchanged<T>(items: T[], isChange: (item: T) => boolean, context = 3, minHidden = 6): Segment<T>[] {
  const keep = new Array(items.length).fill(false);
  items.forEach((item, idx) => {
    if (!isChange(item)) return;
    for (let k = Math.max(0, idx - context); k <= Math.min(items.length - 1, idx + context); k++) keep[k] = true;
  });
  if (!items.some(isChange)) return items.length ? [{ kind: 'shown', items }] : [];
  const segments: Segment<T>[] = [];
  let idx = 0;
  while (idx < items.length) {
    const shown = keep[idx];
    let end = idx;
    while (end < items.length && keep[end] === shown) end++;
    const run = items.slice(idx, end);
    if (shown || run.length < minHidden) {
      const last = segments[segments.length - 1];
      if (last?.kind === 'shown') last.items.push(...run);
      else segments.push({ kind: 'shown', items: run });
    } else {
      segments.push({ kind: 'hidden', items: run });
    }
    idx = end;
  }
  return segments;
}
