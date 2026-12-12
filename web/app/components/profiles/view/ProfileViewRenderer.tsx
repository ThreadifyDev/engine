import type { EntityProfile } from '~/lib/api';
import ConfiguredMetricView from './ConfiguredMetricView';
import OverviewTab from '../OverviewTab';
import MetricsTab from '../MetricsTab';
import DeliveryHealthTab from '../DeliveryHealthTab';
import { sources, type ProfileView } from './profile-view';

export default function ProfileViewRenderer({ definition, profile, type, onRangeChange, draft = false }: { definition: ProfileView; profile: EntityProfile | null; type: string; onRangeChange?: (range: ProfileView['range']) => void; draft?: boolean }) {
  if (draft) return <div className="space-y-3">
    <div className="flex items-center justify-between gap-2 text-[11px] text-stone-400"><span className="truncate">{definition.title}</span><span className="shrink-0">{definition.range}</span></div>
    <div className={`grid gap-2 ${definition.columns === 2 ? 'grid-cols-2' : 'grid-cols-1'}`}>
      {definition.blocks.map(block => {
        const source = sources[block.source];
        const metric = source.kind === 'metric' || block.display === 'card';
        const chart = block.display === 'line' || block.display === 'bar' || block.source === 'deliveryTrendChart' || block.source === 'deliveryHealthChart';
        const chartKind = block.display || (block.source === 'deliveryTrendChart' ? 'line' : 'bar');
        return <section key={block.id} className={`min-w-0 rounded-lg bg-stone-50 px-3 py-3 ${metric ? '' : 'col-span-full'}`}>
          <h3 className="break-words text-[11px] font-semibold text-stone-600">{block.title || source.label}</h3>
          {metric ? <p className="mt-2 text-xl font-semibold text-stone-300">—</p>
            : chart ? <div className="relative mt-2 h-20">
              <svg viewBox="0 0 240 80" preserveAspectRatio="none" role="img" aria-label={`${chartKind} chart layout, awaiting data`} className="h-full w-full text-stone-200"><path d="M0 15H240 M0 40H240 M0 65H240" fill="none" stroke="currentColor" strokeWidth="1" strokeDasharray="3 3" /></svg>
              <span className="absolute inset-0 flex items-center justify-center text-[10px] text-stone-400">{chartKind === 'bar' ? 'Bar chart' : 'Line chart'} · no data yet</span>
            </div>
            : block.display === 'table' ? <div aria-label="Table layout, awaiting data" className="mt-3 grid grid-cols-3 gap-1.5">{Array.from({ length: 9 }, (_, index) => <div key={index} className={`h-2.5 rounded ${index < 3 ? 'bg-stone-200' : 'bg-stone-100'}`} />)}</div>
            : <p className="mt-1 text-[10px] text-stone-400">{block.source === 'details' ? 'Identity and activity dates' : 'Entity data appears here'}</p>}
        </section>;
      })}
    </div>
    <p className="text-[10px] text-stone-400">Layout preview · no live data</p>
  </div>;
  return <div className="min-w-0 space-y-5">
    <div><h2 className="break-words text-xl font-semibold tracking-tight text-stone-900">{definition.title || 'Untitled view'}</h2>{definition.description && <p className="mt-2 break-words text-sm leading-relaxed text-stone-500">{definition.description}</p>}</div>
    <div className={`grid min-w-0 grid-cols-1 gap-4 ${definition.columns === 2 ? 'md:grid-cols-2' : ''}`}>
      {definition.blocks.map(block => {
        const source = sources[block.source];
        const metric = source.kind === 'metric';
        const value = metric && profile?.metrics ? profile.metrics[block.source as keyof typeof profile.metrics] : null;
        return <section key={`${block.id}:${profile?.id ?? 'empty'}:${definition.range}`} className={`min-w-0 rounded-2xl border-[3px] border-ink bg-white ${metric || (block.source === 'configuredMetric' && block.display === 'card') ? 'p-5' : 'p-4 sm:p-5 md:col-span-full'}`}>
          <h3 className="break-words text-sm font-medium text-stone-700">{block.title || source.label}</h3>
          {metric ? <>
            <p className="font-display mt-3 text-3xl tabular-nums text-ink">{typeof value === 'number' && Number.isFinite(value) ? `${value.toLocaleString(undefined, { maximumFractionDigits: 2 })}${block.source === 'averageDeliveryTimeMs' ? ' ms' : ''}` : '—'}</p>
            <p className="mt-3 text-xs leading-relaxed text-stone-500">{profile ? typeof value === 'number' ? source.description : 'No data available for this metric.' : 'Select an entity to preview live data.'}</p>
          </> : !profile ? <div className="mt-4 rounded-xl border-2 border-dashed border-ink/40 bg-stone-50 p-6 text-center"><p className="text-sm text-stone-500">{source.description}</p><p className="mt-2 text-xs text-stone-400">Live data will appear when an entity is selected.</p></div>
            : <div className="mt-4">
              {block.source === 'configuredMetric' && block.metricId && block.display && <ConfiguredMetricView companyId={profile.companyId} metricId={block.metricId} display={block.display} refKey={profile.refKey} type={type} range={definition.range} />}
              {block.source === 'details' && <OverviewTab hideHeading profile={profile} metrics={profile.metrics ?? {}} />}
              {block.source === 'computedMetrics' && <MetricsTab refKey={profile.refKey} type={type} initialRange={definition.range} selectedRange={onRangeChange ? definition.range : undefined} onRangeChange={onRangeChange} hasMetricsConfig={!!profile.profileType?.metricsConfig?.length} />}
              {block.source === 'deliveryHealth' && <DeliveryHealthTab refKey={profile.refKey} type={type} initialRange={definition.range} selectedRange={onRangeChange ? definition.range : undefined} onRangeChange={onRangeChange} />}
              {block.source === 'deliveryTrendChart' && <DeliveryHealthTab trendOnly refKey={profile.refKey} type={type} initialRange={definition.range} selectedRange={onRangeChange ? definition.range : undefined} onRangeChange={onRangeChange} />}
              {block.source === 'deliveryHealthChart' && <DeliveryHealthTab chartOnly refKey={profile.refKey} type={type} initialRange={definition.range} selectedRange={onRangeChange ? definition.range : undefined} onRangeChange={onRangeChange} />}
            </div>}
        </section>;
      })}
    </div>
    {profile && <p className="text-xs leading-relaxed text-stone-400">Summary cards use the profile’s reported metrics. The default time range applies to configured metrics and delivery health. Archived activity may take time to appear.{profile.metrics?.lastCalculatedAt && ` Summary updated ${new Date(profile.metrics.lastCalculatedAt).toLocaleString()}.`}</p>}
  </div>;
}
