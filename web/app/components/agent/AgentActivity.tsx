import { useEffect, useState } from 'react';
import { Check, ChevronDown, Circle, Loader2, MessageCircle, TriangleAlert } from 'lucide-react';
import type { AgentMessage } from './agent-preview';

const labels: Record<string, [string, string]> = {
  create_process_design: ['Saving your process', 'Process saved'],
  list_process_designs: ['Finding saved processes', 'Saved processes checked'],
  get_process_design: ['Reading your process', 'Process reviewed'],
  analyze_process: ['Analyzing your process', 'Analysis step finished'],
  revise_process_design: ['Updating your draft', 'Draft updated'],
  generate_process_resources: ['Preparing your drafts', 'Drafts prepared'],
  navigate_ui: ['Opening the workspace', 'Workspace opened'],
  get_page_context: ['Reading page context', 'Page context checked'],
  preview_draft: ['Building your preview', 'Preview ready'],
  get_chat_drafts: ['Reading your edits', 'Draft edits checked'],
  ask_question: ['Waiting for your answer', 'Answer received'],
};

export function activityLabel(name: string, completed = false): string {
  return labels[name]?.[completed ? 1 : 0] ?? name.replaceAll('_', ' ').replace(/^./, letter => letter.toUpperCase());
}

export default function AgentActivity({ message, expanded = false }: { message: AgentMessage; expanded?: boolean }) {
  const [elapsed, setElapsed] = useState(0);
  const [open, setOpen] = useState(expanded);
  const active = message.phase === 'working' || message.phase === 'continuing';
  const waiting = message.phase === 'waiting';
  const questionVisible = waiting && message.cards?.some(card => card.type === 'question' && card.status === 'pending');
  const tools = message.tools ?? [];
  const running = [...tools].reverse().find(tool => tool.status === 'running');
  const fromAnswer = message.phase === 'continuing' && message.continuingFrom === 'ask_question';
  const label = message.phase === 'continuing'
    ? fromAnswer ? 'Continuing with your answer' : 'Working on the next step'
    : running ? activityLabel(running.name) : 'Working on your request';
  useEffect(() => {
    setElapsed(0);
    if (!active) return;
    const started = Date.now();
    const timer = setInterval(() => setElapsed(Math.floor((Date.now() - started) / 1000)), 1000);
    return () => clearInterval(timer);
  }, [active, label]);
  useEffect(() => setOpen(expanded), [expanded]);
  if (!active && !waiting && !tools.length) return null;
  return <div className="mt-4 text-xs text-stone-500">
    {(active || (waiting && !questionVisible)) && <div role="status" aria-live="polite" className="flex items-start gap-2.5 rounded-xl bg-white/75 px-3 py-3 ring-1 ring-stone-200/80">
      {waiting ? <MessageCircle className="mt-0.5 h-4 w-4 shrink-0 text-stone-400" /> : <Loader2 className="mt-0.5 h-4 w-4 shrink-0 animate-spin text-indigo-500 motion-reduce:animate-none" />}
      <div className="min-w-0 flex-1">
        <p className="font-medium text-stone-700">{waiting ? 'Waiting for your answer' : label}</p>
        {active && elapsed >= 15 && <p className="mt-1 text-[11px] leading-relaxed text-stone-500">Still working. Some draft updates take a minute or two.</p>}
      </div>
      {active && elapsed > 0 && <span aria-hidden="true" className="pt-0.5 text-[10px] tabular-nums text-stone-400">{elapsed < 60 ? `${elapsed}s` : `${Math.floor(elapsed / 60)}m ${elapsed % 60}s`}</span>}
    </div>}
    {tools.length > 0 && <div className={active || waiting ? 'mt-2' : ''}>
      <button type="button" aria-expanded={open} aria-controls={`steps-${message.id}`} onClick={() => setOpen(value => !value)}
        className="group inline-flex max-w-full items-center gap-2 rounded-md px-1 py-1.5 text-[11px] text-stone-400 transition hover:text-stone-700 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark">
        <ChevronDown aria-hidden="true" className={`h-3 w-3 transition-transform ${open ? '' : '-rotate-90'}`} />
        <span>{open ? 'Hide steps' : 'View steps'}</span>
        <span className="rounded bg-stone-200/55 px-1.5 py-0.5 text-[10px] tabular-nums text-stone-500">{tools.length}</span>
      </button>
      {open && <ol id={`steps-${message.id}`} className="ml-2 mt-1 space-y-3 border-l border-stone-200 pb-1 pl-4">
        {tools.map(tool => <li key={tool.id} className="flex items-center gap-2 text-[11px]">
          {tool.status === 'completed' ? <Check className="h-3.5 w-3.5 shrink-0 text-emerald-600" />
            : tool.status === 'running' && active ? <Loader2 className="h-3.5 w-3.5 shrink-0 animate-spin text-indigo-500" />
              : tool.status === 'failed' ? <TriangleAlert className="h-3.5 w-3.5 shrink-0 text-amber-600" /> : <Circle className="h-3 w-3 shrink-0 text-stone-300" />}
          <span className="min-w-0 flex-1 text-stone-600">{activityLabel(tool.name, tool.status === 'completed')}</span>
          {(tool.status === 'failed' || tool.status === 'stopped') && <span className="text-stone-400">{tool.status === 'failed' ? 'Needs attention' : 'Stopped'}</span>}
        </li>)}
      </ol>}
    </div>}
  </div>;
}
