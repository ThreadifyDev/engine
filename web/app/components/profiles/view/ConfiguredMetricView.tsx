import { useEffect, useId, useRef, useState } from 'react';
import { ArrowDownRight, ArrowUpRight } from 'lucide-react';
import Accordion from '~/components/Accordion';
import type { MetricDisplay } from './profile-view';
import { accents, BigValue, compactNumber, formatField, formatNumber, GaugeArc, humanize, seriesFrom, Skeleton, textValue, unitFor, type Accent } from './card-kit';

type Row = Record<string, unknown>;
type Shape = { rows: Row[]; columns: string[]; numeric: string[]; category?: string; primary?: string; unit?: string; accent: Accent };

const num = (row: Row | undefined, key: string) => row && typeof row[key] === 'number' && Number.isFinite(row[key]) ? row[key] as number : null;
const lastIndexOf = <T,>(items: T[], test: (item: T) => boolean) => { for (let i = items.length - 1; i >= 0; i--) if (test(items[i])) return i; return -1; };

function toRows(value: unknown): Row[] | null {
  if (value === undefined) return null;
  if (value === null) return [];
  if (Array.isArray(value)) {
    return value.every(r => r && typeof r === 'object' && !Array.isArray(r)) ? (value as Row[]) : null;
  }
  if (typeof value === 'object') return [value as Row];
  return [{ value }];
}

export default function ConfiguredMetricView({ value, loading = false, error = false, display, unit, goal, accent = 'mint' }: {
  value: unknown; loading?: boolean; error?: boolean; display: MetricDisplay; unit?: string; goal?: number; accent?: Accent;
}) {
  if (loading) return <MetricSkeleton display={display} />;
  if (error) return <Notice tone="error">Could not load this field.</Notice>;
  const raw = toRows(value);
  if (raw === null) return <Notice>This field is unavailable in the current profile version.</Notice>;
  if (!raw.length) return <Notice>No results for this field in the selected period.</Notice>;

  const columns = [...new Set(raw.flatMap(row => Object.keys(row)))];
  const numeric = columns.filter(key => raw.some(row => typeof row[key] === 'number') && raw.every(row => row[key] == null || typeof row[key] === 'number'));
  const category = columns.find(key => raw.some(row => typeof row[key] === 'string'));
  // Period series read oldest → newest regardless of the query's sort order.
  const rows = category && raw.length > 1 && isTimestamp(raw[0][category]) && String(raw[0][category]) > String(raw[raw.length - 1][category]) ? [...raw].reverse() : raw;
  const shape: Shape = { rows, columns, numeric, category, primary: numeric.includes('value') ? 'value' : numeric[0], unit, accent };

  if (display === 'card' && rows.length === 1) return <MetricCard shape={shape} />;
  if (display === 'stat' && shape.primary && (rows.length === 1 || category)) return <MetricStat shape={shape} />;
  if (display === 'gauge' && shape.primary) return <MetricGauge shape={shape} goal={goal ?? (unit === '%' ? 100 : undefined)} />;
  if ((display === 'donut' || display === 'ranking') && category && shape.primary && rows.length > 1) {
    const items = rows.map(row => ({ label: categoryLabel(row[category]), value: num(row, shape.primary!) })).filter((item): item is { label: string; value: number } => item.value !== null);
    if (items.length && items.every(item => item.value >= 0)) return display === 'donut' ? <MetricDonut shape={shape} items={items} /> : <MetricRanking shape={shape} items={items} />;
  }
  if ((display === 'line' || display === 'bar') && category && numeric.length && rows.length <= 100) return <MetricChart shape={shape} category={category} kind={display} />;
  return <div className="min-w-0">
    {display !== 'table' && <p className="mb-3 text-xs text-stone-500">{fallbackHint(display)}</p>}
    <DataTable rows={rows} columns={columns} unit={unit} numeric={numeric} />
  </div>;
}

