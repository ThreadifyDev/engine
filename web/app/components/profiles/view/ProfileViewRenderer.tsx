import { useEffect, useMemo, useState } from 'react';
import { BarChart3, Fingerprint, Gauge, Hash, ListOrdered, PieChart, Sparkles, Table2, TrendingUp, type LucideIcon } from 'lucide-react';
import type { EntityProfile } from '~/lib/api';
import { graphqlClient, type ProfileDataPayload, type ProfileMetricDefInfo } from '~/lib/graphql';
import ConfiguredMetricView from './ConfiguredMetricView';
import ProfileDetailsBlock from './ProfileDetailsBlock';
import { sources, type ProfileView } from './profile-view';
import { accentByName, accents, Badge, ProfileCard, type Accent } from './card-kit';

type Block = ProfileView['blocks'][number];
type Range = ProfileView['range'];
type Meta = { icon: LucideIcon; accent: Accent };

const displayMeta: Record<NonNullable<Block['display']>, Meta> = {
  card: { icon: Hash, accent: 'mint' },
  stat: { icon: Sparkles, accent: 'cloud' },
  gauge: { icon: Gauge, accent: 'pitch' },
  line: { icon: TrendingUp, accent: 'cloud' },
  bar: { icon: BarChart3, accent: 'grape' },
  donut: { icon: PieChart, accent: 'sun' },
  ranking: { icon: ListOrdered, accent: 'peach' },
  table: { icon: Table2, accent: 'peach' },
};

const blockMeta = (block: Block): Meta => {
  const meta = block.source === 'configuredMetric' ? displayMeta[block.display ?? 'card'] : { icon: Fingerprint, accent: 'peach' as Accent };
  return block.accent ? { ...meta, accent: accentByName[block.accent] } : meta;
};

const isStat = (block: Block) => block.source === 'configuredMetric' && (block.display === 'card' || block.display === 'stat' || block.display === 'gauge');
const widthOf = (block: Block): 'cell' | 'wide' | 'full' =>
  block.width ?? (isStat(block) ? 'cell' : block.display === 'donut' || block.display === 'ranking' ? 'wide' : 'full');
const widthClass = { cell: '', wide: 'profile-view-wide', full: 'col-span-full' } as const;

