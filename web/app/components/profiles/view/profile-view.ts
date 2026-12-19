/** Versioned, declarative profile views backed by a profile's declared fields. */
export const sources = {
  details: { label: 'Profile details', description: 'Identity, first observed, and last active dates.' },
  configuredMetric: { label: 'Configured field', description: 'A presentation of a declared profile field or metric.' },
} as const;

export type ViewSource = keyof typeof sources;
export const metricDisplays = ['card', 'stat', 'gauge', 'line', 'bar', 'donut', 'ranking', 'table'] as const;
export const blockAccents = ['blue', 'green', 'red', 'yellow', 'purple', 'orange'] as const;
export type MetricDisplay = typeof metricDisplays[number];
export type BlockAccent = typeof blockAccents[number];

export type ProfileFieldMeta = {
  key: string;
  label?: string;
  name?: string;
  unit?: string | null;
  groupBy?: string[];
};

export type ProfileViewBlock = {
  id: string;
  source: ViewSource;
  title: string;
  metricId?: string;
  display?: MetricDisplay;
  accent?: BlockAccent;
  width?: 'wide' | 'full';
  goal?: number;
};

export type ProfileView = {
  schemaVersion: 1;
  title: string;
  description: string;
  range: '7d' | '30d' | '90d';
  columns: 1 | 2;
  blocks: ProfileViewBlock[];
};

export const defaultView = (): ProfileView => ({
  schemaVersion: 1,
  title: 'Overview',
  description: 'Execution-backed highlights for this entity.',
  range: '30d',
  columns: 2,
  blocks: [{ id: 'details', source: 'details', title: sources.details.label }],
});

const FIELD_KEY_RE = /^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$/;

export function withMetricPresentations(view: ProfileView, fields: ProfileFieldMeta[]): ProfileView {
  const valid = fields.filter(f => f.key && FIELD_KEY_RE.test(f.key));
  const keys = new Set(valid.map(f => f.key));
  const blocks = view.blocks.filter(b => b.source !== 'configuredMetric' || (b.metricId && keys.has(b.metricId)));
  for (const field of valid) {
    if (blocks.some(b => b.metricId === field.key)) continue;
    const group = field.groupBy?.[0];
    let id = `metric_${field.key}`;
    while (blocks.some(b => b.id === id)) id = `_${id}`;
    blocks.push({
      id,
      source: 'configuredMetric',
      metricId: field.key,
      title: (field.label || field.name || field.key).slice(0, 100),
      display: group === 'period' ? 'line' : group ? 'table' : 'card',
    });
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

  const ids = new Set<string>();
  const usedBindings = new Set<string>();
  const blocks = v.blocks.map(raw => {
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return fail('Each block must be an object.');
    const block = raw as Record<string, unknown>;
    if (Object.keys(block).some(key => !['id', 'source', 'title', 'metricId', 'metricKey', 'display', 'accent', 'width', 'goal'].includes(key))) {
      return fail('A block contains unsupported properties.');
    }
    if (typeof block.id !== 'string' || !/^[a-zA-Z0-9_-]{1,80}$/.test(block.id) || ids.has(block.id)) {
      return fail('Block IDs must be unique letters, numbers, dashes, or underscores.');
    }
    if (typeof block.source !== 'string' || !Object.hasOwn(sources, block.source)) {
      return fail('Choose a supported Threadify data source.');
    }
    const fieldRef = block.metricKey !== undefined ? block.metricKey : block.metricId;
    const binding = block.source === 'configuredMetric' ? `metric:${fieldRef}` : block.source;
    if (block.source === 'configuredMetric') {
      if (typeof fieldRef !== 'string' || !FIELD_KEY_RE.test(fieldRef)) return fail('Choose a declared profile field.');
      if (!(metricDisplays as readonly unknown[]).includes(block.display)) return fail(`Choose a ${metricDisplays.join(', ')} presentation.`);
    } else if (fieldRef !== undefined || block.display !== undefined) {
      return fail('Field bindings are only supported on configured fields.');
    }
    if (block.accent !== undefined && !(blockAccents as readonly unknown[]).includes(block.accent)) return fail(`Accent must be ${blockAccents.join(', ')}.`);
    if (block.width !== undefined && block.width !== 'wide' && block.width !== 'full') return fail('Width must be wide or full.');
    if (block.goal !== undefined && (block.display !== 'gauge' || typeof block.goal !== 'number' || !Number.isFinite(block.goal) || block.goal <= 0)) {
      return fail('A goal must be a positive number on a gauge block.');
    }
    if (usedBindings.has(binding)) return fail('Use each data source only once.');
    if (typeof block.title !== 'string' || !block.title.trim() || block.title.length > 100) return fail('Use block titles of 1–100 characters.');

    ids.add(block.id);
    usedBindings.add(binding);
    return {
      id: block.id,
      source: block.source as ViewSource,
      title: block.title.trim(),
      ...(block.source === 'configuredMetric' ? { metricId: fieldRef as string, display: block.display as MetricDisplay } : {}),
      ...(block.accent !== undefined ? { accent: block.accent as BlockAccent } : {}),
      ...(block.width !== undefined ? { width: block.width as 'wide' | 'full' } : {}),
      ...(block.goal !== undefined ? { goal: block.goal as number } : {}),
    };
  });

  return {
    schemaVersion: 1,
    title: v.title.trim(),
    description: v.description,
    range: v.range as ProfileView['range'],
    columns: v.columns,
    blocks,
  };
}