function fallbackHint(display: MetricDisplay) {
  if (display === 'card' || display === 'stat' || display === 'gauge') return 'This display needs a single numeric result (or a period series for stat), so the results are shown as a table.';
  return 'This display needs rows grouped by a label with a non-negative number, so the results are shown as a table.';
}

function Notice({ children, tone = 'muted' }: { children: string; tone?: 'muted' | 'error' }) {
  return <p role={tone === 'error' ? 'alert' : undefined} className={`rounded-xl border-2 border-dashed px-4 py-5 text-center text-sm ${tone === 'error' ? 'border-[#E04848]/40 bg-[#FFF1F1] text-[#B12F2F]' : 'border-stone-200 bg-stone-50 text-stone-500'}`}>{children}</p>;
}

function MetricSkeleton({ display }: { display: MetricDisplay }) {
  return <div role="status" aria-label="Loading metric" className="space-y-3">
    {display === 'card' || display === 'stat' || display === 'gauge' ? <><Skeleton className="h-10 w-32" /><Skeleton className="h-3 w-24" /></>
      : display === 'table' || display === 'ranking' ? Array.from({ length: 4 }, (_, i) => <Skeleton key={i} className="h-6 w-full" />)
      : <Skeleton className="h-48 w-full" />}
  </div>;
}

function MetricCard({ shape }: { shape: Shape }) {
  const row = shape.rows[0];
  const entries = Object.entries(row);
  const primaryIndex = Math.max(0, entries.findIndex(([key]) => key === shape.primary));
  const [primaryKey, primaryValue] = entries[primaryIndex] ?? ['value', null];
  const rest = entries.filter((_, i) => i !== primaryIndex);
  const primary = formatField(primaryKey, primaryValue, unitFor(primaryKey, shape.numeric, shape.unit));
  return <div className="flex flex-1 flex-col">
    <BigValue value={primary.value} unit={primary.unit} muted={primaryValue == null} />
    <p className="mt-2 text-xs font-semibold text-stone-500">{humanize(primaryKey)}</p>
    {rest.length > 0 && <div className="mt-auto pt-4">
      <dl className="space-y-1.5 border-t-2 border-dashed border-stone-200 pt-3">
        {rest.map(([key, value]) => { const f = formatField(key, value, unitFor(key, shape.numeric, shape.unit)); return <div key={key} className="flex items-baseline justify-between gap-3 text-sm">
          <dt className="min-w-0 truncate text-stone-500">{humanize(key)}</dt>
          <dd className="shrink-0 font-bold tabular-nums text-ink">{f.value}{f.unit && <span className="ml-0.5 text-xs text-stone-500">{f.unit}</span>}</dd>
        </div>; })}
      </dl>
    </div>}
  </div>;
}

