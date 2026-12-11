import { useEffect, useMemo, useRef, useState } from 'react';
import { useNavigate, useParams, Link } from 'react-router';
import AppLayout from '~/components/AppLayout';
import { api } from '~/lib/api';
import type { EntityProfileType } from '~/lib/api';
import { graphqlClient, type EntityProfileListItem } from '~/lib/graphql';
import { ChevronLeft, ChevronRight, UserCircle, Search, X, Activity, Loader2, Settings, GitBranch } from 'lucide-react';
import { formatDistanceToNow } from 'date-fns';
import { TeamChip } from '~/components/TeamChip';
import CopyableCommand from '~/components/CopyableCommand';
import { GuideStepsPanel } from '~/components/GettingStartedGuide';
import ProcessDesignLink from '~/components/processes/ProcessDesignLink';


const PAGE_SIZE = 20;

const metricBadgeStyles = [
  'border-ink bg-emerald-200 text-ink',
  'border-ink bg-rose-200 text-ink',
  'border-ink bg-amber-200 text-ink',
  'border-ink bg-sky-200 text-ink',
  'border-ink bg-violet-200 text-ink',
];

export default function EntityProfilesByType() {
  const { type } = useParams();
  const navigate = useNavigate();

  const [items, setItems] = useState<EntityProfileListItem[]>([]);
  const [total, setTotal] = useState(0);
  const [profileType, setProfileType] = useState<EntityProfileType | null>(null);

  const [offset, setOffset] = useState(0);
  const [isLoading, setIsLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  // Search: two values — `search` is what the user types, `committed` is what
  // gets sent to the backend (debounced).
  const [search, setSearch] = useState('');
  const [committed, setCommitted] = useState('');

  useEffect(() => {
    const token = api.isAuthenticated();
    if (!token) navigate('/login');
  }, [navigate]);

  // Only commit search when user triggers it
  const handleSearch = () => {
    setCommitted(search.trim());
    setOffset(0);
  };

  const handleClear = () => {
    setSearch('');
    setCommitted('');
    setOffset(0);
  };

  const fetchProfiles = async () => {
    if (!type) return;
    try {
      setIsLoading(true);
      setError(null);
      const res = await graphqlClient.getEntityProfilesByType({
        type,
        search: committed || undefined,
        limit: PAGE_SIZE,
        offset,
      });

      setItems(res.items || []);
      setTotal(res.totalCount || 0);

      if (res.profileType) {
        setProfileType({
          ...res.profileType,
          metrics: res.profileType.metricsConfig?.map((m: any) => ({
            id: m.id,
            template_id: m.templateId,
            name: m.name,
            parameters: m.parameters || {},
            custom_definition: m.customDefinition ? {
              name: m.customDefinition.name,
              target: m.customDefinition.target,
              step_name: m.customDefinition.stepName,
              operation: m.customDefinition.operation,
              field: m.customDefinition.field,
              filters: m.customDefinition.filters || [],
              group_by: m.customDefinition.groupBy,
              granularity: m.customDefinition.granularity,
              visualisation: m.customDefinition.visualisation,
            } : undefined,
          })) || []
        } as EntityProfileType);
      }
    } catch (err: any) {
      setError(err.message || 'Failed to load entity profiles');
    } finally {
      setIsLoading(false);
    }
  };

  // Fetch from backend via GraphQL whenever type/offset/committed change
  useEffect(() => {
    fetchProfiles();
  }, [type, offset, committed]);

  const page = Math.floor(offset / PAGE_SIZE) + 1;
  const totalPages = Math.max(1, Math.ceil(total / PAGE_SIZE));

  return (
    <AppLayout>
      <div className="min-h-screen overflow-hidden bg-cream px-4 py-7 sm:px-7 sm:py-10 lg:px-10">
        <div className="mx-auto max-w-6xl">
        {/* Back link */}
        <div className="mb-6">
          <Link
            to="/u/profiles"
            className="inline-flex items-center gap-1 text-sm font-medium text-stone-500 transition-colors hover:text-emerald-700"
          >
            <ChevronLeft className="w-4 h-4" /> Back to Entity Profile Types
          </Link>
        </div>

        {/* Header */}
        <div className="mb-7 rounded-2xl border-[3px] border-ink bg-white p-6 shadow-md sm:p-8">
          <div className="mb-4 flex justify-end"><ProcessDesignLink label="Build a process for these entities" context={`Entity profile type ${type}. Reuse its definition and identity references where appropriate.`} /></div>
          <p className="eyebrow mb-4">Entity profiles / {type}</p>
          <div className="mb-4 flex min-w-0 flex-col gap-5 lg:flex-row lg:items-end lg:justify-between">
            <div className="min-w-0 flex-1">
              <div className="mb-3 flex min-w-0 flex-wrap items-start gap-2 sm:items-center sm:gap-3">
                <h1 className="min-w-0 break-words text-4xl leading-[1.05] text-ink sm:text-5xl">
                  {profileType?.name || type}
                </h1>
                {profileType?.team && <TeamChip team={profileType.team} />}
              </div>
              <div className="flex flex-wrap items-center gap-2">
                <span className="text-[11px] font-medium text-gray-400 uppercase tracking-wider">Refs:</span>
                {profileType?.type?.map((key: string) => (
                  <span
                    key={key}
                    className="max-w-full break-all rounded border-2 border-ink bg-gray-100 px-2 py-0.5 font-mono text-[11px] text-gray-600"
                  >
                    {key}
                  </span>
                ))}
              </div>
            </div>

            {/* Explicit search */}
            <div className="w-full min-w-0 lg:w-[28rem] lg:shrink-0">
              <InlineSearch
                value={search}
                onChange={setSearch}
                onSearch={handleSearch}
                onClear={handleClear}
                isLoading={isLoading && committed !== ''}
                placeholder="Search profiles…"
              />
            </div>
          </div>
          
          {profileType?.description && (
            <p className="mb-5 max-w-3xl break-words text-sm leading-relaxed text-gray-600 sm:mb-6">
              {profileType.description}
            </p>
          )}
          
          {!!profileType?.metrics?.length && (
            <div className="flex min-w-0 flex-wrap items-center gap-2" aria-label="Configured metrics">
              <span className="text-xs text-gray-500">Metrics</span>
              {profileType.metrics.map((metric, index) => (
                <span key={metric.id || index} className={`inline-flex max-w-full min-w-0 items-center gap-1.5 rounded-md border px-2 py-1 text-xs font-medium ${metricBadgeStyles[index % metricBadgeStyles.length]}`}>
                  <Settings className="h-3 w-3 shrink-0 opacity-70" />
                  <span className="min-w-0 break-words">{metric.name || metric.custom_definition?.name || metric.template_id}</span>
                </span>
              ))}
            </div>
          )}
        </div>

        {!isLoading && !error && <div className="mb-3 flex items-center gap-2">
          <h3 className="text-sm font-semibold text-gray-800">{committed ? 'Matching profiles' : 'Profiles'}</h3>
          <span className="text-xs tabular-nums text-gray-400">{total}</span>
        </div>}

        {/* Content */}
        {isLoading && items.length === 0 ? (
          <div className="flex items-center justify-center gap-2 rounded-2xl border-[3px] border-ink bg-white shadow-md p-8 text-center text-gray-500 sm:p-12">
            <Activity className="w-5 h-5 animate-pulse" /> Loading profiles…
          </div>
        ) : error ? (
          <div className="rounded-2xl border-2 border-ink bg-red-50 p-6 text-center text-red-600 sm:p-8">
            {error}
          </div>
        ) : items.length === 0 ? (
          committed ? (
            <div className="flex flex-col items-center rounded-2xl border-[3px] border-ink bg-white shadow-md p-8 text-center sm:p-12">
              <UserCircle className="w-12 h-12 text-gray-300 mb-3" />
              <h3 className="font-display text-xl text-ink">No matches</h3>
              <p className="text-gray-500 mt-1 max-w-md">
                No profiles match &ldquo;{committed}&rdquo;.
              </p>
            </div>
          ) : (
            <div className="rounded-2xl border-[3px] border-ink bg-white p-5 shadow-md sm:p-6">
              <GuideStepsPanel
                ariaLabel={`Start populating ${profileType?.name || type} profiles`}
                title={`Start populating ${profileType?.name || type} profiles`}
                icon={GitBranch}
                intro="Profiles appear here automatically as threads reference entities matching this profile type's keys."
                steps={[
                  {
                    title: 'Attach a matching ref when recording a thread',
                    content: (
                      <>
                        <CopyableCommand
                          command={`await thread.addRefs({ ${JSON.stringify(profileType?.type?.[0] || 'entity_id')}: 'example_123' });`}
                        />
                        <p className="mt-2 text-xs leading-5 text-stone-500">
                          Configured ref keys:{' '}
                          {(profileType?.type?.length ? profileType.type : ['entity_id']).map((refKey, idx) => (
                            <span key={refKey}>
                              {idx > 0 ? ', ' : ''}
                              <code className="font-mono text-ink">{refKey}</code>
                            </span>
                          ))}
                        </p>
                      </>
                    ),
                  },
                  {
                    title: 'Backtest against existing threads (optional)',
                    content: (
                      <>
                        <CopyableCommand command={`threadify profile test threadify/profiles/${profileType?.slug || 'profile'}.profile.ts`} />
                        <p className="mt-2 text-xs leading-5 text-stone-500">
                          Check which historical threads match this profile type before making changes.
                        </p>
                      </>
                    ),
                  },
                ]}
                footerLink={{
                  href: 'https://docs.threadify.dev/entity-profiles/overview',
                  label: 'Entity profile documentation',
                }}
              />
            </div>
          )
        ) : (
          <div className="grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-3">
            {items.map((p) => (
              <ProfileCard key={p.id} type={type!} profile={p} />
            ))}
          </div>
        )}

        {/* Pagination */}
        {total > PAGE_SIZE && (
          <div className="mt-8 flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
            <p className="text-sm text-gray-500">
              Page {page} of {totalPages}
            </p>
            <div className="grid grid-cols-2 gap-2 sm:flex sm:items-center">
              <button
                onClick={() => setOffset(Math.max(0, offset - PAGE_SIZE))}
                disabled={offset === 0}
                className="px-3 py-2 border-2 border-ink rounded-md text-sm flex items-center gap-1 disabled:opacity-40 disabled:cursor-not-allowed hover:bg-gray-50 shadow-sm press"
              >
                <ChevronLeft className="w-4 h-4" /> Prev
              </button>
              <button
                onClick={() => setOffset(offset + PAGE_SIZE)}
                disabled={offset + PAGE_SIZE >= total}
                className="px-3 py-2 border-2 border-ink rounded-md text-sm flex items-center gap-1 disabled:opacity-40 disabled:cursor-not-allowed hover:bg-gray-50 shadow-sm press"
              >
                Next <ChevronRight className="w-4 h-4" />
              </button>
            </div>
          </div>
        )}
        </div>
      </div>
    </AppLayout>
  );
}

// --- Inline search component — icon + input + clear X ---

function InlineSearch({
  value,
  onChange,
  onSearch,
  onClear,
  isLoading,
  placeholder,
}: {
  value: string;
  onChange: (v: string) => void;
  onSearch: () => void;
  onClear: () => void;
  isLoading?: boolean;
  placeholder?: string;
}) {
  const inputRef = useRef<HTMLInputElement>(null);
  
  const handleKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Enter') {
      onSearch();
    }
  };

  return (
    <div className="grid w-full min-w-0 grid-cols-1 gap-2 min-[420px]:grid-cols-[minmax(0,1fr)_auto]">
      <div className="relative min-w-0">
        <div className="absolute inset-y-0 left-3 flex items-center text-gray-400 pointer-events-none">
          {isLoading ? (
            <Loader2 className="w-4 h-4 animate-spin" />
          ) : (
            <Search className="w-4 h-4" />
          )}
        </div>
        <input
          ref={inputRef}
          type="text"
          value={value}
          onChange={(e) => onChange(e.target.value)}
          onKeyDown={handleKeyDown}
          placeholder={placeholder}
          className="w-full pl-10 pr-9 py-2 text-sm border-2 border-ink rounded-lg bg-white placeholder-gray-400 focus:outline-none focus:ring-[3px] focus:ring-cloud-dark focus:border-ink"
        />
        {value && (
          <button
            type="button"
            onClick={() => {
              onClear();
              inputRef.current?.focus();
            }}
            className="absolute inset-y-0 right-2 flex items-center text-gray-400 hover:text-gray-700 px-1"
            aria-label="Clear search"
          >
            <X className="w-4 h-4" />
          </button>
        )}
      </div>
      <button
        onClick={onSearch}
        className="w-full whitespace-nowrap rounded-lg bg-pitch px-4 py-2 text-sm font-extrabold text-ink min-[420px]:w-auto border-[2.5px] border-ink shadow-sm press"
      >
        Search
      </button>
    </div>
  );
}

