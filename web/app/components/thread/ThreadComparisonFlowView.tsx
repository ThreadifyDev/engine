import { memo, useEffect, useMemo, useState } from 'react';
import ReactFlow, {
  Background,
  BackgroundVariant,
  Controls,
  Handle,
  MarkerType,
  MiniMap,
  Position,
  ReactFlowProvider,
  useReactFlow,
  type Edge,
  type Node,
  type NodeProps,
} from 'reactflow';
import 'reactflow/dist/style.css';
import {
  AlertTriangle,
  ArrowDownUp,
  ArrowLeftRight,
  Ban,
  BookOpen,
  CheckCircle2,
  Clock,
  Eye,
  EyeOff,
  GitBranch,
  HelpCircle,
  Loader2,
  Maximize2,
  RefreshCw,
  Shield,
  Sparkles,
  Timer,
  Workflow,
  XCircle,
} from 'lucide-react';
import type { ComparisonFlowEdge, ComparisonFlowNode, ThreadComparisonFlow } from '~/lib/graphql';
import {
  buildComparisonLayout,
  formatStepDuration,
  formatTimerDelta,
  type LayoutDirection,
} from './comparison-layout';

interface FlowNodeData {
  item: ComparisonFlowNode;
  direction: LayoutDirection;
  dimmed: boolean;
  nowMs: number;
}

interface NodeStyle {
  bg: string;
  border: string;
  dashed?: boolean;
  accent: string;
  badgeBg: string;
  badgeText: string;
  badgeLabel: string;
  shadow: string;
  opacity?: number;
}

function styleForNode(item: ComparisonFlowNode): NodeStyle {
  switch (item.status) {
    case 'passed':
    case 'completed':
    case 'hit':
      return {
        bg: '#EEFAF2',
        border: '#1B1B2F',
        accent: '#2E7D4F',
        badgeBg: '#A9E6BE',
        badgeText: '#1B1B2F',
        badgeLabel: item.kind === 'workflow' ? 'Completed' : item.kind === 'event' ? 'Fired' : 'Matched',
        shadow: '3px 3px 0 0 #1B1B2F',
      };
    case 'violated':
      return {
        bg: '#FFF2EB',
        border: '#1B1B2F',
        accent: '#C2410C',
        badgeBg: '#FFB38A',
        badgeText: '#1B1B2F',
        badgeLabel: item.violationCount > 1 ? `${item.violationCount} violations` : 'Violated',
        shadow: '3px 3px 0 0 #FF6B6B',
      };
    case 'failed':
      return {
        bg: '#FFF1F2',
        border: '#1B1B2F',
        accent: '#B42318',
        badgeBg: '#FFC9C9',
        badgeText: '#1B1B2F',
        badgeLabel: 'Failed',
        shadow: '3px 3px 0 0 #FF6B6B',
      };
    case 'denied':
      return {
        bg: '#FFF0F0',
        border: '#1B1B2F',
        dashed: !item.actual,
        accent: '#B42318',
        badgeBg: '#FF8F8F',
        badgeText: '#1B1B2F',
        badgeLabel: item.denialCount > 0 ? `Denied ×${item.denialCount}` : 'Denied',
        shadow: '3px 3px 0 0 #1B1B2F',
      };
    case 'unexpected':
      return {
        bg: '#F6F2FF',
        border: '#1B1B2F',
        dashed: true,
        accent: '#5B21B6',
        badgeBg: '#C9B6FF',
        badgeText: '#1B1B2F',
        badgeLabel: 'Unexpected',
        shadow: '3px 3px 0 0 #1B1B2F',
      };
    case 'pending_next':
      return {
        bg: '#FFF9E5',
        border: '#1B1B2F',
        dashed: true,
        accent: '#92400E',
        badgeBg: '#FFC83D',
        badgeText: '#1B1B2F',
        badgeLabel: item.nextMode === '$threadify.strict' ? 'Next · STRICT' : 'Next · GUIDED',
        shadow: '3px 3px 0 0 #FFC83D',
      };
    case 'timer_pending':
    case 'in_progress':
    case 'running':
      return {
        bg: '#EEF6FF',
        border: '#1B1B2F',
        accent: '#1D4ED8',
        badgeBg: '#DCEBFF',
        badgeText: '#1B1B2F',
        badgeLabel:
          item.status === 'timer_pending'
            ? 'Timer active'
            : item.status === 'running'
              ? 'Running'
              : 'In progress',
        shadow: '3px 3px 0 0 #5B9BFF',
      };
    case 'missing':
    case 'unpublished':
      return {
        bg: '#FFFBEB',
        border: '#1B1B2F',
        dashed: true,
        accent: '#B45309',
        badgeBg: '#FFE7A3',
        badgeText: '#1B1B2F',
        badgeLabel: item.status === 'missing' ? 'Missing' : 'Draft only',
        shadow: '2px 2px 0 0 #1B1B2F',
      };
    case 'timer_cancelled':
      return {
        bg: '#FBF1DF',
        border: '#62607A',
        dashed: true,
        accent: '#62607A',
        badgeBg: '#F0E4CC',
        badgeText: '#4A4A63',
        badgeLabel: 'Cancelled early',
        shadow: 'none',
        opacity: 0.78,
      };
    case 'pending':
      return {
        bg: '#FFFBF3',
        border: '#62607A',
        dashed: true,
        accent: '#62607A',
        badgeBg: '#FFE7A3',
        badgeText: '#1B1B2F',
        badgeLabel: 'Awaiting',
        shadow: 'none',
        opacity: 0.85,
      };
    default:
      return {
        bg: '#FFFBF3',
        border: '#827E96',
        dashed: true,
        accent: '#62607A',
        badgeBg: '#F0E4CC',
        badgeText: '#4A4A63',
        badgeLabel: 'Unreached',
        shadow: 'none',
        opacity: 0.72,
      };
  }
}

