import { memo, useEffect, useMemo, useState } from 'react';
import ReactFlow, {
  Background, BackgroundVariant, Controls, Handle, MarkerType, MiniMap, Position,
  ReactFlowProvider, useReactFlow, type Edge, type Node, type NodeProps,
} from 'reactflow';
import 'reactflow/dist/style.css';
import {
  AlertTriangle, ArrowDownUp, ArrowLeftRight, Ban, BookOpen, CheckCircle2, Clock,
  Eye, EyeOff, GitBranch, HelpCircle, Loader2, Maximize2, RefreshCw, Shield,
  Sparkles, Timer, Workflow as JobIcon, XCircle,
} from 'lucide-react';
import type { ComparisonFlowEdge, ComparisonFlowNode, ThreadComparisonFlow } from '~/lib/graphql';
import {
  buildComparisonLayout, formatStepDuration, formatTimerDelta, nodeMeta,
  summarizeComparisonFlow, type LayoutDirection,
} from './comparison-layout';

interface FlowNodeData {
  item: ComparisonFlowNode;
  direction: LayoutDirection;
  dimmed: boolean;
  nowMs: number;
}

interface VisualStyle {
  bg: string;
  border: string;
  dashed?: boolean;
  accent: string;
  badgeBg: string;
  badgeText: string;
  badge: string;
  shadow: string;
  opacity?: number;
}

function styleForNode(item: ComparisonFlowNode): VisualStyle {
  const m = nodeMeta(item);
  const violCount = Number(m.violationCount ?? 0);
  const denyCount = Number(m.denialCount ?? 0);
  const map: Record<string, VisualStyle> = {
    passed: { bg: '#EEFAF2', border: '#1B1B2F', accent: '#2E7D4F', badgeBg: '#A9E6BE', badgeText: '#1B1B2F', badge: 'Matched', shadow: '3px 3px 0 0 #1B1B2F' },
    completed: { bg: '#EEFAF2', border: '#1B1B2F', accent: '#2E7D4F', badgeBg: '#A9E6BE', badgeText: '#1B1B2F', badge: 'Completed', shadow: '3px 3px 0 0 #1B1B2F' },
    hit: { bg: '#EEFAF2', border: '#1B1B2F', accent: '#2E7D4F', badgeBg: '#A9E6BE', badgeText: '#1B1B2F', badge: 'Fired', shadow: '3px 3px 0 0 #1B1B2F' },
    violated: { bg: '#FFF2EB', border: '#1B1B2F', accent: '#C2410C', badgeBg: '#FFB38A', badgeText: '#1B1B2F', badge: violCount > 1 ? `${violCount} violations` : 'Violated', shadow: '3px 3px 0 0 #FF6B6B' },
    failed: { bg: '#FFF1F2', border: '#1B1B2F', accent: '#B42318', badgeBg: '#FFC9C9', badgeText: '#1B1B2F', badge: 'Failed', shadow: '3px 3px 0 0 #FF6B6B' },
    denied: { bg: '#FFF0F0', border: '#1B1B2F', dashed: !item.actual, accent: '#B42318', badgeBg: '#FF8F8F', badgeText: '#1B1B2F', badge: denyCount > 0 ? `Denied ×${denyCount}` : 'Denied', shadow: '3px 3px 0 0 #1B1B2F' },
    unexpected: { bg: '#F6F2FF', border: '#1B1B2F', dashed: true, accent: '#5B21B6', badgeBg: '#C9B6FF', badgeText: '#1B1B2F', badge: 'Unexpected', shadow: '3px 3px 0 0 #1B1B2F' },
    pending_next: { bg: '#FFF9E5', border: '#1B1B2F', dashed: true, accent: '#92400E', badgeBg: '#FFC83D', badgeText: '#1B1B2F', badge: m.nextMode === '$threadify.strict' ? 'Next · STRICT' : 'Next · GUIDED', shadow: '3px 3px 0 0 #FFC83D' },
    timer_pending: { bg: '#EEF6FF', border: '#1B1B2F', accent: '#1D4ED8', badgeBg: '#DCEBFF', badgeText: '#1B1B2F', badge: 'Timer active', shadow: '3px 3px 0 0 #5B9BFF' },
    in_progress: { bg: '#EEF6FF', border: '#1B1B2F', accent: '#1D4ED8', badgeBg: '#DCEBFF', badgeText: '#1B1B2F', badge: 'In progress', shadow: '3px 3px 0 0 #5B9BFF' },
    running: { bg: '#EEF6FF', border: '#1B1B2F', accent: '#1D4ED8', badgeBg: '#DCEBFF', badgeText: '#1B1B2F', badge: 'Running', shadow: '3px 3px 0 0 #5B9BFF' },
    missing: { bg: '#FFFBEB', border: '#1B1B2F', dashed: true, accent: '#B45309', badgeBg: '#FFE7A3', badgeText: '#1B1B2F', badge: 'Missing', shadow: '2px 2px 0 0 #1B1B2F' },
    unpublished: { bg: '#FFFBEB', border: '#1B1B2F', dashed: true, accent: '#B45309', badgeBg: '#FFE7A3', badgeText: '#1B1B2F', badge: 'Draft only', shadow: '2px 2px 0 0 #1B1B2F' },
    timer_cancelled: { bg: '#FBF1DF', border: '#62607A', dashed: true, accent: '#62607A', badgeBg: '#F0E4CC', badgeText: '#4A4A63', badge: 'Cancelled early', shadow: 'none', opacity: 0.78 },
    pending: { bg: '#FFFBF3', border: '#62607A', dashed: true, accent: '#62607A', badgeBg: '#FFE7A3', badgeText: '#1B1B2F', badge: 'Awaiting', shadow: 'none', opacity: 0.85 },
  };
  return map[item.status] ?? { bg: '#FFFBF3', border: '#827E96', dashed: true, accent: '#62607A', badgeBg: '#F0E4CC', badgeText: '#4A4A63', badge: 'Unreached', shadow: 'none', opacity: 0.72 };
}

