import type { DependencyExpression, StepStateInfo } from '~/lib/graphql';

export type ThreadPanel =
  | { sidebar: 'step' | 'step-history' | 'step-validations' | 'step-violations'; step: StepStateInfo }
  | { sidebar: 'validations' | 'participants' | 'comparison-omitted' | 'comparison-denials' }
  | { sidebar: 'comparison-node'; node: string };

// Keep the occurrence stable when a retry replaces latestStepID.
export function panelParams(search: URLSearchParams, panel: ThreadPanel | null) {
  const params = new URLSearchParams(search);
  for (const key of ['sidebar', 'step', 'stepKey', 'node', 'notification']) params.delete(key);
  if (!panel) return params;
  params.set('sidebar', panel.sidebar);
  if ('step' in panel) {
    params.set('step', panel.step.stepName);
    params.set('stepKey', panel.step.idempotencyKey);
  }
  if ('node' in panel) params.set('node', panel.node);
  return params;
}

export function readPanel(params: URLSearchParams, steps: StepStateInfo[]): ThreadPanel | null {
  const sidebar = params.get('sidebar');
  switch (sidebar) {
    case 'step':
    case 'step-history':
    case 'step-validations':
    case 'step-violations': {
      const name = params.get('step');
      const key = params.get('stepKey');
      const step = steps.find(s => s.stepName === name && s.idempotencyKey === key);
      return step ? { sidebar, step } : null;
    }
    case 'participants':
    case 'validations':
    case 'comparison-omitted':
    case 'comparison-denials':
      return { sidebar };
    case 'comparison-node': {
      const node = params.get('node');
      return node ? { sidebar, node } : null;
    }
    default:
      return null;
  }
}

export function previousStepLinks(step: StepStateInfo, steps: StepStateInfo[]) {
  const matches = steps.filter(candidate =>
    candidate.stepName === step.previousStep &&
    (candidate.stepName !== step.stepName || candidate.idempotencyKey !== step.idempotencyKey)
  );
  // Older archives retain only a name. Offer all matching occurrences instead
  // of guessing from timestamps, which can overlap or be out of order.
  const targets = step.previousStepKey
    ? matches.filter(candidate => candidate.stepName + ':' + candidate.idempotencyKey === step.previousStepKey)
    : matches;
  return { targets, showKey: matches.length > 1 || step.previousStep === step.stepName };
}

export type PreviousRow = {
  name: string;
  target?: StepStateInfo;
  keyLabel?: string;
  status?: string;
  result?: boolean;
  unevaluated?: boolean;
  condition?: 'has' | 'succeeded';
};

export function previousStepRows(step: StepStateInfo, steps: StepStateInfo[]): PreviousRow[] {
  if (step.requiredSteps?.length) {
    return step.requiredSteps.map(({ stepName, idempotencyKey, status, condition }) => {
      const matches = steps.filter(s => s.stepName === stepName);
      // Missing reports must stay missing even if the prerequisite ran later.
      const target = status !== 'missing' && idempotencyKey
        ? matches.find(s => s.idempotencyKey === idempotencyKey) : undefined;
      return { name: stepName, target, status, condition, keyLabel: matches.length > 1 ? idempotencyKey : undefined };
    });
  }
  if (!step.previousStep) return [];
  const { targets, showKey } = previousStepLinks(step, steps);
  return targets.length
    ? targets.map(target => ({ name: target.stepName, target, keyLabel: showKey ? target.idempotencyKey : undefined }))
    : [{ name: step.previousStep }];
}

export type PreviousNode = PreviousRow | {
  op: 'and' | 'or';
  result?: boolean;
  children: PreviousNode[];
};

// Each group starts at its first observed predicate. Only consume matching
// rows. A skipped branch never borrows a link from a later report or rule.
export function previousStepTree(step: StepStateInfo, steps: StepStateInfo[]): PreviousNode[] {
  const rows = previousStepRows(step, steps);
  const nodes: PreviousNode[] = [];
  let index = 0;
  function read(expr: DependencyExpression): PreviousNode | null {
    if ('children' in expr) {
      const children: PreviousNode[] = [];
      for (const child of expr.children) {
        const node = read(child);
        if (!node) return null;
        children.push(node);
      }
      return { op: expr.op, result: expr.result, children };
    }
    if (expr.result === undefined) return { name: expr.stepName, condition: expr.op, unevaluated: true };
    const row = rows[index];
    if (!row || row.name !== expr.stepName || row.condition !== expr.op) return null;
    index++;
    return { ...row, result: expr.result };
  }
  while (index < rows.length) {
    const start = index;
    const group = step.requiredSteps?.[start]?.group;
    const node = group && read(group);
    if (node && index > start) {
      nodes.push(node);
    } else {
      nodes.push(rows[start]);
      index = start + 1;
    }
  }
  return nodes;
}