export default function ProfileViewRenderer({
  definition,
  profile,
  type,
  fields = [],
  onRangeChange,
  draft = false,
}: {
  definition: ProfileView;
  profile: EntityProfile | null;
  type: string;
  fields?: ProfileMetricDefInfo[];
  onRangeChange?: (range: Range) => void;
  draft?: boolean;
}) {
  const [range, setRange] = useState<Range>(definition.range);
  useEffect(() => setRange(definition.range), [definition.range]);
  const changeRange = (next: Range) => { setRange(next); onRangeChange?.(next); };

  const hasFieldBlocks = definition.blocks.some(b => b.source === 'configuredMetric');
  const [dataState, setDataState] = useState<{ payload: ProfileDataPayload | null; loading: boolean; error: boolean }>({
    payload: null,
    loading: !draft && Boolean(profile) && hasFieldBlocks,
    error: false,
  });

  useEffect(() => {
    if (draft || !profile || !hasFieldBlocks) {
      setDataState({ payload: null, loading: false, error: false });
      return;
    }
    let active = true;
    setDataState(prev => ({ ...prev, loading: true, error: false }));
    graphqlClient
      .getEntityProfileData({ type, refKey: profile.refKey, range })
      .then(payload => {
        if (active) setDataState({ payload, loading: false, error: false });
      })
      .catch(() => {
        if (active) setDataState({ payload: null, loading: false, error: true });
      });
    return () => { active = false; };
  }, [draft, profile?.id, profile?.refKey, type, range, hasFieldBlocks]);

  const valuesByField = useMemo(() => {
    const out: Record<string, unknown> = {};
    if (!dataState.payload) return out;
    for (const sec of dataState.payload.sections ?? []) {
      Object.assign(out, sec.data ?? {});
    }
    return out;
  }, [dataState.payload]);

  if (draft) return <DraftPreview definition={definition} />;

  const grid = definition.columns === 2 ? 'profile-view-grid grid-cols-[repeat(auto-fill,minmax(min(100%,14.5rem),1fr))]' : 'grid-cols-1';

  return (
    <div className="min-w-0 space-y-5">
      <header className="flex flex-wrap items-end justify-between gap-4">
        <div className="min-w-0">
          <h2 className="font-display break-words text-2xl text-ink sm:text-3xl">{definition.title || 'Overview'}</h2>
          {definition.description && <p className="mt-1 max-w-2xl break-words text-sm leading-relaxed text-stone-500">{definition.description}</p>}
        </div>
        {hasFieldBlocks && <RangePicker value={range} onChange={changeRange} />}
      </header>
      <div className={`grid min-w-0 gap-4 ${grid}`}>
        {definition.blocks.map(block => {
          const meta = blockMeta(block);
          const stat = isStat(block);
          const title = block.title || sources[block.source].label;
          const badge = block.source === 'configuredMetric' ? <Badge>{range}</Badge> : undefined;
          const unit = block.metricId ? fields.find(f => f.key === block.metricId)?.unit || undefined : undefined;
          return (
            <ProfileCard
              key={`${block.id}:${profile?.id ?? 'empty'}:${range}`}
              title={title}
              icon={meta.icon}
              accent={meta.accent}
              badge={badge}
              decorate={stat}
              className={definition.columns === 2 ? widthClass[widthOf(block)] : ''}
            >
              {!profile ? (
                <div className="rounded-xl border-2 border-dashed border-stone-200 bg-stone-50 p-6 text-center">
                  <p className="text-sm text-stone-500">{sources[block.source].description}</p>
                  <p className="mt-2 text-xs text-stone-400">Live data will appear when an entity is selected.</p>
                </div>
              ) : block.source === 'configuredMetric' && block.metricId && block.display ? (
                <ConfiguredMetricView
                  value={valuesByField[block.metricId]}
                  loading={dataState.loading}
                  error={dataState.error}
                  display={block.display}
                  unit={unit}
                  goal={block.goal}
                  accent={meta.accent}
                />
              ) : (
                <ProfileDetailsBlock profile={profile} />
              )}
            </ProfileCard>
          );
        })}
      </div>
    </div>
  );
}

function RangePicker({ value, onChange }: { value: Range; onChange: (range: Range) => void }) {
  return (
    <div role="group" aria-label="Time range" className="inline-flex shrink-0 items-center gap-1 rounded-xl border-2 border-ink bg-white p-1 shadow-sm">
      {(['7d', '30d', '90d'] as const).map(r => (
        <button
          key={r}
          type="button"
          aria-pressed={value === r}
          onClick={() => onChange(r)}
          className={`rounded-lg px-3 py-1 text-sm font-extrabold transition-colors focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark ${
            value === r ? 'bg-sun text-ink shadow-[inset_0_0_0_2px_#1B1B2F]' : 'text-stone-500 hover:bg-stone-100 hover:text-ink'
          }`}
        >
          {r}
        </button>
      ))}
    </div>
  );
}

