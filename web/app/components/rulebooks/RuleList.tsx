import { ruleTiming, type CodeRule } from './rulebook';

const severityClass: Record<string, string> = {
  critical: 'bg-red-200 text-ink ring-ink ring-2 ring-inset',
  major: 'bg-amber-200 text-ink ring-ink ring-2 ring-inset',
  minor: 'bg-sky-200 text-ink ring-ink ring-2 ring-inset',
  warning: 'bg-yellow-200 text-ink ring-ink ring-2 ring-inset',
  info: 'bg-stone-100 text-stone-600 ring-stone-200',
};

export default function RuleList({ rules, muted = false, compact = false }: { rules: CodeRule[]; muted?: boolean; compact?: boolean }) {
  return (
    <ul className="divide-y divide-stone-100">
      {rules.map(rule => (
        <li key={rule.name} className={compact ? 'py-3 first:pt-0 last:pb-0' : 'px-5 py-4 sm:px-6'}>
          <div className="flex flex-wrap items-center gap-2">
            <span className={`break-words ${compact ? 'text-xs' : 'text-sm'} font-semibold ${muted ? 'text-stone-700' : 'text-stone-900'}`}>{rule.name}</span>
            <span className={`rounded-md px-1.5 py-0.5 text-[9px] font-semibold uppercase tracking-wide ${compact ? 'bg-stone-100 text-stone-500' : `ring-1 ${severityClass[rule.severity] ?? severityClass.info}`}`}>{rule.severity}</span>
          </div>
          {rule.description && <p className={compact ? 'mt-1 text-[11px] leading-relaxed text-stone-500' : 'mt-1 text-sm text-stone-600'}>{rule.description}</p>}
          <p className={compact ? 'mt-1.5 text-[10px] text-stone-400' : 'mt-1.5 text-xs text-stone-500'}>{ruleTiming(rule)}</p>
        </li>
      ))}
    </ul>
  );
}