/** Headline value; with a period series, adds the change since the previous period and a sparkline. */
function MetricStat({ shape }: { shape: Shape }) {
  const gradient = useId();
  const { rows, category, primary, accent } = shape as Shape & { primary: string };
  const unit = unitFor(primary, shape.numeric, shape.unit);
  const values = rows.map(row => num(row, primary));
  const lastIndex = lastIndexOf(values, v => v !== null);
  const last = lastIndex >= 0 ? values[lastIndex]! : null;
  const prevIndex = lastIndexOf(values.slice(0, Math.max(0, lastIndex)), v => v !== null);
  const prev = prevIndex >= 0 ? values[prevIndex]! : null;
  const headline = formatField(primary, last, unit);
  const series = values.map((v, i) => [i, v] as const).filter((p): p is readonly [number, number] => p[1] !== null);
  const lo = Math.min(...series.map(p => p[1])), hi = Math.max(...series.map(p => p[1]));
  const px = (i: number) => rows.length === 1 ? 50 : i / (rows.length - 1) * 200;
  const py = (v: number) => hi === lo ? 22 : 40 - (v - lo) / (hi - lo) * 36;
  const line = series.map(([i, v], n) => `${n ? 'L' : 'M'}${px(i)},${py(v)}`).join(' ');
  const delta = last !== null && prev !== null ? last - prev : null;
  const deltaPct = delta !== null && prev ? delta / Math.abs(prev) * 100 : null;
  return <div className="flex flex-1 flex-col">
    <BigValue value={headline.value} unit={headline.unit} muted={last === null} />
    <p className="mt-2 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs font-semibold text-stone-500">
      {category && lastIndex >= 0 ? <span>{categoryLabel(rows[lastIndex][category])}</span> : <span>{humanize(primary)}</span>}
      {delta !== null && category && <span className="inline-flex items-center gap-0.5 rounded-full bg-stone-100 px-1.5 py-0.5 font-bold text-ink">
        {delta >= 0 ? <ArrowUpRight className="h-3 w-3" aria-hidden="true" /> : <ArrowDownRight className="h-3 w-3" aria-hidden="true" />}
        {deltaPct !== null ? `${formatNumber(Math.abs(deltaPct))}%` : formatNumber(Math.abs(delta))}
        <span className="font-semibold text-stone-500">vs {categoryLabel(rows[prevIndex][category], true)}</span>
      </span>}
    </p>
    {series.length > 1 && <svg viewBox="0 0 200 44" preserveAspectRatio="none" className="mt-auto h-12 w-full overflow-visible pt-3" role="img" aria-label={`Trend of ${humanize(primary)} over ${series.length} periods`}>
      <defs><linearGradient id={gradient} x1="0" x2="0" y1="0" y2="1"><stop offset="0%" stopColor={accents[accent].fill} stopOpacity="0.4" /><stop offset="100%" stopColor={accents[accent].fill} stopOpacity="0" /></linearGradient></defs>
      <path d={`${line} L${px(series[series.length - 1][0])},44 L${px(series[0][0])},44 Z`} fill={`url(#${gradient})`} />
      <path d={line} fill="none" stroke={accents[accent].stroke} strokeWidth="2.5" strokeLinejoin="round" strokeLinecap="round" vectorEffect="non-scaling-stroke" />
    </svg>}
  </div>;
}

function MetricGauge({ shape, goal }: { shape: Shape; goal?: number }) {
  const { rows, primary, accent } = shape as Shape & { primary: string };
  const value = num(rows[lastIndexOf(rows, row => num(row, primary) !== null)], primary);
  if (!goal) return <Notice>Add a goal to this gauge block to show progress.</Notice>;
  if (value === null) return <Notice>No value for this metric in the selected period.</Notice>;
  const unit = unitFor(primary, shape.numeric, shape.unit);
  const f = formatField(primary, value, unit), g = formatField(primary, goal, unit);
  const goalText = `${g.value}${g.unit === '%' ? '%' : g.unit ? ` ${g.unit}` : ''}`;
  const isPercentScale = unit === '%' && goal === 100;
  return <div className="flex flex-1 flex-wrap items-end gap-x-3 gap-y-2">
    <GaugeArc fraction={value / goal} color={accents[accent].fill} label={`${f.value}${f.unit === '%' ? '%' : ''}`} ariaLabel={`${humanize(primary)} ${f.value}${f.unit ?? ''} of ${goalText}`} className="w-32" />
    <div className="min-w-0 pb-1 text-xs">
      {isPercentScale
        ? <p className="font-semibold text-stone-500">Out of 100%</p>
        : <><p className="font-display text-xl text-ink">{formatNumber(value / goal * 100)}%</p><p className="font-semibold text-stone-500">of {goalText} goal</p></>}
    </div>
  </div>;
}

type Item = { label: string; value: number };

