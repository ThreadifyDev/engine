import dagre from 'dagre';
import type {
  AttachedRuleCheck,
  ComparisonFlowEdge,
  ComparisonFlowNode,
  ThreadComparisonFlow,
} from '~/lib/graphql';

export type LayoutDirection = 'LR' | 'TB';

export interface ComparisonLayoutOptions {
  showRuleChecks: boolean;
  showJobs: boolean;
  showUnreached: boolean;
  showActualPath: boolean;
  direction: LayoutDirection;
  selectedService?: string | null;
}

export interface ComparisonSummaryStats {
  expectedSteps: number;
  matchedSteps: number;
  missingSteps: number;
  unexpectedSteps: number;
  violatedSteps: number;
  failedSteps: number;
  rulesViolated: number;
  jobsExpected: number;
  jobsTriggered: number;
  jobsFailed: number;
  denialsCount: number;
  omittedCount: number;
  pendingNextCount: number;
  pendingTimersCount: number;
}

export const MAX_INLINE_RULES = 3;

const RULE_SORT_ORDER: Record<string, number> = {
  violated: 0,
  denied: 1,
  timer_pending: 2,
  passed: 3,
  timer_cancelled: 4,
  unreached: 5,
};

const EDGE_PRIORITY: Record<string, number> = {
  violated: 6,
  denied: 5,
  pending: 4,
  unexpected: 3,
  matched: 2,
  actual: 1,
  unreached: 0,
};

export function nodeMeta(node: ComparisonFlowNode): Record<string, any> {
  return node.metadata ?? {};
}

export function attachedRulesOf(node: ComparisonFlowNode): AttachedRuleCheck[] {
  const raw = node.metadata?.rules;
  if (!Array.isArray(raw) || raw.length === 0) return [];
  return [...(raw as AttachedRuleCheck[])].sort(
    (a, b) => (RULE_SORT_ORDER[a.status] ?? 9) - (RULE_SORT_ORDER[b.status] ?? 9),
  );
}

export function getNodeDimensions(
  node: ComparisonFlowNode,
  showRuleChecks: boolean,
): { width: number; height: number } {
  if (node.kind === 'job') return { width: 244, height: 88 };
  if (node.kind === 'rule') return { width: 238, height: 86 };

  const rules = showRuleChecks ? attachedRulesOf(node) : [];
  if (node.kind === 'event') {
    if (rules.length === 0) return { width: 204, height: 56 };
    const shown = rules.slice(0, MAX_INLINE_RULES);
    let extra = 14;
    for (const r of shown) extra += r.message && (r.status === 'violated' || r.status === 'denied') ? 42 : 24;
    if (rules.length > MAX_INLINE_RULES) extra += 18;
    return { width: 256, height: 58 + extra };
  }

  // Step node
  if (rules.length === 0) return { width: 256, height: 92 };
  const shown = rules.slice(0, MAX_INLINE_RULES);
  let extra = 16;
  for (const r of shown) {
    extra += r.message && (r.status === 'violated' || r.status === 'denied') ? 44 : 24;
  }
  if (rules.length > MAX_INLINE_RULES) extra += 18;
  return { width: 268, height: 92 + extra };
}

export function summarizeComparisonFlow(flow: ThreadComparisonFlow): ComparisonSummaryStats {
  const s: ComparisonSummaryStats = {
    expectedSteps: 0,
    matchedSteps: 0,
    missingSteps: 0,
    unexpectedSteps: 0,
    violatedSteps: 0,
    failedSteps: 0,
    rulesViolated: 0,
    jobsExpected: 0,
    jobsTriggered: 0,
    jobsFailed: 0,
    denialsCount: (flow.denials ?? []).reduce((sum, d) => sum + (d.count || 1), 0),
    omittedCount: Object.values(flow.omittedSteps ?? {}).reduce((sum, n) => sum + Number(n || 0), 0),
    pendingNextCount: (flow.nextSteps ?? []).reduce((sum, n) => sum + n.steps.length, 0),
    pendingTimersCount: (flow.timers ?? []).filter(t => t.status === 'pending').length,
  };
  const violatedRuleKeys = new Set<string>();
  for (const n of flow.nodes ?? []) {
    if (n.kind === 'step') {
      if (n.expected) {
        s.expectedSteps++;
        if (n.actual) s.matchedSteps++;
      } else if (n.actual && flow.hasRulebook) {
        s.unexpectedSteps++;
      }
      if (n.status === 'missing') s.missingSteps++;
      else if (n.status === 'violated') s.violatedSteps++;
      else if (n.status === 'failed') s.failedSteps++;
    } else if (n.kind === 'rule' && n.status === 'violated') {
      violatedRuleKeys.add(`${n.metadata?.rulebook ?? ''}:${n.label}`);
    } else if (n.kind === 'job') {
      if (n.expected) s.jobsExpected++;
      if (n.actual) {
        s.jobsTriggered++;
        if (n.status === 'failed') s.jobsFailed++;
      }
    }
    for (const r of attachedRulesOf(n)) {
      if (r.status === 'violated') {
        violatedRuleKeys.add(`${r.rulebook}:${r.name}`);
      }
    }
  }
  s.rulesViolated = violatedRuleKeys.size;
  return s;
}

