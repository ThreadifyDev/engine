import { useNavigate, useSearchParams } from 'react-router';
import Alert from '~/components/Alert';
import { useState, useEffect, useRef } from 'react';
import { Search, Calendar, ChevronLeft, ChevronRight, Trash2 } from 'lucide-react';
import WorkspacePage from '~/components/WorkspacePage';
import ThreadSearchFilters, {
  hasActiveThreadFilters,
  type ThreadSearchFilterState,
} from '~/components/thread/ThreadSearchFilters';
import { DeleteThreadsModal } from '~/components/thread/DeleteThreadsModal';
import ThreadsGettingStarted from '~/components/thread/ThreadsGettingStarted';
import ThreadsSdkGuide from '~/components/thread/ThreadsSdkGuide';
import { GuideDisclosure } from '~/components/GettingStartedGuide';
import { ThreadIntegrityIcon } from '~/components/thread/ThreadIntegrityIcon';
import { TeamChip } from '~/components/TeamChip';
import { usePermissions } from '~/components/SessionProvider';
import type { DeleteThreadsFilter, DeleteThreadsResponse } from '~/lib/api';
import { graphqlClient, type Thread } from '~/lib/graphql';
import { formatDistanceToNow } from 'date-fns';

type SearchFilters = ThreadSearchFilterState;

type ParsedSearchType = 'thread_id' | 'contract' | 'reference' | 'tag';

interface ParsedSearch {
  type: ParsedSearchType;
  value: string;
}

function toRFC3339(value?: string): string | undefined {
  if (!value) return undefined;
  const trimmed = value.trim();
  if (!trimmed) return undefined;
  const parsed = Date.parse(trimmed);
  if (!Number.isNaN(parsed)) {
    return new Date(parsed).toISOString();
  }
  return trimmed;
}

function filtersFromSearchParams(searchParams: URLSearchParams): SearchFilters {
  const searchQuery = searchParams.get('q') || '';
  const contractName = searchParams.get('contract') || undefined;
  const contractVersion = searchParams.get('version');
  const threadId = searchParams.get('threadId') || undefined;
  const status = searchParams.get('status') || undefined;
  const team = searchParams.get('team') || undefined;
  const timeRange = (searchParams.get('timeRange') as SearchFilters['timeRange']) || 'all';
  const refKey = searchParams.get('refKey');
  const refValue = searchParams.get('refValue');

  return {
    searchQuery,
    refs: refKey && refValue ? [{ key: refKey, value: refValue }] : [{ key: '', value: '' }],
    timeRange,
    threadId,
    contractName,
    contractVersion: contractVersion ? parseInt(contractVersion, 10) : undefined,
    status,
    team,
  };
}

