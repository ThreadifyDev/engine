import type { ReactNode } from 'react';
import type { LucideIcon } from 'lucide-react';

/** Shared look for profile view cards: ink outline, hard shadow, accent chip. */
export type Accent = 'cloud' | 'pitch' | 'coral' | 'sun' | 'grape' | 'peach' | 'mint';

export const accents: Record<Accent, { chip: string; soft: string; bar: string; stroke: string; fill: string }> = {
  cloud: { chip: 'bg-cloud-light', soft: 'bg-cloud-light/70', bar: 'bg-cloud', stroke: '#2C6FD6', fill: '#7DB7FF' },
  pitch: { chip: 'bg-pitch-100', soft: 'bg-pitch-50', bar: 'bg-pitch', stroke: '#2E7D4F', fill: '#4CB872' },
  coral: { chip: 'bg-[#FFE1E1]', soft: 'bg-[#FFF1F1]', bar: 'bg-coral', stroke: '#E04848', fill: '#FF6B6B' },
  sun: { chip: 'bg-sun-light', soft: 'bg-[#FFF5DA]', bar: 'bg-sun', stroke: '#B7791F', fill: '#FFC83D' },
  grape: { chip: 'bg-[#EDE6FF]', soft: 'bg-[#F6F2FF]', bar: 'bg-grape', stroke: '#7C5CD6', fill: '#C9B6FF' },
  peach: { chip: 'bg-[#FFE6D6]', soft: 'bg-[#FFF3EB]', bar: 'bg-peach', stroke: '#C0612B', fill: '#FFB38A' },
  mint: { chip: 'bg-[#DDF7E6]', soft: 'bg-[#EFFBF3]', bar: 'bg-mint', stroke: '#2E7D4F', fill: '#9BE7B4' },
};

/** Series order for multi-series charts. */
export const seriesAccents: Accent[] = ['pitch', 'cloud', 'coral', 'grape', 'sun', 'peach'];

/** Author-facing colour names (view definitions) mapped to palette accents. */
export const accentByName: Record<'blue' | 'green' | 'red' | 'yellow' | 'purple' | 'orange', Accent> = {
  blue: 'cloud', green: 'pitch', red: 'coral', yellow: 'sun', purple: 'grape', orange: 'peach',
};

/** Series colours starting from the block accent. */
export const seriesFrom = (accent: Accent): Accent[] => [accent, ...seriesAccents.filter(a => a !== accent)];

export function ProfileCard({ title, icon: IconComponent, accent, badge, decorate = false, className = '', children }: {
  title: string; icon: LucideIcon; accent: Accent; badge?: ReactNode; decorate?: boolean; className?: string; children: ReactNode;
}) {
  return <section className={`relative flex min-w-0 flex-col overflow-hidden rounded-2xl border-[3px] border-ink bg-white shadow-md ${className}`}>
    {decorate && <span aria-hidden="true" className={`pointer-events-none absolute -right-10 -top-10 h-28 w-28 rounded-full ${accents[accent].soft}`} />}
    <header className="relative flex items-center gap-2.5 px-4 pt-4 sm:px-5">
      <span aria-hidden="true" className={`grid h-8 w-8 shrink-0 place-items-center rounded-lg border-2 border-ink ${accents[accent].chip}`}>
        <IconComponent className="h-4 w-4 text-ink" strokeWidth={2.5} />
      </span>
      <h3 className="min-w-0 flex-1 break-words text-sm font-bold leading-tight text-ink">{title}</h3>
      {badge}
    </header>
    <div className="relative flex min-w-0 flex-1 flex-col px-4 pb-4 pt-3 sm:px-5 sm:pb-5">{children}</div>
  </section>;
}

export function Badge({ children, tone = 'neutral' }: { children: ReactNode; tone?: 'neutral' | 'good' | 'warn' | 'bad' }) {
  const tones = { neutral: 'bg-stone-50 text-stone-500 border-ink/15', good: 'bg-pitch-100 text-pitch-800 border-pitch-700/30', warn: 'bg-sun-light text-[#7A4E0B] border-[#B7791F]/30', bad: 'bg-[#FFE1E1] text-[#B12F2F] border-[#E04848]/30' };
  return <span className={`inline-flex shrink-0 items-center gap-1 rounded-full border-2 px-2 py-0.5 text-[10px] font-bold uppercase tracking-wide ${tones[tone]}`}>{children}</span>;
}

export function BigValue({ value, unit, muted = false }: { value: string; unit?: string; muted?: boolean }) {
  return <p className={`font-display break-words text-[2.5rem] leading-none tabular-nums ${muted ? 'text-stone-300' : 'text-ink'}`}>
    {value}{unit && <span className="ml-1 font-sans text-base font-bold text-stone-500">{unit}</span>}
  </p>;
}