function DraftPreview({ definition }: { definition: ProfileView }) {
  return (
    <div className="space-y-3">
      <div className="flex items-center justify-between gap-2 text-[11px]">
        <span className="truncate font-bold text-ink">{definition.title}</span>
        <span className="shrink-0 rounded-full bg-stone-100 px-2 py-0.5 font-bold text-stone-500">{definition.range}</span>
      </div>
      <div className={`grid gap-2 ${definition.columns === 2 ? 'grid-cols-2' : 'grid-cols-1'}`}>
        {definition.blocks.map(block => {
          const source = sources[block.source];
          const { icon: Icon, accent } = blockMeta(block);
          const metric = isStat(block);
          const chart = ['line', 'bar', 'donut', 'ranking'].includes(block.display ?? '');
          const chartKind = block.display || 'bar';
          const fill = accents[accent].fill;
          return (
            <section key={block.id} className={`min-w-0 rounded-lg border-2 border-ink/10 bg-white px-3 py-2.5 ${widthOf(block) === 'cell' ? '' : 'col-span-full'}`}>
              <h3 className="flex items-center gap-1.5 break-words text-[11px] font-bold text-stone-600">
                <span aria-hidden="true" className={`grid h-5 w-5 shrink-0 place-items-center rounded-md border-[1.5px] border-ink ${accents[accent].chip}`}>
                  <Icon className="h-3 w-3 text-ink" strokeWidth={2.5} />
                </span>
                <span className="min-w-0">{block.title || source.label}</span>
              </h3>
              {metric ? (
                block.display === 'gauge' ? (
                  <svg aria-hidden="true" viewBox="0 0 100 54" className="mt-2 w-16">
                    <path d="M10,50 A40,40 0 0 1 90,50" fill="none" stroke={fill} strokeOpacity="0.3" strokeWidth="10" strokeLinecap="round" />
                  </svg>
                ) : (
                  <div aria-hidden="true" className="mt-2 h-5 w-14 rounded bg-stone-100" />
                )
              ) : chart ? (
                <div className="relative mt-2 h-16">
                  <svg viewBox="0 0 240 64" preserveAspectRatio={chartKind === 'donut' ? 'xMidYMid meet' : 'none'} role="img" aria-label={`${chartKind} chart layout, awaiting data`} className="h-full w-full">
                    {chartKind !== 'donut' && <path d="M0 12H240 M0 32H240 M0 52H240" fill="none" stroke="#F0E4CC" strokeWidth="1" strokeDasharray="3 3" />}
                    {chartKind === 'bar'
                      ? [0, 1, 2, 3, 4, 5].map(i => <rect key={i} x={14 + i * 38} y={52 - [22, 34, 18, 40, 28, 14][i]} width="22" height={[22, 34, 18, 40, 28, 14][i]} rx="3" fill={fill} opacity="0.25" />)
                      : chartKind === 'ranking'
                        ? [0, 1, 2].map(i => <rect key={i} x="0" y={6 + i * 20} width={[220, 150, 90][i]} height="10" rx="5" fill={fill} opacity="0.25" />)
                        : chartKind === 'donut'
                          ? <circle cx="120" cy="32" r="24" fill="none" stroke={fill} strokeOpacity="0.3" strokeWidth="12" />
                          : <path d="M0 46 C30 40 50 22 80 28 S130 50 160 30 S210 14 240 20" fill="none" stroke={accents[accent].stroke} strokeOpacity="0.3" strokeWidth="3" strokeLinecap="round" />}
                  </svg>
                  <span className="absolute inset-0 flex items-center justify-center text-[10px] font-semibold text-stone-400">
                    {{ bar: 'Bar chart', line: 'Line chart', donut: 'Donut', ranking: 'Ranking' }[chartKind as string] ?? 'Chart'} · no data yet
                  </span>
                </div>
              ) : block.display === 'table' ? (
                <div aria-label="Table layout, awaiting data" className="mt-2.5 grid grid-cols-3 gap-1.5">
                  {Array.from({ length: 9 }, (_, index) => <div key={index} className={`h-2.5 rounded ${index < 3 ? 'bg-stone-200' : 'bg-stone-100'}`} />)}
                </div>
              ) : (
                <p className="mt-1 text-[10px] text-stone-400">Identity and activity dates</p>
              )}
            </section>
          );
        })}
      </div>
      <p className="text-[10px] text-stone-400">Layout preview · no live data</p>
    </div>
  );
}