export default function ThreadsPage() {
  const navigate = useNavigate();
  const { can } = usePermissions();
  const canDelete = can('thread.delete');
  const [searchParams, setSearchParams] = useSearchParams();
  const searchParamsKey = searchParams.toString();

  const [filters, setFilters] = useState<SearchFilters>(() => filtersFromSearchParams(searchParams));

  const [searchResults, setSearchResults] = useState<Thread[]>([]);
  const [isSearching, setIsSearching] = useState(false);
  const [hasSearched, setHasSearched] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [currentPage, setCurrentPage] = useState(() => parseInt(searchParams.get('page') || '1', 10) || 1);
  const [totalResults, setTotalResults] = useState(0);
  const [activeFilter, setActiveFilter] = useState<DeleteThreadsFilter>({});
  const [isThreadIdLookup, setIsThreadIdLookup] = useState(false);
  const [selectedIds, setSelectedIds] = useState<Set<string>>(() => new Set());
  const [deleteModalMode, setDeleteModalMode] = useState<'ids' | 'filter' | null>(null);
  const [deleteNotice, setDeleteNotice] = useState<string | null>(null);
  const lastExecutedFiltersRef = useRef<SearchFilters>(filters);
  const resultsPerPage = 20;

  // Execute search once per URL search-param state (handles mount + browser back/forward + submitted filters)
  useEffect(() => {
    const params = new URLSearchParams(searchParamsKey);
    const page = parseInt(params.get('page') || '1', 10) || 1;
    const restored = filtersFromSearchParams(params);
    setFilters(restored);
    void executeSearch(page, restored);
  }, [searchParamsKey]);

  const parseSearchQuery = (query: string): ParsedSearch => {
    const trimmed = query.trim();

    // Check for explicit prefixes
    if (trimmed.startsWith('tag:')) {
      return {
        type: 'tag',
        value: trimmed.substring(4).trim(),
      };
    }

    if (trimmed.startsWith('contract:')) {
      return {
        type: 'contract',
        value: trimmed.substring(9).trim(),
      };
    }

    if (trimmed.startsWith('ref:')) {
      return {
        type: 'reference',
        value: trimmed.substring(4).trim(),
      };
    }

    if (trimmed.startsWith('thread:')) {
      return {
        type: 'thread_id',
        value: trimmed.substring(7).trim(),
      };
    }

    // Auto-detect: UUID = thread_id, otherwise = reference
    const uuidRegex = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

    if (uuidRegex.test(trimmed)) {
      return { type: 'thread_id', value: trimmed };
    }

    // Default to reference search
    return { type: 'reference', value: trimmed };
  };

  const getTimeFilters = (activeFilters?: SearchFilters) => {
    const filterToUse = activeFilters || filters;
    const now = new Date();
    let startedAfter: string | undefined;
    let startedBefore: string | undefined;

    switch (filterToUse.timeRange) {
      case '24h':
        startedAfter = new Date(now.getTime() - 24 * 60 * 60 * 1000).toISOString();
        break;
      case '7d':
        startedAfter = new Date(now.getTime() - 7 * 24 * 60 * 60 * 1000).toISOString();
        break;
      case '30d':
        startedAfter = new Date(now.getTime() - 30 * 24 * 60 * 60 * 1000).toISOString();
        break;
      case '90d':
        startedAfter = new Date(now.getTime() - 90 * 24 * 60 * 60 * 1000).toISOString();
        break;
      case 'custom':
        startedAfter = toRFC3339(filterToUse.startedAfter);
        startedBefore = toRFC3339(filterToUse.startedBefore);
        break;
    }

    return { startedAfter, startedBefore };
  };

  const buildCanonicalFilter = (activeFilters: SearchFilters): {
    threadId?: string;
    filter: DeleteThreadsFilter;
  } => {
    const parsed =
      activeFilters.searchQuery && activeFilters.searchQuery.trim()
        ? parseSearchQuery(activeFilters.searchQuery)
        : null;

    if (parsed?.type === 'thread_id' && parsed.value) {
      return { threadId: parsed.value, filter: {} };
    }
    if (!parsed && activeFilters.threadId?.trim()) {
      return { threadId: activeFilters.threadId.trim(), filter: {} };
    }

    const { startedAfter, startedBefore } = getTimeFilters(activeFilters);
    const filter: DeleteThreadsFilter = {};

    const contractName =
      parsed?.type === 'contract'
        ? parsed.value || undefined
        : activeFilters.contractName?.trim() || undefined;
    if (contractName) {
      filter.contractName = contractName;
      if (activeFilters.contractVersion !== undefined) {
        filter.contractVersion = activeFilters.contractVersion;
      }
    }

    if (activeFilters.status) {
      filter.status = activeFilters.status;
    }

    if (activeFilters.team) {
      filter.team = activeFilters.team;
    }

    if (parsed?.type === 'tag' && parsed.value) {
      filter.tags = [parsed.value];
    }

    const filledPairs = activeFilters.refs
      .filter((r) => r.key.trim() && r.value.trim())
      .map((r) => [r.key.trim(), r.value.trim()] as const);
    const valueOnlyRef = activeFilters.refs.find((r) => !r.key.trim() && r.value.trim())?.value.trim();

    if (parsed?.type === 'reference' && parsed.value) {
      filter.refValue = parsed.value;
      if (filledPairs.length > 0) {
        filter.refs = Object.fromEntries(filledPairs);
      }
    } else if (filledPairs.length === 1) {
      filter.refKey = filledPairs[0][0];
      filter.refValue = filledPairs[0][1];
    } else if (filledPairs.length > 1) {
      filter.refs = Object.fromEntries(filledPairs);
    } else if (valueOnlyRef) {
      filter.refValue = valueOnlyRef;
    }

    if (startedAfter) filter.startedAfter = startedAfter;
    if (startedBefore) filter.startedBefore = startedBefore;

    return { filter };
  };

  const performAdvancedSearch = (page: number = 1, searchFilters?: SearchFilters) => {
    const activeFilters = searchFilters || filters;

    const params: Record<string, string> = {
      mode: 'advanced',
      page: page.toString(),
    };
    if (activeFilters.searchQuery) params.q = activeFilters.searchQuery;
    if (activeFilters.threadId) params.threadId = activeFilters.threadId;
    if (activeFilters.contractName) params.contract = activeFilters.contractName;
    if (activeFilters.contractVersion) params.version = activeFilters.contractVersion.toString();
    if (activeFilters.status) params.status = activeFilters.status;
    if (activeFilters.team) params.team = activeFilters.team;
    if (activeFilters.timeRange !== 'all') params.timeRange = activeFilters.timeRange;
    if (activeFilters.refs.length > 0 && activeFilters.refs[0].key) {
      params.refKey = activeFilters.refs[0].key;
      params.refValue = activeFilters.refs[0].value;
    }

    const nextKey = new URLSearchParams(params).toString();
    if (nextKey !== searchParamsKey) {
      // Updating URL params triggers the single [searchParamsKey] effect above.
      setSearchParams(params);
    } else {
      // Same filters/page (e.g. clicking Search to refresh or multiple client-side refs changed).
      void executeSearch(page, activeFilters);
    }
  };

  const executeSearch = async (page: number, activeFilters: SearchFilters) => {
    setIsSearching(true);
    setError(null);
    setHasSearched(true);
    setCurrentPage(page);
    setSelectedIds(new Set());
    lastExecutedFiltersRef.current = activeFilters;
    const offset = (page - 1) * resultsPerPage;

    try {
      const { threadId, filter } = buildCanonicalFilter(activeFilters);

      if (threadId) {
        setIsThreadIdLookup(true);
        setActiveFilter({});
        const thread = await graphqlClient.getThread(threadId);
        const matchesTeam =
          !activeFilters.team ||
          Boolean(
            thread?.teams?.some(
              (t) => t.id === activeFilters.team || t.slug === activeFilters.team,
            ),
          );
        const results = thread && matchesTeam ? [thread] : [];
        setSearchResults(results);
        setTotalResults(results.length);
      } else {
        setIsThreadIdLookup(false);
        setActiveFilter(filter);
        const response = await graphqlClient.getThreads({
          ...filter,
          limit: resultsPerPage,
          offset,
        });
        setSearchResults(response.threads);
        setTotalResults(response.totalCount);
      }
    } catch (err) {
      setError((err as Error).message);
      setSearchResults([]);
    } finally {
      setIsSearching(false);
    }
  };

  const toggleSelectId = (threadId: string) => {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (next.has(threadId)) next.delete(threadId);
      else next.add(threadId);
      return next;
    });
  };

  const allOnPageSelected =
    searchResults.length > 0 && searchResults.every((thread) => selectedIds.has(thread.id));

  const toggleSelectAllOnPage = () => {
    if (allOnPageSelected) {
      setSelectedIds(new Set());
    } else {
      setSelectedIds(new Set(searchResults.map((thread) => thread.id)));
    }
  };

  const handleDeleted = (summary: DeleteThreadsResponse) => {
    const deletedCount = summary.deleted;
    const mode = deleteModalMode;
    const selectedCount = selectedIds.size;

    setDeleteModalMode(null);
    setSelectedIds(new Set());
    setDeleteNotice(
      `Deleted ${deletedCount.toLocaleString()} thread${deletedCount === 1 ? '' : 's'}${
        summary.deletedRunning > 0
          ? ` (${summary.deletedRunning.toLocaleString()} running)`
          : ''
      }${summary.skippedRunning > 0 ? `. Skipped ${summary.skippedRunning.toLocaleString()} running.` : '.'}`,
    );

    const nextPage =
      mode === 'filter'
        ? 1
        : currentPage > 1 && selectedCount >= searchResults.length
          ? currentPage - 1
          : currentPage;

    if (nextPage !== currentPage) {
      performAdvancedSearch(nextPage, lastExecutedFiltersRef.current);
    } else {
      void executeSearch(nextPage, lastExecutedFiltersRef.current);
    }
  };

  const handleClearFilters = () => {
    const cleared: SearchFilters = {
      searchQuery: '',
      refs: [{ key: '', value: '' }],
      timeRange: 'all',
    };
    setFilters(cleared);
    if (searchParamsKey !== '') {
      setSearchParams({});
    } else if (error || hasActiveThreadFilters(lastExecutedFiltersRef.current)) {
      void executeSearch(1, cleared);
    }
  };

  return (
    <WorkspacePage eyebrow="Workspace / Activity" title="Threads" description="Find and inspect workflow execution across your workspace.">
      <div className="space-y-5">
        {deleteNotice && (
          <div role="status">
            <Alert
              type="success"
              message={deleteNotice}
              action={{ label: 'Dismiss', variant: 'secondary', onClick: () => setDeleteNotice(null) }}
            />
          </div>
        )}

        {/* Advanced Search */}
        <div>
            <ThreadSearchFilters
              filters={filters}
              onChange={setFilters}
              onSubmit={() => performAdvancedSearch(1)}
              onClear={handleClearFilters}
              isLoading={isSearching}
            />

            <div className="mt-6">
              {isSearching && (
                <div className="flex items-center justify-center py-12">
                  <div className="h-8 w-8 animate-spin rounded-full border-[3px] border-ink/15 border-t-ink"></div>
                </div>
              )}

              {error && (
                <div className="mt-4 rounded-2xl border-2 border-ink bg-red-50 p-6">
                  <h3 className="text-red-800 font-bold mb-2">Search Error</h3>
                  <p className="text-red-600">{error}</p>
                </div>
              )}

              {!isSearching && !error && hasSearched && (
                <div className="mt-4">
                  <ThreadSearchResults
                    threads={searchResults}
                    totalResults={totalResults}
                    navigate={navigate}
                    canDelete={canDelete}
                    selectedIds={selectedIds}
                    allOnPageSelected={allOnPageSelected}
                    onToggleSelect={toggleSelectId}
                    onToggleSelectAll={toggleSelectAllOnPage}
                    onDeleteSelected={() => setDeleteModalMode('ids')}
                    onDeleteAllMatching={!isThreadIdLookup && totalResults > 0 ? () => setDeleteModalMode('filter') : undefined}
                    filtersActive={hasActiveThreadFilters(lastExecutedFiltersRef.current)}
                    onClearFilters={hasActiveThreadFilters(lastExecutedFiltersRef.current) ? handleClearFilters : undefined}
                    onTagClick={(tag) => {
                      const newFilters = { ...filters, searchQuery: `tag:${tag}` };
                      setFilters(newFilters);
                      performAdvancedSearch(1, newFilters);
                    }}
                  />
                  {(currentPage > 1 || totalResults > resultsPerPage) && (
                    <PaginationControls
                      currentPage={currentPage}
                      totalResults={totalResults}
                      resultsPerPage={resultsPerPage}
                      onPageChange={(page) => performAdvancedSearch(page, lastExecutedFiltersRef.current)}
                    />
                  )}
                  {(searchResults.length > 0 || hasActiveThreadFilters(lastExecutedFiltersRef.current)) && (
                    <GuideDisclosure openLabel="Record threads from another service" closeLabel="Hide SDK guide">
                      <ThreadsSdkGuide />
                    </GuideDisclosure>
                  )}
                </div>
              )}
            </div>
          </div>
      </div>

      {canDelete && deleteModalMode !== null && (
        <DeleteThreadsModal
          open={true}
          onClose={() => setDeleteModalMode(null)}
          mode={deleteModalMode}
          ids={deleteModalMode === 'ids' ? Array.from(selectedIds) : undefined}
          filter={deleteModalMode === 'filter' ? activeFilter : undefined}
          onDeleted={handleDeleted}
        />
      )}
    </WorkspacePage>
  );
}

