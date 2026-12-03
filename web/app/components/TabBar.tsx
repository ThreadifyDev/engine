import type { KeyboardEvent, ReactNode } from 'react';

type TabItem<T extends string> = { value: T; label: ReactNode };

/** Keyboard accessible content navigation shared by every tabbed view. */
export function TabBar<T extends string>({ label, value, items, onChange, panelId, className = '', surface = true }: {
  label: string;
  value: T;
  items: TabItem<T>[];
  onChange: (value: T) => void;
  panelId: string;
  className?: string;
  surface?: boolean;
}) {
  function navigate(event: KeyboardEvent<HTMLButtonElement>, index: number) {
    let next = index;
    if (event.key === 'ArrowRight') next = (index + 1) % items.length;
    else if (event.key === 'ArrowLeft') next = (index - 1 + items.length) % items.length;
    else if (event.key === 'Home') next = 0;
    else if (event.key === 'End') next = items.length - 1;
    else return;
    event.preventDefault();
    onChange(items[next].value);
    const tabs = event.currentTarget.parentElement?.querySelectorAll<HTMLButtonElement>('[role="tab"]');
    tabs?.[next]?.focus();
  }
  return <div role="tablist" aria-label={label} className={`scrollbar-hide flex min-w-0 max-w-full items-center gap-1 overflow-x-auto ${surface ? 'w-full rounded-2xl border-[3px] border-ink bg-white p-1.5 shadow-md' : ''} ${className}`}>
    {items.map((item, index) => <button
      key={item.value}
      type="button"
      role="tab"
      aria-selected={value === item.value}
      aria-controls={panelId}
      tabIndex={value === item.value ? 0 : -1}
      onClick={() => onChange(item.value)}
      onKeyDown={event => navigate(event, index)}
      className={`inline-flex shrink-0 items-center justify-center gap-2 whitespace-nowrap rounded-xl border-[2.5px] px-4 py-2 text-sm font-extrabold leading-5 transition-all focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-cloud focus-visible:ring-offset-2 ${value === item.value
        ? 'border-ink bg-sun text-ink shadow-sm'
        : 'border-transparent text-stone-600 hover:border-ink hover:bg-cream hover:text-ink'}`}
    ><span aria-hidden="true" className={`h-2 w-2 rounded-full border-2 ${value === item.value ? 'border-ink bg-coral' : 'border-transparent bg-transparent'}`} />{item.label}</button>)}
  </div>;
}
