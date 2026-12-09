import dagre from 'dagre';
import type { ComparisonFlowEdge, ComparisonFlowNode, ThreadComparisonFlow } from '~/lib/graphql';

export type LayoutDirection = 'LR' | 'TB';

export interface ComparisonLayoutOptions {
  showRules: boolean;
  showWorkflows: boolean;
  showUnreached: boolean;
  showActualPath: boolean;
  direction: LayoutDirection;
  selectedService?: string | null;
}

export interface PositionedComparisonNode {
  node: ComparisonFlowNode;
  x: number;
  y: number;
  width: number;
  height: number;
  dimmed: boolean;
}

export interface PositionedComparisonGraph {
  nodes: PositionedComparisonNode[];
  edges: ComparisonFlowEdge[];
}

export const NODE_DIMENSIONS: Record<ComparisonFlowNode['kind'], { width: number; height: number }> = {
  event: { width: 196, height: 56 },
  step: { width: 244, height: 92 },
  rule: { width: 238, height: 86 },
  workflow: { width: 238, height: 88 },
};

const EDGE_PRIORITY: Record<string, number> = {
  violated: 6,
  denied: 5,
  pending: 4,
  unexpected: 3,
  matched: 2,
  actual: 2,
  unreached: 1,
};

function isActiveOrObserved(node: ComparisonFlowNode): boolean {
  if (node.actual) return true;
  if (node.id === 'event:$thread.started') return true;
  if (node.denialCount > 0) return true;
  if (
    node.status === 'denied' ||
    node.status === 'pending_next' ||
    node.status === 'timer_pending' ||
    node.status === 'violated' ||
    node.status === 'failed' ||
    node.status === 'running'
  ) {
    return true;
  }
  return false;
}

/**
 * Filters a ThreadComparisonFlow according to view toggles, contracts edges
 * across hidden rule nodes so the process stays connected, and computes
 * deterministic Dagre coordinates.
 */
