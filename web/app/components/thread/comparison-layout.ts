import dagre from 'dagre';
import type { ComparisonFlowEdge, ComparisonFlowNode, ThreadComparisonFlow } from '~/lib/graphql';

export type LayoutDirection = 'LR' | 'TB';

export interface ComparisonLayoutOptions {
  showRules: boolean;
  showJobs: boolean;
  showUnreached: boolean;
  showActualPath: boolean;
  direction: LayoutDirection;
  selectedService?: string | null;
}

export interface ComparisonSummaryStats {
  expectedSteps: number;
  matchedSteps: number;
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

export const NODE_DIMENSIONS: Record<ComparisonFlowNode['kind'], { width: number; height: number }> = {
  event: { width: 196, height: 56 },
  step: { width: 244, height: 92 },
  rule: { width: 238, height: 86 },
  job: { width: 238, height: 88 },
};

const EDGE_PRIORITY: Record<string, number> = {
  violated: 6, denied: 5, pending: 4, unexpected: 3, matched: 2, actual: 2, unreached: 1,
};

export function nodeMeta(node: ComparisonFlowNode): Record<string, any> {
  return node.metadata ?? {};
}

export function summarizeComparisonFlow(flow: ThreadComparisonFlow): ComparisonSummaryStats {
  const s: ComparisonSummaryStats = {
    expectedSteps: 0, matchedSteps: 0, unexpectedSteps: 0, violatedSteps: 0, failedSteps: 0,
    rulesViolated: 0, jobsExpected: 0, jobsTriggered: 0, jobsFailed: 0,
    denialsCount: (flow.denials ?? []).reduce((sum, d) => sum + (d.count || 1), 0),
    omittedCount: Object.values(flow.omittedSteps ?? {}).reduce((sum, n) => sum + Number(n || 0), 0),
    pendingNextCount: (flow.nextSteps ?? []).reduce((sum, n) => sum + n.steps.length, 0),
    pendingTimersCount: (flow.timers ?? []).filter(t => t.status === 'pending').length,
  };
  for (const n of flow.nodes ?? []) {
    if (n.kind === 'step') {
      if (n.expected) {
        s.expectedSteps++;
        if (n.actual) s.matchedSteps++;
      } else if (n.actual && flow.hasRulebook) {
        s.unexpectedSteps++;
      }
      if (n.status === 'violated') s.violatedSteps++;
      else if (n.status === 'failed') s.failedSteps++;
    } else if (n.kind === 'rule' && n.status === 'violated') {
      s.rulesViolated++;
    } else if (n.kind === 'job') {
      if (n.expected) s.jobsExpected++;
      if (n.actual) {
        s.jobsTriggered++;
        if (n.status === 'failed') s.jobsFailed++;
      }
    }
  }
  return s;
}

function isObserved(n: ComparisonFlowNode): boolean {
  return (
    n.actual ||
    n.id === 'event:$thread.started' ||
    Number(n.metadata?.denialCount ?? 0) > 0 ||
    ['denied', 'pending_next', 'timer_pending', 'violated', 'failed', 'running'].includes(n.status)
  );
}

export function buildComparisonLayout(flow: ThreadComparisonFlow, opts: ComparisonLayoutOptions) {
  const rawNodes = flow.nodes ?? [];
  const rawEdges = flow.edges ?? [];
  const byId = new Map(rawNodes.map(n => [n.id, n]));

  const visibleIds = new Set(
    rawNodes
      .filter(n => (opts.showRules || n.kind !== 'rule') && (opts.showJobs || n.kind !== 'job') && (opts.showUnreached || isObserved(n)))
      .map(n => n.id),
  );

  const edgeMap = new Map<string, ComparisonFlowEdge>();
  const addEdge = (e: ComparisonFlowEdge) => {
    if (e.from === e.to || !visibleIds.has(e.from) || !visibleIds.has(e.to)) return;
    if (e.kind === 'actual_sequence' && !opts.showActualPath) return;
    const key = `${e.from}\0${e.to}\0${e.kind}`;
    const prev = edgeMap.get(key);
    if (!prev) {
      edgeMap.set(key, e);
      return;
    }
    edgeMap.set(key, {
      ...prev,
      status: (EDGE_PRIORITY[e.status] ?? 0) > (EDGE_PRIORITY[prev.status] ?? 0) ? e.status : prev.status,
      animated: prev.animated || e.animated,
      label: prev.label || e.label,
    });
  };

  for (const e of rawEdges) addEdge(e);

  // Contract (source -> hidden rule -> target) when rules are toggled off.
  if (!opts.showRules) {
    const incoming = new Map<string, ComparisonFlowEdge[]>();
    const outgoing = new Map<string, ComparisonFlowEdge[]>();
    for (const e of rawEdges) {
      if (byId.get(e.to)?.kind === 'rule' && !visibleIds.has(e.to)) {
        (incoming.get(e.to) ?? incoming.set(e.to, []).get(e.to)!).push(e);
      }
      if (byId.get(e.from)?.kind === 'rule' && !visibleIds.has(e.from)) {
        (outgoing.get(e.from) ?? outgoing.set(e.from, []).get(e.from)!).push(e);
      }
    }
    for (const [ruleId, inList] of incoming) {
      for (const inE of inList) {
        for (const outE of outgoing.get(ruleId) ?? []) {
          const status = (EDGE_PRIORITY[outE.status] ?? 0) >= (EDGE_PRIORITY[inE.status] ?? 0) ? outE.status : inE.status;
          addEdge({
            id: `bridge:${inE.from}:${ruleId}:${outE.to}:${outE.kind}`,
            from: inE.from, to: outE.to, kind: outE.kind, label: outE.label,
            status, animated: inE.animated || outE.animated,
          });
        }
      }
    }
  }

  const connected = new Set<string>();
  for (const e of edgeMap.values()) {
    connected.add(e.from);
    connected.add(e.to);
  }
  const visibleNodes = rawNodes.filter(
    n => visibleIds.has(n.id) && (n.kind !== 'event' || n.id === 'event:$thread.started' || connected.has(n.id)),
  );
  const finalIds = new Set(visibleNodes.map(n => n.id));
  const edges = Array.from(edgeMap.values()).filter(e => finalIds.has(e.from) && finalIds.has(e.to));

  const g = new dagre.graphlib.Graph();
  g.setDefaultEdgeLabel(() => ({}));
  g.setGraph({
    rankdir: opts.direction,
    ranksep: opts.direction === 'LR' ? 96 : 74,
    nodesep: opts.direction === 'LR' ? 38 : 48,
    marginx: 32,
    marginy: 32,
  });
  for (const n of visibleNodes) g.setNode(n.id, NODE_DIMENSIONS[n.kind]);
  for (const e of edges) g.setEdge(e.from, e.to);
  dagre.layout(g);

  const nodes = visibleNodes.map(node => {
    const dim = NODE_DIMENSIONS[node.kind];
    const pos = g.node(node.id);
    const service = node.metadata?.actorService as string | undefined;
    return {
      node,
      x: (pos?.x ?? 0) - dim.width / 2,
      y: (pos?.y ?? 0) - dim.height / 2,
      dimmed: Boolean(opts.selectedService && node.kind === 'step' && service && service !== opts.selectedService),
    };
  });
  return { nodes, edges };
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
  const span = days > 0 ? `${days}d ${hours % 24}h` : hours > 0 ? `${hours}h ${mins % 60}m` : mins > 0 ? `${mins}m ${secs % 60}s` : `${secs}s`;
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
