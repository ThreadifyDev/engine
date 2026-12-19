import { useMemo } from 'react';
import { ChevronLeft, ChevronRight } from 'lucide-react';

export function parsePageParam(raw: string | null): number {
  if (!raw) return 1;
  const parsed = Number.parseInt(raw, 10);
  return Number.isFinite(parsed) && parsed >= 1 ? parsed : 1;
}

export interface PaginationProps {
  page: number;
  pageSize: number;
  total: number;
  onPageChange: (page: number) => void;
  itemLabel?: string;
  variant?: 'embedded' | 'standalone';
}

export default function Pagination({
  page,
  pageSize,
  total,
  onPageChange,
  itemLabel,
  variant = 'embedded',
}: PaginationProps) {
  const totalPages = Math.max(1, Math.ceil(total / pageSize));
  const safePage = Math.min(Math.max(1, page), totalPages);

  const pageOptions = useMemo(() => {
    if (totalPages <= 200) {
      return Array.from({ length: totalPages }, (_, i) => i + 1);
    }
    const set = new Set<number>();
    for (let i = 1; i <= 10; i++) set.add(i);
    for (let i = Math.max(1, safePage - 25); i <= Math.min(totalPages, safePage + 25); i++) set.add(i);
    for (let i = Math.max(1, totalPages - 9); i <= totalPages; i++) set.add(i);
    const step = totalPages > 2000 ? 100 : 25;
    for (let i = step; i < totalPages; i += step) set.add(i);
    return Array.from(set).sort((a, b) => a - b);
  }, [totalPages, safePage]);

  if (total <= pageSize && page <= 1) return null;

  const start = (safePage - 1) * pageSize + 1;
  const end = Math.min(safePage * pageSize, total);
  const hasPrev = safePage > 1;
  const hasNext = safePage < totalPages;

  const containerClass =
    variant === 'standalone'
      ? 'mt-5 flex flex-col gap-3 rounded-2xl border-[3px] border-ink bg-white px-5 py-4 shadow-md sm:flex-row sm:items-center sm:justify-between'
      : 'flex flex-col gap-3 border-t border-stone-200 px-5 py-4 sm:flex-row sm:items-center sm:justify-between sm:px-6';

  return (
    <nav aria-label="Pagination" className={containerClass}>
      <div className="text-center text-xs font-medium text-stone-500 sm:text-left sm:text-sm">
        Showing {start.toLocaleString()}–{end.toLocaleString()} of {total.toLocaleString()}
        {itemLabel ? ` ${itemLabel}` : ''}
      </div>
      <div className="flex flex-wrap items-center justify-center gap-2 sm:justify-end">
        <button
          type="button"
          onClick={() => onPageChange(safePage - 1)}
          disabled={!hasPrev}
          aria-label="Previous page"
          className="press inline-flex items-center justify-center gap-1 rounded-lg border-2 border-ink bg-white px-3 py-1.5 text-xs font-extrabold text-ink shadow-sm transition-colors hover:bg-stone-50 disabled:cursor-not-allowed disabled:opacity-40 sm:text-sm"
        >
          <ChevronLeft className="h-4 w-4" aria-hidden="true" />
          Previous
        </button>

        <label className="inline-flex items-center gap-1.5 text-xs font-semibold text-stone-600 sm:text-sm">
          <span className="text-stone-500">Page</span>
          <select
            aria-label="Go to page"
            value={safePage}
            onChange={(e) => {
              const next = Number.parseInt(e.target.value, 10);
              if (Number.isFinite(next) && next >= 1 && next <= totalPages && next !== safePage) {
                onPageChange(next);
              }
            }}
            className="rounded-lg border-2 border-ink bg-stone-50 px-2.5 py-1.5 text-xs font-bold tabular-nums text-ink focus:border-ink focus:bg-white focus:outline-none focus:ring-[3px] focus:ring-cloud-dark sm:text-sm"
          >
            {pageOptions.map((p) => (
              <option key={p} value={p}>
                {p}
              </option>
            ))}
          </select>
          <span className="text-stone-500">of {totalPages.toLocaleString()}</span>
        </label>

        <button
          type="button"
          onClick={() => onPageChange(safePage + 1)}
          disabled={!hasNext}
          aria-label="Next page"
          className="press inline-flex items-center justify-center gap-1 rounded-lg border-2 border-ink bg-white px-3 py-1.5 text-xs font-extrabold text-ink shadow-sm transition-colors hover:bg-stone-50 disabled:cursor-not-allowed disabled:opacity-40 sm:text-sm"
        >
          Next
          <ChevronRight className="h-4 w-4" aria-hidden="true" />
        </button>
      </div>
    </nav>
  );
}