// Pagination Controls Component
function PaginationControls({
  currentPage,
  totalResults,
  resultsPerPage,
  onPageChange,
}: {
  currentPage: number;
  totalResults: number;
  resultsPerPage: number;
  onPageChange: (page: number) => void;
}) {
  const totalPages = Math.ceil(totalResults / resultsPerPage);
  const hasNextPage = currentPage < totalPages;
  const hasPrevPage = currentPage > 1;
  
  const startResult = (currentPage - 1) * resultsPerPage + 1;
  const endResult = Math.min(currentPage * resultsPerPage, totalResults);

  return (
    <div className="mt-5 flex flex-col gap-3 rounded-2xl border-[3px] border-ink bg-white px-5 py-4 shadow-md sm:flex-row sm:items-center sm:justify-between">
      <div className="text-sm text-gray-600 text-center sm:text-left">
        Showing {startResult}-{endResult} of {totalResults.toLocaleString()} results
      </div>
      <div className="grid grid-cols-2 gap-2 sm:flex">
        <button
          onClick={() => onPageChange(currentPage - 1)}
          disabled={!hasPrevPage}
          className="flex items-center justify-center gap-1 rounded-lg border-2 border-ink bg-white px-3 py-2 text-sm font-extrabold text-ink transition-colors hover:bg-stone-50 disabled:cursor-not-allowed disabled:opacity-50 shadow-sm press"
        >
          <ChevronLeft className="w-4 h-4" />
          Previous
        </button>
        <button
          onClick={() => onPageChange(currentPage + 1)}
          disabled={!hasNextPage}
          className="flex items-center justify-center gap-1 rounded-lg border-2 border-ink bg-white px-3 py-2 text-sm font-extrabold text-ink transition-colors hover:bg-stone-50 disabled:cursor-not-allowed disabled:opacity-50 shadow-sm press"
        >
          Next
          <ChevronRight className="w-4 h-4" />
        </button>
      </div>
    </div>
  );
}