function StatusGlyph({ status, kind }: { status: string; kind: ComparisonFlowNode['kind'] }) {
  const cls = 'h-3.5 w-3.5 shrink-0';
  switch (status) {
    case 'passed':
    case 'completed':
    case 'hit':
      return <CheckCircle2 className={cls} />;
    case 'violated':
      return <AlertTriangle className={cls} />;
    case 'failed':
      return <XCircle className={cls} />;
    case 'denied':
      return <Ban className={cls} />;
    case 'pending_next':
      return <Sparkles className={cls} />;
    case 'timer_pending':
    case 'timer_cancelled':
      return <Timer className={cls} />;
    case 'in_progress':
    case 'running':
      return <Clock className={`${cls} animate-pulse`} />;
    case 'unexpected':
      return <GitBranch className={cls} />;
    default:
      if (kind === 'workflow') return <Workflow className={cls} />;
      if (kind === 'rule') return <Shield className={cls} />;
      return <Clock className={cls} />;
  }
}

function handlePositions(direction: LayoutDirection) {
  return direction === 'LR'
    ? { target: Position.Left, source: Position.Right }
    : { target: Position.Top, source: Position.Bottom };
}

const EventFlowNode = memo(function EventFlowNode({ data }: NodeProps<FlowNodeData>) {
  const { item, direction, dimmed } = data;
  const st = styleForNode(item);
  const pos = handlePositions(direction);
  return (
    <div
      style={{
        background: st.bg,
        border: `2.5px ${st.dashed ? 'dashed' : 'solid'} ${st.border}`,
        boxShadow: st.shadow,
        opacity: dimmed ? 0.35 : st.opacity ?? 1,
      }}
      className="flex h-[56px] w-[196px] items-center justify-between gap-2 rounded-full px-3.5 text-ink transition-transform hover:-translate-y-0.5 cursor-pointer"
    >
      <Handle type="target" position={pos.target} className="!h-2 !w-2 !border-ink !bg-cream" />
      <div className="min-w-0 flex-1">
        <div className="truncate font-mono text-xs font-bold text-ink" title={item.label}>
          {item.label}
        </div>
        <div className="truncate text-[10px] font-semibold text-stone-600">{item.subtitle ?? 'Event'}</div>
      </div>
      <span
        style={{ background: st.badgeBg, color: st.badgeText }}
        className="shrink-0 rounded-full border border-ink px-1.5 py-0.5 text-[9px] font-extrabold uppercase"
      >
        {st.badgeLabel}
      </span>
      <Handle type="source" position={pos.source} className="!h-2 !w-2 !border-ink !bg-cream" />
    </div>
  );
});

