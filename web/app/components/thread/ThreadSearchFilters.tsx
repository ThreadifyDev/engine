import { useState, type KeyboardEvent, type ReactNode } from 'react';
import {
  Calendar,
  ChevronDown,
  ChevronUp,
  FileText,
  Filter,
  Hash,
  PlusCircle,
  Search,
  X,
} from 'lucide-react';
import { usePermissions } from '~/components/SessionProvider';
import { TeamSelect } from '~/components/TeamSelect';
import { useTeams } from '~/hooks/useTeams';

export interface RefFilter {
  key: string;
  value: string;
}

export type ThreadTimeRange = 'all' | '24h' | '7d' | '30d' | '90d' | 'custom';

export interface ThreadSearchFilterState {
  searchQuery?: string;
  threadId?: string;
  contractName?: string;
  contractVersion?: number;
  refs: RefFilter[];
  timeRange: ThreadTimeRange;
  startedAfter?: string;
  startedBefore?: string;
  status?: string;
  team?: string;
}

export function hasActiveThreadFilters(filters: ThreadSearchFilterState): boolean {
  return Boolean(
    filters.searchQuery?.trim() ||
    filters.threadId?.trim() ||
    filters.contractName?.trim() ||
    filters.contractVersion !== undefined ||
    filters.status ||
    filters.team ||
    filters.timeRange !== 'all' ||
    filters.startedAfter?.trim() ||
    filters.startedBefore?.trim() ||
    filters.refs.some((ref) => ref.key.trim() || ref.value.trim()),
  );
}

export interface ThreadSearchFiltersProps {
  filters: ThreadSearchFilterState;
  onChange: (filters: ThreadSearchFilterState) => void;
  onSubmit: () => void;
  onClear?: () => void;
  isLoading?: boolean;
  /** Render inside an existing card without adding a second outer border/shadow. */
  embedded?: boolean;
  label?: string;
  placeholder?: string;
  tip?: ReactNode;
  submitLabel?: string;
  loadingLabel?: string;
  submitIcon?: ReactNode;
  contractLabel?: string;
  contractPlaceholder?: string;
  includeActiveStatus?: boolean;
  include90d?: boolean;
  defaultShowAdvanced?: boolean;
  /** Show the admin Team filter dropdown (defaults to true). */
  showTeamFilter?: boolean;
  /** Optional extra fields appended inside the Advanced Filters grid. */
  extraAdvancedFields?: ReactNode;
}

export const threadFilterInputClass =
  'w-full rounded-lg border-2 border-ink bg-white px-3 py-2.5 text-sm outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark';

