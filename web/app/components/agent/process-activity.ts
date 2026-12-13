import type { ProcessRun, ProcessTask } from '~/lib/process-design';

export type ProcessActivity = {
  label: string;
  detail: string;
  completed: number;
  total: number;
};

export function processPhase(name?: string): ProcessRun['phase'] | undefined {
  if (name === 'generate_process_resources') return 'generation';
  if (name === 'analyze_process') return 'analysis';
}

function resourceName(task: ProcessTask) {
  return task.label.replace(/^(Draft|Review) /, '').replace(/[_-]+/g, ' ');
}

// Use only public task metadata. A specialist's result can contain full source,
// validation diagnostics or a report, none of which belong in the chat log.
export function processActivity(run: ProcessRun): ProcessActivity {
  const completed = run.tasks.filter(task => task.status === 'completed').length;
  const total = run.tasks.length;
  const active = run.tasks.filter(task => task.status === 'running');
  const failed = run.tasks.find(task => task.status === 'failed');
  const step = (label: string, detail: string) => ({ label, detail, completed, total });
  if (run.status === 'cancelled') return step('Run cancelled', 'Completed work is saved.');
  if (failed) return step('A step needs attention', failed.label);
  if (run.status === 'completed') return run.phase === 'generation'
    ? step('Drafts saved', 'Checking the saved files before review.')
    : step('Analysis saved', 'Getting the review ready.');
  if (total && completed === total) return run.phase === 'generation'
    ? step('Saving the reviewed drafts', 'All specialist steps are done. Waiting for the Engine to confirm the save.')
    : step('Saving the process summary', 'Combining the findings for review.');
  if (!active.length) {
    const next = run.tasks.find(task => task.status === 'queued');
    return step(completed ? 'Moving to the next step' : 'Starting the saved plan', next ? `Up next · ${next.label}` : '');
  }
  const task = active.find(t => t.repairAttempt) ?? active[0];
  if (task.repairAttempt) {
    return step(`Correcting ${resourceName(task)}`, `Fixing validation errors · attempt ${task.repairAttempt} of 2`);
  }
  if (active.length > 1) {
    const names = active.slice(0, 3).map(t => t.label).join(' · ');
    return step(`${active.length} steps running in parallel`, names + (active.length > 3 ? ` · +${active.length - 3} more` : ''));
  }
  if (run.phase === 'analysis') return step(task.label, task.role === 'analysis'
    ? 'Checking your explanation and documents for requirements.'
    : 'Reconciling the findings and open questions.');
  if (task.role === 'review_artifact') return step(`Reviewing ${resourceName(task)}`, 'Checking the draft against your confirmed requirements.');
  if (task.role === 'review_synthesis') return step(task.label, 'Checking how the drafts work together.');
  const kind = task.role === 'profile' ? 'entity profile' : task.role;
  return step(`Writing the ${kind}`, resourceName(task));
}