const StepFlowNode = memo(function StepFlowNode({ data }: NodeProps<FlowNodeData>) {
  const { item, direction, dimmed } = data;
  const st = styleForNode(item);
  const pos = handlePositions(direction);
  const duration = formatStepDuration(item.startedAt, item.finishedAt);
  const instanceCount = Number(item.metadata?.instanceCount ?? 1);

  return (
    <div
      style={{
        background: st.bg,
        border: `2.5px ${st.dashed ? 'dashed' : 'solid'} ${st.border}`,
        boxShadow: st.shadow,
        opacity: dimmed ? 0.3 : st.opacity ?? 1,
      }}
      className="flex h-[92px] w-[244px] flex-col justify-between rounded-xl px-3 py-2.5 text-ink transition-transform hover:-translate-y-0.5 cursor-pointer"
    >
      <Handle type="target" position={pos.target} className="!h-2.5 !w-2.5 !border-2 !border-ink !bg-white" />
      <div className="flex items-start justify-between gap-1.5">
        <div className="flex min-w-0 items-center gap-1.5" style={{ color: st.accent }}>
          <StatusGlyph status={item.status} kind="step" />
          <span className="truncate font-mono text-xs font-bold text-ink" title={item.label}>
            {item.label}
          </span>
        </div>
        {instanceCount > 1 && (
          <span className="shrink-0 rounded border border-ink bg-white px-1 py-0.2 text-[9px] font-extrabold text-ink">
            ×{instanceCount}
          </span>
        )}
      </div>

      <div className="flex items-center justify-between gap-1.5 text-[10px] text-stone-600">
        <span className="truncate">{item.actorService || item.subtitle || (item.expected ? 'Declared step' : 'Step')}</span>
        <div className="flex shrink-0 items-center gap-1 font-mono">
          {duration && <span className="text-stone-700">{duration}</span>}
          {item.retryCount > 1 && (
            <span className="inline-flex items-center gap-0.5 text-orange-700" title={`${item.retryCount} attempts`}>
              <RefreshCw className="h-2.5 w-2.5" />
              {item.retryCount}
            </span>
          )}
        </div>
      </div>

      <div className="flex flex-wrap items-center gap-1">
        <span
          style={{ background: st.badgeBg, color: st.badgeText }}
          className="rounded-md border border-ink px-1.5 py-0.5 text-[9px] font-extrabold uppercase tracking-wide"
        >
          {st.badgeLabel}
        </span>
        {!item.expected && item.actual && item.status !== 'unexpected' && (
          <span className="rounded-md border border-ink bg-grape px-1.5 py-0.5 text-[9px] font-extrabold uppercase text-ink">
            Off-spec
          </span>
        )}
        {item.denialCount > 0 && item.status !== 'denied' && (
          <span className="rounded-md border border-ink bg-coral/40 px-1.5 py-0.5 text-[9px] font-extrabold uppercase text-ink">
            {item.denialCount}× blocked
          </span>
        )}
      </div>
      <Handle type="source" position={pos.source} className="!h-2.5 !w-2.5 !border-2 !border-ink !bg-white" />
    </div>
  );
});

const RuleFlowNode = memo(function RuleFlowNode({ data }: NodeProps<FlowNodeData>) {
  const { item, direction, dimmed, nowMs } = data;
  const st = styleForNode(item);
  const pos = handlePositions(direction);
  const countdown = item.status === 'timer_pending' ? formatTimerDelta(item.timerDeadlineAt, nowMs) : null;

  return (
    <div
      style={{
        background: st.bg,
        border: `2px ${st.dashed ? 'dashed' : 'solid'} ${st.border}`,
        boxShadow: st.shadow,
        opacity: dimmed ? 0.35 : st.opacity ?? 1,
      }}
      className="flex h-[86px] w-[238px] flex-col justify-between rounded-2xl px-3 py-2 text-ink transition-transform hover:-translate-y-0.5 cursor-pointer"
    >
      <Handle type="target" position={pos.target} className="!h-2 !w-2 !border-ink !bg-sun" />
      <div className="flex items-start justify-between gap-1.5">
        <div className="flex min-w-0 items-center gap-1.5" style={{ color: st.accent }}>
          <Shield className="h-3.5 w-3.5 shrink-0" />
          <span className="truncate text-xs font-extrabold text-ink" title={item.label}>
            {item.label}
          </span>
        </div>
        {item.severity && (
          <span className="shrink-0 rounded border border-ink/50 bg-white px-1 py-0.5 text-[9px] font-extrabold uppercase text-stone-700">
            {item.severity}
          </span>
        )}
      </div>

      <div className="truncate text-[10px] font-semibold text-stone-600" title={item.subtitle}>
        {item.subtitle}
      </div>

      <div className="flex items-center justify-between gap-1">
        <span
          style={{ background: st.badgeBg, color: st.badgeText }}
          className="inline-flex items-center gap-1 rounded-md border border-ink px-1.5 py-0.5 text-[9px] font-extrabold uppercase tracking-wide"
        >
          <StatusGlyph status={item.status} kind="rule" />
          {st.badgeLabel}
        </span>
        {countdown && (
          <span className="rounded-full border border-ink bg-sun px-1.5 py-0.5 font-mono text-[9px] font-bold text-ink">
            {countdown}
          </span>
        )}
      </div>
      <Handle type="source" position={pos.source} className="!h-2 !w-2 !border-ink !bg-sun" />
    </div>
  );
});

