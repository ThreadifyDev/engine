import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { useLocation, useNavigate } from 'react-router';
import { processAgentPrompt, processDesignAPI, uploadProcessDocuments, type IntakeDraft, type ProcessDesign } from '~/lib/process-design';
import { canContinueIntake, intakeDraft, intakeTitle, saveIntakeAnswer, saveIntakeQuestion } from '~/lib/process-intake';
import AgentSidebar from './AgentSidebar';
import AgentToggleButton from './AgentToggleButton';
import { getAgentContext, supportsAgent, type AgentMessage, type AgentContext } from './agent-preview';
import { agentInput, connectedPageContext, readAttachments } from './agent-input';
import { AgentStateContext, type ProcessSetupDraft } from './agent-context';
import { harnest, type HarnestStreamEvent } from '~/lib/harnest';
import { api } from '~/lib/api';
import { executeFrontendTool, type RulebookDraft } from './client-tools';
import { processPhase } from './process-activity';
import { completedToolActivities, toolResult, updateToolActivity } from './tool-activity';
import { useAgentStatus } from './use-agent-status';
import { agentError } from './agent-error';
import { usePermissions } from '~/components/SessionProvider';
import { previewDraft, waitForAnswer, type QuestionCard } from './chat-cards';
import { finalResponseText } from './response-text';

