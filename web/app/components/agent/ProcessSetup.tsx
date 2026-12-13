import { useRef } from 'react';
import { Link, useNavigate } from 'react-router';
import { ArrowLeft, Check, GitBranch, Paperclip, X } from 'lucide-react';
import SavedProcesses from '~/components/processes/SavedProcesses';
import { processAgentLabel, processAgentPrompt } from '~/lib/process-design';
import { useAgent } from './agent-context';
import { getAgentContext, type AgentMessage } from './agent-preview';
import { QuestionCardView } from './ChatCardView';

export default function ProcessSetup() {
  const { processSetup, processReviewBlocked, returnToChat, agentStatus, isSending, closeAgent, isCompact, resumeIntake, submitIntake } = useAgent();
  if (!processSetup) return null;
  const { draft, source, saving, error } = processSetup;
  const question = draft?.intakeQuestion;
  const leave = () => { returnToChat(); if (isCompact) closeAgent(); };
  return <div className="space-y-4 px-5 py-5 text-[13px] leading-5">
    <div className="flex items-center justify-between gap-2">
      <span className="inline-flex items-center gap-1.5 rounded-md bg-cloud-light px-2 py-1 text-xs font-bold text-ink">
        <GitBranch className="h-3.5 w-3.5" />Process design skill
      </span>
      <button type="button" disabled={saving} onClick={processReviewBlocked ? leave : returnToChat}
        aria-label={processReviewBlocked ? 'Back to review' : 'Dismiss process design skill'}
        className="flex items-center gap-1.5 rounded-md p-1.5 text-xs font-bold text-stone-600 hover:bg-stone-100 hover:text-ink">
        {processReviewBlocked ? <><ArrowLeft className="h-3.5 w-3.5" />Back to review</> : <X className="h-4 w-4" />}
      </button>
    </div>
    {processReviewBlocked ? <p role="status">Save your changes to this process before starting or resuming another.</p>
      : draft ? <>
        <p className="break-words">We can pick up where you left off with <strong>{draft.title}</strong>.</p>
        {question && <QuestionCardView key={draft.id} card={{ ...question, type: 'question', id: draft.id, status: 'pending' }}
          answer={(_, value) => submitIntake(value)} disabled={saving} />}
        {!question && !!processSetup.files.length && <IntakeAttachments />}
        {!question && <button type="button" disabled={saving || isSending || agentStatus.status !== 'ready'} onClick={() => void submitIntake()} className="rounded-lg bg-ink px-4 py-2 text-xs font-bold text-white disabled:opacity-50">
          {processSetup.files.length ? 'Retry remaining uploads' : 'Continue with agent'}
        </button>}
        <Link to={`/u/processes/${draft.id}`} onClick={leave} className="block text-xs font-bold underline">Open saved draft</Link>
      </> : <>
        {source && <p className="break-words text-xs text-stone-500">{source}</p>}
        <div>
          <p className="text-base font-bold leading-6 text-ink">What’s one process you’d like to walk me through?</p>
          <p className="mt-2 text-stone-600">Start with what happens first, or attach a document. I’ll ask about anything that’s unclear and save each reply.</p>
        </div>
        {!saving && !isSending && <SavedProcesses onSelect={leave} onResume={resumeIntake} />}
      </>}
    {saving && <p role="status" className="text-xs text-stone-500">Updating your draft…</p>}
    {error && <p role="alert" className="text-xs text-red-700">{error}</p>}
  </div>;
}

export function IntakeAttachments() {
  const { processSetup, setProcessSetup } = useAgent();
  const upload = useRef<HTMLInputElement>(null);
  if (!processSetup) return null;
  const { files, saving } = processSetup;
  return <div className="mb-2 text-xs">
    <button type="button" disabled={saving} className="flex items-center gap-1.5 rounded-md px-1 py-1 font-bold text-stone-600 hover:bg-stone-100" onClick={() => upload.current?.click()}>
      <Paperclip className="h-3.5 w-3.5" />Attach documents
    </button>
    <input ref={upload} type="file" multiple accept=".pdf,.docx,.md,.markdown,.txt" className="hidden" aria-label="Attach process documents" onChange={event => {
      const added = Array.from(event.target.files ?? []);
      event.target.value = '';
      setProcessSetup({ ...processSetup, files: [...files, ...added] });
    }} />
    {!!files.length && <div className="max-h-28 overflow-y-auto">
      <p className="text-[11px] text-stone-500">10 MB and 10,000 extracted characters per file</p>
      {files.map((file, index) => <div key={index} className="mt-1 flex items-center gap-2 rounded-lg bg-cloud-light px-2 py-1">
        <span className="min-w-0 flex-1 truncate">{file.name}</span>
        <button type="button" disabled={saving} aria-label={`Remove ${file.name}`} className="p-1" onClick={() => setProcessSetup({ ...processSetup, files: files.filter((_, i) => i !== index) })}><X className="h-4 w-4" /></button>
      </div>)}
    </div>}
  </div>;
}

export function IntakeProgress({ message, latest }: { message: AgentMessage; latest: boolean }) {
  const { isSending, isCompact, closeAgent, sendMessage, processReviewBlocked, agentStatus } = useAgent();
  const navigate = useNavigate();
  const draft = message.intake;
  if (!draft) return null;
  const path = `/u/processes/${encodeURIComponent(draft.id)}`;
  const ready = latest && message.phase === 'completed' && !isSending && !processReviewBlocked && agentStatus.status === 'ready';
  return <div className="mt-3 space-y-2">
    <div role="status" className="flex items-center gap-1 text-[11px] text-stone-600">
      <Check className="h-3.5 w-3.5 shrink-0 text-emerald-700" />Saved
      {processReviewBlocked ? <span className="truncate">{draft.title}</span> :
        <Link to={path} onClick={() => { if (isCompact) closeAgent(); }} className="truncate font-bold underline">{draft.title}</Link>}
    </div>
    {ready && <button className="rounded-lg border-2 border-ink bg-pitch px-3 py-2 text-xs font-bold shadow-sm" onClick={() => {
      navigate(path);
      sendMessage(processAgentPrompt('analysis', draft.id), {
        displayText: processAgentLabel('analysis', draft.title), context: { ...getAgentContext(path, ''), detail: draft.title },
      });
    }}>Analyze process</button>}
  </div>;
}