function MetricDonut({ shape, items }: { shape: Shape; items: Item[] }) {
  const sorted = [...items].sort((a, b) => b.value - a.value);
  const slices = sorted.length > 6 ? [...sorted.slice(0, 5), { label: 'Other', value: sorted.slice(5).reduce((n, item) => n + item.value, 0) }] : sorted;
  const total = slices.reduce((n, item) => n + item.value, 0);
  if (total <= 0) return <Notice>No positive values to chart in the selected period.</Notice>;
  const colors = seriesFrom(shape.accent).map(a => accents[a].fill);
  const unit = unitFor(shape.primary!, shape.numeric, shape.unit);
  const point = (fraction: number, r: number) => { const a = fraction * 2 * Math.PI - Math.PI / 2; return `${60 + r * Math.cos(a)},${60 + r * Math.sin(a)}`; };
  let start = 0;
  return <div className="flex flex-wrap items-center gap-5">
    <svg viewBox="0 0 120 120" className="w-36 shrink-0" role="img" aria-label={`Share of ${humanize(shape.primary!)} by ${humanize(shape.category!)}`}>
      {slices.map((slice, i) => {
        const fraction = slice.value / total, end = start + fraction, large = fraction > 0.5 ? 1 : 0;
        const d = fraction >= 0.9999
          ? 'M60,4 A56,56 0 1 1 59.99,4 Z M60,26 A34,34 0 1 0 60.01,26 Z'
          : `M${point(start, 56)} A56,56 0 ${large} 1 ${point(end, 56)} L${point(end, 34)} A34,34 0 ${large} 0 ${point(start, 34)} Z`;
        start = end;
        return fraction > 0 && <path key={slice.label} d={d} fill={colors[i % colors.length]} fillRule="evenodd" stroke="#1B1B2F" strokeWidth="2" strokeLinejoin="round"><title>{slice.label}: {formatField(shape.primary!, slice.value, unit).value}</title></path>;
      })}
      <text x="60" y="62" textAnchor="middle" fontSize="16" className="font-display" fill="#1B1B2F">{compactNumber(total)}</text>
      <text x="60" y="76" textAnchor="middle" fontSize="8" fontWeight="700" fill="#827E96">TOTAL</text>
    </svg>
    <ul className="min-w-[10rem] flex-1 space-y-1.5">
      {slices.map((slice, i) => { const f = formatField(shape.primary!, slice.value, unit); return <li key={slice.label} className="flex items-center gap-2 text-sm">
        <span aria-hidden="true" className="h-3 w-3 shrink-0 rounded-full border-2 border-ink" style={{ background: colors[i % colors.length] }} />
        <span className="min-w-0 flex-1 truncate font-semibold text-ink" title={slice.label}>{slice.label}</span>
        <span className="shrink-0 tabular-nums text-stone-500">{f.value}{f.unit}</span>
        <span className="w-12 shrink-0 text-right text-xs font-bold tabular-nums text-ink">{(slice.value / total * 100).toLocaleString(undefined, { maximumFractionDigits: 1 })}%</span>
      </li>; })}
    </ul>
  </div>;
}

function MetricRanking({ shape, items }: { shape: Shape; items: Item[] }) {
  const sorted = [...items].sort((a, b) => b.value - a.value);
  const top = sorted.slice(0, 10), max = Math.max(...top.map(item => item.value), 0);
  const unit = unitFor(shape.primary!, shape.numeric, shape.unit);
  return <div>
    <ol className="space-y-2.5">
      {top.map((item, i) => { const f = formatField(shape.primary!, item.value, unit); return <li key={`${item.label}:${i}`} className="grid grid-cols-[1.5rem_minmax(0,1fr)_auto] items-center gap-x-2.5 gap-y-1">
        <span className={`grid h-6 w-6 place-items-center rounded-full border-2 border-ink text-[11px] font-extrabold ${i === 0 ? accents[shape.accent].chip : 'bg-white'}`}>{i + 1}</span>
        <span className="min-w-0">
          <span className="block truncate text-sm font-semibold text-ink" title={item.label}>{item.label}</span>
          <span aria-hidden="true" className="mt-1 block h-2.5 overflow-hidden rounded-full bg-stone-100"><span className={`block h-full rounded-full ${accents[shape.accent].bar}`} style={{ width: `${max > 0 ? item.value / max * 100 : 0}%` }} /></span>
        </span>
        <span className="text-sm font-bold tabular-nums text-ink">{f.value}{f.unit && <span className="ml-0.5 text-xs text-stone-500">{f.unit}</span>}</span>
      </li>; })}
    </ol>
    {sorted.length > top.length && <p className="mt-3 text-xs text-stone-500">Top {top.length} of {sorted.length}.</p>}
  </div>;
}