// --- Contact-card style profile tile with lightweight metrics ---

function ProfileCard({ type, profile }: { type: string; profile: EntityProfileListItem }) {
  const navigate = useNavigate();
  const p = profile;

  const source = (p.name || p.refKey || '?').trim();
  const initials = useMemo(
    () =>
      source
        .split(/[\s_\-]+/)
        .filter(Boolean)
        .slice(0, 2)
        .map((s) => s[0]?.toUpperCase())
        .join('') ||
      source[0]?.toUpperCase() ||
      '?',
    [source]
  );

  const displayName = p.name || p.refKey;
  const showRefKey = Boolean(p.name) && p.name !== p.refKey;

  return (
    <div
      role="button"
      tabIndex={0}
      onClick={() =>
        navigate(`/u/profiles/${encodeURIComponent(type)}/${encodeURIComponent(p.refKey)}`)
      }
      onKeyDown={(e) => {
        if (e.key === 'Enter' || e.key === ' ') {
          e.preventDefault();
          navigate(`/u/profiles/${encodeURIComponent(type)}/${encodeURIComponent(p.refKey)}`);
        }
      }}
      className="press bg-white border-2 border-ink rounded-xl shadow-sm cursor-pointer overflow-hidden"
    >
      <div className="h-1.5 bg-gradient-to-r from-gray-900 to-gray-700" />

      <div className="p-4 sm:p-5">
        <div className="flex items-center gap-4">
          <div className="w-12 h-12 rounded-full bg-gradient-to-br from-gray-700 to-gray-900 text-white flex items-center justify-center font-semibold text-sm tracking-wide shrink-0">
            {initials}
          </div>

          <div className="min-w-0 flex-1">
            <h3 className="break-words font-semibold text-gray-900">{displayName}</h3>
            {showRefKey && (
              <code className="block break-all font-mono text-xs text-gray-500">{p.refKey}</code>
            )}
          </div>
        </div>

        <div className="mt-4 pt-3 border-t border-gray-100 flex items-center justify-between text-xs text-gray-500">
          <span>
            Active{' '}
            {p.lastActiveAt
              ? formatDistanceToNow(new Date(p.lastActiveAt), { addSuffix: true })
              : '—'}
          </span>
        </div>
      </div>
    </div>
  );
}
