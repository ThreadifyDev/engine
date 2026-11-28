import { useMemo, useState } from 'react';
import { collapseUnchanged, diffLines, diffStats, splitRows, type DiffLine, type Segment } from '~/components/contracts/diff';

const focus = 'focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-emerald-700';

/** A code line that wraps instead of scrolling, with wrapped parts hanging under the line's own indent. */
function Code({ text }: { text: string }) {
  const body = text.replace(/^ +/, '');
  const indent = text.length - body.length;
  return (
    <div className="whitespace-pre-wrap [overflow-wrap:anywhere]" style={{ paddingLeft: `${indent + 2}ch`, textIndent: '-2ch' }}>
      {body || ' '}
    </div>
  );
}

function Fold({ count, onShow, colSpan }: { count: number; onShow: () => void; colSpan: number }) {
  return (
    <tr>
      <td colSpan={colSpan} className="border-y border-stone-200 bg-stone-50 px-3 py-1.5 text-center">
        <button type="button" onClick={onShow} className={`rounded px-2 py-0.5 font-sans text-xs font-medium text-stone-600 hover:text-stone-900 ${focus}`}>
          Show {count} unchanged {count === 1 ? 'line' : 'lines'}
        </button>
      </td>
    </tr>
  );
}

function useExpanded() {
  const [open, setOpen] = useState<Set<number>>(new Set());
  return [open, (i: number) => setOpen(prev => new Set(prev).add(i))] as const;
}

const num = 'select-none whitespace-nowrap px-2 py-0.5 text-right align-top text-stone-400';

/**
 * Two versions of a rulebook's code, compared line by line git style.
 * Side by side on wide screens; one column of − and + lines on narrow ones.
 * Long unchanged stretches fold away. Nothing scrolls sideways.
 */
export default function CodeDiff({ oldText, newText, oldLabel, newLabel }: {
  oldText: string;
  newText: string;
  oldLabel: string;
  newLabel: string;
}) {
  const lines = useMemo(() => diffLines(oldText, newText), [oldText, newText]);
  const stats = diffStats(lines);
  const split = useMemo(() => collapseUnchanged(splitRows(lines), r => !!(r.left?.changed || r.right?.changed)), [lines]);
  const unified = useMemo(() => collapseUnchanged(lines, l => l.type !== 'same'), [lines]);
  const [splitOpen, openSplit] = useExpanded();
  const [unifiedOpen, openUnified] = useExpanded();

  const summary = (
    <p className="text-xs text-stone-600">
      {stats.added === 0 && stats.removed === 0 ? 'No changes: these versions are the same.' : (
        <>
          <span className="font-semibold text-emerald-700">+{stats.added}</span>{' '}
          <span className="font-semibold text-red-700">−{stats.removed}</span>{' '}
          {stats.added + stats.removed === 1 ? 'line' : 'lines'} changed
        </>
      )}
    </p>
  );

  const shown = <T,>(segments: Segment<T>[], open: Set<number>, onOpen: (i: number) => void, colSpan: number, row: (item: T, key: string) => React.ReactNode) =>
    segments.map((seg, si) => seg.kind === 'hidden' && !open.has(si)
      ? <Fold key={'fold' + si} count={seg.items.length} colSpan={colSpan} onShow={() => onOpen(si)} />
      : seg.items.map((item, ii) => row(item, `${si}-${ii}`)));

  return (
    <div className="space-y-3">
      {summary}

      {/* Side by side */}
      <div className="hidden overflow-hidden rounded-xl border border-stone-200 bg-white lg:block">
        <table className="w-full table-fixed border-collapse font-mono text-xs leading-5 text-stone-800">
          <caption className="sr-only">{oldLabel} compared with {newLabel}</caption>
          <colgroup><col className="w-12" /><col /><col className="w-12" /><col /></colgroup>
          <thead>
            <tr className="border-b border-stone-200 bg-stone-50 font-sans text-xs font-medium text-stone-700">
              <th scope="col" colSpan={2} className="px-3 py-2 text-left">{oldLabel}</th>
              <th scope="col" colSpan={2} className="border-l border-stone-200 px-3 py-2 text-left">{newLabel}</th>
            </tr>
          </thead>
          <tbody>
            {shown(split, splitOpen, openSplit, 4, (row, key) => (
              <tr key={key}>
                <td className={`${num} ${row.left?.changed ? 'bg-red-100/70' : row.left ? '' : 'bg-stone-50'}`}>{row.left?.no}</td>
                <td className={`py-0.5 pr-3 align-top ${row.left?.changed ? 'bg-red-50 text-red-950' : row.left ? '' : 'bg-stone-50'}`}>
                  {row.left && <>{row.left.changed && <span className="sr-only">Removed: </span>}<Code text={row.left.text} /></>}
                </td>
                <td className={`${num} border-l border-stone-200 ${row.right?.changed ? 'bg-emerald-100/70' : row.right ? '' : 'bg-stone-50'}`}>{row.right?.no}</td>
                <td className={`py-0.5 pr-3 align-top ${row.right?.changed ? 'bg-emerald-50 text-emerald-950' : row.right ? '' : 'bg-stone-50'}`}>
                  {row.right && <>{row.right.changed && <span className="sr-only">Added: </span>}<Code text={row.right.text} /></>}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>

      {/* One column on narrow screens */}
      <div className="overflow-hidden rounded-xl border border-stone-200 bg-white lg:hidden">
        <p className="border-b border-stone-200 bg-stone-50 px-3 py-2 text-xs font-medium text-stone-700">
          <span className="text-red-700">−</span> {oldLabel} <span className="mx-1 text-stone-400">→</span> <span className="text-emerald-700">+</span> {newLabel}
        </p>
        <table className="w-full table-fixed border-collapse font-mono text-[11px] leading-5 text-stone-800">
          <caption className="sr-only">{oldLabel} compared with {newLabel}</caption>
          <colgroup><col className="w-8" /><col className="w-8" /><col className="w-4" /><col /></colgroup>
          <tbody>
            {shown(unified, unifiedOpen, openUnified, 4, (line: DiffLine, key) => {
              const tone = line.type === 'del' ? 'bg-red-50 text-red-950' : line.type === 'add' ? 'bg-emerald-50 text-emerald-950' : '';
              return (
                <tr key={key} className={tone}>
                  <td className={`${num} px-1`}>{line.type !== 'add' ? line.oldNo : ''}</td>
                  <td className={`${num} px-1`}>{line.type !== 'del' ? line.newNo : ''}</td>
                  <td className="select-none py-0.5 text-center align-top" aria-hidden="true">{line.type === 'del' ? '−' : line.type === 'add' ? '+' : ''}</td>
                  <td className="py-0.5 pr-2 align-top">
                    {line.type !== 'same' && <span className="sr-only">{line.type === 'del' ? 'Removed: ' : 'Added: '}</span>}
                    <Code text={line.text} />
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    </div>
  );
}