const isTimestamp = (value: unknown) => /^\d{4}-\d{2}-\d{2}(T|$)/.test(String(value));
function categoryLabel(value: unknown, short = false) {
  if (isTimestamp(value)) {
    const date = new Date(String(value).length === 10 ? `${value}T00:00:00Z` : String(value));
    if (Number.isFinite(date.getTime())) return date.toLocaleDateString(undefined, { month: 'short', day: 'numeric', ...(short ? {} : { year: 'numeric' }), timeZone: 'UTC' });
  }
  return textValue(value);
}

function niceStep(spread: number) {
  const raw = spread / 4, magnitude = 10 ** Math.floor(Math.log10(raw || 1));
  return ([1, 2, 2.5, 5, 10].find(m => m * magnitude >= raw) ?? 10) * magnitude;
}

function MetricChart({ shape, category, kind }: { shape: Shape; category: string; kind: 'line' | 'bar' }) {
  const { rows, numeric: values } = shape;
  const [active, setActive] = useState<number | null>(null);
  const gradient = useId();
  // Draw at the rendered width so labels stay legible on narrow cards.
  const frame = useRef<HTMLDivElement>(null);
  const [W, setW] = useState(1000);
  useEffect(() => {
    const el = frame.current;
    if (!el || typeof ResizeObserver === 'undefined') return;
    const observer = new ResizeObserver(([entry]) => setW(Math.max(280, Math.round(entry.contentRect.width))));
    observer.observe(el);
    return () => observer.disconnect();
  }, []);
  const palette = seriesFrom(shape.accent);
  const series = values.map((key, i) => ({ key, ...accents[palette[i % palette.length]] }));
  const numbers = rows.flatMap(row => values.map(key => num(row, key)).filter((v): v is number => v !== null));
  const step = niceStep(Math.max(1, ...numbers) - Math.min(0, ...numbers));
  const min = Math.floor(Math.min(0, ...numbers) / step) * step, max = Math.max(step, Math.ceil(Math.max(0, ...numbers) / step) * step);
  const H = W < 520 ? 220 : 262, left = 44, right = 8, top = 16, plotH = H - 56, plotW = W - left - right;
  const x = (i: number) => left + (i + 0.5) / rows.length * plotW;
  const y = (value: number) => top + plotH - (value - min) / (max - min) * plotH;
  const ticks = Array.from({ length: Math.round((max - min) / step) + 1 }, (_, i) => min + i * step);
  const labelEvery = Math.max(1, Math.ceil(rows.length / Math.max(2, Math.min(7, Math.floor(plotW / 90)))));
  const shown = active ?? rows.length - 1;
  const labelBars = rows.length * values.length <= Math.min(12, plotW / 40);
  const barWidth = Math.min(64, plotW / rows.length / values.length * 0.72);
  const show = (key: string, value: unknown) => { const f = formatField(key, value, unitFor(key, values, shape.unit)); return `${f.value}${f.unit && f.unit.length <= 3 ? f.unit : ''}`; };

  return <figure aria-label={`${kind} chart of configured metric`} className="min-w-0">
    <figcaption className="mb-3 flex flex-wrap items-center justify-between gap-2">
      <span className="flex flex-wrap gap-1.5">{series.map(s => <span key={s.key} className="inline-flex items-center gap-1.5 rounded-full border-2 border-ink/10 bg-stone-50 px-2 py-0.5 text-[11px] font-bold text-stone-700">
        <span aria-hidden="true" className="h-2.5 w-2.5 rounded-full border-2 border-ink" style={{ background: s.fill }} />{humanize(s.key)}
      </span>)}</span>
      <span aria-live="polite" className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs tabular-nums text-stone-500">
        <span className="font-bold text-ink">{categoryLabel(rows[shown][category])}</span>
        {series.map(s => <span key={s.key}><span style={{ color: s.stroke }} className="font-bold">{rows[shown][s.key] == null ? '—' : show(s.key, rows[shown][s.key])}</span> {humanize(s.key).toLowerCase()}</span>)}
      </span>
    </figcaption>
    <div ref={frame} className="min-w-0">
      <svg viewBox={`0 0 ${W} ${H}`} className="w-full overflow-visible" role="img" aria-label={`${values.join(', ')} by ${category}`} onMouseLeave={() => setActive(null)}>
        <defs>{series.map((s, i) => <linearGradient key={s.key} id={`${gradient}-${i}`} x1="0" x2="0" y1="0" y2="1"><stop offset="0%" stopColor={s.fill} stopOpacity="0.35" /><stop offset="100%" stopColor={s.fill} stopOpacity="0" /></linearGradient>)}</defs>
        {ticks.map(tick => <g key={tick}>
          <line x1={left} x2={W - right} y1={y(tick)} y2={y(tick)} stroke={tick === 0 ? '#DED0B3' : '#F0E4CC'} strokeWidth={tick === 0 ? 2 : 1} strokeDasharray={tick === 0 ? undefined : '4 4'} />
          <text x={left - 10} y={y(tick) + 4} textAnchor="end" fontSize="11" fontWeight="700" fill="#827E96">{compactNumber(tick)}</text>
        </g>)}
        {active !== null && kind === 'line' && <line x1={x(active)} x2={x(active)} y1={top} y2={top + plotH} stroke="#1B1B2F" strokeWidth="1.5" strokeDasharray="3 3" />}
        {kind === 'line' ? series.map((s, si) => {
          const segments = rows.map((row, i) => { const v = num(row, s.key); return v === null ? '' : `${i === 0 || num(rows[i - 1], s.key) === null ? 'M' : 'L'}${x(i)},${y(v)}`; }).join(' ');
          const points = rows.map((row, i) => [i, num(row, s.key)] as const).filter((p): p is readonly [number, number] => p[1] !== null);
          const area = points.length > 1 && points.length === rows.length ? `${segments} L${x(rows.length - 1)},${y(Math.max(min, 0))} L${x(0)},${y(Math.max(min, 0))} Z` : '';
          return <g key={s.key}>
            {area && <path d={area} fill={`url(#${gradient}-${si})`} />}
            <path d={segments} fill="none" stroke={s.stroke} strokeWidth="3" strokeLinejoin="round" strokeLinecap="round" />
            {points.map(([i, v]) => (i === shown || rows.length <= 16) && <circle key={i} cx={x(i)} cy={y(v)} r={i === shown ? 5.5 : 3.5} fill={i === shown ? s.fill : 'white'} stroke={i === shown ? '#1B1B2F' : s.stroke} strokeWidth={i === shown ? 2.5 : 2} />)}
          </g>;
        }) : rows.map((row, i) => <g key={i} opacity={active === null || active === i ? 1 : 0.45}>
          {series.map((s, si) => { const v = num(row, s.key); if (v === null) return null;
            const bx = x(i) + (si - values.length / 2) * barWidth;
            return <g key={s.key}>
              <rect x={bx} y={Math.min(y(v), y(0))} width={Math.max(2, barWidth - 3)} height={Math.max(2, Math.abs(y(v) - y(0)))} rx="5" fill={s.fill} stroke="#1B1B2F" strokeWidth="2" />
              {labelBars && <text x={bx + (barWidth - 3) / 2} y={Math.min(y(v), y(0)) - 7} textAnchor="middle" fontSize="12" fontWeight="800" fill="#1B1B2F">{compactNumber(v)}</text>}
            </g>; })}
        </g>)}
        {rows.map((row, i) => (i % labelEvery === 0 || i === rows.length - 1) && (rows.length - 1 - i >= labelEvery / 2 || i === rows.length - 1) ? <text key={i} x={x(i)} y={H - 8} textAnchor="middle" fontSize="11" fontWeight="700" fill="#827E96">{categoryLabel(row[category], true).slice(0, 16)}</text> : null)}
        {rows.map((row, i) => <rect key={i} x={left + i / rows.length * plotW} y={top} width={plotW / rows.length} height={plotH} fill="transparent" className="cursor-crosshair" onMouseEnter={() => setActive(i)} onClick={() => setActive(i)}>
          <title>{categoryLabel(row[category])} · {values.map(key => `${humanize(key)}: ${show(key, row[key])}`).join(' · ')}</title>
        </rect>)}
      </svg>
    </div>
    <Accordion title="View values" count={rows.length} className="mt-3" panelClassName="w-full">
      <div className="max-h-64 overflow-auto"><DataTable rows={rows} columns={[category, ...values]} unit={shape.unit} numeric={values} compact /></div>
    </Accordion>
  </figure>;
}