export default function ThreadSearchFilters({
  filters,
  onChange,
  onSubmit,
  onClear,
  isLoading = false,
  embedded = false,
  label = 'Search Threads',
  placeholder = 'Search by thread ID, contract, tag, or reference value...',
  tip,
  submitLabel = 'Search',
  loadingLabel = 'Searching...',
  submitIcon,
  contractLabel = 'Filter by Contract',
  contractPlaceholder = 'e.g., order_fulfillment (optional)',
  includeActiveStatus = true,
  include90d = false,
  defaultShowAdvanced = false,
  showTeamFilter = true,
  extraAdvancedFields,
}: ThreadSearchFiltersProps) {
  const [showAdvanced, setShowAdvanced] = useState(defaultShowAdvanced);
  const { can } = usePermissions();
  const canAssignTeam = can('team.assign');
  const { teams } = useTeams({ includeDeleted: true, enabled: showTeamFilter && canAssignTeam });
  const selectedTeamValue = filters.team
    ? (teams.find((t) => t.id === filters.team || t.slug === filters.team)?.id ?? filters.team)
    : '';

  const refs = filters.refs.length > 0 ? filters.refs : [{ key: '', value: '' }];

  const addRefFilter = () => {
    onChange({
      ...filters,
      refs: [...refs, { key: '', value: '' }],
    });
  };

  const removeRefFilter = (index: number) => {
    onChange({
      ...filters,
      refs: refs.filter((_, i) => i !== index),
    });
  };

  const updateRefFilter = (index: number, field: 'key' | 'value', value: string) => {
    const next = refs.map((item, i) => (i === index ? { ...item, [field]: value } : item));
    onChange({ ...filters, refs: next });
  };

  const handleKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Enter' && !isLoading) {
      e.preventDefault();
      onSubmit();
    }
  };

  const wrapperClass = embedded
    ? 'space-y-5'
    : 'space-y-5 rounded-2xl border-[3px] border-ink bg-white p-5 shadow-md sm:p-6';

  return (
    <div className={wrapperClass}>
      {/* Simple Search Box */}
      <div>
        <label className="mb-2 block text-sm font-semibold text-stone-800">
          <Search className="mr-1 inline h-4 w-4" />
          {label}
        </label>
        <div className="flex flex-col gap-2 sm:flex-row">
          <input
            type="text"
            placeholder={placeholder}
            value={filters.searchQuery || ''}
            onChange={(e) => onChange({ ...filters, searchQuery: e.target.value })}
            onKeyDown={handleKeyDown}
            className="min-w-0 flex-1 rounded-lg border-2 border-ink bg-white px-4 py-3 text-sm outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark"
          />
          {showTeamFilter && canAssignTeam && (
            <TeamSelect
              aria-label="Team"
              teams={teams}
              includeDeleted
              includeAllOption
              allLabel="All teams"
              value={selectedTeamValue}
              onChange={(team) => onChange({ ...filters, team: team || undefined })}
              className="rounded-lg border-2 border-ink bg-white px-3 py-3 text-sm outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark sm:w-52"
            />
          )}
          <button
            type="button"
            onClick={onSubmit}
            disabled={isLoading}
            className="inline-flex items-center justify-center gap-2 whitespace-nowrap rounded-lg border-[2.5px] border-ink bg-pitch px-6 py-3 text-sm font-extrabold text-ink shadow-sm press disabled:cursor-not-allowed disabled:opacity-50"
          >
            {isLoading ? (
              <>
                <div className="h-4 w-4 animate-spin rounded-full border-2 border-ink/25 border-t-ink" />
                {loadingLabel}
              </>
            ) : (
              <>
                {submitIcon ?? <Search className="h-4 w-4" />}
                {submitLabel}
              </>
            )}
          </button>
        </div>
        <p className="mt-1.5 break-words text-xs text-gray-500">
          {tip ?? (
            <>
              <b>Tip</b>: Use{' '}
              <code className="break-all rounded bg-gray-100 px-1 py-0.5">contract:order_fulfillment</code>,{' '}
              <code className="break-all rounded bg-gray-100 px-1 py-0.5">ref:customer@example.com</code> or{' '}
              <code className="break-all rounded bg-gray-100 px-1 py-0.5">tag:vip</code> for specific searches
            </>
          )}
        </p>
      </div>

      {/* Advanced Filters Toggle & Clear */}
      <div className="flex flex-wrap items-center justify-between gap-2 border-t border-stone-100 pt-4">
        <button
          type="button"
          onClick={() => setShowAdvanced(!showAdvanced)}
          className="flex items-center gap-1.5 text-sm font-medium text-stone-600 hover:text-emerald-700"
        >
          <Filter className="h-4 w-4" />
          {showAdvanced ? <ChevronUp className="h-4 w-4" /> : <ChevronDown className="h-4 w-4" />}
          {showAdvanced ? 'Hide' : 'Show'} Advanced Filters
        </button>
        {onClear && hasActiveThreadFilters(filters) && (
          <button
            type="button"
            onClick={onClear}
            disabled={isLoading}
            className="inline-flex items-center gap-1 text-sm font-medium text-stone-600 transition-colors hover:text-red-700 disabled:opacity-50"
          >
            <X className="h-3.5 w-3.5" />
            Clear filters
          </button>
        )}
      </div>

      {/* Advanced Filters */}
      {showAdvanced && (
        <div className="grid gap-5 border-t border-stone-100 pt-5 md:grid-cols-2">
          {/* Contract / Rulebook Filter */}
          <div>
            <label className="mb-2 block text-sm font-medium text-stone-700">
              <FileText className="mr-1 inline h-4 w-4" />
              {contractLabel}
            </label>
            <input
              type="text"
              placeholder={contractPlaceholder}
              value={filters.contractName || ''}
              onChange={(e) => onChange({ ...filters, contractName: e.target.value })}
              className={threadFilterInputClass}
            />
          </div>

          {/* Time Range */}
          <div>
            <label className="mb-2 block text-sm font-medium text-stone-700">
              <Calendar className="mr-1 inline h-4 w-4" />
              Time Range
            </label>
            <select
              value={filters.timeRange}
              onChange={(e) => onChange({ ...filters, timeRange: e.target.value as ThreadTimeRange })}
              className={threadFilterInputClass}
            >
              <option value="all">All Time</option>
              <option value="24h">Last 24 Hours</option>
              <option value="7d">Last 7 Days</option>
              <option value="30d">Last 30 Days</option>
              {include90d && <option value="90d">Last 90 Days</option>}
              <option value="custom">Custom Range</option>
            </select>
          </div>

          {/* Custom Date Range */}
          {filters.timeRange === 'custom' && (
            <div className="flex flex-col gap-2 sm:flex-row md:col-span-2">
              <div className="flex-1">
                <label className="mb-2 block text-sm font-medium text-stone-700">Start (From)</label>
                <input
                  type="datetime-local"
                  value={filters.startedAfter || ''}
                  onChange={(e) => onChange({ ...filters, startedAfter: e.target.value })}
                  className={threadFilterInputClass}
                />
              </div>
              <div className="flex-1">
                <label className="mb-2 block text-sm font-medium text-stone-700">End (To)</label>
                <input
                  type="datetime-local"
                  value={filters.startedBefore || ''}
                  onChange={(e) => onChange({ ...filters, startedBefore: e.target.value })}
                  className={threadFilterInputClass}
                />
              </div>
            </div>
          )}

          {/* Ref Key/Value Filter */}
          <div>
            <label className="mb-2 block text-sm font-medium text-stone-700">
              <Hash className="mr-1 inline h-4 w-4" />
              Filter by Reference
            </label>
            <div className="space-y-2">
              {refs.map((ref, index) => (
                <div key={index} className="flex flex-col gap-2 sm:flex-row">
                  <input
                    type="text"
                    placeholder="Ref key (e.g., customer)"
                    value={ref.key}
                    onChange={(e) => updateRefFilter(index, 'key', e.target.value)}
                    className={threadFilterInputClass}
                  />
                  <input
                    type="text"
                    placeholder="Ref value (e.g., customer@example.com)"
                    value={ref.value}
                    onChange={(e) => updateRefFilter(index, 'value', e.target.value)}
                    className={threadFilterInputClass}
                  />
                  <div className="flex justify-end gap-1 sm:justify-start">
                    {refs.length > 1 && (
                      <button
                        type="button"
                        onClick={() => removeRefFilter(index)}
                        className="p-2 text-red-700 transition-colors hover:text-red-800"
                        title="Remove reference"
                      >
                        <X className="h-4 w-4" />
                      </button>
                    )}
                    {index === refs.length - 1 && (
                      <button
                        type="button"
                        onClick={addRefFilter}
                        className="rounded-md p-2 text-gray-600 transition-colors hover:bg-gray-100 hover:text-gray-900"
                        title="Add another reference"
                      >
                        <PlusCircle className="h-4 w-4" />
                      </button>
                    )}
                  </div>
                </div>
              ))}
            </div>
            <p className="mt-1 text-xs text-gray-500">
              Search threads by external reference (e.g., payment ID, customer email)
            </p>
          </div>

          {/* Status Filter */}
          <div>
            <label className="mb-2 block text-sm font-medium text-stone-700">Status</label>
            <select
              value={filters.status || ''}
              onChange={(e) => onChange({ ...filters, status: e.target.value || undefined })}
              className={threadFilterInputClass}
            >
              <option value="">All Statuses</option>
              {includeActiveStatus && <option value="active">Active</option>}
              <option value="completed">Completed</option>
              <option value="closed">Closed</option>
              <option value="failed">Failed</option>
              <option value="cancelled">Cancelled</option>
            </select>
          </div>

          {extraAdvancedFields}
        </div>
      )}
    </div>
  );
}