const WorkflowFlowNode = memo(function WorkflowFlowNode({ data }: NodeProps<FlowNodeData>) {
  const { item, direction, dimmed } = data;
  const st = styleForNode(item);
  const pos = handlePositions(direction);

  return (
    <div
      style={{
        background: st.bg,
        border: `2.5px ${st.dashed ? 'dashed' : 'solid'} ${st.border}`,
        boxShadow: st.shadow,
        opacity: dimmed ? 0.35 : st.opacity ?? 1,
      }}
      className="flex h-[88px] w-[238px] flex-col justify-between rounded-xl px-3 py-2 text-ink transition-transform hover:-translate-y-0.5 cursor-pointer"
    >
      <Handle type="target" position={pos.target} className="!h-2.5 !w-2.5 !border-2 !border-ink !bg-grape" />
      <div className="flex items-center justify-between gap-1.5">
        <div className="flex min-w-0 items-center gap-1.5 text-ink">
          <span className="flex h-5 w-5 shrink-0 items-center justify-center rounded-md border border-ink bg-grape">
            <Workflow className="h-3 w-3 text-ink" />
          </span>
          <span className="truncate font-mono text-xs font-bold" title={item.label}>
            {item.label}
          </span>
        </div>
        {item.rulebookVersion ? (
          <span className="shrink-0 font-mono text-[10px] font-bold text-stone-500">v{item.rulebookVersion}</span>
        ) : null}
      </div>

      <div className="truncate text-[10px] font-semibold text-stone-600">
        {item.subtitle || 'Hosted workflow'}
      </div>

      <div className="flex items-center justify-between gap-1">
        <span
          style={{ background: st.badgeBg, color: st.badgeText }}
          className="inline-flex items-center gap-1 rounded-md border border-ink px-1.5 py-0.5 text-[9px] font-extrabold uppercase tracking-wide"
        >
          <StatusGlyph status={item.status} kind="workflow" />
          {st.badgeLabel}
        </span>
        {item.runCount > 0 && (
          <span className="font-mono text-[10px] font-bold text-stone-700">
            {item.runCount} {item.runCount === 1 ? 'run' : 'runs'}
          </span>
        )}
      </div>
      <Handle type="source" position={pos.source} className="!h-2.5 !w-2.5 !border-2 !border-ink !bg-grape" />
    </div>
  );
});

const NODE_TYPES = {
  event: EventFlowNode,
  step: StepFlowNode,
  rule: RuleFlowNode,
  workflow: WorkflowFlowNode,
};

function styleForEdge(edge: ComparisonFlowEdge) {
  if (edge.kind === 'actual_sequence') {
    const color =
      edge.status === 'violated'
        ? '#FF6B6B'
        : edge.status === 'unexpected'
          ? '#7C3AED'
          : '#1B1B2F';
    return {
      stroke: color,
      strokeWidth: 3,
      strokeDasharray: edge.status === 'unexpected' ? '6 4' : undefined,
      labelBg: '#FFF6E5',
    };
  }
  switch (edge.status) {
    case 'violated':
      return { stroke: '#DC2626', strokeWidth: 2.5, strokeDasharray: undefined, labelBg: '#FFF1F2' };
    case 'denied':
      return { stroke: '#E11D48', strokeWidth: 2.2, strokeDasharray: '5 3', labelBg: '#FFF0F0' };
    case 'pending':
      return { stroke: '#D97706', strokeWidth: 2.4, strokeDasharray: '6 4', labelBg: '#FFF9E5' };
    case 'matched':
      return { stroke: '#2E7D4F', strokeWidth: 2.2, strokeDasharray: undefined, labelBg: '#EEFAF2' };
    default:
      return { stroke: '#9B96AD', strokeWidth: 1.6, strokeDasharray: '5 4', labelBg: '#FFFBF3' };
  }
}

