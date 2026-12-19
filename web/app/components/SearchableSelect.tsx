import {
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
} from 'react';
import { createPortal } from 'react-dom';
import { Check, ChevronDown, Search, X } from 'lucide-react';

export interface SearchableSelectOption {
  value: string;
  label: string;
  description?: string;
  badge?: string;
  keywords?: readonly string[];
  disabled?: boolean;
}

export interface SearchableSelectProps {
  options: readonly SearchableSelectOption[];
  value: string;
  onChange: (value: string) => void;
  placeholder?: string;
  searchPlaceholder?: string;
  emptyMessage?: string;
  disabled?: boolean;
  clearable?: boolean;
  id?: string;
  name?: string;
  className?: string;
  'aria-label'?: string;
  'aria-labelledby'?: string;
}

interface MenuPosition {
  top: number;
  left: number;
  width: number;
  maxHeight: number;
  placement: 'bottom' | 'top';
}

const useIsomorphicLayoutEffect =
  typeof document !== 'undefined' && typeof document.createElement === 'function'
    ? useLayoutEffect
    : useEffect;

/** Filter options case-insensitively across label, description, badge, value, and keywords. */
export function filterSearchableOptions(
  options: readonly SearchableSelectOption[],
  rawQuery: string,
): SearchableSelectOption[] {
  const q = rawQuery.trim().toLowerCase();
  if (!q) return [...options];
  return options.filter(opt => {
    if (opt.label.toLowerCase().includes(q)) return true;
    if (opt.value.toLowerCase().includes(q)) return true;
    if (opt.description && opt.description.toLowerCase().includes(q)) return true;
    if (opt.badge && opt.badge.toLowerCase().includes(q)) return true;
    if (opt.keywords?.some(k => k.toLowerCase().includes(q))) return true;
    return false;
  });
}

/**
 * Reusable searchable select combobox styled with Threadify's ink-bordered surfaces.
 * Renders its dropdown menu in a body portal so parent `overflow-hidden` cards or modals never clip it.
 */
