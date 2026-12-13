import { useEffect, useRef, type FormEvent } from 'react';
import { ArrowUp, Check, ChevronRight, FileCode2, GitBranch, Loader2, MapPin, Plus, ScanLine, Square, X } from 'lucide-react';
import AgentMarkdown from './AgentMarkdown';
import ChatCardView from './ChatCardView';
import ProcessSetup, { IntakeAttachments, IntakeProgress } from './ProcessSetup';
import AgentActivity from './AgentActivity';
import { useNavigate } from 'react-router';
import { useAgent } from './agent-context';
import { previewTasks, type PreviewTask } from './agent-preview';
import { AgentBot } from '~/components/Mascots';
import { usePermissions } from '~/components/SessionProvider';
import { processAgentPrompt } from '~/lib/process-design';
import Alert from '~/components/Alert';
import { agentError, isFusedAICreditError } from './agent-error';

const taskIcons = { process: GitBranch, rulebook: FileCode2, extraction: ScanLine, investigation: GitBranch };
const focusStyle = 'focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark';

export default function AgentSidebar({ isCompact }: { isCompact: boolean }) {
  const { processSetup, submitIntake, setProcessSetup, processReviewBlocked, openProcessSetup, agentStatus, checkingAgentStatus, refreshAgentStatus, closeAgent, context, includeContext, setIncludeContext, detailed, setDetailed, waitingForAnswer, answerQuestion, editChatDraft, messages, composer, setComposer, sendMessage, newConversation, isSending, error, stop } = useAgent();
  const { can, canAny } = usePermissions();
  const navigate = useNavigate();
  const creditError = isFusedAICreditError(error);
  const canViewBilling = canAny(['engine_settings.read', 'company.update']);
  const visibleTasks = previewTasks.filter(task => can(task.requiredPermission));
  const isReady = agentStatus.status === 'ready';
  const reviewingProcess = context.resource?.designID;
  const showingChat = !processSetup;
  const messageText = processSetup?.text ?? composer;
  const canSend = processSetup ? !processSetup.saving && !isSending && Boolean(messageText.trim() || processSetup.files.length) : isReady && Boolean(messageText.trim());
  const panel = useRef<HTMLElement>(null);
  const input = useRef<HTMLTextAreaElement>(null);
  const scrollArea = useRef<HTMLDivElement>(null);
  const skillStart = useRef<HTMLDivElement>(null);
  const followResponse = useRef(true);

  useEffect(() => { input.current?.focus(); }, [showingChat]);
  useEffect(() => {
    const area = scrollArea.current;
    if (!area) return;
    if (!showingChat && skillStart.current) {
      area.scrollTop += skillStart.current.getBoundingClientRect().top - area.getBoundingClientRect().top;
      return;
    }
    if (!followResponse.current) return;
    // Keep a new question's heading visible instead of jumping past it to the
    // activity footer. The user can scroll through longer choices themselves.
    const question = waitingForAnswer ? area.querySelector<HTMLElement>('[data-pending-question]') : null;
    const top = question ? area.scrollTop + question.getBoundingClientRect().top - area.getBoundingClientRect().top - 16
      : messages.length ? area.scrollHeight : 0;
    area.scrollTo({ top, behavior: 'instant' });
  }, [messages, waitingForAnswer, showingChat]);
  useEffect(() => {
    if (isCompact && !panel.current?.contains(document.activeElement)) input.current?.focus();
  }, [isCompact]);

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && !event.defaultPrevented) { event.preventDefault(); closeAgent(); }

    };
    document.addEventListener('keydown', onKeyDown);
    return () => document.removeEventListener('keydown', onKeyDown);
  }, [closeAgent, isCompact]);

  const send = (event?: FormEvent) => {
    event?.preventDefault();
    if (!canSend || isSending) return;
    followResponse.current = true;
    if (processSetup) void submitIntake();
    else sendMessage(composer);
    input.current?.focus();
  };
  const startExample = (task: PreviewTask) => {
    if (task === 'process') return openProcessSetup();
    const example = previewTasks.find(item => item.id === task)!;
    if (isReady && !isSending) sendMessage(example.prompt);
    input.current?.focus();
  };

  return (
    <>
      {isCompact && <div className="fixed inset-x-0 bottom-0 top-14 z-[60] bg-stone-950/25 backdrop-blur-[2px]" onClick={closeAgent} aria-hidden="true" />}
      <aside ref={panel} id="threadify-agent" role="complementary" aria-labelledby="agent-title" aria-describedby={processSetup ? undefined : 'agent-preview-note'}
        className="fixed bottom-0 top-14 right-0 z-[70] flex w-full sm:max-w-[420px] flex-col border-l-[3px] border-ink bg-cream text-stone-900 lg:w-[360px] xl:w-[420px]">
        <header className="flex shrink-0 items-center gap-3 border-b-[3px] border-ink bg-white px-5 py-3">
          <div className="flex h-11 w-11 shrink-0 items-center justify-center rounded-full border-[2.5px] border-ink bg-cloud-light"><AgentBot className="h-8 w-auto" /></div>
          <div className="min-w-0 flex-1"><h2 id="agent-title" className="text-lg leading-tight text-ink">Threadify agent</h2><p className="mt-0.5 text-[11px] font-bold text-stone-500">A hand with your workflows</p></div>
          <button disabled={processSetup?.saving} onClick={() => { newConversation(); input.current?.focus(); }} aria-label="New conversation" title="New conversation" className={`rounded-lg p-2 text-stone-500 hover:bg-stone-100 hover:text-stone-900 ${focusStyle}`}><Plus className="h-4 w-4" /></button>
          <button onClick={closeAgent} aria-label="Close agent" title="Close (Esc)" className={`rounded-lg p-2 text-stone-500 hover:bg-stone-100 hover:text-stone-900 ${focusStyle}`}><X className="h-4 w-4" /></button>
        </header>

        {!processSetup && <div className="shrink-0 border-b-2 border-ink/15 bg-white/60 px-5 py-3">
          {(messages.length > 0 || reviewingProcess) && <button type="button" onClick={() => openProcessSetup()} disabled={isSending} title="Start or resume with the process design skill"
            className={`float-right ml-2 flex items-center gap-1 rounded-md px-1 text-xs font-extrabold hover:underline disabled:opacity-50 ${focusStyle}`}>
            <GitBranch className="h-3.5 w-3.5" />Process design
          </button>}
          <div className="flex items-center gap-2 text-xs text-stone-500"><MapPin className="h-3.5 w-3.5 shrink-0" /><span>Viewing</span><span className="truncate font-medium text-stone-800">{context.title}</span></div>
          {context.detail && <p title={context.detail} className="mt-1 truncate pl-[22px] font-mono text-[10px] text-stone-400">{context.detail}</p>}
        </div>}

        {!isReady && <div role="status" aria-live="polite" className="shrink-0 border-b border-stone-200 bg-stone-100/70 px-5 py-4">
          <p className="text-sm font-medium">{agentStatus.status === 'starting' ? 'Agent is starting' : 'Agent is temporarily unavailable'}</p>
          <p className="mt-1 text-xs leading-relaxed text-stone-500">{agentStatus.status === 'starting' ? 'Getting the agent ready. You can keep working while it starts.' : 'Your conversation and draft are still here. Check again after the agent connection is restored.'}</p>
          <button type="button" onClick={refreshAgentStatus} disabled={checkingAgentStatus} className={`mt-3 inline-flex items-center gap-2 rounded-lg border-2 border-ink bg-white px-3 py-1.5 text-xs font-medium disabled:opacity-50 ${focusStyle}`}>
            {checkingAgentStatus && <Loader2 className="h-3 w-3 animate-spin" />}{checkingAgentStatus ? 'Checking…' : 'Check connection'}
          </button>
        </div>}

        <div ref={scrollArea} onScroll={event => { const element = event.currentTarget; followResponse.current = element.scrollHeight - element.scrollTop - element.clientHeight < 80; }} className="min-h-0 flex-1 overflow-y-auto overscroll-contain scroll-smooth motion-reduce:scroll-auto">
          {!processSetup && messages.length === 0 && reviewingProcess ? (
            <div className="space-y-3 px-5 py-6">
              <AgentBot className="h-12 w-auto" />
              <h3 className="break-words text-xl leading-tight">{context.detail || 'Process review'}</h3>
              <p className="text-[13px] leading-5 text-stone-600">{includeContext
                ? 'Ask me about a step, a decision or a generated file. I’ll use this saved process.'
                : 'Turn on page context to discuss this saved process with me.'}</p>
              <button type="button" disabled={!isReady || !includeContext} onClick={() => sendMessage(processAgentPrompt('review', reviewingProcess), { displayText: 'What needs my attention next?' })}
                className={`rounded-xl border-2 border-ink bg-white px-3 py-2 text-xs font-bold shadow-sm hover:bg-sun-light disabled:opacity-50 ${focusStyle}`}>What needs my attention?</button>
            </div>
          ) : !processSetup && messages.length === 0 ? (
            <div className="px-6 pb-7 pt-9 sm:pt-12">
              <AgentBot className="mb-5 h-20 w-auto animate-bob motion-reduce:animate-none" />
              <p className="eyebrow mb-4">Your workspace companion</p>
              <h3 className="font-display text-[30px] leading-tight text-ink">What are we<br />working on?</h3>
              <p className="mt-3 max-w-[300px] text-[13px] font-semibold leading-[1.7] text-stone-600">From the first rule to the next step.<br />Ask, inspect, and draft right where you work.</p>
              <div className="mt-7 space-y-2.5">
                {visibleTasks.map(task => {
                  const Icon = taskIcons[task.id];
                  return <button key={task.id} disabled={!isReady && task.id !== 'process'} onClick={() => startExample(task.id)} className={`group press disabled:cursor-not-allowed disabled:opacity-50 flex w-full items-center gap-3 rounded-xl border-2 border-ink bg-white p-3.5 text-left shadow-sm hover:bg-sun-light ${focusStyle}`}>
                    <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border-2 border-ink bg-sun text-ink"><Icon className="h-4 w-4" strokeWidth={2.2} /></div>
                    <div className="min-w-0 flex-1"><p className="text-xs font-extrabold">{task.title}</p><p className="mt-1 text-[11px] text-stone-500">{task.description}</p></div><ChevronRight className="h-3.5 w-3.5 shrink-0 text-stone-400" />
                  </button>;
                })}
              </div>
              <p className="mt-5 text-[11px] leading-relaxed text-stone-400">Choose a task or describe what you need.</p>
            </div>
          ) : messages.length > 0 && (
            <div role="log" aria-label="Agent conversation" aria-live="polite" aria-relevant="additions" className="space-y-7 px-5 py-6">
              {messages.map(message => message.role === 'user' ? (
                <div key={message.id} className="ml-8 rounded-2xl rounded-br-sm border-2 border-ink bg-sun-light px-4 py-3 shadow-sm">
                  {message.context && <div className="mb-2 flex min-w-0 items-center gap-1 text-[10px] text-stone-500" title={message.context.path}><MapPin className="h-3 w-3 shrink-0" /><span className="truncate">{message.context.title}{message.context.detail ? ` · ${message.context.detail}` : ''}</span></div>}
                  <p className="whitespace-pre-wrap break-words text-[13px] leading-relaxed">{message.text}</p>
                </div>
              ) : (
                <div key={message.id}>
                  <div className="mb-2.5 flex items-center gap-2 text-[11px] font-medium text-stone-500"><AgentBot className="h-4 w-auto" />Threadify<span className="text-stone-300">/</span><span className="font-normal text-stone-400">Agent</span></div>
                  {!message.intake && message.text && <AgentMarkdown text={message.text} />}
                  {!!message.cards?.length && <div className="space-y-4">{message.cards.map(card => <ChatCardView key={card.id} card={card} answer={answerQuestion} edit={editChatDraft} />)}</div>}
                  {message.intake && message.text && <div className="mt-3"><AgentMarkdown text={message.text} /></div>}
                  {message.intake && <IntakeProgress message={message} latest={!processSetup && message === messages.at(-1)} />}
                  <AgentActivity message={message} expanded={detailed} />
                </div>
              ))}
            </div>
          )}
          {processSetup && <div ref={skillStart}><ProcessSetup /></div>}
        </div>

        {!processSetup?.draft && !(processSetup && processReviewBlocked) && <footer className="shrink-0 border-t-2 border-ink/15 bg-cream px-4 pb-[max(1rem,env(safe-area-inset-bottom))] pt-3">
          {error && !processSetup && <div role="alert" className="mb-3">
            <Alert type="error" message={creditError
              ? `${agentError(new Error(error)).message}${canViewBilling ? '' : ' Ask a workspace administrator to review AI credits.'}`
              : error}
              action={creditError && canViewBilling ? {
                label: can('company.update') ? 'Top up AI credits' : 'View AI credits',
                onClick: () => { navigate('/u/settings?tab=billing'); if (isCompact) closeAgent(); },
              } : undefined}
            />
          </div>}
          {waitingForAnswer ? <div className="flex items-center gap-3 px-1 py-1">
            <p role="status" className="min-w-0 flex-1 text-xs leading-relaxed text-stone-500">Choose an option or write your answer in the card above.</p>
            <button type="button" onClick={stop} aria-label="Stop response" className={`flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-stone-300 bg-white text-stone-500 hover:text-stone-800 ${focusStyle}`}><Square className="h-3.5 w-3.5" /></button>
          </div> : <form onSubmit={send} className="rounded-2xl border-[3px] border-ink bg-white p-3 shadow-md focus-within:border-ink focus-within:ring-[3px] focus-within:ring-cloud-dark">
            {processSetup ? <IntakeAttachments /> : <div className="mb-2 flex flex-wrap items-center gap-2">
            <button type="button" aria-pressed={includeContext} onClick={() => setIncludeContext(!includeContext)} title="Allow the agent to read this page’s route, supported drafts, and connected page data" className={`mb-2 flex max-w-full items-center gap-1.5 rounded-md px-2 py-1 text-[10px] ${includeContext ? 'bg-mint font-bold text-ink' : 'bg-stone-100 text-stone-500'} ${focusStyle}`}>
              <MapPin className="h-3 w-3 shrink-0" /><span className="truncate">{includeContext ? context.title : 'Page context off'}</span>{includeContext && <Check className="h-3 w-3 shrink-0" />}
            </button>
            <button type="button" role="switch" aria-checked={detailed} aria-label="Detailed replies" onClick={() => setDetailed(!detailed)} title="Include more explanation in the next reply" className={`mb-2 flex items-center gap-1.5 rounded-md px-2 py-1 text-[10px] ${detailed ? 'bg-sun font-bold text-ink' : 'bg-stone-100 text-stone-500'} ${focusStyle}`}><span>Detailed replies</span><span aria-hidden="true">{detailed ? 'On' : 'Off'}</span></button>
            </div>}
            <label htmlFor="agent-message" className="sr-only">Message Threadify agent</label>
            <textarea ref={input} id="agent-message" value={messageText} disabled={waitingForAnswer || processSetup?.saving}
              onChange={event => processSetup ? setProcessSetup({ ...processSetup, text: event.target.value }) : setComposer(event.target.value)} maxLength={processSetup ? 1_000_000 : 4000} rows={2}
              onKeyDown={event => { if (event.key === 'Enter' && !event.shiftKey && !event.nativeEvent.isComposing) { event.preventDefault(); send(); } }}
              placeholder={processSetup ? "When a customer asks for a refund…" : "Describe what you’d like to do…"}
              className="block max-h-36 min-h-12 w-full resize-none bg-transparent text-[13px] leading-relaxed text-stone-800 outline-none placeholder:text-stone-400" />
            <div className="mt-2 flex items-center justify-between gap-2"><span className="text-[10px] text-stone-400">Enter to send · Shift + Enter for a new line</span>{isSending ? <button type="button" onClick={stop} aria-label="Stop response" className={`flex h-8 w-8 items-center justify-center rounded-lg border-2 border-ink bg-coral text-ink ${focusStyle}`}><Square className="h-3.5 w-3.5" /></button> : <button type="submit" disabled={!canSend} aria-label="Send message" className={`press flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border-2 border-ink bg-pitch text-ink shadow-sm disabled:cursor-not-allowed disabled:border-stone-300 disabled:bg-stone-100 disabled:text-stone-400 disabled:shadow-none ${focusStyle}`}><ArrowUp className="h-4 w-4" /></button>}</div>
          </form>}
          <p id="agent-preview-note" className="mt-2.5 text-center text-[10px] leading-relaxed text-stone-400">{processSetup ? 'Your replies are saved privately to your account.' : 'Review generated changes before creating resources.'}</p>
        </footer>}
      </aside>
    </>
  );
}
