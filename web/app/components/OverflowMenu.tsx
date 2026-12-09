import { MoreHorizontal } from 'lucide-react';
import { useEffect, useId, useRef, useState, type ReactNode } from 'react';

export type OverflowItem = {
  label: ReactNode;
  onClick: () => void;
  icon?: ReactNode;
  danger?: boolean;
  disabled?: boolean;
};

/** A "⋯" button holding secondary actions, so narrow screens show fewer buttons. */
export default function OverflowMenu({ items, label = 'More actions', className = '' }: {
  items: OverflowItem[];
  label?: string;
  className?: string;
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

  return (
    <div ref={root} className={`relative ${className}`}>
      <button
        type="button"
        aria-label={label}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={menuId}
        onClick={() => setOpen(value => !value)}
        className="flex h-9 w-9 items-center justify-center rounded-lg border-2 border-ink bg-white text-ink shadow-sm press focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark"
      >
        <MoreHorizontal className="h-4 w-4" strokeWidth={3} />
      </button>
      {open && (
        <div id={menuId} role="menu" aria-label={label} className="absolute right-0 top-full z-30 mt-2 min-w-[13rem] space-y-1 rounded-xl border-[2.5px] border-ink bg-cream p-1.5 shadow-lg">
          {items.map((item, index) => (
            <button
              key={index}
              type="button"
              role="menuitem"
              disabled={item.disabled}
              onClick={() => { setOpen(false); item.onClick(); }}
              className={`flex w-full items-center gap-2 rounded-lg border-2 border-transparent px-3 py-2 text-left text-sm font-extrabold disabled:cursor-not-allowed disabled:opacity-50 ${item.danger ? 'text-red-800 hover:border-ink hover:bg-red-50' : 'text-ink hover:border-ink hover:bg-white'}`}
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
