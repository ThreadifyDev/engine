import { useId, useState } from 'react';
import { CheckCircle2, ChevronRight, MinusCircle, XCircle } from 'lucide-react';
import type { StepStateInfo } from '~/lib/graphql';
import { previousStepTree, type PreviousNode, type PreviousRow } from './thread-panel';

type OpenStep = (step: StepStateInfo) => void;
type Group = Extract<PreviousNode, { children: PreviousNode[] }>;

function groupLabel({ op, children }: Group) {
  if (op === 'and') return children.length === 2 ? 'Both are required' : 'All are required';
  if (children.every(child => 'name' in child && child.condition === 'succeeded')) return 'Only one needs to succeed';
  if (children.every(child => 'name' in child && child.condition === 'has')) return 'Only one needs to be recorded';
  return 'Only one condition needs to be met';
}

function groupOutcome({ op, children, result }: Group, topLevel: boolean) {
  if (result === undefined) return 'Not checked';
  if (op === 'and' && topLevel) {
    if (!result) return 'Not all requirements met';
    return children.length === 2 ? 'Both requirements met' : `All ${children.length} requirements met`;
  }
  if (!result) return 'Not met';
  if (op === 'or') {
    const match = children.find(child => child.result);
    if (match && 'name' in match) return `Met by ${match.name}`;
  }
  return 'Met';
}

function StepGroup({ title, group, nodes, onOpenStep }: {
  title?: string; group?: Group; nodes: PreviousNode[]; onOpenStep?: OpenStep;
}) {
  const [expanded, setExpanded] = useState(true);
  const id = useId();
  const toggle = (
    <button
      type="button"
      aria-expanded={expanded}
      aria-controls={id}
      onClick={() => setExpanded(open => !open)}
      className={`flex min-h-10 w-full items-center gap-2 rounded text-left text-ink hover:bg-gray-50 focus-visible:ring-2 focus-visible:ring-cloud-dark ${title ? '' : 'px-2.5'}`}
    >
      <ChevronRight aria-hidden="true" className={`h-4 w-4 shrink-0 transition-transform ${expanded ? 'rotate-90' : ''}`} />
      <span className="flex min-w-0 flex-1 flex-wrap items-center justify-between gap-x-2 gap-y-1 py-1.5 [overflow-wrap:anywhere]">
        <span className="font-bold">
          {title}
          {group && (!title || group.op === 'or') && (
            <span className="block text-sm">{groupLabel(group)}</span>
          )}
        </span>
        {group && (
          <span className={`text-xs font-bold ${group.result === undefined ? 'text-gray-500' : group.result ? 'text-green-700' : 'text-red-700'}`}>
            {groupOutcome(group, !!title)}
          </span>
        )}
      </span>
    </button>
  );
  return (
    <div className={title ? 'min-w-0' : 'min-w-0 rounded-md border border-gray-200'}>
      {title ? <h5>{toggle}</h5> : toggle}
      <div id={id} hidden={!expanded} className={`space-y-2 ${title ? 'pt-1' : 'px-2 pb-2'}`}>
        {nodes.map((node, i) => 'children' in node
          ? <StepGroup key={i} group={node} nodes={node.children} onOpenStep={onOpenStep} />
          : <StepRow key={i} node={node} onOpenStep={onOpenStep} />)}
      </div>
    </div>
  );
}

function StepRow({ node, onOpenStep }: { node: PreviousRow; onOpenStep?: OpenStep }) {
  const { name, target, keyLabel, status, condition, unevaluated } = node;
  const passed = node.result ?? (status === 'success' || (condition === 'has' && status !== 'missing'));
  let detail = status === 'success' ? 'Succeeded' : status;
  if (unevaluated) {
    detail = 'Not checked';
  } else if (condition === 'has' && passed) {
    detail = status === 'success' ? 'Recorded' : `Recorded · ${status}`;
  } else if (status === 'skipped') {
    detail = 'Step skipped';
  }

  return (
    <button
      type="button"
      disabled={!target || !onOpenStep}
      onClick={() => target && onOpenStep?.(target)}
      className={`flex w-full items-center gap-2 rounded px-2.5 py-2 text-left text-sm font-semibold transition-colors enabled:hover:bg-sun-light focus-visible:ring-2 focus-visible:ring-cloud-dark ${
        unevaluated ? 'bg-gray-50 text-gray-500' : 'bg-gray-100 text-ink'
      }`}
    >
      {condition && (unevaluated
        ? <MinusCircle aria-hidden="true" className="h-4 w-4 shrink-0" />
        : passed
          ? <CheckCircle2 aria-label="Check returned true" className="h-4 w-4 shrink-0 text-green-700" />
          : <XCircle aria-label="Check returned false" className="h-4 w-4 shrink-0 text-red-700" />)}
      <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">
        <span>{name}</span>
        {keyLabel && <code className="block text-xs font-normal text-gray-600">{keyLabel}</code>}
      </span>
      {condition && (
        <span className="max-w-[42%] text-right text-xs font-normal text-gray-600 first-letter:uppercase [overflow-wrap:anywhere]" title={`require.${condition}(${JSON.stringify(name)})`}>
          {detail}
        </span>
      )}
      {target && onOpenStep && <ChevronRight className="h-4 w-4 shrink-0" />}
    </button>
  );
}

export function PreviousSteps({ step, steps, onOpenStep }: {
  step: StepStateInfo; steps: StepStateInfo[]; onOpenStep?: OpenStep;
}) {
  const nodes = previousStepTree(step, steps);
  if (!nodes.length) return null;
  // A single expression belongs to the section itself. Avoid two toggles
  // that would collapse exactly the same steps.
  const root = nodes.length === 1 && 'children' in nodes[0] ? nodes[0] : undefined;
  const title = nodes.some(node => 'children' in node) ? 'Previous Steps'
    : nodes.length === 1 ? 'Previous Step'
    : step.requiredSteps?.length ? `Previous Steps (${nodes.length})`
    : 'Previous Step · Choose an occurrence';
  return (
    <StepGroup key={JSON.stringify([step.threadId, step.stepName, step.idempotencyKey])}
      title={title} group={root} nodes={root?.children ?? nodes} onOpenStep={onOpenStep} />
  );
}