export function Meter({ pct, accent, label }: { pct: number; accent: Accent; label: ReactNode }) {
  const width = Math.max(0, Math.min(100, pct));
  return <div className="mt-auto pt-4">
    <div aria-hidden="true" className="h-3 overflow-hidden rounded-full border-2 border-ink bg-stone-100">
      <div className={`h-full rounded-full ${accents[accent].bar} ${width < 100 ? 'border-r-2 border-ink' : ''}`} style={{ width: `${width}%` }} />
    </div>
    <p className="mt-2 text-xs font-semibold text-stone-500">{label}</p>
  </div>;
}

/** Semicircle gauge with a knob; `fraction` is clamped to 0–1. */
export function GaugeArc({ fraction, color, label, ariaLabel, className = 'w-28' }: { fraction: number; color: string; label: string; ariaLabel: string; className?: string }) {
  const pct = Math.max(0, Math.min(1, fraction));
  const at = (p: number) => { const a = Math.PI * (1 - p); return [50 + 40 * Math.cos(a), 50 - 40 * Math.sin(a)] as const; };
  const [kx, ky] = at(pct);
  return <svg viewBox="0 0 100 58" className={`shrink-0 overflow-visible ${className}`} role="img" aria-label={ariaLabel}>
    <path d="M10,50 A40,40 0 0 1 90,50" fill="none" stroke="#F0E4CC" strokeWidth="10" strokeLinecap="round" />
    {pct > 0 && <path d={`M10,50 A40,40 0 0 1 ${kx},${ky}`} fill="none" stroke={color} strokeWidth="10" strokeLinecap="round" />}
    <circle cx={kx} cy={ky} r="6" fill="white" stroke="#1B1B2F" strokeWidth="3" />
    <text x="50" y="50" textAnchor="middle" fontSize={label.length > 4 ? 14 : label.length > 3 ? 17 : 20} className="font-display" fill="#1B1B2F">{label}</text>
  </svg>;
}

export function Skeleton({ className = '' }: { className?: string }) {
  return <div aria-hidden="true" className={`animate-pulse rounded-lg bg-stone-100 ${className}`} />;
}

export const humanize = (key: string) => key.replaceAll('_', ' ').trim().replace(/^\w/, c => c.toUpperCase());
export const textValue = (value: unknown) => value == null ? '—' : typeof value === 'object' ? JSON.stringify(value) : String(value);

export function formatNumber(n: number) {
  return n.toLocaleString(undefined, { maximumFractionDigits: Math.abs(n) < 10 ? 2 : 1 });
}

export function compactNumber(n: number) {
  return Math.abs(n) < 1000 ? Number(n.toFixed(2)).toLocaleString() : n.toLocaleString(undefined, { notation: 'compact', maximumFractionDigits: 1 });
}

export function formatDuration(ms: number): { value: string; unit: string } {
  if (ms < 1000) return { value: Math.round(ms).toLocaleString(), unit: 'ms' };
  if (ms < 60_000) return { value: (ms / 1000).toFixed(ms < 10_000 ? 2 : 1), unit: 's' };
  if (ms < 3_600_000) return { value: (ms / 60_000).toFixed(1), unit: 'min' };
  return { value: (ms / 3_600_000).toFixed(1), unit: 'h' };
}

/** Formats a metric result column. A metric `unit` ("USD", "%", "ms", "kg") wins over key suffixes. */
export function formatField(key: string, value: unknown, unit?: string): { value: string; unit?: string } {
  if (typeof value !== 'number' || !Number.isFinite(value)) return { value: textValue(value) };
  if (unit) {
    if (/^[A-Z]{3}$/.test(unit)) {
      try { return { value: value.toLocaleString(undefined, { style: 'currency', currency: unit, maximumFractionDigits: Math.abs(value) >= 1000 ? 0 : 2 }) }; }
      catch { /* not an ISO currency: fall through to a plain suffix */ }
    }
    if (unit === 'ms') return formatDuration(value);
    return { value: formatNumber(value), unit };
  }
  if (/(^|_)(pct|percent|percentage)($|_)/i.test(key)) return { value: formatNumber(value), unit: '%' };
  if (/(^|_)ms$/i.test(key)) return formatDuration(value);
  return { value: formatNumber(value) };
}

/** The metric unit describes its value, so apply it to `value` or to the only numeric column. */
export function unitFor(key: string, numericColumns: string[], unit?: string) {
  return unit && (key === 'value' || numericColumns.length === 1) ? unit : undefined;
}
