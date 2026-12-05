import type { EntityTypeMetric } from '~/lib/api';
/** Versioned, declarative profile views. No code, URLs, credentials, or entity data. */
export const sources = {
  totalDeliveries: { label: 'Total deliveries', description: 'Delivery count from the profile summary.', kind: 'metric', operation: 'entityProfile', field: 'metrics.totalDeliveries' },
  completedSuccessfully: { label: 'Successful deliveries', description: 'Completed deliveries, including recovered runs.', kind: 'metric', operation: 'entityProfile', field: 'metrics.completedSuccessfully' },
  validationViolations: { label: 'Validation violations', description: 'Recorded violations from the profile summary.', kind: 'metric', operation: 'entityProfile', field: 'metrics.validationViolations' },
  averageDeliveryTimeMs: { label: 'Average delivery time', description: 'Average delivery duration in milliseconds.', kind: 'metric', operation: 'entityProfile', field: 'metrics.averageDeliveryTimeMs' },
  deliveryHealthScore: { label: 'Delivery health score', description: 'An aggregate health signal, not proof of compliance.', kind: 'metric', operation: 'entityProfile', field: 'metrics.deliveryHealthScore' },
  details: { label: 'Profile details', description: 'Identity, first observed, and last active dates.', kind: 'section', operation: 'entityProfile', field: '' },
  configuredMetric: { label: 'Configured metric', description: 'A presentation of an existing metric definition.', kind: 'section', operation: 'getComputedMetrics', field: 'computedMetrics' },
  computedMetrics: { label: 'Configured metrics', description: 'Tables and cards from this profile type’s metric definitions.', kind: 'section', operation: 'getComputedMetrics', field: 'computedMetrics' },
  deliveryHealth: { label: 'Delivery health & trends', description: 'Completion, failures, recovery, and duration for the selected period.', kind: 'section', operation: 'getDeliveryHealthMetrics', field: 'deliveryHealth' },
  deliveryTrendChart: { label: 'Delivery outcome line graph', description: 'Two-series line graph of daily completed and failed/cancelled thread counts by UTC creation date. Uses real daily_outcomes data; both series remain visible at zero.', kind: 'section', operation: 'getDeliveryHealthMetrics', field: 'deliveryHealth' },
  deliveryHealthChart: { label: 'Delivery rates chart', description: 'Horizontal bar graph comparing completion, failure, error, and recovery percentages for the selected period. Not a time series. Missing rates stay unavailable.', kind: 'section', operation: 'getDeliveryHealthMetrics', field: 'deliveryHealth' },
} as const;
export type ViewSource = keyof typeof sources;
export type ProfileView = {
  schemaVersion: 1;
  title: string;
  description: string;
  range: '7d' | '30d' | '90d';
  columns: 1 | 2;
  blocks: { id: string; source: ViewSource; title: string; metricId?: string; display?: 'card' | 'table' | 'line' | 'bar' }[];
};
export const defaultView = (): ProfileView => ({
  schemaVersion: 1, title: 'Overview', description: 'The activity and evidence that matter for this entity.', range: '30d', columns: 2,
  blocks: ['totalDeliveries', 'completedSuccessfully', 'validationViolations', 'averageDeliveryTimeMs', 'details'].map(source => ({ id: source, source: source as ViewSource, title: sources[source as ViewSource].label })),
});

/** Fill presentation gaps from the type's saved data definitions. Entity data is
 * resolved at render time; a metric never needs a second creation step. */
export function withMetricPresentations(view: ProfileView, metrics: EntityTypeMetric[]): ProfileView {
  const savedMetrics = metrics.filter(metric => metric.id);
  const ids = new Set(savedMetrics.map(metric => metric.id));
  const blocks = view.blocks.filter(block => block.source !== 'configuredMetric' || ids.has(block.metricId));
  // A legacy "all metrics" section already presents the full metric catalog.
  if (!blocks.some(block => block.source === 'computedMetrics')) {
    for (const metric of savedMetrics) {
      if (blocks.some(block => block.metricId === metric.id)) continue;
      const group = metric.custom_definition?.group_by;
      let id = `metric_${metric.id}`;
      while (blocks.some(block => block.id === id)) id = `_${id}`;
      blocks.push({ id, source: 'configuredMetric', metricId: metric.id,
        title: (metric.name || metric.custom_definition?.name || 'Metric').slice(0, 100),
        display: group === 'period' ? 'line' : group && group !== 'none' ? 'table' : 'card' });
    }
  }
  return { ...view, blocks };
}