// Search Results Component
function ThreadSearchResults({
  threads,
  totalResults,
  navigate,
  canDelete,
  selectedIds,
  allOnPageSelected,
  onToggleSelect,
  onToggleSelectAll,
  onDeleteSelected,
  onDeleteAllMatching,
  filtersActive,
  onClearFilters,
  onTagClick,
}: {
  threads: Thread[];
  totalResults: number;
  navigate: any;
  canDelete: boolean;
  selectedIds: Set<string>;
  allOnPageSelected: boolean;
  onToggleSelect: (id: string) => void;
  onToggleSelectAll: () => void;
  onDeleteSelected: () => void;
  onDeleteAllMatching?: () => void;
  /** Whether the results are filtered; without filters "all matching" means every visible thread. */
  filtersActive: boolean;
  onClearFilters?: () => void;
  onTagClick?: (tag: string) => void;
}) {
  if (threads.length === 0) {
    if (!filtersActive) {
      return <ThreadsGettingStarted />;
    }
    return (
      <div className="rounded-2xl border-[3px] border-ink bg-white p-12 text-center shadow-md">
        <Search className="mx-auto mb-4 h-12 w-12 rounded-xl border-[2.5px] border-ink bg-mint p-2 text-ink shadow-sm" />
        <h3 className="font-display text-xl text-ink mb-1">No threads found</h3>
        <p className="text-sm text-gray-600">Try adjusting your search criteria</p>
        {onClearFilters && (
          <button
            type="button"
            onClick={onClearFilters}
            className="mt-4 text-sm font-semibold text-emerald-700 hover:text-emerald-900"
          >
            Clear filters
          </button>
        )}
      </div>
    );
  }

  const getStatusBadge = (status: string) => {
    const baseClasses = 'rounded-full px-2.5 py-1 text-xs font-medium capitalize';
    const configs = {
      active: `${baseClasses} bg-amber-200 text-ink ring-2 ring-inset ring-ink`,
      completed: `${baseClasses} bg-emerald-200 text-ink ring-2 ring-inset ring-ink`,
      closed: `${baseClasses} bg-stone-200 text-ink ring-2 ring-inset ring-ink`,
      failed: `${baseClasses} bg-red-200 text-ink ring-2 ring-inset ring-ink`,
      cancelled: `${baseClasses} bg-gray-100 text-gray-700`,
    };
    return configs[status as keyof typeof configs] || `${baseClasses} bg-gray-100 text-gray-700`;
  };

  return (
    <div className="space-y-2">
      <div className="mb-3 flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-3">
          {canDelete && (
            <label className="inline-flex cursor-pointer items-center gap-2 rounded-lg border-2 border-ink bg-white px-3 py-1.5 text-xs font-bold text-ink shadow-sm">
              <input
                type="checkbox"
                aria-label="Select all threads on page"
                checked={allOnPageSelected}
                onChange={onToggleSelectAll}
                className="h-4 w-4 rounded border-2 border-ink"
              />
              <span>Select all on page</span>
            </label>
          )}
          <div className="text-xs font-medium uppercase tracking-wide text-stone-500">
            Found <span className="font-semibold text-gray-900">{totalResults.toLocaleString()}</span> thread{totalResults !== 1 ? 's' : ''}
          </div>
        </div>

        {canDelete && (
          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              disabled={selectedIds.size === 0}
              onClick={onDeleteSelected}
              className="inline-flex items-center gap-1.5 rounded-lg border-2 border-ink bg-white px-3 py-1.5 text-xs font-extrabold text-ink shadow-sm hover:bg-stone-50 disabled:cursor-not-allowed disabled:opacity-50 press"
            >
              <Trash2 className="h-3.5 w-3.5" />
              Delete selected ({selectedIds.size})
            </button>
            {onDeleteAllMatching && (
              <button
                type="button"
                onClick={onDeleteAllMatching}
                className="inline-flex items-center gap-1.5 rounded-lg border-2 border-ink bg-coral px-3 py-1.5 text-xs font-extrabold text-ink shadow-sm press"
              >
                <Trash2 className="h-3.5 w-3.5" />
                {filtersActive
                  ? `Delete all ${totalResults.toLocaleString()} matching`
                  : `Delete all ${totalResults.toLocaleString()} threads`}
              </button>
            )}
          </div>
        )}
      </div>

      {threads.map((thread) => {
        const refs = thread.refs 
          ? (typeof thread.refs === 'string' ? JSON.parse(thread.refs) : thread.refs)
          : {};

        const threadIdSummary = thread.id.split('-').pop() || '';
        const threadTitle = thread.label 
          ? `${thread.label} (${threadIdSummary})` 
          : thread.contractName 
            ? `${thread.contractName} (${threadIdSummary})` 
            : threadIdSummary;
        const isSelected = selectedIds.has(thread.id);
        const showCheckbox = isSelected || selectedIds.size > 0;

        return (
          <div
            key={thread.id}
            role="button"
            tabIndex={0}
            aria-label={`Open thread ${threadTitle}`}
            onClick={() => navigate(`/u/threads/${thread.id}`)}
            onKeyDown={(event) => {
              if (event.key === 'Enter' || event.key === ' ') {
                event.preventDefault();
                navigate(`/u/threads/${thread.id}`);
              }
            }}
            className={`group press cursor-pointer overflow-hidden rounded-2xl border-[3px] bg-white p-5 shadow-md focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark ${
              isSelected ? 'border-ink ring-2 ring-cloud-dark bg-stone-50/60' : 'border-ink'
            }`}
          >
            <div className="flex flex-col gap-3 sm:flex-row sm:justify-between sm:items-start">
              {canDelete && (
                <div
                  className={`flex shrink-0 items-center pt-0.5 transition-opacity ${
                    showCheckbox
                      ? 'opacity-100'
                      : '[@media(hover:hover)]:opacity-0 [@media(hover:hover)]:group-hover:opacity-100 [@media(hover:hover)]:focus-within:opacity-100'
                  }`}
                  onClick={(e) => e.stopPropagation()}
                  onKeyDown={(e) => e.stopPropagation()}
                >
                  <input
                    type="checkbox"
                    aria-label={`Select thread ${threadTitle}`}
                    checked={isSelected}
                    onChange={() => onToggleSelect(thread.id)}
                    className="h-4 w-4 cursor-pointer rounded border-2 border-ink"
                  />
                </div>
              )}
              <div className="flex-1 min-w-0">
                <div className="flex flex-wrap items-center gap-2 mb-1.5">
                  <h3 className="min-w-0 flex-1 break-words text-base font-semibold text-stone-900 sm:truncate">
                    {threadTitle}
                  </h3>
                  {(thread.teams ?? []).length > 0 && (
                    <div className="flex flex-wrap items-center gap-1">
                      {(thread.teams ?? []).map((t) => (
                        <TeamChip key={t.id} team={t} compact />
                      ))}
                    </div>
                  )}
                  <span className={getStatusBadge(thread.status)}>{thread.status}</span>
                  <ThreadIntegrityIcon verified={thread.hashChainVerified} hasSteps={Boolean(thread.lastHash)} />
                </div>

                {thread.contractName && thread.contractVersion ? (
                  <p className="text-xs text-gray-500 font-mono mb-2 truncate">
                    {`${thread.contractName} v${thread.contractVersion}`}
                  </p>
                ) : (
                  <div className="flex items-center gap-1 mb-2">
                    {thread.tags && thread.tags.length > 0 && (
                      <>
                        {thread.tags.slice(0, 3).map((tag) => (
                          <span
                            key={tag}
                            onClick={(e) => {
                              if (onTagClick) {
                                e.stopPropagation();
                                onTagClick(tag);
                              }
                            }}
                            className={`px-1.5 py-0.5 rounded-full text-[10px] font-medium bg-violet-200 text-ink border-2 border-ink ${onTagClick ? 'cursor-pointer hover:bg-violet-100' : ''}`}
                          >
                            {tag}
                          </span>
                        ))}
                        {thread.tags.length > 3 && (
                          <span className="text-[10px] text-gray-500">+{thread.tags.length - 3}</span>
                        )}
                      </>
                    )}
                  </div>
                )}

                <div className="flex flex-col items-start gap-2 text-xs text-gray-600 sm:flex-row sm:flex-wrap sm:items-center sm:gap-3">
                  {thread.startedAt && (
                    <div className="flex items-center gap-1 shrink-0">
                      <Calendar className="w-3 h-3 shrink-0" />
                      {formatDistanceToNow(new Date(thread.startedAt), { addSuffix: true })}
                    </div>
                  )}
                  {Object.keys(refs).length > 0 && (
                    <div className="flex max-w-full flex-wrap items-center gap-1.5">
                      {Object.entries(refs).slice(0, 2).map(([key, value]) => (
                        <span
                          key={key}
                          className="inline-flex min-w-0 max-w-full items-center px-1.5 py-0.5 bg-gray-50 border-2 border-ink text-xs rounded"
                        >
                          <span className="shrink-0 font-medium text-gray-500">{key}:</span>
                          <span className="ml-0.5 min-w-0 truncate font-mono text-gray-700">{String(value)}</span>
                        </span>
                      ))}
                      {Object.keys(refs).length > 2 && (
                        <span className="text-xs text-gray-500">+{Object.keys(refs).length - 2} more</span>
                      )}
                    </div>
                  )}
                  {/* Tags for threads with a contract are displayed next to the contract */}
                  {thread.contractName && thread.tags && thread.tags.length > 0 && (
                    <div className="flex max-w-full flex-wrap items-center gap-1">
                      {thread.tags.slice(0, 3).map((tag) => (
                        <span
                          key={tag}
                          onClick={(e) => {
                            if (onTagClick) {
                              e.stopPropagation();
                              onTagClick(tag);
                            }
                          }}
                          className={`px-1.5 py-0.5 rounded-full text-[10px] font-medium bg-violet-200 text-ink border-2 border-ink ${onTagClick ? 'cursor-pointer hover:bg-violet-100' : ''}`}
                        >
                          {tag}
                        </span>
                      ))}
                      {thread.tags.length > 3 && (
                        <span className="text-[10px] text-gray-500">+{thread.tags.length - 3}</span>
                      )}
                    </div>
                  )}
                </div>
              </div>

              <div className="flex-shrink-0 self-stretch sm:self-auto">
                <button className="w-full rounded-lg px-3 py-1.5 text-right text-xs font-semibold text-emerald-700 transition-colors hover:bg-emerald-50 hover:text-emerald-900 sm:w-auto sm:text-left">
                  View →
                </button>
              </div>
            </div>
          </div>
        );
      })}
    </div>
  );
}