function isObserved(n: ComparisonFlowNode): boolean {
  return (
    n.actual ||
    n.id === 'event:$thread.started' ||
    Number(n.metadata?.denialCount ?? 0) > 0 ||
    ['missing', 'denied', 'pending_next', 'timer_pending', 'violated', 'failed', 'running'].includes(n.status)
  );
}

/**
 * Merges parallel edges between the same (from, to) pair so React Flow never
 * draws overlapping edge labels when actual execution follows an expected edge
 * or when multiple expectations (e.g. strict next + SLA timer) share endpoints.
 */
function mergeEdgesByEndpoints(edges: ComparisonFlowEdge[]): ComparisonFlowEdge[] {
  const grouped = new Map<string, ComparisonFlowEdge[]>();
  for (const e of edges) {
    const key = `${e.from}\0${e.to}`;
    const list = grouped.get(key);
    if (list) list.push(e);
    else grouped.set(key, [e]);
  }

  const merged: ComparisonFlowEdge[] = [];
  for (const group of grouped.values()) {
    if (group.length === 1) {
      merged.push(group[0]);
      continue;
    }
    const actualEdge = group.find(e => e.kind === 'actual_sequence');
    const expectedEdges = group.filter(e => e.kind !== 'actual_sequence');

    let bestStatus = group[0].status;
    let animated = false;
    for (const e of group) {
      animated = animated || e.animated;
      if ((EDGE_PRIORITY[e.status] ?? 0) > (EDGE_PRIORITY[bestStatus] ?? 0)) {
        bestStatus = e.status;
      }
    }

    const labelParts: string[] = [];
    const seenLabels = new Set<string>();
    const addLabel = (l?: string) => {
      const trimmed = l?.trim();
      if (!trimmed || seenLabels.has(trimmed)) return;
      seenLabels.add(trimmed);
      labelParts.push(trimmed);
    };

    for (const e of expectedEdges) addLabel(e.label);
    if (labelParts.length === 0 && actualEdge) addLabel(actualEdge.label);

    const primary = actualEdge ?? expectedEdges[0];
    merged.push({
      ...primary,
      id: group.map(e => e.id).join('+'),
      status: bestStatus,
      animated,
      label: labelParts.join(' · ') || undefined,
    });
  }
  return merged;
}

export interface Point2D {
  x: number;
  y: number;
}

export interface PositionedComparisonEdge {
  edge: ComparisonFlowEdge;
  waypoints: Point2D[];
  labelPoint?: Point2D;
}

