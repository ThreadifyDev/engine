import { useCallback, useEffect, useRef, useState, type ChangeEvent } from 'react';
import { Link, useParams } from 'react-router';
import { Check, CheckCircle2, Copy, Download, FileText, ListChecks, Loader2, Play, Save, Sparkles, Square, Trash2, Upload } from 'lucide-react';
import ProcessMarkdown from '~/components/processes/ProcessMarkdown';
import WorkspacePage from '~/components/WorkspacePage';
import Alert from '~/components/Alert';
import { processActivity } from '~/components/agent/process-activity';
import { useAgent } from '~/components/agent/agent-context';
import { usePermissions } from '~/components/SessionProvider';
import UnderstandingEditor, { ProcessField, processButton, processInput } from '~/components/processes/UnderstandingEditor';
import MarkdownField from '~/components/processes/MarkdownField';
import ArtifactReview from '~/components/processes/ArtifactReview';
import ArtifactNavigator from '~/components/processes/ArtifactNavigator';
import { GuideDisclosure } from '~/components/GettingStartedGuide';
import { TabBar } from '~/components/TabBar';
import { recordProcessAnswer, type DecisionKind } from '~/lib/process-questions';
import {
  artifactDisplayName, artifactFilename, openProcessEditor, processAgentLabel, processAgentPrompt, processChanges, processResume, processDesignAPI, ProcessDesignError, receiveProcess, receiveProcessProgress, taskReview, uploadProcessDocuments,
  type ProcessDesign, type ProcessDocument, type ProcessEditorState, type ProcessStage, type ProcessValidation,
} from '~/lib/process-design';

const errorText = (error: unknown) => error instanceof Error ? error.message : 'The process could not be updated. Try again.';