export function SearchableSelect({
  options,
  value,
  onChange,
  placeholder = 'Select an option…',
  searchPlaceholder = 'Search…',
  emptyMessage = 'No matching options',
  disabled = false,
  clearable = false,
  id,
  name,
  className = '',
  'aria-label': ariaLabel,
  'aria-labelledby': ariaLabelledBy,
}: SearchableSelectProps) {
  const reactId = useId();
  const triggerId = id || `searchable-select-${reactId}`;
  const listboxId = `${triggerId}-listbox`;

  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const menuRef = useRef<HTMLDivElement | null>(null);
  const searchInputRef = useRef<HTMLInputElement | null>(null);
  const optionRefs = useRef<Array<HTMLButtonElement | null>>([]);

  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState('');
  const [activeIndex, setActiveIndex] = useState<number>(-1);
  const [menuPos, setMenuPos] = useState<MenuPosition | null>(null);

  const selectedOption = useMemo(
    () => options.find(opt => opt.value === value),
    [options, value],
  );

  const filtered = useMemo(
    () => filterSearchableOptions(options, query),
    [options, query],
  );

  const computePosition = () => {
    const el = triggerRef.current;
    if (!el || typeof window === 'undefined') return;
    const rect = el.getBoundingClientRect();
    const viewportHeight = window.innerHeight;
    const margin = 8;
    const spaceBelow = viewportHeight - rect.bottom - margin;
    const spaceAbove = rect.top - margin;
    const preferredMax = 300;
    const placeTop = spaceBelow < 180 && spaceAbove > spaceBelow;
    const maxHeight = Math.max(
      140,
      Math.min(preferredMax, (placeTop ? spaceAbove : spaceBelow) - 8),
    );
    setMenuPos({
      top: placeTop ? rect.top - 6 : rect.bottom + 6,
      left: Math.max(8, Math.min(rect.left, window.innerWidth - rect.width - 8)),
      width: rect.width,
      maxHeight,
      placement: placeTop ? 'top' : 'bottom',
    });
  };

  useIsomorphicLayoutEffect(() => {
    if (!open) return;
    computePosition();
    const handleRelayout = () => computePosition();
    window.addEventListener('resize', handleRelayout);
    window.addEventListener('scroll', handleRelayout, true);
    return () => {
      window.removeEventListener('resize', handleRelayout);
      window.removeEventListener('scroll', handleRelayout, true);
    };
  }, [open, filtered.length]);

  useEffect(() => {
    if (!open) return;
    const idx = filtered.findIndex(o => o.value === value && !o.disabled);
    const firstEnabled = filtered.findIndex(o => !o.disabled);
    setActiveIndex(idx >= 0 ? idx : firstEnabled);
  }, [open, query, value, filtered]);

  useEffect(() => {
    if (!open) return;
    const frame = requestAnimationFrame(() => {
      searchInputRef.current?.focus();
    });
    const onPointerDown = (e: MouseEvent) => {
      const target = e.target as Node | null;
      if (!target) return;
      if (triggerRef.current?.contains(target)) return;
      if (menuRef.current?.contains(target)) return;
      setOpen(false);
      setQuery('');
    };
    document.addEventListener('mousedown', onPointerDown);
    return () => {
      cancelAnimationFrame(frame);
      document.removeEventListener('mousedown', onPointerDown);
    };
  }, [open]);

  useEffect(() => {
    if (!open || activeIndex < 0) return;
    optionRefs.current[activeIndex]?.scrollIntoView({ block: 'nearest' });
  }, [open, activeIndex]);

  const closeMenu = (restoreFocus = false) => {
    setOpen(false);
    setQuery('');
    if (restoreFocus) {
      requestAnimationFrame(() => triggerRef.current?.focus());
    }
  };

  const selectOption = (opt: SearchableSelectOption) => {
    if (opt.disabled) return;
    onChange(opt.value);
    closeMenu(true);
  };

  const moveActive = (delta: 1 | -1) => {
    if (filtered.length === 0) return;
    let next = activeIndex;
    for (let i = 0; i < filtered.length; i++) {
      next = (next + delta + filtered.length) % filtered.length;
      if (!filtered[next]?.disabled) {
        setActiveIndex(next);
        return;
      }
    }
  };

  const handleKeyDown = (e: KeyboardEvent<HTMLElement>) => {
    if (disabled) return;
    if (!open) {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp' || e.key === 'Enter' || e.key === ' ') {
        e.preventDefault();
        setOpen(true);
      }
      return;
    }
    switch (e.key) {
      case 'ArrowDown':
        e.preventDefault();
        moveActive(1);
        break;
      case 'ArrowUp':
        e.preventDefault();
        moveActive(-1);
        break;
      case 'Home': {
        e.preventDefault();
        const first = filtered.findIndex(o => !o.disabled);
        if (first >= 0) setActiveIndex(first);
        break;
      }
      case 'End': {
        e.preventDefault();
        for (let i = filtered.length - 1; i >= 0; i--) {
          if (!filtered[i]?.disabled) {
            setActiveIndex(i);
            break;
          }
        }
        break;
      }
      case 'Enter':
        e.preventDefault();
        if (activeIndex >= 0 && filtered[activeIndex] && !filtered[activeIndex].disabled) {
          selectOption(filtered[activeIndex]);
        }
        break;
      case 'Escape':
        e.preventDefault();
        e.stopPropagation();
        closeMenu(true);
        break;
      case 'Tab':
        closeMenu(false);
        break;
    }
  };

  const canPortal = open && typeof document !== 'undefined' && Boolean(document.body);
  const widthClass = /\bw-\S+/.test(className) ? '' : 'w-full';

  return (
    <div className={`relative ${widthClass} ${className}`.trim()}>
      {name && <input type="hidden" name={name} value={value} />}
      <button
        ref={triggerRef}
        id={triggerId}
        type="button"
        role="combobox"
        aria-expanded={open}
        aria-haspopup="listbox"
        aria-controls={open ? listboxId : undefined}
        aria-label={ariaLabel}
        aria-labelledby={ariaLabelledBy}
        disabled={disabled}
        onClick={() => {
          if (disabled) return;
          if (open) {
            closeMenu(false);
          } else {
            setOpen(true);
          }
        }}
        onKeyDown={handleKeyDown}
        className="flex w-full items-center justify-between gap-2 rounded-lg border-2 border-ink bg-white px-3 py-2 text-left text-sm text-stone-900 outline-none transition focus-visible:border-ink focus-visible:ring-[3px] focus-visible:ring-cloud-dark disabled:cursor-not-allowed disabled:bg-stone-100 disabled:text-stone-500 disabled:opacity-60"
      >
        <span className="flex min-w-0 flex-1 items-center gap-2">
          {selectedOption ? (
            <>
              <span className="truncate font-medium text-stone-900">{selectedOption.label}</span>
              {selectedOption.badge && (
                <span className="shrink-0 rounded border border-ink/20 bg-stone-100 px-1.5 py-0.5 font-mono text-[11px] font-semibold text-stone-700">
                  {selectedOption.badge}
                </span>
              )}
              {selectedOption.description && (
                <span className="hidden truncate text-xs text-stone-500 sm:inline">
                  {selectedOption.description}
                </span>
              )}
            </>
          ) : (
            <span className="truncate text-stone-400">{placeholder}</span>
          )}
        </span>
        <span className="flex shrink-0 items-center gap-1 text-stone-500">
          {clearable && selectedOption && !disabled && (
            <span
              role="button"
              tabIndex={-1}
              aria-label="Clear selection"
              onClick={e => {
                e.stopPropagation();
                onChange('');
              }}
              className="rounded p-0.5 text-stone-400 hover:bg-stone-100 hover:text-stone-800"
            >
              <X size={14} aria-hidden="true" />
            </span>
          )}
          <ChevronDown
            size={16}
            aria-hidden="true"
            className={`transition-transform duration-150 ${open ? 'rotate-180' : ''}`}
          />
        </span>
      </button>

      {canPortal &&
        createPortal(
          <div
            ref={menuRef}
            style={
              menuPos
                ? {
                    position: 'fixed',
                    top: menuPos.placement === 'bottom' ? `${menuPos.top}px` : undefined,
                    bottom:
                      menuPos.placement === 'top'
                        ? `${window.innerHeight - menuPos.top}px`
                        : undefined,
                    left: `${menuPos.left}px`,
                    width: `${menuPos.width}px`,
                    zIndex: 9999,
                  }
                : { position: 'fixed', visibility: 'hidden', zIndex: 9999 }
            }
            className="overflow-hidden rounded-xl border-[2.5px] border-ink bg-white text-stone-900 shadow-md"
          >
            <div className="flex items-center gap-2 border-b-2 border-ink bg-stone-50 px-3 py-2">
              <Search size={14} aria-hidden="true" className="shrink-0 text-stone-500" />
              <input
                ref={searchInputRef}
                type="text"
                value={query}
                onChange={e => setQuery(e.target.value)}
                onKeyDown={handleKeyDown}
                placeholder={searchPlaceholder}
                aria-label={searchPlaceholder}
                aria-controls={listboxId}
                className="w-full bg-transparent text-sm text-stone-900 placeholder:text-stone-400 focus:outline-none"
              />
              {query && (
                <button
                  type="button"
                  onClick={() => {
                    setQuery('');
                    searchInputRef.current?.focus();
                  }}
                  aria-label="Clear search"
                  className="rounded p-0.5 text-stone-400 hover:bg-stone-200 hover:text-stone-800"
                >
                  <X size={13} aria-hidden="true" />
                </button>
              )}
            </div>

            <div
              id={listboxId}
              role="listbox"
              style={{ maxHeight: menuPos ? `${menuPos.maxHeight - 44}px` : '240px' }}
              className="overflow-y-auto py-1"
            >
              {filtered.length === 0 ? (
                <div className="px-3 py-4 text-center text-xs text-stone-500">{emptyMessage}</div>
              ) : (
                filtered.map((opt, idx) => {
                  const isSelected = opt.value === value;
                  const isActive = idx === activeIndex;
                  return (
                    <button
                      key={opt.value}
                      ref={el => {
                        optionRefs.current[idx] = el;
                      }}
                      type="button"
                      role="option"
                      aria-selected={isSelected}
                      disabled={opt.disabled}
                      onMouseEnter={() => {
                        if (!opt.disabled) setActiveIndex(idx);
                      }}
                      onClick={() => selectOption(opt)}
                      className={`flex w-full items-center justify-between gap-3 px-3 py-2 text-left text-sm transition disabled:cursor-not-allowed disabled:opacity-40 ${
                        isActive
                          ? 'bg-stone-100 text-stone-900'
                          : isSelected
                            ? 'bg-pitch-50 text-stone-900'
                            : 'bg-white text-stone-800 hover:bg-stone-50'
                      }`}
                    >
                      <div className="min-w-0 flex-1">
                        <div className="flex items-center gap-2">
                          <span className="truncate font-semibold">{opt.label}</span>
                          {opt.badge && (
                            <span className="shrink-0 rounded border border-ink/20 bg-stone-100 px-1.5 py-0.5 font-mono text-[11px] font-semibold text-stone-700">
                              {opt.badge}
                            </span>
                          )}
                        </div>
                        {opt.description && (
                          <p className="mt-0.5 truncate font-mono text-xs text-stone-500">
                            {opt.description}
                          </p>
                        )}
                      </div>
                      {isSelected && (
                        <Check size={15} aria-hidden="true" className="shrink-0 text-pitch-700" />
                      )}
                    </button>
                  );
                })
              )}
            </div>
          </div>,
          document.body,
        )}
    </div>
  );
}