function DataTable({ rows, columns, numeric: numericColumns, unit, compact = false }: { rows: Row[]; columns: string[]; numeric: string[]; unit?: string; compact?: boolean }) {
  const numeric = new Set(numericColumns.filter(key => columns.includes(key)));
  const maxima = Object.fromEntries([...numeric].map(key => [key, Math.max(0, ...rows.map(row => num(row, key)).filter((v): v is number => v !== null))]));
  const showBars = (key: string) => !compact && rows.length > 1 && maxima[key] > 0 && rows.every(row => row[key] == null || (row[key] as number) >= 0);
  const pad = compact ? 'px-2.5 py-1.5' : 'px-3 py-2.5';
  return <div className={`overflow-auto ${compact ? '' : 'rounded-xl border-2 border-ink'}`}>
    <table className="w-full text-left text-sm">
      <thead className={compact ? '' : 'bg-cream'}><tr>{columns.map(key => <th key={key} scope="col" className={`${pad} whitespace-nowrap border-b-2 ${compact ? 'border-stone-200' : 'border-ink'} text-[11px] font-bold uppercase tracking-wide text-stone-600 ${numeric.has(key) ? 'text-right' : ''}`}>{humanize(key)}</th>)}</tr></thead>
      <tbody>{rows.map((row, index) => <tr key={index} className="border-b border-stone-200/70 last:border-b-0 even:bg-stone-50/70">
        {columns.map(key => { const f = formatField(key, row[key], unitFor(key, numericColumns, unit)); const text = <>{f.value}{f.unit && <span className="ml-0.5 text-stone-500">{f.unit}</span>}</>; return <td key={key} className={`${pad} ${numeric.has(key) ? 'text-right font-mono tabular-nums text-stone-700' : 'font-semibold text-ink'}`}>
          {numeric.has(key) && showBars(key) ? <span className="inline-flex items-center justify-end gap-2.5">
            <span aria-hidden="true" className="hidden h-2 w-16 overflow-hidden rounded-full bg-stone-100 sm:inline-block"><span className="block h-full rounded-full bg-cloud" style={{ width: `${(num(row, key) ?? 0) / maxima[key] * 100}%` }} /></span>
            <span>{text}</span>
          </span> : isTimestamp(row[key]) ? categoryLabel(row[key]) : text}
        </td>; })}
      </tr>)}</tbody>
    </table>
  </div>;
}