function download(name: string, contents: string, type = 'text/plain') {
  const url = URL.createObjectURL(new Blob([contents], { type }));
  const link = document.createElement('a'); link.href = url; link.download = name; link.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function DocumentPreview({ document }: { document: ProcessDocument }) {
  return <GuideDisclosure openLabel="Read extracted content" closeLabel="Hide extracted content" icon={FileText} className="mt-3">
    <DocumentPreviewContent document={document} />
  </GuideDisclosure>;
}

function DocumentPreviewContent({ document }: { document: ProcessDocument }) {
  const preview: { label: string; text: string }[] = [];
  let remaining = 20_000;
  for (const section of document.sections?.length ? document.sections : [{ label: 'Extracted text', text: document.text }]) {
    preview.push({ label: section.label, text: section.text.slice(0, remaining) });
    remaining -= section.text.length;
    if (remaining <= 0) break;
  }
  return <div className="text-xs text-stone-600"><p className="font-mono text-[10px]">Source ID: {document.id}</p>
      <div className="mt-3 max-h-80 overflow-auto whitespace-pre-wrap rounded bg-white p-3">{preview.map((section, i) => <section key={i} className="mb-4"><h4 className="mb-2 font-bold">{section.label}</h4><p>{section.text}</p></section>)}</div>
      <div className="mt-2 flex flex-wrap items-center gap-3"><span>Preview shows up to 20,000 characters.</span><button type="button" className="font-semibold underline" onClick={() => download(`${document.name.replace(/[^A-Za-z0-9_.-]/g, '_')}.extracted.txt`, document.text)}>Download all extracted text</button></div>
  </div>;
}

export default function ProcessWorkspace() {
  const { designID = '' } = useParams();
  const { can } = usePermissions();
  const agent = useAgent();
  const [state, setState] = useState<ProcessEditorState | null>(null);
  const stateRef = useRef(state); stateRef.current = state;
  // Follow saved progress until the user chooses a step or starts editing.
  const [selectedTab, setTab] = useState<ProcessStage | null>(null);
  const tab = selectedTab ?? (state ? processResume(state.remote).tab : 'sources');
  const [selectedArtifact, setSelectedArtifact] = useState('');
  const [busy, setBusy] = useState('');
  const [error, setError] = useState('');
  const [syncError, setSyncError] = useState('');
  const [notice, setNotice] = useState('');
  const [validation, setValidation] = useState<{ revision: number; value: ProcessValidation } | null>(null);
  const [copied, setCopied] = useState('');
  const requestEpoch = useRef(0);
  const mutating = useRef(false);
  const uploadInput = useRef<HTMLInputElement>(null);
  const permitted = can('agent.use');
  const ready = agent.isEnabled && agent.agentStatus.status === 'ready';
  const { setContextDetail, setProcessReviewBlocked } = agent;
  useEffect(() => {
    setProcessReviewBlocked(Boolean(state?.dirty || busy));
    return () => setProcessReviewBlocked(false);
  }, [state?.dirty, busy, setProcessReviewBlocked]);
  const savedTitle = state?.remote.id === designID ? state.remote.title : undefined;
  useEffect(() => {
    const path = `/u/processes/${designID}`;
    setContextDetail(path, savedTitle);
    return () => setContextDetail(path);
  }, [designID, savedTitle, setContextDetail]);

  const accept = useCallback((process: ProcessDesign, saved = false) => {
    setState(current => saved ? openProcessEditor(process) : receiveProcess(current, process));
  }, []);

  useEffect(() => {
    setState(null); setError(''); setValidation(null); setTab(null); setNotice(''); setSyncError(''); setSelectedArtifact('');
    if (!permitted) return;
    const controller = new AbortController();
    let inFlight = false;
    let loaded = false;
    const poll = async () => {
      if (inFlight || mutating.current || controller.signal.aborted) return;
      inFlight = true; const epoch = requestEpoch.current;
      try {
        const progress = loaded ? await processDesignAPI.progress(designID, controller.signal) : null;
        if (controller.signal.aborted || epoch !== requestEpoch.current) return;
        if (!progress || stateRef.current?.remote.revision !== progress.revision || stateRef.current?.remote.id !== designID) {
          const process = await processDesignAPI.get(designID, controller.signal);
          if (!controller.signal.aborted && epoch === requestEpoch.current) {
            accept(process);
            loaded = true;
          }
        } else {
          setState(current => current ? receiveProcessProgress(current, progress) : current);
        }
        setSyncError('');
      } catch (error) {
        if (!controller.signal.aborted) setSyncError(errorText(error));
      } finally { inFlight = false; }
    };
    void poll();
    const interval = setInterval(poll, 2500);
    return () => { controller.abort(); clearInterval(interval); requestEpoch.current++; };
  }, [designID, permitted, accept]);

  useEffect(() => {
    if (!state?.dirty) return;
    const warn = (event: BeforeUnloadEvent) => { event.preventDefault(); event.returnValue = ''; };
    window.addEventListener('beforeunload', warn);
    return () => window.removeEventListener('beforeunload', warn);
  }, [state?.dirty]);

  const mutate = async (label: string, operation: () => Promise<ProcessDesign>, preserveEdits = false) => {
    if (mutating.current) return undefined;
    mutating.current = true; requestEpoch.current++; setBusy(label); setError(''); setNotice('');
    try {
      const process = await operation(); accept(process, !preserveEdits); setValidation(null); return process;
    } catch (error) {
      setError(errorText(error));
      // Receipts can have been saved before a later resource fails. Keep manual
      // edits if a stale revision is rejected, while still refreshing progress.
      try { accept(await processDesignAPI.get(designID)); } catch { /* retain original error */ }
      if (error instanceof ProcessDesignError && error.status === 409) setNotice('Your unsaved changes are still here. Compare them with the saved version before reloading.');
    } finally { mutating.current = false; requestEpoch.current++; setBusy(''); }
    return undefined;
  };

  const edit = (patch: Partial<ProcessDesign>) => {
    setTab(tab);
    setState(current => current ? { ...current, working: { ...current.working, ...patch }, dirty: true } : current);
    setValidation(null); setCopied(''); setNotice('');
  };

  const save = async () => {
    const current = stateRef.current;
    if (!current || !current.dirty || current.conflict) return;
    const saved = await mutate('Saving', () => processDesignAPI.update(designID, processChanges(current)));
    if (saved) setNotice('Changes saved.');
  };

  const confirmAnswer = async (kind: DecisionKind, question: string, answer: string) => {
    const current = stateRef.current;
    if (!current || current.conflict || mutating.current || current.remote.receipts.length || current.remote.run?.status === 'running') {
      throw new Error('Finish the active run or resolve the draft conflict before confirming an answer. Your text is still here.');
    }
    const understanding = recordProcessAnswer(current.working.understanding!, kind, question, answer);
    const candidate = { ...current, working: { ...current.working, understanding }, dirty: true };
    const saved = await mutate('Saving answer', () => processDesignAPI.update(designID, processChanges(candidate)));
    if (!saved) throw new Error('The answer was not confirmed. Your text is still here; check the error above and try again.');
    setNotice(kind === 'question' ? 'Answer confirmed and saved.' : 'Resolution confirmed and saved.');
  };

  const launch = (phase: 'analysis' | 'generation') => {
    if (!ready || agent.isSending || stateRef.current?.dirty) return;
    agent.openAgent();
    agent.sendMessage(processAgentPrompt(phase, designID), { displayText: processAgentLabel(phase, savedTitle ?? '') });
    setNotice(phase === 'analysis' ? 'The agent is starting or continuing the analysis. Progress will appear below.' : 'The agent is starting or continuing generation from your confirmed understanding.');
    setTab(phase === 'analysis' ? 'understanding' : 'files');
  };

  const approve = async () => {
    const current = stateRef.current;
    if (!current || current.dirty || current.conflict || agent.isSending || !ready) return;
    const approved = await mutate('Confirming understanding', () => processDesignAPI.approve(designID, current.baseRevision));
    if (approved) {
      agent.openAgent(); agent.sendMessage(processAgentPrompt('generation', designID), { displayText: processAgentLabel('generation', approved.title) }); setTab('files');
      setNotice('Understanding confirmed. The agent will generate files for your review.');
    }
  };

  const upload = async (event: ChangeEvent<HTMLInputElement>) => {
    const files = Array.from(event.target.files ?? []); event.target.value = '';
    const current = stateRef.current;
    if (!current || current.dirty || !files.length) return;
    await mutate('Uploading documents', () => uploadProcessDocuments(current.remote, files, process => accept(process, true)));
  };

  const validate = async () => {
    if (!state || state.dirty || busy) return;
    mutating.current = true; requestEpoch.current++; setBusy('Validating'); setError('');
    try { const value = await processDesignAPI.validate(designID, state.baseRevision); setValidation({ revision: state.baseRevision, value }); }
    catch (error) { setError(errorText(error)); }
    finally { mutating.current = false; requestEpoch.current++; setBusy(''); }
  };

  const stop = async () => {
    const run = stateRef.current?.remote.run;
    if (!run) return;
    const cancelled = await mutate('Stopping', () => processDesignAPI.cancel(designID, run.id), true);
    if (cancelled) agent.stop();
  };

  const process = state?.working;
  const remote = state?.remote;
  const run = remote?.run;
  const running = run?.status === 'running';
  const activity = running && run.phase === 'generation' ? processActivity(run) : undefined;
  const needsSave = activity && activity.completed === activity.total;
  const locked = Boolean(busy || remote?.receipts?.length || agent.processSetup?.saving);
  const unchanged = Boolean(state && !state.dirty && !state.conflict);
  const actionReady = unchanged && ready && !agent.isSending && !busy && !agent.processSetup?.saving;
  const artifact = process?.artifacts.find(item => item.id === selectedArtifact) ?? process?.artifacts[0];
  const checked = validation && validation.revision === remote?.revision && !state?.dirty ? validation.value : null;
  const allCreated = Boolean(remote?.artifacts.length && remote.receipts.length === remote.artifacts.length);
  const canApply = Boolean(remote?.artifacts.every(item => item.kind === 'profile' ? can('entity_profile_type.update') : item.kind === 'webhook' ? can('rulebook.update.*') || can('fused_connector.update') || can('nango_connector.update') : item.kind === 'job' ? can('rulebook.update.*') : can('rulebook.create') || can('rulebook.update.*')));

  return <WorkspacePage wide fullWidthTitle eyebrow="Process review" title={process?.title || 'Your process'}
    description="Review the agent’s understanding, then check the generated files before creating drafts."
    actions={agent.isEnabled ? <>
      <button type="button" className={processButton} onClick={() => agent.openProcessSetup()}>Start or resume a process</button>
      {!agent.isOpen && <button type="button" className={processButton} onClick={agent.openAgent}><Sparkles className="h-4 w-4" />Open agent</button>}
    </> : permitted && <Link className={processButton} to="/u/processes">Saved processes</Link>}>
    {!permitted ? <Alert type="error" message="You need agent access to view this process." /> : !state || !process || !remote ? syncError ? <div role="alert"><Alert type="error" message={syncError} /></div> : <p role="status" className="rounded-2xl border-[3px] border-ink bg-white px-6 py-10 text-sm text-stone-600">Loading process…</p> : <>
      {syncError && <div role="status" className="mb-4"><Alert type="error" message={`Progress could not be refreshed: ${syncError}`} /></div>}
      {error && <div role="alert" className="mb-4"><Alert type="error" message={error} /></div>}
      {notice && <div role="status" className="mb-4"><Alert type="info" message={notice} /></div>}
      {!ready && <div className="mb-4"><Alert type="info" message={`${agent.agentStatus.status === 'starting' ? 'The agent is starting.' : 'The agent is unavailable.'} You can still review and edit this saved process.`} /></div>}
      {run && <section aria-labelledby="process-progress-heading" className="mb-6 rounded-2xl border-[3px] border-ink bg-white p-5 shadow-md sm:p-6">
        <div className="flex flex-wrap items-center justify-between gap-3"><div><h2 id="process-progress-heading" className="text-xl">{run.phase === 'analysis' ? 'Process analysis' : 'Resource generation'}</h2><p className="mt-1 text-xs text-stone-500">{run.tasks.filter(task => task.status === 'completed').length} of {run.tasks.length} tasks complete · {needsSave ? agent.isSending ? 'saving' : 'save pending' : run.status}</p></div>
          <div className="flex gap-2">{running && <button type="button" className={processButton} disabled={Boolean(busy)} onClick={stop}><Square className="h-3 w-3" />Stop tasks</button>}
            {run.status !== 'completed' && <button type="button" className={processButton} disabled={!actionReady || run.status === 'cancelled'} onClick={() => launch(run.phase)}><Play className="h-3.5 w-3.5" />{needsSave ? 'Finish saving' : `Continue ${run.phase}`}</button>}</div>
        </div>
        <GuideDisclosure openLabel="Specialist tasks and reviewer findings" closeLabel="Hide specialist tasks and reviewer findings" icon={ListChecks} className="mt-3">
        <ul className="grid max-h-96 gap-2 overflow-auto md:grid-cols-2">{run.tasks.map(task => <li key={task.id} className="flex items-start gap-2 rounded-lg bg-stone-50 px-3 py-2 text-xs">
          {task.status === 'running' ? <Loader2 className="mt-0.5 h-3.5 w-3.5 shrink-0 animate-spin" /> : task.status === 'completed' ? <CheckCircle2 className="mt-0.5 h-3.5 w-3.5 shrink-0 text-emerald-700" /> : <span className="mt-1 h-2 w-2 shrink-0 rounded-full bg-stone-300" />}
          <div className="min-w-0 flex-1"><span className="font-semibold">{task.label}</span><span className="ml-2 text-stone-500">{task.repairAttempt ? `Fixing validation errors · attempt ${task.repairAttempt}` : task.status}</span>{task.error && <p className="mt-1 break-words text-red-700">{task.error}</p>}{taskReview(task) && <GuideDisclosure openLabel="Reviewer findings" closeLabel="Hide reviewer findings" icon={CheckCircle2} className="mt-2 rounded border border-stone-200 bg-white p-2"><ProcessMarkdown>{taskReview(task)!}</ProcessMarkdown></GuideDisclosure>}</div>
        </li>)}</ul></GuideDisclosure>
      </section>}

      {state.conflict && <div role="alert" className="mb-4"><Alert type="warning" message={<>
        <p className="font-bold">A newer version was saved while you were editing.</p><p className="mt-1">Your changes are preserved below. Download them before loading the saved version; saving is blocked until you reconcile this change.</p>
        <div className="mt-3 flex flex-wrap gap-2"><button type="button" className={processButton} onClick={() => download('unsaved-process-changes.json', JSON.stringify(process, null, 2), 'application/json')}>Download my changes</button>
          <button type="button" className={processButton} onClick={() => { setState(openProcessEditor(remote)); setValidation(null); }}>Discard my edits and load saved version</button></div>
      </>} /></div>}

      <div className="mb-5 flex min-w-0 flex-col gap-3 xl:flex-row xl:items-center">
        <div className="min-w-0 xl:flex-1">
          <TabBar<ProcessStage> label="Process review views" value={tab} panelId="process-review-panel" onChange={next => { if (!state.dirty) setTab(next); }} items={[
            { value: 'sources', label: '1. Explain or upload', shortLabel: 'Sources', disabled: state.dirty && tab !== 'sources' },
            { value: 'understanding', label: '2. Confirm understanding', shortLabel: 'Process', disabled: state.dirty && tab !== 'understanding' },
            { value: 'files', label: `3. Review files (${process.artifacts.length})`, shortLabel: `Files (${process.artifacts.length})`, disabled: state.dirty && tab !== 'files' },
          ]} />
        </div>
        <div className="flex items-center justify-between gap-3 xl:shrink-0"><span className="min-w-0 text-xs text-stone-500">{state.dirty ? 'Unsaved changes' : `Saved · revision ${remote.revision}`}</span><button type="button" className={`${processButton} shrink-0 bg-pitch`} disabled={!state.dirty || state.conflict || Boolean(busy) || Boolean(remote.receipts.length)} onClick={save}>{busy === 'Saving' ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Save className="h-3.5 w-3.5" />}Save changes</button></div>
      </div>

      {tab === 'sources' && <section id="process-review-panel" role="tabpanel" aria-label="Explanation and documents" className="space-y-6 rounded-2xl border-[3px] border-ink bg-white p-5 shadow-md sm:p-7">
        <ProcessField label="Process name"><input className={processInput} disabled={locked} maxLength={200} value={process.title} onChange={e => edit({ title: e.target.value })} /></ProcessField>
        <MarkdownField label="Explain the entire process" hint="Changes to this explanation or the documents require a new analysis and confirmation." disabled={locked} maxLength={1_000_000} value={process.description} onChange={description => edit({ description })} />
        <section aria-labelledby="documents-heading" className="rounded-xl border-2 border-dashed border-stone-300 p-4">
          <div className="flex flex-wrap items-center justify-between gap-3"><div><h2 id="documents-heading" className="text-lg">Process documents</h2><p className="mt-1 text-xs text-stone-500">PDF, DOCX, Markdown, or plain text · up to 10 MB and 10,000 characters of extracted text per document. Split longer policies into smaller documents and upload them separately.</p></div><button type="button" className={processButton} disabled={locked || state.dirty || state.conflict} onClick={() => uploadInput.current?.click()}><Upload className="h-4 w-4" />Upload documents</button><input ref={uploadInput} type="file" multiple accept=".pdf,.docx,.md,.markdown,.txt" className="hidden" aria-label="Upload process documents" onChange={upload} /></div>
          {state.dirty && <p className="mt-2 text-xs text-amber-700">Save your edits before adding or removing documents.</p>}
          {!process.documents.length && <p className="mt-5 text-sm text-stone-500">Use your existing procedures, onboarding guides, or operating manuals. An explanation alone also works.</p>}
          <ul className="mt-4 space-y-3">{process.documents.map(document => <li key={document.id} className="rounded-lg border border-stone-200 bg-stone-50 p-3">
            <div className="flex items-start gap-3"><FileText className="mt-1 h-4 w-4 shrink-0 text-stone-500" /><div className="min-w-0 flex-1"><p className="break-words text-sm font-semibold">{document.name}</p><p className="mt-1 text-xs text-stone-500">{document.status === 'partial' ? 'Partially extracted — review warnings' : 'Ready for analysis'} · {(document.size / 1024).toFixed(0)} KB</p></div><button type="button" className="rounded p-1 text-stone-400 hover:text-red-700 disabled:opacity-40" disabled={locked || state.dirty || state.conflict} aria-label={`Remove ${document.name}`} onClick={() => mutate('Removing document', () => processDesignAPI.removeDocument(designID, document.id, state.baseRevision))}><Trash2 className="h-4 w-4" /></button></div>
            {!!document.warnings?.length && <ul className="mt-2 list-disc space-y-1 pl-5 text-xs text-amber-800">{document.warnings.map((warning, i) => <li key={i}>{warning}</li>)}</ul>}
            <DocumentPreview document={document} />
          </li>)}</ul>
        </section>
        <div className="flex flex-wrap items-center gap-4"><button type="button" className={`${processButton} bg-pitch px-5 py-3 text-sm`} disabled={!actionReady || locked || running || (!process.description.trim() && !process.documents.length)} onClick={() => launch('analysis')}><Sparkles className="h-4 w-4" />{process.understanding ? 'Analyze updated process' : 'Analyze process'}</button><p className="max-w-lg text-xs leading-5 text-stone-500">Large documents are analyzed in smaller tasks, then brought together for you to review. No resources are created yet.</p></div>
      </section>}

      {tab === 'understanding' && <section id="process-review-panel" role="tabpanel" aria-label="Understanding" className="space-y-5 rounded-2xl border-[3px] border-ink bg-white p-5 shadow-md sm:p-7">
        <div><h2 className="text-2xl">Here is our understanding</h2><p className="mt-2 text-sm leading-6 text-stone-500">Check the business meaning and proposed resource boundaries. Your confirmation becomes the shared context used by every specialist.</p></div>
        {process.understanding ? <>
          {remote.approval && <Alert type="success" message="Understanding confirmed. Editing it requires a new confirmation." />}
          <UnderstandingEditor value={process.understanding} documents={process.documents} onChange={understanding => edit({ understanding })} onAnswer={confirmAnswer} disabled={locked || running} />
          <div className="flex flex-wrap items-center gap-3 border-t border-stone-200 pt-5">
            <button type="button" className={`${processButton} bg-pitch px-4 py-3 text-sm`} disabled={!actionReady || locked || running || process.understanding.questions.length > 0} onClick={remote.approval ? () => launch('generation') : approve}><Check className="h-4 w-4" />{remote.approval ? 'Generate from confirmed understanding' : 'This is correct — generate drafts'}</button>
            {process.understanding.questions.length > 0 && <p className="text-xs text-amber-700">Resolve the open questions before confirming.</p>}
          </div>
          <p className="text-xs leading-5 text-stone-500">This confirms your understanding and starts generation. You will review the generated source before approving resource creation.</p>
        </> : <p className="rounded-xl border-2 border-dashed border-stone-300 p-6 text-sm text-stone-500">{running ? 'Analysis is in progress. The combined understanding will appear here.' : 'Add your explanation or documents, then ask the agent to analyze the process.'}</p>}
      </section>}

      {tab === 'files' && <section id="process-review-panel" role="tabpanel" aria-label="Generated files" className="process-files min-w-0 space-y-5">
        {!process.artifacts.length ? <div className="rounded-2xl border-[3px] border-ink bg-white px-6 py-10 text-sm text-stone-600 shadow-md">{needsSave && !agent.isSending
          ? 'Review is complete. Choose Finish saving to assemble the saved work without generating it again.'
          : activity ? <><strong className="block">{activity.label}</strong>{activity.detail}</>
          : 'Confirm the process understanding to generate the rulebooks, jobs, and profiles for review.'}</div> : <>
          <div className="process-file-layout grid min-w-0 grid-cols-[minmax(0,1fr)] items-start gap-4">
            <ArtifactNavigator artifacts={process.artifacts} selectedId={artifact?.id} onSelect={setSelectedArtifact} />
            {artifact && <div className="min-w-0 overflow-hidden rounded-2xl border-[3px] border-ink bg-white shadow-md">
              <div className="space-y-3 border-b border-stone-200 p-4"><div className="flex flex-wrap items-start justify-between gap-3"><div className="min-w-0 flex-1 basis-48">
                <p className="mb-1 text-xs font-semibold text-stone-500">Resource {process.artifacts.indexOf(artifact) + 1} of {process.artifacts.length} · <span className="capitalize">{artifact.kind}</span></p>
                <h2 className="font-sans text-lg font-extrabold leading-6 [overflow-wrap:anywhere]">{artifactDisplayName(artifact)}</h2>
                <p className="mt-1 font-mono text-[10px] leading-4 text-stone-500 [overflow-wrap:anywhere]">{artifactFilename(artifact)}</p>
              </div><div className="flex flex-wrap gap-2">
                <button type="button" className={processButton} onClick={async () => { try { await navigator.clipboard.writeText(artifact.source); setCopied(artifact.id); } catch { setError('Could not copy. Select the code and copy it manually.'); } }}><Copy className="h-3.5 w-3.5" />{copied === artifact.id ? 'Copied' : 'Copy'}</button>
                <button type="button" className={processButton} onClick={() => download(artifactFilename(artifact), artifact.source)}><Download className="h-3.5 w-3.5" />Download</button>
              </div></div></div>
              <ArtifactReview key={artifact.id} artifact={artifact} understanding={process.understanding} locked={locked}
                onChange={source => edit({ artifacts: process.artifacts.map(item => item.id === artifact.id ? { ...item, source, summary: '' } : item) })} />
              {checked?.artifacts.find(item => item.id === artifact.id)?.errors.map((message, i) => <p key={i} className="border-t border-red-100 bg-red-50 px-4 py-2 text-xs text-red-800">{message}</p>)}
            </div>}
          </div>
          {process.review && <GuideDisclosure openLabel="Process review findings" closeLabel="Hide process review findings" icon={CheckCircle2} className="rounded-2xl border-[3px] border-ink bg-white p-5 shadow-md sm:p-6"><ProcessMarkdown>{process.review}</ProcessMarkdown></GuideDisclosure>}
          <section className="rounded-2xl border-[3px] border-ink bg-white p-5 shadow-md sm:p-6">
            <h2 className="text-xl">Review and create drafts</h2><p className="mt-2 text-sm leading-6 text-stone-500">Approve these exact saved files to create {process.artifacts.length} resources. They will be saved as drafts; this does not activate the process or run jobs.</p>
            {state.dirty && <p className="mt-2 text-xs text-amber-700">Save code changes before validating or approving.</p>}
            {checked && <div role="status" className="mt-3"><Alert type={checked.valid ? 'success' : 'error'} message={<>{checked.valid ? 'Code and dependency validation passed. External services were not called.' : 'Some files failed validation. Review the errors before creating resources.'}{!checked.valid && <ul className="mt-2 list-disc pl-5">{checked.artifacts.filter(item => !item.valid).map(item => <li key={item.id}>{process.artifacts.find(file => file.id === item.id)?.name || item.id}: {item.errors.join('; ')}</li>)}</ul>}</>} /></div>}
            <div className="mt-4 flex flex-wrap gap-3"><button type="button" className={processButton} disabled={!unchanged || Boolean(busy) || running} onClick={validate}>{busy === 'Validating' ? <Loader2 className="h-4 w-4 animate-spin" /> : <CheckCircle2 className="h-4 w-4" />}Validate files</button>
              <button type="button" className={`${processButton} bg-pitch`} disabled={!unchanged || !checked?.valid || Boolean(busy) || running || allCreated || !canApply} onClick={() => mutate('Creating resources', () => processDesignAPI.apply(designID, state.baseRevision))}>{busy === 'Creating resources' ? <Loader2 className="h-4 w-4 animate-spin" /> : <Check className="h-4 w-4" />}{allCreated ? 'Resources created' : remote.receipts.length ? 'Approve and create remaining drafts' : 'Approve and create drafts'}</button>
              <button type="button" className={processButton} onClick={() => download('process-resources.json', JSON.stringify({ understanding: process.understanding, artifacts: process.artifacts }, null, 2), 'application/json')}><Download className="h-4 w-4" />Download source bundle</button>
            </div>
            {!canApply && <p className="mt-3 text-xs text-amber-700">Creating this set requires permissions for every resource kind. You can still copy or download the source.</p>}
          </section>
        </>}
        {!!remote.receipts.length && <section className="rounded-2xl border-[3px] border-ink bg-mint/30 p-5 shadow-md sm:p-6"><h2 className="text-xl">Created resources</h2><p className="mt-1 text-xs text-stone-600">{remote.receipts.length} of {process.artifacts.length} drafts saved. These version receipts are retained if another save needs to be retried.</p><ul className="mt-3 space-y-2">{remote.receipts.map(receipt => <li key={receipt.artifactId} className="rounded-xl border-2 border-ink bg-white p-3 text-sm"><div className="flex flex-wrap items-center gap-2"><CheckCircle2 className="h-4 w-4 text-emerald-700" /><span className="font-bold">{receipt.name}</span><span className="text-xs text-stone-500">{receipt.kind} · version {receipt.version} · draft</span>{receipt.kind === 'rulebook' && <Link className="ml-auto text-xs font-semibold underline" to={`/u/rulebooks/${encodeURIComponent(receipt.id)}/versions/${receipt.version}`}>Open rulebook</Link>}{receipt.kind === 'webhook' && <Link className="ml-auto text-xs font-semibold underline" to="/u/connectors/webhooks">Open webhooks</Link>}{receipt.kind === 'profile' && <Link className="ml-auto text-xs font-semibold underline" to="/u/profiles">Open profile library</Link>}</div><p className="mt-1 break-all font-mono text-[10px] text-stone-400">{receipt.id}</p></li>)}</ul></section>}
      </section>}
    </>}
  </WorkspacePage>;
}