export interface ThreadComparisonFlowViewProps {
  flow?: ThreadComparisonFlow;
  isLoading: boolean;
  error?: Error | null;
  selectedService?: string | null;
  onNodeSelect: (node: ComparisonFlowNode) => void;
  onOpenOmitted?: () => void;
  onOpenDenials?: () => void;
}

function ComparisonCanvas({
  flow,
  selectedService,
  onNodeSelect,
  onOpenOmitted,
  onOpenDenials,
}: {
  flow: ThreadComparisonFlow;
  selectedService?: string | null;
  onNodeSelect: (node: ComparisonFlowNode) => void;
  onOpenOmitted?: () => void;
  onOpenDenials?: () => void;
}) {
  const { fitView } = useReactFlow();
  const [showRules, setShowRules] = useState(true);
  const [showWorkflows, setShowWorkflows] = useState(true);
  const [showUnreached, setShowUnreached] = useState(true);
  const [showActualPath, setShowActualPath] = useState(true);
  const [direction, setDirection] = useState<LayoutDirection>('LR');
  const [showLegend, setShowLegend] = useState(false);
  const [nowMs, setNowMs] = useState(() => Date.now());

  // Tick every second only when there's an active pending `after` timer.
  const hasPendingTimer = flow.summary.pendingTimersCount > 0;
  useEffect(() => {
    if (!hasPendingTimer) return;
    const timer = window.setInterval(() => setNowMs(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [hasPendingTimer]);

  const positioned = useMemo(
    () =>
      buildComparisonLayout(flow, {
        showRules,
        showWorkflows,
        showUnreached,
        showActualPath,
        direction,
        selectedService,
      }),
    [flow, showRules, showWorkflows, showUnreached, showActualPath, direction, selectedService],
  );

  const rfNodes: Node<FlowNodeData>[] = useMemo(
    () =>
      positioned.nodes.map(pn => ({
        id: pn.node.id,
        type: pn.node.kind,
        position: { x: pn.x, y: pn.y },
        data: {
          item: pn.node,
          direction,
          dimmed: pn.dimmed,
          nowMs,
        },
        draggable: true,
        selectable: true,
      })),
    [positioned.nodes, direction, nowMs],
  );

  const rfEdges: Edge[] = useMemo(
    () =>
      positioned.edges.map(edge => {
        const st = styleForEdge(edge);
        return {
          id: edge.id,
          source: edge.from,
          target: edge.to,
          type: 'smoothstep',
          animated: edge.animated,
          label: edge.label,
          labelStyle: {
            fill: '#1B1B2F',
            fontSize: 10,
            fontWeight: 700,
            fontFamily: '"Nunito Variable", Nunito, sans-serif',
          },
          labelBgStyle: {
            fill: st.labelBg,
            stroke: '#1B1B2F',
            strokeWidth: 1,
          },
          labelBgPadding: [5, 2] as [number, number],
          labelBgBorderRadius: 6,
          style: {
            stroke: st.stroke,
            strokeWidth: st.strokeWidth,
            strokeDasharray: st.strokeDasharray,
          },
          markerEnd: {
            type: MarkerType.ArrowClosed,
            color: st.stroke,
            width: 16,
            height: 16,
          },
        };
      }),
    [positioned.edges],
  );

  useEffect(() => {
    const id = window.setTimeout(() => {
      fitView({ padding: 0.16, duration: 220 });
    }, 30);
    return () => window.clearTimeout(id);
  }, [fitView, direction, showRules, showWorkflows, showUnreached, showActualPath, flow.threadId]);

  const { summary } = flow;

  return (
    <div className="overflow-hidden rounded-2xl border-[3px] border-ink bg-white shadow-md">
      {/* Top Rulebook + Summary Bar */}
      <div className="border-b-2 border-ink bg-cream/70 px-4 py-3 space-y-2.5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2 text-xs">
            {flow.hasRulebook ? (
              <>
                <span className="inline-flex items-center gap-1.5 rounded-lg border-2 border-ink bg-white px-2.5 py-1 font-extrabold text-ink shadow-sm">
                  <BookOpen className="h-3.5 w-3.5 text-pitch-dark" />
                  {flow.contractName}
                  {flow.contractVersion ? <span className="font-mono text-stone-500">v{flow.contractVersion}</span> : null}
                </span>
                {flow.rulebooks.length > 1 && (
                  <span className="rounded-lg border border-ink/40 bg-white px-2 py-1 font-bold text-stone-700">
                    +{flow.rulebooks.length - 1} imported {flow.rulebooks.length - 1 === 1 ? 'rulebook' : 'rulebooks'}
                  </span>
                )}
                {flow.rulebooks[0]?.maxDuration && (
                  <span className="inline-flex items-center gap-1 rounded-lg border border-ink/30 bg-white px-2 py-1 font-mono text-[11px] font-semibold text-stone-700">
                    <Clock className="h-3 w-3" />
                    max {flow.rulebooks[0].maxDuration}
                  </span>
                )}
              </>
            ) : (
              <span className="inline-flex items-center gap-1.5 rounded-lg border-2 border-dashed border-ink/50 bg-white px-2.5 py-1 font-bold text-stone-600">
                <BookOpen className="h-3.5 w-3.5" />
                No rulebook attached — showing actual thread execution flow
              </span>
            )}
          </div>

          {/* Layer & Layout Controls */}
          <div className="flex flex-wrap items-center gap-1.5 text-xs">
            {flow.hasRulebook && (
              <button
                type="button"
                onClick={() => setShowRules(v => !v)}
                className={`inline-flex items-center gap-1 rounded-lg border-2 px-2.5 py-1 font-extrabold transition ${
                  showRules
                    ? 'border-ink bg-sun text-ink shadow-sm'
                    : 'border-ink/25 bg-white text-stone-500 hover:border-ink'
                }`}
                title="Toggle rule nodes (hiding rules contracts transitions directly step-to-step)"
              >
                <Shield className="h-3.5 w-3.5" />
                Rules
              </button>
            )}
            {(summary.workflowsExpected > 0 || summary.workflowsTriggered > 0) && (
              <button
                type="button"
                onClick={() => setShowWorkflows(v => !v)}
                className={`inline-flex items-center gap-1 rounded-lg border-2 px-2.5 py-1 font-extrabold transition ${
                  showWorkflows
                    ? 'border-ink bg-grape text-ink shadow-sm'
                    : 'border-ink/25 bg-white text-stone-500 hover:border-ink'
                }`}
              >
                <Workflow className="h-3.5 w-3.5" />
                Workflows
              </button>
            )}
            {flow.hasRulebook && (
              <button
                type="button"
                onClick={() => setShowUnreached(v => !v)}
                className={`inline-flex items-center gap-1 rounded-lg border-2 px-2.5 py-1 font-extrabold transition ${
                  showUnreached
                    ? 'border-ink bg-white text-ink shadow-sm'
                    : 'border-ink/25 bg-stone-100 text-stone-500 hover:border-ink'
                }`}
                title="Show or hide unreached expected branches"
              >
                {showUnreached ? <Eye className="h-3.5 w-3.5" /> : <EyeOff className="h-3.5 w-3.5" />}
                Unreached
              </button>
            )}
            <button
              type="button"
              onClick={() => setShowActualPath(v => !v)}
              className={`inline-flex items-center gap-1 rounded-lg border-2 px-2.5 py-1 font-extrabold transition ${
                showActualPath
                  ? 'border-ink bg-green-200 text-ink shadow-sm'
                  : 'border-ink/25 bg-white text-stone-500 hover:border-ink'
              }`}
              title="Toggle chronological actual execution path"
            >
              <GitBranch className="h-3.5 w-3.5" />
              Actual path
            </button>
            <button
              type="button"
              onClick={() => setDirection(d => (d === 'LR' ? 'TB' : 'LR'))}
              className="inline-flex items-center gap-1 rounded-lg border-2 border-ink bg-white px-2.5 py-1 font-extrabold text-ink shadow-sm press"
              title="Switch flow orientation"
            >
              {direction === 'LR' ? <ArrowLeftRight className="h-3.5 w-3.5" /> : <ArrowDownUp className="h-3.5 w-3.5" />}
              {direction === 'LR' ? 'Horizontal' : 'Vertical'}
            </button>
            <button
              type="button"
              onClick={() => fitView({ padding: 0.16, duration: 220 })}
              className="inline-flex items-center justify-center rounded-lg border-2 border-ink bg-white p-1.5 text-ink shadow-sm press"
              title="Fit flow to view"
              aria-label="Fit flow to view"
            >
              <Maximize2 className="h-3.5 w-3.5" />
            </button>
            <button
              type="button"
              onClick={() => setShowLegend(v => !v)}
              className={`inline-flex items-center justify-center rounded-lg border-2 p-1.5 transition ${
                showLegend ? 'border-ink bg-sun text-ink' : 'border-ink/30 bg-white text-stone-600 hover:border-ink'
              }`}
              title="Toggle comparison legend"
              aria-label="Toggle comparison legend"
            >
              <HelpCircle className="h-3.5 w-3.5" />
            </button>
          </div>
        </div>

        {/* Summary Metrics Strip */}
        <div className="flex flex-wrap items-center gap-2 text-xs">
          {flow.hasRulebook && (
            <span className="inline-flex items-center gap-1.5 rounded-full border-2 border-ink bg-green-200 px-2.5 py-0.5 font-extrabold text-ink">
              <CheckCircle2 className="h-3.5 w-3.5" />
              {summary.matchedSteps}/{summary.expectedSteps} expected steps matched
            </span>
          )}
          {(summary.violatedSteps > 0 || summary.rulesViolated > 0) && (
            <span className="inline-flex items-center gap-1.5 rounded-full border-2 border-ink bg-peach px-2.5 py-0.5 font-extrabold text-ink">
              <AlertTriangle className="h-3.5 w-3.5" />
              {summary.rulesViolated} {summary.rulesViolated === 1 ? 'rule' : 'rules'} violated
            </span>
          )}
          {summary.failedSteps > 0 && (
            <span className="inline-flex items-center gap-1.5 rounded-full border-2 border-ink bg-red-200 px-2.5 py-0.5 font-extrabold text-ink">
              <XCircle className="h-3.5 w-3.5" />
              {summary.failedSteps} failed {summary.failedSteps === 1 ? 'step' : 'steps'}
            </span>
          )}
          {summary.unexpectedSteps > 0 && (
            <span className="inline-flex items-center gap-1.5 rounded-full border-2 border-ink bg-grape px-2.5 py-0.5 font-extrabold text-ink">
              <GitBranch className="h-3.5 w-3.5" />
              {summary.unexpectedSteps} unexpected {summary.unexpectedSteps === 1 ? 'step' : 'steps'}
            </span>
          )}
          {summary.denialsCount > 0 && (
            <button
              type="button"
              onClick={onOpenDenials}
              className="inline-flex items-center gap-1.5 rounded-full border-2 border-ink bg-coral/40 px-2.5 py-0.5 font-extrabold text-ink hover:bg-coral/60"
            >
              <Ban className="h-3.5 w-3.5" />
              {summary.denialsCount} denied {summary.denialsCount === 1 ? 'attempt' : 'attempts'}
            </button>
          )}
          {summary.pendingNextCount > 0 && (
            <span className="inline-flex items-center gap-1.5 rounded-full border-2 border-ink bg-sun px-2.5 py-0.5 font-extrabold text-ink">
              <Sparkles className="h-3.5 w-3.5" />
              {summary.pendingNextCount} pending next {summary.pendingNextCount === 1 ? 'step' : 'steps'}
            </span>
          )}
          {summary.pendingTimersCount > 0 && (
            <span className="inline-flex items-center gap-1.5 rounded-full border-2 border-ink bg-cloud-light px-2.5 py-0.5 font-extrabold text-ink">
              <Timer className="h-3.5 w-3.5" />
              {summary.pendingTimersCount} active {summary.pendingTimersCount === 1 ? 'timer' : 'timers'}
            </span>
          )}
          {(summary.workflowsExpected > 0 || summary.workflowsTriggered > 0) && (
            <span className="inline-flex items-center gap-1.5 rounded-full border-2 border-ink bg-white px-2.5 py-0.5 font-extrabold text-ink">
              <Workflow className="h-3.5 w-3.5" />
              {summary.workflowsTriggered}/{Math.max(summary.workflowsExpected, summary.workflowsTriggered)} workflows triggered
              {summary.workflowsFailed > 0 ? ` (${summary.workflowsFailed} failed)` : ''}
            </span>
          )}
          {summary.omittedCount > 0 && (
            <button
              type="button"
              onClick={onOpenOmitted}
              className="inline-flex items-center gap-1.5 rounded-full border-2 border-ink/50 bg-stone-100 px-2.5 py-0.5 font-bold text-stone-700 hover:border-ink hover:text-ink"
            >
              <EyeOff className="h-3.5 w-3.5" />
              {summary.omittedCount} omitted {summary.omittedCount === 1 ? 'step' : 'steps'}
            </button>
          )}
        </div>

        {/* Collapsible Legend */}
        {showLegend && (
          <div className="flex flex-wrap items-center gap-x-4 gap-y-2 rounded-xl border-2 border-ink bg-white px-3.5 py-2.5 text-[11px] font-bold text-ink">
            <span className="inline-flex items-center gap-1.5">
              <span className="h-3 w-3 rounded border-2 border-ink bg-[#EEFAF2]" /> Matched / Passed
            </span>
            <span className="inline-flex items-center gap-1.5">
              <span className="h-3 w-3 rounded border-2 border-ink bg-[#FFF2EB]" /> Violated / Failed
            </span>
            <span className="inline-flex items-center gap-1.5">
              <span className="h-3 w-3 rounded border-2 border-dashed border-ink bg-[#FFF0F0]" /> Denied attempt
            </span>
            <span className="inline-flex items-center gap-1.5">
              <span className="h-3 w-3 rounded border-2 border-dashed border-ink bg-[#F6F2FF]" /> Unexpected (off-spec)
            </span>
            <span className="inline-flex items-center gap-1.5">
              <span className="h-3 w-3 rounded border-2 border-dashed border-ink bg-[#FFF9E5]" /> Pending next step
            </span>
            <span className="inline-flex items-center gap-1.5">
              <span className="h-3 w-3 rounded border-2 border-ink bg-[#EEF6FF]" /> Active timer / Running
            </span>
            <span className="inline-flex items-center gap-1.5">
              <span className="h-3 w-3 rounded border-2 border-dashed border-stone-400 bg-[#FFFBF3]" /> Expected · unreached
            </span>
            <span className="inline-flex items-center gap-1.5">
              <span className="inline-block h-0.5 w-5 bg-ink" /> Actual execution path
            </span>
          </div>
        )}
      </div>

      {/* Interactive Flow Canvas */}
      <div className="relative h-[620px] w-full bg-[#FFFBF3]">
        {rfNodes.length === 0 ? (
          <div className="flex h-full flex-col items-center justify-center p-8 text-center">
            <GitBranch className="mb-3 h-10 w-10 text-stone-400" />
            <h3 className="font-display text-xl text-ink">Nothing to display with current filters</h3>
            <p className="mt-1 max-w-md text-xs text-stone-600">
              Enable Rules, Workflows, or Unreached branches above to see the full expected-vs-actual comparison flow.
            </p>
          </div>
        ) : (
          <ReactFlow
            nodes={rfNodes}
            edges={rfEdges}
            nodeTypes={NODE_TYPES}
            onNodeClick={(_, rfNode) => {
              const item = rfNode.data?.item;
              if (item) onNodeSelect(item);
            }}
            fitView
            fitViewOptions={{ padding: 0.16 }}
            minZoom={0.2}
            maxZoom={1.8}
            proOptions={{ hideAttribution: true }}
          >
            <Background variant={BackgroundVariant.Dots} gap={20} size={1.5} color="#DED0B3" />
            <Controls showInteractive={false} className="!border-2 !border-ink !bg-white !shadow-sm" />
            <MiniMap
              pannable
              zoomable
              className="!rounded-xl !border-2 !border-ink !bg-cream !shadow-sm"
              nodeColor={n => {
                const item = (n.data as FlowNodeData | undefined)?.item;
                if (!item) return '#F0E4CC';
                return styleForNode(item).badgeBg;
              }}
            />
          </ReactFlow>
        )}
      </div>
    </div>
  );
}

export default function ThreadComparisonFlowView({
  flow,
  isLoading,
  error,
  selectedService,
  onNodeSelect,
  onOpenOmitted,
  onOpenDenials,
}: ThreadComparisonFlowViewProps) {
  if (isLoading) {
    return (
      <div className="flex h-[520px] flex-col items-center justify-center rounded-2xl border-[3px] border-ink bg-white p-8 shadow-md">
        <Loader2 className="h-10 w-10 animate-spin text-ink" />
        <p className="mt-3 text-sm font-bold text-stone-600">Building rulebook vs. execution comparison flow…</p>
      </div>
    );
  }

  if (error) {
    return (
      <div className="rounded-2xl border-[3px] border-ink bg-red-50 p-6 shadow-md">
        <div className="flex items-center gap-2 font-extrabold text-red-800">
          <AlertTriangle className="h-5 w-5" />
          Couldn&apos;t load comparison flow
        </div>
        <p className="mt-1.5 text-sm text-red-700">{error.message}</p>
      </div>
    );
  }

  if (!flow) {
    return null;
  }

  return (
    <ReactFlowProvider>
      <ComparisonCanvas
        flow={flow}
        selectedService={selectedService}
        onNodeSelect={onNodeSelect}
        onOpenOmitted={onOpenOmitted}
        onOpenDenials={onOpenDenials}
      />
    </ReactFlowProvider>
  );
}