function StatusGlyph({ status, kind }: { status: string; kind: ComparisonFlowNode['kind'] }) {
  const cls = 'h-3.5 w-3.5 shrink-0';
  if (status === 'passed' || status === 'completed' || status === 'hit') return <CheckCircle2 className={cls} />;
  if (status === 'violated') return <AlertTriangle className={cls} />;
  if (status === 'failed') return <XCircle className={cls} />;
  if (status === 'denied') return <Ban className={cls} />;
  if (status === 'pending_next') return <Sparkles className={cls} />;
  if (status === 'timer_pending' || status === 'timer_cancelled') return <Timer className={cls} />;
  if (status === 'in_progress' || status === 'running') return <Clock className={`${cls} animate-pulse`} />;
  if (status === 'unexpected') return <GitBranch className={cls} />;
  return kind === 'job' ? <JobIcon className={cls} /> : kind === 'rule' ? <Shield className={cls} /> : <Clock className={cls} />;
}

const handles = (dir: LayoutDirection) =>
  dir === 'LR' ? { target: Position.Left, source: Position.Right } : { target: Position.Top, source: Position.Bottom };

const ComparisonNodeCard = memo(function ComparisonNodeCard({ data }: NodeProps<FlowNodeData>) {
  const { item, direction, dimmed, nowMs } = data;
  const m = nodeMeta(item);
  const st = styleForNode(item);
  const pos = handles(direction);
  const cardStyle = {
    background: st.bg,
    border: `${item.kind === 'rule' ? '2px' : '2.5px'} ${st.dashed ? 'dashed' : 'solid'} ${st.border}`,
    boxShadow: st.shadow,
    opacity: dimmed ? 0.3 : st.opacity ?? 1,
  };

  if (item.kind === 'event') {
    return (
      <div style={cardStyle} className="flex h-[56px] w-[196px] cursor-pointer items-center justify-between gap-2 rounded-full px-3.5 text-ink transition-transform hover:-translate-y-0.5">
        <Handle type="target" position={pos.target} className="!h-2 !w-2 !border-ink !bg-cream" />
        <div className="min-w-0 flex-1">
          <div className="truncate font-mono text-xs font-bold" title={item.label}>{item.label}</div>
          <div className="truncate text-[10px] font-semibold text-stone-600">{item.subtitle ?? 'Event'}</div>
        </div>
        <span style={{ background: st.badgeBg, color: st.badgeText }} className="shrink-0 rounded-full border border-ink px-1.5 py-0.5 text-[9px] font-extrabold uppercase">{st.badge}</span>
        <Handle type="source" position={pos.source} className="!h-2 !w-2 !border-ink !bg-cream" />
      </div>
    );
  }

  const duration = item.kind === 'step' ? formatStepDuration(m.startedAt, m.finishedAt) : null;
  const countdown = item.kind === 'rule' && item.status === 'timer_pending' ? formatTimerDelta(m.timerDeadlineAt, nowMs) : null;
  const instanceCount = Number(m.instanceCount ?? 1);
  const retryCount = Number(m.retryCount ?? 0);
  const denialCount = Number(m.denialCount ?? 0);
  const runCount = Number(m.runCount ?? 0);
  const sizeCls = item.kind === 'step' ? 'h-[92px] w-[244px] rounded-xl' : item.kind === 'rule' ? 'h-[86px] w-[238px] rounded-2xl' : 'h-[88px] w-[238px] rounded-xl';
  const handleBg = item.kind === 'rule' ? '!bg-sun' : item.kind === 'job' ? '!bg-grape' : '!bg-white';

  return (
    <div style={cardStyle} className={`flex ${sizeCls} cursor-pointer flex-col justify-between px-3 py-2 text-ink transition-transform hover:-translate-y-0.5`}>
      <Handle type="target" position={pos.target} className={`!h-2.5 !w-2.5 !border-2 !border-ink ${handleBg}`} />
      <div className="flex items-start justify-between gap-1.5">
        <div className="flex min-w-0 items-center gap-1.5" style={{ color: st.accent }}>
          {item.kind === 'job' ? (
            <span className="flex h-5 w-5 shrink-0 items-center justify-center rounded-md border border-ink bg-grape text-ink"><JobIcon className="h-3 w-3" /></span>
          ) : (
            <StatusGlyph status={item.status} kind={item.kind} />
          )}
          <span className={`truncate text-xs ${item.kind === 'rule' ? 'font-extrabold' : 'font-mono font-bold'} text-ink`} title={item.label}>{item.label}</span>
        </div>
        {item.kind === 'step' && instanceCount > 1 && <span className="shrink-0 rounded border border-ink bg-white px-1 text-[9px] font-extrabold">×{instanceCount}</span>}
        {item.kind === 'rule' && m.severity && <span className="shrink-0 rounded border border-ink/50 bg-white px-1 py-0.5 text-[9px] font-extrabold uppercase text-stone-700">{m.severity}</span>}
        {item.kind === 'job' && m.version ? <span className="shrink-0 font-mono text-[10px] font-bold text-stone-500">v{m.version}</span> : null}
      </div>

      <div className="flex items-center justify-between gap-1.5 text-[10px] text-stone-600">
        <span className="truncate">{item.subtitle || (item.kind === 'job' ? 'Hosted job' : 'Step')}</span>
        {item.kind === 'step' && (duration || retryCount > 1) && (
          <span className="flex shrink-0 items-center gap-1 font-mono text-stone-700">
            {duration}
            {retryCount > 1 && <span className="inline-flex items-center gap-0.5 text-orange-700"><RefreshCw className="h-2.5 w-2.5" />{retryCount}</span>}
          </span>
        )}
      </div>

      <div className="flex flex-wrap items-center justify-between gap-1">
        <div className="flex flex-wrap items-center gap-1">
          <span style={{ background: st.badgeBg, color: st.badgeText }} className="inline-flex items-center gap-1 rounded-md border border-ink px-1.5 py-0.5 text-[9px] font-extrabold uppercase">
            {st.badge}
          </span>
          {item.kind === 'step' && !item.expected && item.actual && item.status !== 'unexpected' && (
            <span className="rounded-md border border-ink bg-grape px-1.5 py-0.5 text-[9px] font-extrabold uppercase">Off-spec</span>
          )}
          {item.kind === 'step' && denialCount > 0 && item.status !== 'denied' && (
            <span className="rounded-md border border-ink bg-coral/40 px-1.5 py-0.5 text-[9px] font-extrabold uppercase">{denialCount}× blocked</span>
          )}
        </div>
        {countdown && <span className="rounded-full border border-ink bg-sun px-1.5 py-0.5 font-mono text-[9px] font-bold">{countdown}</span>}
        {item.kind === 'job' && runCount > 0 && <span className="font-mono text-[10px] font-bold text-stone-700">{runCount} {runCount === 1 ? 'run' : 'runs'}</span>}
      </div>
      <Handle type="source" position={pos.source} className={`!h-2.5 !w-2.5 !border-2 !border-ink ${handleBg}`} />
    </div>
  );
});