export function buildComparisonLayout(
  flow: ThreadComparisonFlow,
  options: ComparisonLayoutOptions,
): PositionedComparisonGraph {
  const rawNodes = flow.nodes ?? [];
  const rawEdges = flow.edges ?? [];

  const nodeById = new Map<string, ComparisonFlowNode>();
  for (const n of rawNodes) nodeById.set(n.id, n);

  // 1. Determine visible nodes.
  const visibleNodeIds = new Set<string>();
  for (const n of rawNodes) {
    if (n.kind === 'rule' && !options.showRules) continue;
    if (n.kind === 'workflow' && !options.showWorkflows) continue;
    if (!options.showUnreached && !isActiveOrObserved(n)) continue;
    visibleNodeIds.add(n.id);
  }

  // 2. Collect edges between visible nodes, plus contracted edges across hidden rule nodes.
  const edgeMap = new Map<string, ComparisonFlowEdge>();
  const addEdge = (edge: ComparisonFlowEdge) => {
    if (edge.from === edge.to) return;
    if (!visibleNodeIds.has(edge.from) || !visibleNodeIds.has(edge.to)) return;
    if (edge.kind === 'actual_sequence' && !options.showActualPath) return;

    const key = `${edge.from}\0${edge.to}\0${edge.kind}`;
    const existing = edgeMap.get(key);
    if (!existing) {
      edgeMap.set(key, edge);
      return;
    }
    const existingPrio = EDGE_PRIORITY[existing.status] ?? 0;
    const nextPrio = EDGE_PRIORITY[edge.status] ?? 0;
    edgeMap.set(key, {
      ...existing,
      status: nextPrio > existingPrio ? edge.status : existing.status,
      expected: existing.expected || edge.expected,
      actual: existing.actual || edge.actual,
      animated: existing.animated || edge.animated,
      label: existing.label || edge.label,
    });
  };

  for (const e of rawEdges) {
    if (visibleNodeIds.has(e.from) && visibleNodeIds.has(e.to)) {
      addEdge(e);
    }
  }

  // When rules are hidden, bridge (source -> hidden rule -> target) so expected next
  // and workflow trigger connections stay intact.
  if (!options.showRules) {
    const incomingToRule = new Map<string, ComparisonFlowEdge[]>();
    const outgoingFromRule = new Map<string, ComparisonFlowEdge[]>();
    for (const e of rawEdges) {
      const toNode = nodeById.get(e.to);
      const fromNode = nodeById.get(e.from);
      if (toNode?.kind === 'rule' && !visibleNodeIds.has(e.to)) {
        const list = incomingToRule.get(e.to) ?? [];
        list.push(e);
        incomingToRule.set(e.to, list);
      }
      if (fromNode?.kind === 'rule' && !visibleNodeIds.has(e.from)) {
        const list = outgoingFromRule.get(e.from) ?? [];
        list.push(e);
        outgoingFromRule.set(e.from, list);
      }
    }
    for (const [ruleId, inEdges] of incomingToRule.entries()) {
      const outEdges = outgoingFromRule.get(ruleId) ?? [];
      for (const inE of inEdges) {
        for (const outE of outEdges) {
          if (!visibleNodeIds.has(inE.from) || !visibleNodeIds.has(outE.to)) continue;
          const combinedStatus =
            (EDGE_PRIORITY[outE.status] ?? 0) >= (EDGE_PRIORITY[inE.status] ?? 0)
              ? outE.status
              : inE.status;
          addEdge({
            id: `bridge:${inE.from}:${ruleId}:${outE.to}:${outE.kind}`,
            from: inE.from,
            to: outE.to,
            kind: outE.kind,
            label: outE.label,
            status: combinedStatus,
            expected: inE.expected || outE.expected,
            actual: inE.actual && outE.actual,
            animated: inE.animated || outE.animated,
          });
        }
      }
    }
  }

  // Drop orphan non-start event nodes that have no remaining visible edges.
  const connectedIds = new Set<string>();
  for (const e of edgeMap.values()) {
    connectedIds.add(e.from);
    connectedIds.add(e.to);
  }
  const visibleNodes = rawNodes.filter(n => {
    if (!visibleNodeIds.has(n.id)) return false;
    if (n.kind === 'event' && n.id !== 'event:$thread.started' && !connectedIds.has(n.id)) {
      return false;
    }
    return true;
  });
  const finalVisibleIds = new Set(visibleNodes.map(n => n.id));
  const finalEdges = Array.from(edgeMap.values()).filter(
    e => finalVisibleIds.has(e.from) && finalVisibleIds.has(e.to),
  );

  // 3. Layout with Dagre.
  const g = new dagre.graphlib.Graph();
  g.setDefaultEdgeLabel(() => ({}));
  g.setGraph({
    rankdir: options.direction,
    ranksep: options.direction === 'LR' ? 96 : 74,
    nodesep: options.direction === 'LR' ? 38 : 48,
    marginx: 32,
    marginy: 32,
  });

  for (const n of visibleNodes) {
    const dim = NODE_DIMENSIONS[n.kind] ?? { width: 220, height: 80 };
    g.setNode(n.id, { width: dim.width, height: dim.height });
  }
  for (const e of finalEdges) {
    g.setEdge(e.from, e.to);
  }

  dagre.layout(g);

  const positionedNodes: PositionedComparisonNode[] = visibleNodes.map(node => {
    const dim = NODE_DIMENSIONS[node.kind] ?? { width: 220, height: 80 };
    const pos = g.node(node.id);
    const dimmed = Boolean(
      options.selectedService &&
        node.kind === 'step' &&
        node.actorService &&
        node.actorService !== options.selectedService,
    );
    return {
      node,
      x: (pos?.x ?? 0) - dim.width / 2,
      y: (pos?.y ?? 0) - dim.height / 2,
      width: dim.width,
      height: dim.height,
      dimmed,
    };
  });

  return {
    nodes: positionedNodes,
    edges: finalEdges,
  };
}

/** Human-friendly countdown / elapsed string for an `after` rule deadline. */
export function formatTimerDelta(deadlineIso?: string, nowMs: number = Date.now()): string | null {
  if (!deadlineIso) return null;
  const target = new Date(deadlineIso).getTime();
  if (Number.isNaN(target)) return null;
  const diff = target - nowMs;
  const abs = Math.abs(diff);
  const secs = Math.floor(abs / 1000);
  const mins = Math.floor(secs / 60);
  const hours = Math.floor(mins / 60);
  const days = Math.floor(hours / 24);

  let span: string;
  if (days > 0) span = `${days}d ${hours % 24}h`;
  else if (hours > 0) span = `${hours}h ${mins % 60}m`;
  else if (mins > 0) span = `${mins}m ${secs % 60}s`;
  else span = `${secs}s`;

  return diff >= 0 ? `due in ${span}` : `${span} ago`;
}

export function formatStepDuration(startedAt?: string, finishedAt?: string): string | null {
  if (!startedAt || !finishedAt) return null;
  const start = new Date(startedAt).getTime();
  const end = new Date(finishedAt).getTime();
  if (Number.isNaN(start) || Number.isNaN(end) || end < start) return null;
  const ms = end - start;
  if (ms === 0) return '<1ms';
  if (ms < 1000) return `${ms}ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(2)}s`;
  if (ms < 3_600_000) return `${(ms / 60_000).toFixed(1)}m`;
  return `${(ms / 3_600_000).toFixed(1)}h`;
}