export default function AgentProvider({ children }: { children: ReactNode }) {
  const location = useLocation();
  const navigate = useNavigate();
  const { can } = usePermissions();
  const canUseAgent = can('agent.use');
  const signedInRoute = location.pathname.startsWith('/u/');
  const { status: agentStatus, checking: checkingAgentStatus, refresh: refreshAgentStatus } = useAgentStatus(signedInRoute && canUseAgent);
  const enabled = signedInRoute && canUseAgent && agentStatus.enabled;
  const isReady = enabled && agentStatus.status === 'ready';
  const isSupported = supportsAgent(location.pathname);
  const intakeBusy = useRef(false);
  const [processSetup, setProcessSetup] = useState<ProcessSetupDraft | null>(null);
  const [processReviewBlocked, setProcessReviewBlocked] = useState(false);
  const [isOpen, setIsOpen] = useState(false);
  const [isCompact, setIsCompact] = useState(() => window.matchMedia('(max-width: 1023px)').matches);
  const [includeContext, setIncludeContext] = useState(true);
  const [detailed, setDetailed] = useState(() => { try { return localStorage.getItem('threadify.agent.detailed') === 'true'; } catch { return false; } });
  useEffect(() => { try { localStorage.setItem('threadify.agent.detailed', String(detailed)); } catch { /* Storage may be disabled. */ } }, [detailed]);
  const [waitingForAnswer, setWaitingForAnswer] = useState(false);
  const pendingAnswer = useRef<{ id: string; answer: (value: string) => void; save?: (value: string) => Promise<void> } | null>(null);
  const [messages, setMessages] = useState<AgentMessage[]>([]);
  const messagesRef = useRef(messages);
  messagesRef.current = messages;
  const [composer, setComposer] = useState('');
  const [upload, setUpload] = useState<{ files: File[]; error?: string }>({ files: [] });
  const setAttachments = useCallback((files: File[]) => setUpload({ files }), []);
  const [isSending, setIsSending] = useState(false);
  const [error, setError] = useState('');
  const [rulebookDraft, setRulebookDraft] = useState<RulebookDraft>({ source: '', revision: 0, open: false });
  const draftRef = useRef(rulebookDraft);
  const sessionRef = useRef<string | null>(null);
  const runRef = useRef<AbortController | null>(null);
  const previousFocus = useRef<HTMLElement | null>(null);
  const [pageDetail, setPageDetail] = useState<{ path: string; detail?: string }>();
  const setContextDetail = useCallback((path: string, detail?: string) => {
    setPageDetail(previous => detail ? { path, detail } : previous?.path === path ? undefined : previous);
  }, []);
  const context = useMemo(() => {
    const route = getAgentContext(location.pathname, location.search);
    return pageDetail?.path === location.pathname ? { ...route, detail: pageDetail.detail } : route;
  }, [location.pathname, location.search, pageDetail]);
  const current = useRef({ context, includeContext, enabled, processReviewBlocked });
  current.current = { context, includeContext, enabled, processReviewBlocked };
  const visible = enabled && isSupported && isOpen;

  const writeDraft = useCallback((source: string, open = draftRef.current.open) => {
    const next = { source, revision: draftRef.current.revision + 1, open };
    draftRef.current = next;
    setRulebookDraft(next);
    return next;
  }, []);
  const editRulebookDraft = (source: string) => { writeDraft(source); };
  const setRulebookEditorOpen = (open: boolean) => {
    const next = { ...draftRef.current, open };
    draftRef.current = next;
    setRulebookDraft(next);
  };
  const stop = useCallback(() => {
    runRef.current?.abort();
    runRef.current = null;
    pendingAnswer.current = null;
    setWaitingForAnswer(false);
    // A stopped model turn may be partially persisted; use a fresh server
    // session on the next request instead of resuming an unknown pending action.
    sessionRef.current = null;
    setIsSending(false);
    setMessages(previous => previous.map(message => ({ ...message,
      phase: message.phase && ['working', 'waiting', 'continuing'].includes(message.phase) ? 'stopped' : message.phase,
      text: message.role === 'assistant' && !message.text ? 'Response stopped.' : message.text,
      tools: message.tools?.map(tool => tool.status === 'running' ? { ...tool, status: 'stopped' } : tool),
      cards: message.cards?.map(card => card.type === 'question' && card.status === 'pending' ? { ...card, status: 'cancelled' } : card),
    })));
  }, []);
  useEffect(() => () => runRef.current?.abort(), []);

  const openAgent = useCallback(() => {
    if (!enabled || !isSupported) return;
    previousFocus.current = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    setIsOpen(true);
  }, [enabled, isSupported]);
  const openProcessSetup = useCallback((source?: string) => {
    if (!enabled || !isSupported) return;
    if (pendingAnswer.current) { openAgent(); return; }
    setProcessSetup(draft => draft?.hidden ? { ...draft, hidden: false } : draft ?? { text: '', files: [], source: includeContext ? source : undefined });
    if (!isOpen) openAgent();
  }, [enabled, isSupported, includeContext, isOpen, openAgent]);
  const returnToChat = useCallback(() => {
    setProcessSetup(draft => {
      if (!draft || draft.saving || draft.hidden) return draft;
      if (draft.draft || !(draft.text || draft.files.length)) return null;
      return { ...draft, hidden: true };
    });
  }, []);
  const closeAgent = useCallback(() => {
    setIsOpen(false);
    requestAnimationFrame(() => {
      const target = previousFocus.current?.isConnected && previousFocus.current.getClientRects().length
        ? previousFocus.current
        : Array.from(document.querySelectorAll<HTMLElement>('[data-agent-launcher]')).find(element => element.getClientRects().length);
      target?.focus();
    });
  }, []);

  useEffect(() => {
    const media = window.matchMedia('(max-width: 1023px)');
    const update = () => setIsCompact(media.matches);
    media.addEventListener('change', update);
    return () => media.removeEventListener('change', update);
  }, []);

  useEffect(() => {
    if (!enabled) {
      stop();
      setIsOpen(false);
      setProcessSetup(null);
      setMessages([]);
      setComposer('');
      setAttachments([]);
      setIncludeContext(true);
      setError('');
      if (!signedInRoute) writeDraft('', false);
    }
  }, [enabled, signedInRoute, stop, writeDraft, setAttachments]);

  useEffect(() => {
    if (!enabled || !isSupported) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'j') {
        event.preventDefault();
        if (isOpen) closeAgent(); else openAgent();
      }
    };
    document.addEventListener('keydown', onKeyDown);
    return () => document.removeEventListener('keydown', onKeyDown);
  }, [enabled, isSupported, isOpen, openAgent, closeAgent]);

  useEffect(() => {
    if (!visible || !isCompact) return;
    const previousOverflow = document.body.style.overflow;
    document.body.style.overflow = 'hidden';
    return () => {
      document.body.style.overflow = previousOverflow;
    };
  }, [visible, isCompact]);

  useEffect(() => {
    if (!isSupported) setIsOpen(false);
  }, [isSupported]);

  const sendMessage = async (text: string, options?: { displayText?: string; context?: AgentContext; intake?: IntakeDraft; files?: File[] }) => {
    let intake = options?.intake;
    const turnContext = includeContext && !intake ? options?.context ?? context : undefined;
    const files = options?.files ?? [];
    const messageText = text.trim().slice(0, 4000);
    const request = messageText || (files.length ? 'Review the attached documents and ask what I need if the goal is unclear.' : '');
    const label = options?.displayText?.trim() || messageText;
    const displayText = label.length > 4000 ? label.slice(0, 4000) + '…' : label;
    if (!request || runRef.current || !isReady || !isSupported || (intakeBusy.current && !intake)) return;
    const controller = new AbortController();
    runRef.current = controller;
    setIsSending(true);
    setError('');
    if (files.length && upload.error) setAttachments(files);
    let documents: Awaited<ReturnType<typeof readAttachments>> = [];
    let input: string;
    try {
      if (files.length) documents = await readAttachments(files, controller.signal);
      controller.signal.throwIfAborted();
      input = agentInput(request, turnContext, detailed, documents);
      // Leave room for session metadata under the Engine's 1 MiB request limit.
      if (files.length && new Blob([JSON.stringify({ input, turnContext })]).size > 1024 * 1024 - 1024) {
        throw new Error('These documents are too large for one message. Send fewer files at a time.');
      }
    } catch (cause) {
      // Keep the whole selection and message available for correction or retry.
      if (runRef.current === controller) {
        runRef.current = null;
        setIsSending(false);
        setUpload({ files, error: agentError(cause).message });
      }
      return;
    }
    if (files.length) setAttachments([]);
    const user: AgentMessage = {
      id: crypto.randomUUID(), role: 'user', text: displayText, context: turnContext,
      attachments: documents.map(({ name, warnings }) => ({ name, warnings })),
    };
    const reply: AgentMessage = { intake, role: 'assistant', text: '', id: crypto.randomUUID(), tools: [], phase: 'working' };
    setMessages(previous => [...previous, user, reply]);
    returnToChat();
    if (!options?.displayText) setComposer('');
    const update = (change: (message: AgentMessage) => AgentMessage) => {
      if (controller.signal.aborted) return;
      setMessages(previous => previous.map(message => message.id === reply.id ? change(message) : message));
    };
    const toolStatus = (id: string, name: string, status: 'running' | 'completed' | 'failed', claimStreamedCall = false) => update(message => ({ ...message,
      tools: updateToolActivity(message.tools, { id, name, status }, claimStreamedCall),
    }));
    const onEvent = (event: HarnestStreamEvent) => {
      if (event.output) update(message => ({ ...message, tools: completedToolActivities(message.tools, event.output) }));
      if (event.type === 'response.continuing') update(message => ({ ...message, phase: 'continuing', continuingFrom: event.name }));
      if (event.type === 'response.text.delta') update(message => ({ ...message, text: message.text + (event.delta ?? '') }));
      if (event.type === 'response.tool_call' && event.name) {
        const name = event.name;
        const designId = processPhase(name) && typeof event.arguments?.design_id === 'string' ? event.arguments.design_id : undefined;
        update(message => ({ ...message, tools: updateToolActivity(message.tools, { id: event.id ?? name, name, status: 'running', designId }) }));
      }
      if (event.type === 'response.tool_result' && event.name) {
        const result = toolResult(event.callId ?? event.name, event.name, event.output);
        update(message => ({ ...message, tools: updateToolActivity(message.tools, result) }));
      }
      if (event.type === 'response.completed' && event.status === 'completed') update(message => ({ ...message, phase: 'completed', text: finalResponseText(event.outputText || message.text, event.output),
        tools: message.tools?.map(tool => tool.status === 'running' ? { ...tool, status: processPhase(tool.name) ? 'partial' : 'completed' } : tool),
      }));
      if (event.type === 'error') throw new Error(typeof event.error === 'string' ? event.error : 'The agent could not complete this response.');
    };
    try {
      const session = sessionRef.current ?? (await harnest.createSession((displayText || files[0]?.name || 'Documents').slice(0, 70), controller.signal)).id;
      controller.signal.throwIfAborted();
      sessionRef.current = session;
      await harnest.streamResponse(input, session, onEvent, controller.signal, async call => {
        controller.signal.throwIfAborted();
        toolStatus(`client:${call.id}`, call.name, 'running', true);
        const output = await executeFrontendTool(call, {
          can,
          getChatDrafts: () => messagesRef.current.flatMap(message => message.cards ?? []).filter(card => card.type === 'draft').map(card => ({ id: card.id, kind: card.kind, source: card.source, revision: card.revision })),
          previewDraft: async (kind, source) => {
            const preview = await previewDraft(kind, source, controller.signal);
            controller.signal.throwIfAborted();
            update(message => ({ ...message, text: '', cards: [...(message.cards ?? []), { id: call.id, type: 'draft', kind, source, preview, revision: 0 }] }));
            return { id: call.id, ...preview };
          },
          askQuestion: async (question, designId) => {
            if ((intake || designId) && current.current.processReviewBlocked) {
              throw new Error('Save your changes in process review before continuing.');
            }
            const saved = await saveIntakeQuestion(intake, designId, question);
            controller.signal.throwIfAborted();
            if (saved) intake = saved;
            const card: QuestionCard = { id: call.id, type: 'question', ...question, status: 'pending' };
            update(message => ({ ...message, phase: 'waiting', intake, text: '', cards: [...(message.cards ?? []), card] }));
            returnToChat();
            setWaitingForAnswer(true);
            try {
              return await waitForAnswer(controller.signal, answer => {
                pendingAnswer.current = {
                  id: call.id, answer,
                  save: saved ? async value => {
                    if (current.current.processReviewBlocked) throw new Error('Save your edits before answering this question.');
                    const updated = await saveIntakeAnswer(saved, value);
                    intake = intakeDraft(updated);
                    update(message => ({ ...message, intake }));
                  } : undefined,
                };
              });
            } finally {
              if (pendingAnswer.current?.id === call.id) pendingAnswer.current = null;
              if (runRef.current === controller) setWaitingForAnswer(false);
            }
          },
          getContext: () => {
            const snapshot = current.current;
            return connectedPageContext(
              snapshot.context,
              snapshot.includeContext,
              draftRef.current,
              can('engine_settings.read') ? () => api.getEngineSettings() : undefined,
              () => current.current.includeContext && current.current.context.path === snapshot.context.path,
            );
          },
          getEngineSettings: () => api.getEngineSettings(),
          getDraft: () => draftRef.current,
          writeDraft: source => writeDraft(source, true),
          openProcessSetup,
          navigate: async path => {
            controller.signal.throwIfAborted();
            if (current.current.processReviewBlocked && current.current.context.path !== path) {
              throw new Error('Save changes to this process before switching pages.');
            }
            if (path.startsWith('/u/processes/')) returnToChat();
            navigate(path);
            const deadline = Date.now() + 5000;
            while (current.current.context.path !== path) {
              controller.signal.throwIfAborted();
              if (Date.now() > deadline) throw new Error('Page navigation did not complete.');
              await new Promise(resolve => setTimeout(resolve, 20));
            }
          },
        }, controller.signal);
        toolStatus(`client:${call.id}`, call.name, output && typeof output === 'object' && 'ok' in output && !output.ok ? 'failed' : 'completed');
        return output;
      }, turnContext);
    } catch (cause) {
      if (!controller.signal.aborted) {
        sessionRef.current = null;
        const failure = agentError(cause);
        setError(failure.message);
        update(message => ({ ...message, phase: 'failed', text: message.text || failure.reply, tools: message.tools?.map(tool => tool.status === 'running' ? { ...tool, status: 'failed' } : tool) }));
      }
    } finally {
      if (runRef.current === controller) { runRef.current = null; setIsSending(false); }
    }
  };

  const guide = (process: ProcessDesign, displayText: string) => {
    setProcessSetup(null);
    // A resumed draft has its own saved context, independent of previous chat turns.
    sessionRef.current = null;
    void sendMessage(processAgentPrompt('intake', process.id), { displayText, intake: intakeDraft(process) });
  };

  const resumeIntake = async (id: string) => {
    if (!processSetup || intakeBusy.current || runRef.current || processReviewBlocked) return;
    intakeBusy.current = true;
    setProcessSetup({ ...processSetup, saving: true, error: undefined });
    try {
      const process = await processDesignAPI.get(id);
      if (!current.current.enabled) return;
      if (!canContinueIntake(process)) {
        setProcessSetup(null);
        if (!current.current.processReviewBlocked) navigate(`/u/processes/${encodeURIComponent(id)}`);
      } else if (process.intakeQuestion || !isReady) {
        setProcessSetup({ draft: process, text: '', files: [] });
      } else {
        guide(process, `Let’s continue “${process.title}”.`);
      }
    } catch (cause) {
      if (current.current.enabled) setProcessSetup({ ...processSetup, error: cause instanceof Error ? cause.message : 'Could not load this draft.' });
    } finally { intakeBusy.current = false; }
  };

  const submitIntake = async (answer?: string) => {
    if (!processSetup || intakeBusy.current || runRef.current || processReviewBlocked) return;
    const { draft, files, source } = processSetup;
    const text = processSetup.text.trim();
    if (!draft && !text && !files.length) return;
    intakeBusy.current = true;
    setProcessSetup({ ...processSetup, saving: true, error: undefined });
    let saved = draft;
    let uploaded = 0;
    try {
      if (draft?.intakeQuestion) {
        if (!answer?.trim()) throw new Error('Enter your answer to continue.');
        saved = await saveIntakeAnswer(draft, answer);
      } else if (!saved) {
        const description = source && includeContext ? `Process context: ${source}\n\n${text}` : text;
        saved = await processDesignAPI.create(intakeTitle(text, files), description);
      }
      saved = await uploadProcessDocuments(saved, files, updated => { saved = updated; uploaded++; });
      if (!current.current.enabled) return;
      if (isReady) {
        const label = answer || [text, ...files.map(file => file.name)].filter(Boolean).join('\n') || `Let’s continue “${saved.title}”.`;
        guide(saved, label);
      } else {
        setProcessSetup({ draft: saved, files: [], text: '' });
      }
    } catch (cause) {
      if (current.current.enabled) setProcessSetup({
        ...processSetup, draft: saved, files: files.slice(uploaded),
        error: cause instanceof Error ? cause.message : 'Could not save your progress.',
      });
    } finally { intakeBusy.current = false; }
  };

  const newConversation = () => { stop(); setProcessSetup(null); setAttachments([]); setMessages([]); setComposer(''); setError(''); };

  const answerQuestion = async (id: string, answer: string) => {
    if (pendingAnswer.current?.id !== id || !answer.trim()) return;
    const pending = pendingAnswer.current;
    // Keep the card editable on a failed write. The suspended model cannot
    // continue until the user's exact reply is durable.
    await pending.save?.(answer);
    if (pendingAnswer.current !== pending) return;
    pendingAnswer.current = null;
    setMessages(previous => previous.map(message => ({ ...message, cards: message.cards?.map(card => card.type === 'question' && card.id === id ? { ...card, status: 'answered', answer: answer.trim().slice(0, 5000) } : card) })));
    pending.answer(answer);
  };
  const editChatDraft = (id: string, source: string) => {
    setMessages(previous => previous.map(message => ({ ...message, cards: message.cards?.map(card => card.type === 'draft' && card.id === id ? { ...card, source, revision: card.revision + 1 } : card) })));
  };

  return (
    <AgentStateContext.Provider value={{ isEnabled: enabled, agentStatus, checkingAgentStatus, refreshAgentStatus, isOpen: visible, isSupported, isCompact, openAgent, closeAgent,
      processSetup: processSetup?.hidden ? null : processSetup, submitIntake, resumeIntake, setProcessSetup, openProcessSetup, returnToChat, processReviewBlocked, setProcessReviewBlocked,
      context, setContextDetail, includeContext, setIncludeContext, detailed, setDetailed, waitingForAnswer, answerQuestion, editChatDraft, messages, composer, setComposer,
      attachments: upload.files, setAttachments, sendMessage, newConversation, isSending, error: upload.error || error, stop, rulebookDraft, editRulebookDraft, setRulebookEditorOpen }}>
      {children}
      <AgentToggleButton />
      {visible && <AgentSidebar isCompact={isCompact} />}
    </AgentStateContext.Provider>
  );
}
