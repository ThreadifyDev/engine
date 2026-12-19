import { Loader2, Search, X } from 'lucide-react';

export interface SearchBoxProps {
  value: string;
  onChange: (value: string) => void;
  onSubmit: () => void;
  onClear?: () => void;
  placeholder?: string;
  label: string;
  isLoading?: boolean;
  className?: string;
}

export default function SearchBox({
  value,
  onChange,
  onSubmit,
  onClear,
  placeholder,
  label,
  isLoading = false,
  className = 'sm:w-72',
}: SearchBoxProps) {
  return (
    <form
      role="search"
      onSubmit={(e) => {
        e.preventDefault();
        onSubmit();
      }}
      className={`relative block w-full ${className}`}
    >
      <span className="sr-only">{label}</span>
      <input
        type="text"
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder={placeholder}
        aria-label={label}
        className={`w-full rounded-lg border-2 border-ink bg-stone-50 py-2.5 pl-3 text-sm text-stone-900 placeholder:text-stone-400 focus:border-ink focus:bg-white focus:outline-none focus:ring-[3px] focus:ring-cloud-dark ${
          value && onClear ? 'pr-16' : 'pr-10'
        }`}
      />
      <div className="absolute inset-y-0 right-1.5 flex items-center gap-0.5">
        {value && onClear && (
          <button
            type="button"
            onClick={onClear}
            aria-label="Clear search"
            title="Clear search"
            className="inline-flex h-7 w-7 items-center justify-center rounded-md text-stone-400 transition-colors hover:bg-stone-200/70 hover:text-stone-700 focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark"
          >
            <X className="h-3.5 w-3.5" aria-hidden="true" />
          </button>
        )}
        <button
          type="submit"
          aria-label={label}
          title="Search"
          disabled={isLoading}
          className="inline-flex h-7 w-7 items-center justify-center rounded-md bg-emerald-200 text-ink ring-1 ring-inset ring-ink/50 transition-colors hover:bg-emerald-300 focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark disabled:opacity-50"
        >
          {isLoading ? (
            <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" />
          ) : (
            <Search className="h-4 w-4" aria-hidden="true" />
          )}
        </button>
      </div>
    </form>
  );
}
