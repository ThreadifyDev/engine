import { useCallback, useEffect, useMemo, useState } from 'react';
import { Braces, Database, RefreshCw, Terminal } from 'lucide-react';
import CopyButton from '~/components/CopyButton';
import { getConfig } from '~/config.client';
import {
  graphqlClient,
  type ProfileDataPayload,
  type ProfileSectionData,
} from '~/lib/graphql';

type DataRange = '7d' | '30d' | '90d' | 'all';
type SnippetLang = 'curl' | 'typescript' | 'python' | 'go' | 'graphql';
type SnippetScope = 'entity' | 'etl';

const RANGES: Array<{ value: DataRange; label: string }> = [
  { value: '7d', label: '7d' },
  { value: '30d', label: '30d' },
  { value: '90d', label: '90d' },
  { value: 'all', label: 'All' },
];

const LANGS: Array<{ value: SnippetLang; label: string }> = [
  { value: 'curl', label: 'REST (curl)' },
  { value: 'typescript', label: 'TypeScript' },
  { value: 'python', label: 'Python' },
  { value: 'go', label: 'Go' },
  { value: 'graphql', label: 'GraphQL' },
];

function getEngineBaseUrl(): string {
  try {
    return getConfig().engineUrl.replace(/\/+$/, '');
  } catch {
    return 'http://localhost:8080';
  }
}

function buildRestResponsePreview(
  payload: ProfileDataPayload,
  selectedSection: ProfileSectionData | null,
): Record<string, unknown> {
  const entity: Record<string, unknown> = { ref: payload.refValue };
  if (payload.entityId) entity.id = payload.entityId;
  if (payload.entityName) entity.name = payload.entityName;
  if (payload.createdAt) entity.createdAt = payload.createdAt;
  if (payload.lastActiveAt) entity.lastActiveAt = payload.lastActiveAt;

  const base = {
    profile: {
      slug: payload.slug,
      name: payload.name,
      version: payload.version,
      refs: payload.refs,
    },
    entity,
    range: payload.range,
    evaluatedAt: payload.evaluatedAt,
  };

  if (selectedSection) {
    const sectionObj: Record<string, unknown> = {
      key: selectedSection.key,
      label: selectedSection.label,
      data: selectedSection.data ?? {},
    };
    if (selectedSection.description) {
      sectionObj.description = selectedSection.description;
    }
    return { ...base, section: sectionObj };
  }

  const sectionsMap: Record<string, unknown> = {};
  for (const sec of payload.sections) {
    const entry: Record<string, unknown> = {
      key: sec.key,
      label: sec.label,
      data: sec.data ?? {},
    };
    if (sec.description) entry.description = sec.description;
    sectionsMap[sec.key] = entry;
  }

  return {
    ...base,
    sections: sectionsMap,
    data: payload.data ?? {},
  };
}

