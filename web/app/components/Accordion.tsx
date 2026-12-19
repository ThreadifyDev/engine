import { useId, useState, type ReactNode } from 'react';
import { ChevronDown } from 'lucide-react';

export interface AccordionProps {
  title: ReactNode;
  count?: number;
  defaultOpen?: boolean;
  className?: string;
  panelClassName?: string;
  children: ReactNode;
}

export default function Accordion({
  title,
  count,
  defaultOpen = false,
  className = '',
  panelClassName = '',
  children,
}: AccordionProps) {
  const [open, setOpen] = useState(defaultOpen);
  const panelId = useId();

  return (
    <div className={className}>
      <button
        type="button"
        onClick={() => setOpen(prev => !prev)}
        aria-expanded={open}
        aria-controls={panelId}
        className="press inline-flex items-center gap-2 rounded-lg border-2 border-ink bg-white px-3 py-1.5 text-left text-xs font-extrabold text-ink shadow-sm hover:bg-cream/60 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark"
      >
        <span>{title}</span>
        {typeof count === 'number' && (
          <span className="rounded-full bg-cream px-1.5 py-0.5 text-[11px] font-bold tabular-nums text-ink ring-2 ring-inset ring-ink">
            {count}
          </span>
        )}
        <ChevronDown
          aria-hidden="true"
          className={`h-3.5 w-3.5 shrink-0 text-stone-600 transition-transform duration-150 ${open ? 'rotate-180' : ''}`}
        />
      </button>
      {open && (
        <div
          id={panelId}
          className={`mt-2.5 overflow-hidden rounded-xl border border-stone-200 bg-stone-50/70 px-3.5 py-2.5 ${panelClassName}`}
        >
          {children}
        </div>
      )}
    </div>
  );
}