const NODE_TYPES = { event: ComparisonNodeCard, step: ComparisonNodeCard, rule: ComparisonNodeCard, job: ComparisonNodeCard };

function edgeStyle(e: ComparisonFlowEdge) {
  if (e.kind === 'actual_sequence') {
    const stroke = e.status === 'violated' ? '#FF6B6B' : e.status === 'unexpected' ? '#7C3AED' : '#1B1B2F';
    return { stroke, width: 3, dash: e.status === 'unexpected' ? '6 4' : undefined, bg: '#FFF6E5' };
  }
  const map: Record<string, { stroke: string; width: number; dash?: string; bg: string }> = {
    violated: { stroke: '#DC2626', width: 2.5, bg: '#FFF1F2' },
    denied: { stroke: '#E11D48', width: 2.2, dash: '5 3', bg: '#FFF0F0' },
    pending: { stroke: '#D97706', width: 2.4, dash: '6 4', bg: '#FFF9E5' },
    matched: { stroke: '#2E7D4F', width: 2.2, bg: '#EEFAF2' },
  };
  return map[e.status] ?? { stroke: '#9B96AD', width: 1.6, dash: '5 4', bg: '#FFFBF3' };
}

function ComparisonCanvas({
  flow, selectedService, onNodeSelect, onOpenOmitted, onOpenDenials,
}: {
  flow: ThreadComparisonFlow;
  selectedService?: string | null;
  onNodeSelect: (node: ComparisonFlowNode) => void;
  onOpenOmitted?: () => void;
  onOpenDenials?: () => void;
}) {
  const { fitView } = useReactFlow();
  const [showRules, setShowRules] = useState(true);
  const [showJobs, setShowJobs] = useState(true);
  const [showUnreached, setShowUnreached] = useState(true);
  const [showActualPath, setShowActualPath] = useState(true);
  const [direction, setDirection] = useState<LayoutDirection>('LR');
  const [showLegend, setShowLegend] = useState(false);
  const [nowMs, setNowMs] = useState(() => Date.now());

  const summary = useMemo(() => summarizeComparisonFlow(flow), [flow]);

  useEffect(() => {
    if (summary.pendingTimersCount === 0) return;
    const id = window.setInterval(() => setNowMs(Date.now()), 1000);
    return () => window.clearInterval(id);
  }, [summary.pendingTimersCount]);

  const positioned = useMemo(
    () => buildComparisonLayout(flow, { showRules, showJobs, showUnreached, showActualPath, direction, selectedService }),
    [flow, showRules, showJobs, showUnreached, showActualPath, direction, selectedService],
  );

  const rfNodes: Node<FlowNodeData>[] = useMemo(
    () => positioned.nodes.map(pn => ({
      id: pn.node.id, type: pn.node.kind, position: { x: pn.x, y: pn.y },
      data: { item: pn.node, direction, dimmed: pn.dimmed, nowMs },
    })),
    [positioned.nodes, direction, nowMs],
  );

  const rfEdges: Edge[] = useMemo(
    () => positioned.edges.map(e => {
      const s = edgeStyle(e);
      return {
        id: e.id, source: e.from, target: e.to, type: 'smoothstep', animated: e.animated, label: e.label,
        labelStyle: { fill: '#1B1B2F', fontSize: 10, fontWeight: 700 },
        labelBgStyle: { fill: s.bg, stroke: '#1B1B2F', strokeWidth: 1 },
        labelBgPadding: [5, 2] as [number, number],
        labelBgBorderRadius: 6,
        style: { stroke: s.stroke, strokeWidth: s.width, strokeDasharray: s.dash },
        markerEnd: { type: MarkerType.ArrowClosed, color: s.stroke, width: 16, height: 16 },
      };
    }),
    [positioned.edges],
  );

  useEffect(() => {
    const t = window.setTimeout(() => fitView({ padding: 0.16, duration: 220 }), 30);
    return () => window.clearTimeout(t);
  }, [fitView, direction, showRules, showJobs, showUnreached, showActualPath, flow.threadId]);

  const toggleCls = (active: boolean, activeBg: string) =>
    `inline-flex items-center gap-1 rounded-lg border-2 px-2.5 py-1 font-extrabold transition ${
      active ? `border-ink ${activeBg} text-ink shadow-sm` : 'border-ink/25 bg-white text-stone-500 hover:border-ink'
    }`;

  return (
    <div className="overflow-hidden rounded-2xl border-[3px] border-ink bg-white shadow-md">
      <div className="border-b-2 border-ink bg-cream/70 px-4 py-3 space-y-2.5">
        <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
          <div className="flex flex-wrap items-center gap-2">
            {flow.hasRulebook ? (
              <>
                <span className="inline-flex items-center gap-1.5 rounded-lg border-2 border-ink bg-white px-2.5 py-1 font-extrabold text-ink shadow-sm">
                  <BookOpen className="h-3.5 w-3.5 text-pitch-dark" />
                  {flow.contractName}
                  {flow.contractVersion ? <span className="font-mono text-stone-500">v{flow.contractVersion}</span> : null}
                </span>
                {flow.rulebooks.length > 1 && (
                  <span className="rounded-lg border border-ink/40 bg-white px-2 py-1 font-bold text-stone-700">
                    +{flow.rulebooks.length - 1} imported
                  </span>
                )}
                {flow.rulebooks[0]?.maxDuration && (
                  <span className="inline-flex items-center gap-1 rounded-lg border border-ink/30 bg-white px-2 py-1 font-mono text-[11px] font-semibold text-stone-700">
                    <Clock className="h-3 w-3" /> max {flow.rulebooks[0].maxDuration}
                  </span>
                )}
              </>
            ) : (
              <span className="inline-flex items-center gap-1.5 rounded-lg border-2 border-dashed border-ink/50 bg-white px-2.5 py-1 font-bold text-stone-600">
                <BookOpen className="h-3.5 w-3.5" /> No rulebook attached — showing actual execution flow
              </span>
            )}
          </div>

          <div className="flex flex-wrap items-center gap-1.5">
            {flow.hasRulebook && (
              <button type="button" onClick={() => setShowRules(v => !v)} className={toggleCls(showRules, 'bg-sun')}>
                <Shield className="h-3.5 w-3.5" /> Rules
              </button>
            )}
            {(summary.jobsExpected > 0 || summary.jobsTriggered > 0) && (
              <button type="button" onClick={() => setShowJobs(v => !v)} className={toggleCls(showJobs, 'bg-grape')}>
                <JobIcon className="h-3.5 w-3.5" /> Jobs
              </button>
            )}
            {flow.hasRulebook && (
              <button type="button" onClick={() => setShowUnreached(v => !v)} className={toggleCls(showUnreached, 'bg-white')}>
                {showUnreached ? <Eye className="h-3.5 w-3.5" /> : <EyeOff className="h-3.5 w-3.5" />} Unreached
              </button>
            )}
            <button type="button" onClick={() => setShowActualPath(v => !v)} className={toggleCls(showActualPath, 'bg-green-200')}>
              <GitBranch className="h-3.5 w-3.5" /> Actual path
            </button>
            <button type="button" onClick={() => setDirection(d => (d === 'LR' ? 'TB' : 'LR'))} className="inline-flex items-center gap-1 rounded-lg border-2 border-ink bg-white px-2.5 py-1 font-extrabold text-ink shadow-sm press">
              {direction === 'LR' ? <ArrowLeftRight className="h-3.5 w-3.5" /> : <ArrowDownUp className="h-3.5 w-3.5" />}
              {direction === 'LR' ? 'Horizontal' : 'Vertical'}
            </button>
            <button type="button" onClick={() => fitView({ padding: 0.16, duration: 220 })} aria-label="Fit flow to view" className="rounded-lg border-2 border-ink bg-white p-1.5 text-ink shadow-sm press">
              <Maximize2 className="h-3.5 w-3.5" />
            </button>
            <button type="button" onClick={() => setShowLegend(v => !v)} aria-label="Toggle comparison legend" className={`rounded-lg border-2 p-1.5 ${showLegend ? 'border-ink bg-sun text-ink' : 'border-ink/30 bg-white text-stone-600 hover:border-ink'}`}>
              <HelpCircle className="h-3.5 w-3.5" />
            </button>
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-2 text-xs">
          {flow.hasRulebook && (
            <span className="inline-flex items-center gap-1.5 rounded-full border-2 border-ink bg-green-200 px-2.5 py-0.5 font-extrabold">
              <CheckCircle2 className="h-3.5 w-3.5" /> {summary.matchedSteps}/{summary.expectedSteps} expected steps matched
            </span>
          )}
          {summary.rulesViolated > 0 && (
            <span className="inline-flex items-center gap-1.5 rounded-full border-2 border-ink bg-peach px-2.5 py-0.5 font-extrabold">
              <AlertTriangle className="h-3.5 w-3.5" /> {summary.rulesViolated} {summary.rulesViolated === 1 ? 'rule' : 'rules'} violated
            </span>
          )}
          {summary.failedSteps > 0 && (
            <span className="inline-flex items-center gap-1.5 rounded-full border-2 border-ink bg-red-200 px-2.5 py-0.5 font-extrabold">
              <XCircle className="h-3.5 w-3.5" /> {summary.failedSteps} failed
            </span>
          )}
          {summary.unexpectedSteps > 0 && (
            <span className="inline-flex items-center gap-1.5 rounded-full border-2 border-ink bg-grape px-2.5 py-0.5 font-extrabold">
              <GitBranch className="h-3.5 w-3.5" /> {summary.unexpectedSteps} unexpected
            </span>
          )}
          {summary.denialsCount > 0 && (
            <button type="button" onClick={onOpenDenials} className="inline-flex items-center gap-1.5 rounded-full border-2 border-ink bg-coral/40 px-2.5 py-0.5 font-extrabold hover:bg-coral/60">
              <Ban className="h-3.5 w-3.5" /> {summary.denialsCount} denied
            </button>
          )}
          {summary.pendingNextCount > 0 && (
            <span className="inline-flex items-center gap-1.5 rounded-full border-2 border-ink bg-sun px-2.5 py-0.5 font-extrabold">
              <Sparkles className="h-3.5 w-3.5" /> {summary.pendingNextCount} pending next
            </span>
          )}
          {summary.pendingTimersCount > 0 && (
            <span className="inline-flex items-center gap-1.5 rounded-full border-2 border-ink bg-cloud-light px-2.5 py-0.5 font-extrabold">
              <Timer className="h-3.5 w-3.5" /> {summary.pendingTimersCount} active {summary.pendingTimersCount === 1 ? 'timer' : 'timers'}
            </span>
          )}
          {(summary.jobsExpected > 0 || summary.jobsTriggered > 0) && (
            <span className="inline-flex items-center gap-1.5 rounded-full border-2 border-ink bg-white px-2.5 py-0.5 font-extrabold">
              <JobIcon className="h-3.5 w-3.5" /> {summary.jobsTriggered}/{Math.max(summary.jobsExpected, summary.jobsTriggered)} jobs
              {summary.jobsFailed > 0 ? ` (${summary.jobsFailed} failed)` : ''}
            </span>
          )}
          {summary.omittedCount > 0 && (
            <button type="button" onClick={onOpenOmitted} className="inline-flex items-center gap-1.5 rounded-full border-2 border-ink/50 bg-stone-100 px-2.5 py-0.5 font-bold text-stone-700 hover:border-ink hover:text-ink">
              <EyeOff className="h-3.5 w-3.5" /> {summary.omittedCount} omitted
            </button>
          )}
        </div>

        {showLegend && (
          <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5 rounded-xl border-2 border-ink bg-white px-3.5 py-2 text-[11px] font-bold">
            {[
              ['#EEFAF2', 'border-ink', 'Matched / Passed'],
              ['#FFF2EB', 'border-ink', 'Violated / Failed'],
              ['#FFF0F0', 'border-dashed border-ink', 'Denied'],
              ['#F6F2FF', 'border-dashed border-ink', 'Unexpected'],
              ['#FFF9E5', 'border-dashed border-ink', 'Pending next'],
              ['#EEF6FF', 'border-ink', 'Timer / Running'],
              ['#FFFBF3', 'border-dashed border-stone-400', 'Unreached'],
            ].map(([bg, border, label]) => (
              <span key={label} className="inline-flex items-center gap-1.5">
                <span style={{ background: bg }} className={`h-3 w-3 rounded border-2 ${border}`} /> {label}
              </span>
            ))}
            <span className="inline-flex items-center gap-1.5"><span className="inline-block h-0.5 w-5 bg-ink" /> Actual path</span>
          </div>
        )}
      </div>

      <div className="relative h-[620px] w-full bg-[#FFFBF3]">
        {rfNodes.length === 0 ? (
          <div className="flex h-full flex-col items-center justify-center p-8 text-center">
            <GitBranch className="mb-3 h-10 w-10 text-stone-400" />
            <h3 className="font-display text-xl text-ink">Nothing to display with current filters</h3>
            <p className="mt-1 text-xs text-stone-600">Enable Rules, Jobs, or Unreached branches above to inspect the full flow.</p>
          </div>
        ) : (
          <ReactFlow
            nodes={rfNodes}
            edges={rfEdges}
            nodeTypes={NODE_TYPES}
            onNodeClick={(_, n) => n.data?.item && onNodeSelect(n.data.item)}
            fitView
            fitViewOptions={{ padding: 0.16 }}
            minZoom={0.2}
            maxZoom={1.8}
            proOptions={{ hideAttribution: true }}
          >
            <Background variant={BackgroundVariant.Dots} gap={20} size={1.5} color="#DED0B3" />
            <Controls showInteractive={false} className="!border-2 !border-ink !bg-white !shadow-sm" />
            <MiniMap
              pannable zoomable
              className="!rounded-xl !border-2 !border-ink !bg-cream !shadow-sm"
              nodeColor={n => (n.data as FlowNodeData | undefined)?.item ? styleForNode((n.data as FlowNodeData).item).badgeBg : '#F0E4CC'}
            />
          </ReactFlow>
        )}
      </div>
    </div>
  );
}

