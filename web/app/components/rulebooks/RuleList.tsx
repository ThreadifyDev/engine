import { useState } from 'react';
import { Link } from 'react-router';
import { ChevronDown, Code2 } from 'lucide-react';
import { ruleTiming, type CodeRule } from './rulebook';

const severityClass: Record<string, string> = {
  critical: 'bg-red-200 text-ink ring-ink ring-2 ring-inset',
  major: 'bg-amber-200 text-ink ring-ink ring-2 ring-inset',
  minor: 'bg-sky-200 text-ink ring-ink ring-2 ring-inset',
  warning: 'bg-yellow-200 text-ink ring-ink ring-2 ring-inset',
  info: 'bg-stone-100 text-stone-600 ring-stone-200',
};

export default function RuleList({ rules, muted = false, compact = false, expandable = false, sourceLinkFor }: {
  rules: CodeRule[];
  muted?: boolean;
  compact?: boolean;
  expandable?: boolean;
  sourceLinkFor?: (ruleName: string) => string;
}) {
  const [selected, setSelected] = useState<string | null>(rules[0]?.name ?? null);
  return (
    <ul className="divide-y divide-stone-100">
      {rules.map(rule => {
        const open = !expandable || selected === rule.name;
        const sourceHref = sourceLinkFor?.(rule.name);
        const heading = (
          <span className="flex min-w-0 flex-wrap items-center gap-2">
            <span className={`[overflow-wrap:anywhere] ${compact ? 'text-xs' : 'text-sm'} font-semibold ${muted ? 'text-stone-700' : 'text-stone-900'}`}>{rule.name}</span>
            <span className={`rounded-md px-1.5 py-0.5 text-[9px] font-semibold uppercase tracking-wide ${compact ? 'bg-stone-100 text-stone-500' : `ring-1 ${severityClass[rule.severity] ?? severityClass.info}`}`}>{rule.severity}</span>
          </span>
        );
        return <li key={rule.name} className={compact ? 'py-3 first:pt-0 last:pb-0' : 'px-5 py-4 sm:px-6'}>
          {expandable ? <button type="button" aria-expanded={open} onClick={() => setSelected(open ? null : rule.name)}
            className="flex w-full items-center justify-between gap-2 rounded text-left focus-visible:outline-2 focus-visible:outline-cloud-dark">
            {heading}
            <ChevronDown aria-hidden="true" className={`h-4 w-4 shrink-0 text-stone-500 ${open ? 'rotate-180' : ''}`} />
          </button> : heading}
          {open && <div className="[overflow-wrap:anywhere]">
            {rule.description && <p className={compact ? 'mt-1 text-[11px] leading-relaxed text-stone-500' : 'mt-1 text-sm text-stone-600'}>{rule.description}</p>}
            <div className="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-1">
              <p className={compact ? 'text-[10px] text-stone-400' : 'text-xs text-stone-500'}>{ruleTiming(rule)}</p>
              {sourceHref && (
                <Link to={sourceHref} className="inline-flex items-center gap-1 text-xs font-semibold text-ink underline decoration-stone-400 underline-offset-2 hover:decoration-ink">
                  <Code2 aria-hidden="true" className="h-3.5 w-3.5" />View in source
                </Link>
              )}
            </div>
          </div>}
        </li>;
      })}
    </ul>
  );
}