function escapeSingleQuote(value: string): string {
  return value.replace(/\\/g, '\\\\').replace(/'/g, "\\'");
}

function escapeDoubleQuote(value: string): string {
  return value.replace(/\\/g, '\\\\').replace(/"/g, '\\"');
}

function buildSnippet(opts: {
  lang: SnippetLang;
  scope: SnippetScope;
  engineUrl: string;
  slug: string;
  refKey: string;
  sectionKey: string | null;
  range: DataRange;
}): string {
  const { lang, scope, engineUrl, slug, refKey, sectionKey, range } = opts;
  const encSlug = encodeURIComponent(slug);
  const encRef = encodeURIComponent(refKey);
  const encSection = sectionKey ? encodeURIComponent(sectionKey) : '';
  const includeRange = range !== '30d';

  if (scope === 'etl') {
    const qs = new URLSearchParams();
    if (sectionKey) qs.set('sections', sectionKey);
    if (includeRange) qs.set('range', range);
    qs.set('updated_since', '2026-01-01T00:00:00Z');
    qs.set('limit', '100');

    switch (lang) {
      case 'curl':
        return [
          `curl -sS \\`,
          `  -H "X-API-Key: $THREADIFY_API_KEY" \\`,
          `  "${engineUrl}/v1/profiles/${encSlug}/entities?${qs.toString()}"`,
        ].join('\n');
      case 'typescript': {
        const args = [
          sectionKey ? `  sections: ['${escapeSingleQuote(sectionKey)}'],` : null,
          includeRange ? `  range: '${range}',` : null,
          `  updatedSince: '2026-01-01T00:00:00Z',`,
          `  limit: 100,`,
        ].filter(Boolean);
        return [
          `const page = await conn.listProfileEntities('${escapeSingleQuote(slug)}', {`,
          ...args,
          `});`,
          `for (const item of page.items) {`,
          `  // item.entity.ref, item.data${sectionKey ? `['${escapeSingleQuote(sectionKey)}']` : ''}`,
          `}`,
        ].join('\n');
      }
      case 'python': {
        const args = [
          `    "${escapeDoubleQuote(slug)}",`,
          sectionKey ? `    sections=["${escapeDoubleQuote(sectionKey)}"],` : null,
          includeRange ? `    range="${range}",` : null,
          `    updated_since="2026-01-01T00:00:00Z",`,
          `    limit=100,`,
        ].filter(Boolean);
        return [
          `page = await conn.list_profile_entities(`,
          ...args,
          `)`,
          `for item in page["items"]:`,
          `    # item["entity"]["ref"], item["data"]${sectionKey ? `["${escapeDoubleQuote(sectionKey)}"]` : ''}`,
          `    pass`,
        ].join('\n');
      }
      case 'go': {
        const fields = [
          sectionKey ? `\tSections:     []string{"${escapeDoubleQuote(sectionKey)}"},` : null,
          includeRange ? `\tRange:        "${range}",` : null,
          `\tUpdatedSince: since, // time.Time watermark`,
          `\tLimit:        100,`,
        ].filter(Boolean);
        return [
          `page, err := conn.ListProfileEntities(ctx, "${escapeDoubleQuote(slug)}", threadify.ProfileEntitiesOptions{`,
          ...fields,
          `})`,
        ].join('\n');
      }
      case 'graphql':
        return [
          `# Use GET /v1/profiles/${encSlug}/entities for incremental ETL exports.`,
          `# For one entity over GraphQL, query profileData:`,
          `query ProfileData {`,
          `  profileData(slug: "${escapeDoubleQuote(slug)}", refValue: "${escapeDoubleQuote(refKey)}"${sectionKey ? `, sections: ["${escapeDoubleQuote(sectionKey)}"]` : ''}, range: "${range}") {`,
          `    slug`,
          `    version`,
          `    evaluatedAt`,
          `    sections { key label data }`,
          `    data`,
          `  }`,
          `}`,
        ].join('\n');
    }
  }

  // Single entity (full profile or single section)
  const rangeQs = includeRange ? `?range=${range}` : '';
  switch (lang) {
    case 'curl': {
      const path = sectionKey
        ? `/v1/profiles/${encSlug}/entities/${encRef}/sections/${encSection}${rangeQs}`
        : `/v1/profiles/${encSlug}/entities/${encRef}${rangeQs}`;
      return [
        `curl -sS \\`,
        `  -H "X-API-Key: $THREADIFY_API_KEY" \\`,
        `  "${engineUrl}${path}"`,
      ].join('\n');
    }
    case 'typescript':
      if (sectionKey) {
        const opt = includeRange ? `, { range: '${range}' }` : '';
        return [
          `const res = await conn.getProfileSection('${escapeSingleQuote(slug)}', '${escapeSingleQuote(refKey)}', '${escapeSingleQuote(sectionKey)}'${opt});`,
          `console.log(res.section.data);`,
        ].join('\n');
      }
      return [
        `const res = await conn.getProfile('${escapeSingleQuote(slug)}', '${escapeSingleQuote(refKey)}'${includeRange ? `, { range: '${range}' }` : ''});`,
        `console.log(res.data);`,
      ].join('\n');
    case 'python':
      if (sectionKey) {
        const opt = includeRange ? `, range="${range}"` : '';
        return [
          `res = await conn.get_profile_section("${escapeDoubleQuote(slug)}", "${escapeDoubleQuote(refKey)}", "${escapeDoubleQuote(sectionKey)}"${opt})`,
          `print(res["section"]["data"])`,
        ].join('\n');
      }
      return [
        `res = await conn.get_profile("${escapeDoubleQuote(slug)}", "${escapeDoubleQuote(refKey)}"${includeRange ? `, range="${range}"` : ''})`,
        `print(res["data"])`,
      ].join('\n');
    case 'go':
      if (sectionKey) {
        const opt = includeRange ? `, threadify.ProfileDataOptions{Range: "${range}"}` : '';
        return [
          `res, err := conn.GetProfileSection(ctx, "${escapeDoubleQuote(slug)}", "${escapeDoubleQuote(refKey)}", "${escapeDoubleQuote(sectionKey)}"${opt})`,
          `// res.Section.Data -> map[string]any`,
        ].join('\n');
      }
      return [
        `res, err := conn.GetProfile(ctx, "${escapeDoubleQuote(slug)}", "${escapeDoubleQuote(refKey)}"${includeRange ? `, threadify.ProfileDataOptions{Range: "${range}"}` : ''})`,
        `// res.Data -> map[string]map[string]any`,
      ].join('\n');
    case 'graphql':
      return [
        `query ProfileData {`,
        `  profileData(`,
        `    slug: "${escapeDoubleQuote(slug)}"`,
        `    refValue: "${escapeDoubleQuote(refKey)}"`,
        ...(sectionKey ? [`    sections: ["${escapeDoubleQuote(sectionKey)}"]`] : []),
        `    range: "${range}"`,
        `  ) {`,
        `    slug`,
        `    version`,
        `    evaluatedAt`,
        `    sections { key label data }`,
        `    data`,
        `  }`,
        `}`,
      ].join('\n');
  }
}

export default function ProfileDataTab({
  type,
  refKey,
  initialRange = '30d',
}: {
  type: string;
  refKey: string;
  initialRange?: DataRange;
}) {
  const [range, setRange] = useState<DataRange>(initialRange);
  const [payload, setPayload] = useState<ProfileDataPayload | null>(null);
  const [isLoading, setIsLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [unavailableReason, setUnavailableReason] = useState<string | null>(null);
  const [selectedSectionKey, setSelectedSectionKey] = useState<string | null>(null);
  const [snippetLang, setSnippetLang] = useState<SnippetLang>('curl');
  const [snippetScope, setSnippetScope] = useState<SnippetScope>('entity');
  const [refreshTick, setRefreshTick] = useState(0);

  const loadData = useCallback(async (isCurrent: () => boolean) => {
    try {
      setIsLoading(true);
      setError(null);
      setUnavailableReason(null);
      const res = await graphqlClient.getEntityProfileData({
        type,
        refKey,
        range,
      });
      if (!isCurrent()) return;
      if (!res) {
        setPayload(null);
        setUnavailableReason(
          'This profile type does not have a live code profile definition yet. Sync and publish a .profile.ts file with sections to expose structured JSON data.',
        );
      } else {
        setPayload(res);
      }
    } catch (err: any) {
      if (!isCurrent()) return;
      const msg = err?.message || 'Failed to load profile data';
      if (/not found/i.test(msg)) {
        setPayload(null);
        setUnavailableReason(
          'No live profile version found for this type yet. Sync and publish a .profile.ts definition to expose its sectioned JSON API.',
        );
      } else {
        setError(msg);
      }
    } finally {
      if (isCurrent()) setIsLoading(false);
    }
  }, [type, refKey, range]);

  useEffect(() => {
    let active = true;
    loadData(() => active);
    return () => { active = false; };
  }, [loadData, refreshTick]);

  const sections = payload?.sections ?? [];
  const selectedSection = useMemo(
    () => (selectedSectionKey ? sections.find(s => s.key === selectedSectionKey) ?? null : null),
    [sections, selectedSectionKey],
  );

  // Reset selected section if it no longer exists in a refreshed version.
  useEffect(() => {
    if (selectedSectionKey && sections.length > 0 && !sections.some(s => s.key === selectedSectionKey)) {
      setSelectedSectionKey(null);
    }
  }, [sections, selectedSectionKey]);

  const formattedJson = useMemo(() => {
    if (!payload) return '';
    return JSON.stringify(buildRestResponsePreview(payload, selectedSection), null, 2);
  }, [payload, selectedSection]);

  const engineUrl = useMemo(() => getEngineBaseUrl(), []);
  const canonicalSlug = payload?.slug || type;

  const activeEndpointPath = useMemo(() => {
    const encSlug = encodeURIComponent(canonicalSlug);
    const encRef = encodeURIComponent(refKey);
    if (snippetScope === 'etl') {
      return `/v1/profiles/${encSlug}/entities`;
    }
    if (selectedSection) {
      return `/v1/profiles/${encSlug}/entities/${encRef}/sections/${encodeURIComponent(selectedSection.key)}`;
    }
    return `/v1/profiles/${encSlug}/entities/${encRef}`;
  }, [canonicalSlug, refKey, selectedSection, snippetScope]);

  const snippet = useMemo(
    () =>
      buildSnippet({
        lang: snippetLang,
        scope: snippetScope,
        engineUrl,
        slug: canonicalSlug,
        refKey,
        sectionKey: selectedSection?.key ?? null,
        range,
      }),
    [snippetLang, snippetScope, engineUrl, canonicalSlug, refKey, selectedSection, range],
  );

  return (
    <div className="min-w-0 space-y-6">
      {/* Card 1: Captured sectioned JSON payload */}
      <section
        aria-label="Captured profile data"
        className="overflow-hidden rounded-2xl border-[3px] border-ink bg-white shadow-md"
      >
        <div className="flex flex-wrap items-center justify-between gap-3 border-b border-stone-200 px-5 py-4 sm:px-6">
          <div className="flex items-center gap-3">
            <span className="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg bg-emerald-200 text-ink ring-2 ring-inset ring-ink">
              <Braces className="h-4 w-4" aria-hidden="true" />
            </span>
            <div>
              <div className="flex flex-wrap items-center gap-2">
                <h2 className="text-sm font-bold text-ink">Captured Data (JSON)</h2>
                {payload && (
                  <span className="rounded-md border border-stone-300 bg-stone-50 px-1.5 py-0.5 font-mono text-[11px] font-semibold text-stone-700">
                    v{payload.version}
                  </span>
                )}
              </div>
              <p className="text-xs text-stone-500">
                Live execution data evaluated from threads for this entity.
              </p>
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <div
              role="group"
              aria-label="Time range"
              className="inline-flex rounded-lg border-2 border-ink bg-stone-100 p-0.5"
            >
              {RANGES.map(item => (
                <button
                  key={item.value}
                  type="button"
                  onClick={() => setRange(item.value)}
                  className={`rounded-md px-2.5 py-1 text-xs font-bold transition-colors ${
                    range === item.value
                      ? 'bg-sun text-ink ring-1 ring-ink'
                      : 'text-stone-600 hover:text-ink'
                  }`}
                >
                  {item.label}
                </button>
              ))}
            </div>
            <button
              type="button"
              onClick={() => setRefreshTick(v => v + 1)}
              disabled={isLoading}
              aria-label="Refresh profile data"
              title="Refresh"
              className="inline-flex h-8 w-8 items-center justify-center rounded-lg border-2 border-ink bg-white text-ink transition-colors hover:bg-stone-50 disabled:opacity-50"
            >
              <RefreshCw className={`h-3.5 w-3.5 ${isLoading ? 'animate-spin' : ''}`} aria-hidden="true" />
            </button>
          </div>
        </div>

        {/* Section filter strip */}
        {sections.length > 0 && (
          <div className="border-b border-stone-200 bg-stone-50/70 px-5 py-3 sm:px-6">
            <div className="flex flex-wrap items-center gap-2">
              <span className="mr-1 text-xs font-semibold text-stone-500">Section:</span>
              <button
                type="button"
                onClick={() => setSelectedSectionKey(null)}
                className={`inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1 text-xs font-semibold transition-colors ${
                  selectedSection === null
                    ? 'border-ink bg-ink text-white'
                    : 'border-stone-300 bg-white text-stone-700 hover:border-ink hover:text-ink'
                }`}
              >
                <span>All sections</span>
                <span
                  className={`rounded-full px-1.5 py-0.25 text-[10px] font-bold tabular-nums ${
                    selectedSection === null ? 'bg-white/20 text-white' : 'bg-stone-100 text-stone-600'
                  }`}
                >
                  {sections.length}
                </span>
              </button>
              {sections.map(sec => {
                const active = selectedSection?.key === sec.key;
                const fieldCount = Object.keys(sec.data ?? {}).length;
                return (
                  <button
                    key={sec.key}
                    type="button"
                    onClick={() => setSelectedSectionKey(sec.key)}
                    className={`inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1 text-xs font-semibold transition-colors ${
                      active
                        ? 'border-ink bg-sun text-ink ring-1 ring-ink'
                        : 'border-stone-300 bg-white text-stone-700 hover:border-ink hover:text-ink'
                    }`}
                  >
                    <span>{sec.label}</span>
                    <code className="font-mono text-[11px] opacity-70">{sec.key}</code>
                    <span
                      className={`rounded-full px-1.5 py-0.25 text-[10px] font-bold tabular-nums ${
                        active ? 'bg-white/80 text-ink' : 'bg-stone-100 text-stone-600'
                      }`}
                    >
                      {fieldCount}
                    </span>
                  </button>
                );
              })}
            </div>
            {selectedSection?.description && (
              <p className="mt-2 text-xs text-stone-600">{selectedSection.description}</p>
            )}
          </div>
        )}

        <div className="p-5 sm:p-6">
          {isLoading && !payload ? (
            <div role="status" className="space-y-2.5">
              <div className="h-5 w-48 animate-pulse rounded bg-stone-100" />
              <div className="h-56 animate-pulse rounded-xl bg-stone-100" />
              <span className="sr-only">Loading captured profile data</span>
            </div>
          ) : error ? (
            <div role="alert" className="rounded-xl border-2 border-ink bg-[#FFE3E3] p-4 text-sm font-semibold text-red-800">
              {error}
            </div>
          ) : unavailableReason || !payload ? (
            <div className="flex flex-col items-center rounded-xl border border-stone-200 bg-stone-50/60 px-6 py-10 text-center">
              <Database className="mb-3 h-8 w-8 text-stone-400" aria-hidden="true" />
              <h3 className="text-sm font-bold text-ink">No captured profile schema yet</h3>
              <p className="mt-1.5 max-w-md text-xs leading-5 text-stone-600">
                {unavailableReason}
              </p>
            </div>
          ) : (
            <div className="overflow-hidden rounded-xl border-2 border-ink bg-ink">
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-white/10 px-4 py-2 text-xs text-stone-300">
                <div className="flex min-w-0 items-center gap-2 font-mono">
                  <span className="rounded bg-emerald-400/20 px-1.5 py-0.5 text-[11px] font-bold text-emerald-300">
                    GET
                  </span>
                  <span className="truncate text-stone-200">
                    {selectedSection
                      ? `/v1/profiles/${encodeURIComponent(canonicalSlug)}/entities/${encodeURIComponent(refKey)}/sections/${encodeURIComponent(selectedSection.key)}`
                      : `/v1/profiles/${encodeURIComponent(canonicalSlug)}/entities/${encodeURIComponent(refKey)}`}
                    {range !== '30d' ? `?range=${range}` : ''}
                  </span>
                </div>
                <div className="flex items-center gap-2">
                  <span className="hidden text-[11px] text-stone-400 sm:inline">
                    Evaluated {new Date(payload.evaluatedAt).toLocaleTimeString()}
                  </span>
                  <CopyButton text={formattedJson} label="Copy JSON payload" dark compact />
                </div>
              </div>
              <pre className="max-h-[28rem] overflow-auto p-4 font-mono text-xs leading-5 text-stone-100">
                <code>{formattedJson}</code>
              </pre>
            </div>
          )}
        </div>
      </section>

      {/* Card 2: API & SDK snippets */}
      <section
        aria-label="Fetch profile data via API or SDK"
        className="overflow-hidden rounded-2xl border-[3px] border-ink bg-white shadow-md"
      >
        <div className="flex flex-wrap items-center justify-between gap-3 border-b border-stone-200 px-5 py-4 sm:px-6">
          <div className="flex items-center gap-3">
            <span className="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg bg-sun text-ink ring-2 ring-inset ring-ink">
              <Terminal className="h-4 w-4" aria-hidden="true" />
            </span>
            <div>
              <h2 className="text-sm font-bold text-ink">API &amp; SDK Access</h2>
              <p className="text-xs text-stone-500">
                {snippetScope === 'etl'
                  ? 'Incremental bulk export for data warehouses and ETL pipelines.'
                  : selectedSection
                    ? `Fetch only the "${selectedSection.key}" section for this entity.`
                    : 'Fetch the full sectioned payload for this entity.'}
              </p>
            </div>
          </div>

          <div
            role="group"
            aria-label="Endpoint scope"
            className="inline-flex rounded-lg border-2 border-ink bg-stone-100 p-0.5"
          >
            <button
              type="button"
              onClick={() => setSnippetScope('entity')}
              className={`rounded-md px-2.5 py-1 text-xs font-bold transition-colors ${
                snippetScope === 'entity'
                  ? 'bg-white text-ink ring-1 ring-ink'
                  : 'text-stone-600 hover:text-ink'
              }`}
            >
              {selectedSection ? `Section: ${selectedSection.key}` : 'This entity'}
            </button>
            <button
              type="button"
              onClick={() => setSnippetScope('etl')}
              className={`rounded-md px-2.5 py-1 text-xs font-bold transition-colors ${
                snippetScope === 'etl'
                  ? 'bg-white text-ink ring-1 ring-ink'
                  : 'text-stone-600 hover:text-ink'
              }`}
            >
              Bulk ETL export
            </button>
          </div>
        </div>

        <div className="p-5 sm:p-6">
          <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
            <div role="tablist" aria-label="Code example language" className="flex flex-wrap items-center gap-1.5">
              {LANGS.map(item => (
                <button
                  key={item.value}
                  type="button"
                  role="tab"
                  aria-selected={snippetLang === item.value}
                  onClick={() => setSnippetLang(item.value)}
                  className={`rounded-lg border px-2.5 py-1 text-xs font-semibold transition-colors ${
                    snippetLang === item.value
                      ? 'border-ink bg-ink text-white'
                      : 'border-stone-300 bg-white text-stone-700 hover:border-ink hover:text-ink'
                  }`}
                >
                  {item.label}
                </button>
              ))}
            </div>
            <code className="hidden rounded bg-stone-100 px-2 py-1 font-mono text-[11px] text-stone-600 md:inline">
              GET {activeEndpointPath}
            </code>
          </div>

          <div className="flex items-start gap-2 rounded-xl border-2 border-ink bg-ink p-3.5">
            <pre className="min-w-0 flex-1 overflow-x-auto font-mono text-xs leading-6 text-stone-100">
              <code>{snippet}</code>
            </pre>
            <CopyButton text={snippet} label={`Copy ${snippetLang} snippet`} dark compact />
          </div>
        </div>
      </section>
    </div>
  );
}
