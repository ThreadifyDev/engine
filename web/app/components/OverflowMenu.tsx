import { ChevronDown, MoreHorizontal } from 'lucide-react';
import { useEffect, useId, useRef, useState, type ReactNode } from 'react';

export type OverflowItem = {
  label: ReactNode;
  onClick: () => void;
  icon?: ReactNode;
  danger?: boolean;
  disabled?: boolean;
};

/** A "⋯" button holding secondary actions, so narrow screens show fewer buttons. */
export default function OverflowMenu({ items, label = 'More actions', buttonLabel, className = '', variant = 'default' }: {
  items: OverflowItem[];
  label?: string;
  buttonLabel?: string;
  className?: string;
  variant?: 'default' | 'plain';
}) {
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const menuId = useId();

  useEffect(() => {
    if (!open) return;
    const onPointerDown = (event: PointerEvent) => {
      if (!root.current?.contains(event.target as Node)) setOpen(false);
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') setOpen(false);
    };
    document.addEventListener('pointerdown', onPointerDown);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('pointerdown', onPointerDown);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, [open]);

  if (items.length === 0) return null;

  const usePlain = variant === 'plain' && !buttonLabel;

  return (
    <div ref={root} className={`relative ${className}`}>
      <button
        type="button"
        aria-label={label}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={menuId}
        onClick={() => setOpen(value => !value)}
        className={buttonLabel
          ? 'press inline-flex items-center justify-center gap-2 rounded-lg border-2 border-ink bg-white px-3 py-1.5 text-xs font-extrabold text-ink shadow-sm hover:bg-stone-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark'
          : `flex items-center justify-center rounded-lg text-xs font-semibold text-ink focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark ${usePlain ? 'h-11 w-11 hover:bg-stone-100' : 'h-9 w-9 border-2 border-ink bg-white shadow-sm hover:bg-stone-50 press'}`}
      >
        {buttonLabel ? (
          <>
            {buttonLabel}
            <ChevronDown size={14} aria-hidden="true" className={`transition-transform ${open ? 'rotate-180' : ''}`} />
          </>
        ) : (
          <MoreHorizontal className="h-4 w-4" strokeWidth={3} />
        )}
      </button>
      {open && (
        <div id={menuId} role="menu" aria-label={label} className={`absolute right-0 top-full z-30 mt-2 min-w-[13rem] max-w-[calc(100vw-2rem)] space-y-1 rounded-xl p-1.5 ${usePlain
          ? 'border border-gray-200 bg-white shadow-[0_8px_24px_rgba(27,27,47,0.12)]'
          : 'border-[2.5px] border-ink bg-white shadow-md'}`}>
          {items.map((item, index) => (
            <button
              key={index}
              type="button"
              role="menuitem"
              disabled={item.disabled}
              onClick={() => { setOpen(false); item.onClick(); }}
              className={`flex w-full items-center gap-2 rounded-lg px-3 py-2 text-left disabled:cursor-not-allowed disabled:opacity-50 ${usePlain
                ? `min-h-11 text-sm font-semibold ${item.danger ? 'text-red-800 hover:bg-red-50' : 'text-ink hover:bg-stone-50'}`
                : `text-xs font-extrabold transition-colors ${item.danger ? 'text-red-700 hover:bg-red-50' : 'text-ink hover:bg-sun-light'}`}`}
            >
              {item.icon}
              {item.label}
            </button>
          ))}
        </div>
      )}
    </div>
  );
}
