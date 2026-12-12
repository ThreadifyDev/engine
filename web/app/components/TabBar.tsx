import { useEffect, useRef, type KeyboardEvent, type ReactNode } from 'react';

type TabItem<T extends string> = {
  value: T;
  label: ReactNode;
  /** Shorter label for phones, where the row has to fit without scrolling. */
  shortLabel?: ReactNode;
  /** Plain-text name for the phone dropdown when label isn't a string. */
  text?: string;
  disabled?: boolean;
};

/** Keyboard accessible content navigation shared by every tabbed view. */
export function TabBar<T extends string>({ label, value, items, onChange, panelId, className = '', surface = true, selectOnMobile = false, subtle = false }: {
  label: string;
  value: T;
  items: TabItem<T>[];
  onChange: (value: T) => void;
  panelId: string;
  className?: string;
  surface?: boolean;
  /** Show a single dropdown on phones instead of a long row of tabs. */
  selectOnMobile?: boolean;
  /** Understated navigation for sections nested inside another tabbed view. */
  subtle?: boolean;
}) {
  const list = useRef<HTMLDivElement>(null);
  // Keep the selected tab visible when the row scrolls sideways on narrow screens.
  useEffect(() => {
    const container = list.current;
    const tab = container?.querySelector<HTMLElement>('[aria-selected="true"]');
    if (!container || !tab || container.scrollWidth <= container.clientWidth) return;
    const box = container.getBoundingClientRect();
    const rect = tab.getBoundingClientRect();
    if (rect.left >= box.left && rect.right <= box.right) return;
    container.scrollLeft += rect.left - box.left - (box.width - rect.width) / 2;
  }, [value]);
  function navigate(event: KeyboardEvent<HTMLButtonElement>, index: number) {
    const enabled = items.map((_, i) => i).filter(i => !items[i].disabled);
    if (!enabled.length) return;
    const current = enabled.indexOf(index);
    let next = index;
    if (event.key === 'ArrowRight') next = enabled[(current + 1) % enabled.length];
    else if (event.key === 'ArrowLeft') next = enabled[(current - 1 + enabled.length) % enabled.length];
    else if (event.key === 'Home') next = enabled[0];
    else if (event.key === 'End') next = enabled[enabled.length - 1];
    else return;
    event.preventDefault();
    onChange(items[next].value);
    const tabs = event.currentTarget.parentElement?.querySelectorAll<HTMLButtonElement>('[role="tab"]');
    tabs?.[next]?.focus();
  }
  const tabs = <div ref={list} role="tablist" aria-label={label} className={`${selectOnMobile ? 'hidden sm:flex' : 'flex'} scrollbar-hide min-w-0 max-w-full items-center gap-1 overflow-x-auto ${surface ? 'w-full rounded-2xl border-[3px] border-ink bg-white p-1.5 shadow-md' : ''} ${className}`}>
    {items.map((item, index) => <button
      key={item.value}
      type="button"
      role="tab"
      aria-selected={value === item.value}
      aria-controls={panelId}
      disabled={item.disabled}
      tabIndex={value === item.value && !item.disabled ? 0 : -1}
      onClick={() => onChange(item.value)}
      onKeyDown={event => navigate(event, index)}
      className={subtle ? `inline-flex shrink-0 items-center justify-center gap-1.5 whitespace-nowrap border-b-2 px-3 py-3 text-xs font-semibold transition-colors disabled:cursor-not-allowed disabled:opacity-40 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-cloud-dark ${value === item.value ? 'border-stone-800 text-stone-900' : 'border-transparent text-stone-500 hover:border-stone-300 hover:text-stone-800'}` : `inline-flex flex-1 shrink-0 items-center justify-center gap-2 whitespace-nowrap rounded-xl border-[2.5px] px-3 py-2 text-sm sm:flex-none sm:px-4 font-extrabold leading-5 transition-all disabled:cursor-not-allowed disabled:opacity-40 focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-cloud focus-visible:ring-offset-2 ${value === item.value
        ? 'border-ink bg-sun text-ink shadow-sm'
        : 'border-transparent text-stone-600 hover:border-ink hover:bg-cream hover:text-ink'}`}
    >{!subtle && <span aria-hidden="true" className={`hidden h-2 w-2 rounded-full border-2 sm:block ${value === item.value ? 'border-ink bg-coral' : 'border-transparent bg-transparent'}`} />}{item.shortLabel ? <><span className="sm:hidden">{item.shortLabel}</span><span className="hidden items-center gap-2 sm:inline-flex">{item.label}</span></> : item.label}</button>)}
  </div>;
  if (!selectOnMobile) return tabs;
  return <>
    <label className={`block sm:hidden ${className}`}>
      <span className="sr-only">{label}</span>
      <select
        value={value}
        onChange={event => onChange(event.target.value as T)}
        aria-controls={panelId}
        className={subtle ? 'w-full rounded-lg border border-stone-300 bg-white px-3 py-2.5 text-sm font-semibold text-stone-800 focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark' : 'w-full rounded-xl border-[2.5px] border-ink bg-white px-4 py-2.5 text-sm font-extrabold text-ink shadow-sm focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-cloud'}
      >
        {items.map(item => <option key={item.value} value={item.value} disabled={item.disabled}>{item.text ?? (typeof item.label === 'string' ? item.label : item.value)}</option>)}
      </select>
    </label>
    {tabs}
  </>;
}