export default function ThreadComparisonFlowView(props: {
  flow?: ThreadComparisonFlow;
  isLoading: boolean;
  error?: Error | null;
  selectedService?: string | null;
  onNodeSelect: (node: ComparisonFlowNode) => void;
  onOpenOmitted?: () => void;
  onOpenDenials?: () => void;
}) {
  if (props.isLoading) {
    return (
      <div className="flex h-[520px] flex-col items-center justify-center rounded-2xl border-[3px] border-ink bg-white p-8 shadow-md">
        <Loader2 className="h-10 w-10 animate-spin text-ink" />
        <p className="mt-3 text-sm font-bold text-stone-600">Building rulebook vs. execution comparison flow…</p>
      </div>
    );
  }
  if (props.error) {
    return (
      <div className="rounded-2xl border-[3px] border-ink bg-red-50 p-6 shadow-md">
        <div className="flex items-center gap-2 font-extrabold text-red-800"><AlertTriangle className="h-5 w-5" /> Couldn&apos;t load comparison flow</div>
        <p className="mt-1.5 text-sm text-red-700">{props.error.message}</p>
      </div>
    );
  }
  if (!props.flow) return null;
  return (
    <ReactFlowProvider>
      <ComparisonCanvas
        flow={props.flow}
        selectedService={props.selectedService}
        onNodeSelect={props.onNodeSelect}
        onOpenOmitted={props.onOpenOmitted}
        onOpenDenials={props.onOpenDenials}
      />
    </ReactFlowProvider>
  );
}