export function buildComparisonLayout(flow: ThreadComparisonFlow, opts: ComparisonLayoutOptions) {
  const rawNodes = flow.nodes ?? [];
  const rawEdges = flow.edges ?? [];

  const visibleIds = new Set(
    rawNodes
      .filter(n => n.kind !== 'rule' && (opts.showJobs || n.kind !== 'job') && (opts.showUnreached || isObserved(n)))
      .map(n => n.id),
  );

  const filteredEdges: ComparisonFlowEdge[] = [];
  for (const e of rawEdges) {
    if (e.from === e.to || !visibleIds.has(e.from) || !visibleIds.has(e.to)) continue;
    if (e.kind === 'actual_sequence' && !opts.showActualPath) continue;
    filteredEdges.push(e);
  }

  const mergedEdges = mergeEdgesByEndpoints(filteredEdges);

  const connected = new Set<string>();
  for (const e of mergedEdges) {
    connected.add(e.from);
    connected.add(e.to);
  }
  const visibleNodes = rawNodes.filter(
    n =>
      visibleIds.has(n.id) &&
      (n.kind !== 'event' || n.id === 'event:$thread.started' || connected.has(n.id) || attachedRulesOf(n).length > 0),
  );
  const finalIds = new Set(visibleNodes.map(n => n.id));
  const edges = mergedEdges.filter(e => finalIds.has(e.from) && finalIds.has(e.to));
  if (!visibleNodes.length) return { nodes: [], edges: [], bounds: { x: 0, y: 0, width: 0, height: 0 } };

  const g = new dagre.graphlib.Graph();
  g.setDefaultEdgeLabel(() => ({}));
  g.setGraph({
    rankdir: opts.direction,
    ranksep: opts.direction === 'LR' ? 92 : 68,
    nodesep: opts.direction === 'LR' ? 68 : 76,
    edgesep: 56,
    marginx: 44,
    marginy: 44,
  });

  const dimsById = new Map<string, { width: number; height: number }>();
  for (const n of visibleNodes) {
    const dim = getNodeDimensions(n, opts.showRuleChecks);
    dimsById.set(n.id, dim);
    g.setNode(n.id, dim);
  }
  for (const e of edges) {
    const labelWidth = e.label ? Math.max(48, Math.ceil(e.label.length * 6.8) + 22) : 24;
    g.setEdge(e.from, e.to, { width: labelWidth, height: 28, labelpos: 'c' });
  }
  dagre.layout(g);

  const nodes = visibleNodes.map(node => {
    const dim = dimsById.get(node.id) ?? { width: 256, height: 92 };
    const pos = g.node(node.id);
    const service = node.metadata?.actorService as string | undefined;
    return {
      node,
      width: dim.width,
      height: dim.height,
      x: (pos?.x ?? 0) - dim.width / 2,
      y: (pos?.y ?? 0) - dim.height / 2,
      dimmed: Boolean(opts.selectedService && node.kind === 'step' && service && service !== opts.selectedService),
    };
  });

  const routedEdges: PositionedComparisonEdge[] = edges.map(edge => {
    const layoutEdge = g.edge(edge.from, edge.to) as
      | { points?: Point2D[]; x?: number; y?: number }
      | undefined;
    const pts = layoutEdge?.points ?? [];
    const waypoints = pts.length > 2 ? pts.slice(1, -1) : [];
    const labelPoint =
      typeof layoutEdge?.x === 'number' && typeof layoutEdge?.y === 'number'
        ? { x: layoutEdge.x, y: layoutEdge.y }
        : undefined;
    return { edge, waypoints, labelPoint };
  });

  // Dagre measures nodes and labels, but a return path can bend past both.
  let left = 0, top = 0;
  let { width: right = 0, height: bottom = 0 } = g.graph();
  for (const { waypoints } of routedEdges) {
    for (const { x, y } of waypoints) {
      left = Math.min(left, x);
      top = Math.min(top, y);
      right = Math.max(right, x);
      bottom = Math.max(bottom, y);
    }
  }
  const bounds = { x: left, y: top, width: right - left, height: bottom - top };
  return { nodes, edges: routedEdges, bounds };
}

export function formatTimerDelta(deadlineIso?: string, nowMs = Date.now()): string | null {
  if (!deadlineIso) return null;
  const target = new Date(deadlineIso).getTime();
  if (Number.isNaN(target)) return null;
  const diff = target - nowMs;
  const secs = Math.floor(Math.abs(diff) / 1000);
  const mins = Math.floor(secs / 60);
  const hours = Math.floor(mins / 60);
  const days = Math.floor(hours / 24);
  const span =
    days > 0
      ? `${days}d ${hours % 24}h`
      : hours > 0
        ? `${hours}h ${mins % 60}m`
        : mins > 0
          ? `${mins}m ${secs % 60}s`
          : `${secs}s`;
  return diff >= 0 ? `due in ${span}` : `${span} ago`;
}

export function formatStepDuration(startedAt?: string, finishedAt?: string): string | null {
  if (!startedAt || !finishedAt) return null;
  const ms = new Date(finishedAt).getTime() - new Date(startedAt).getTime();
  if (Number.isNaN(ms) || ms < 0) return null;
  if (ms === 0) return '<1ms';
  if (ms < 1000) return `${ms}ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(2)}s`;
  if (ms < 3_600_000) return `${(ms / 60_000).toFixed(1)}m`;
  return `${(ms / 3_600_000).toFixed(1)}h`;
}