export function validateProfileView(value: unknown): ProfileView {
  const fail = (message: string): never => { throw new Error(message); };
  if (!value || typeof value !== 'object' || Array.isArray(value)) return fail('A profile view must be an object.');
  const v = value as Record<string, unknown>;
  const allowed = ['schemaVersion', 'title', 'description', 'range', 'columns', 'blocks'];
  if (Object.keys(v).some(key => !allowed.includes(key))) return fail('The view contains unsupported properties.');
  if (v.schemaVersion !== 1) return fail('Unsupported profile view version.');
  if (typeof v.title !== 'string' || !v.title.trim() || v.title.length > 100) return fail('Use a view title of 1–100 characters.');
  if (typeof v.description !== 'string' || v.description.length > 500) return fail('Use a description of at most 500 characters.');
  if (typeof v.range !== 'string' || !['7d', '30d', '90d'].includes(v.range)) return fail('Choose a 7, 30, or 90 day range.');
  if (v.columns !== 1 && v.columns !== 2) return fail('Choose one or two columns.');
  if (!Array.isArray(v.blocks) || v.blocks.length < 1 || v.blocks.length > 100) return fail('Add between 1 and 100 blocks.');
  const ids = new Set<string>(); const usedSources = new Set<string>();
  const blocks = v.blocks.map(block => {
    if (!block || typeof block !== 'object' || Array.isArray(block)) return fail('Each block must be an object.');
    if (Object.keys(block).some(key => !['id', 'source', 'title', 'metricId', 'display'].includes(key))) return fail('A block contains unsupported properties.');
    if (typeof block.id !== 'string' || !/^[a-zA-Z0-9_-]{1,80}$/.test(block.id) || ids.has(block.id)) return fail('Block IDs must be unique letters, numbers, dashes, or underscores.');
    if (typeof block.source !== 'string' || !Object.hasOwn(sources, block.source)) return fail('Choose a supported Threadify data source.');
    const binding = block.source === 'configuredMetric' ? `metric:${block.metricId}` : block.source;
    if (block.source === 'configuredMetric') {
      if (typeof block.metricId !== 'string' || !/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(block.metricId)) return fail('Choose a saved metric definition.');
      if (!['card', 'table', 'line', 'bar'].includes(block.display)) return fail('Choose card, table, line, or bar presentation.');
    } else if (block.metricId !== undefined || block.display !== undefined) return fail('Metric bindings are only supported on configured metrics.');
    if (usedSources.has(binding)) return fail('Use each data source only once.');
    if (typeof block.title !== 'string' || !block.title.trim() || block.title.length > 100) return fail('Use block titles of 1–100 characters.');
    ids.add(block.id); usedSources.add(binding);
    return { id: block.id, source: block.source as ViewSource, title: block.title.trim(), ...(block.source === 'configuredMetric' ? { metricId: block.metricId as string, display: block.display as 'card' | 'table' | 'line' | 'bar' } : {}) };
  });
  return { schemaVersion: 1, title: v.title.trim(), description: v.description, range: v.range as ProfileView['range'], columns: v.columns, blocks };
}

/** Runtime parameters are resolved from the authenticated page, never from generated input. */
export function compileProfileRequests(view: ProfileView) {
  return view.blocks.map(block => ({
    blockId: block.id, operation: sources[block.source].operation, field: sources[block.source].field,
    parameters: { ...(block.metricId ? { metricId: block.metricId } : {}), refKey: '$entity.refKey', type: '$profileType.name',
        ...(['configuredMetric', 'computedMetrics', 'deliveryHealth', 'deliveryHealthChart', 'deliveryTrendChart'].includes(block.source) ? { range: view.range } : {}) },
  }));
}
