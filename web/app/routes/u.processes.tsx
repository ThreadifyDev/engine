import { useEffect, useState, type FormEvent } from 'react';
import { Link, useNavigate, useSearchParams } from 'react-router';
import { ArrowRight, FileText, Loader2, Sparkles } from 'lucide-react';
import WorkspacePage from '~/components/WorkspacePage';
import Alert from '~/components/Alert';
import { usePermissions } from '~/components/SessionProvider';
import { useAgent } from '~/components/agent/agent-context';
import { ProcessField, processButton, processInput } from '~/components/processes/UnderstandingEditor';
import { processDesignAPI, type ProcessDesign } from '~/lib/process-design';

export default function Processes() {
  const navigate = useNavigate();
  const [params] = useSearchParams();
  const { can } = usePermissions();
  const { isEnabled, openAgent } = useAgent();
  const [title, setTitle] = useState('');
  const [description, setDescription] = useState(() => params.get('context') ? `Process context: ${params.get('context')}\n\n` : '');
  const [items, setItems] = useState<ProcessDesign[]>([]);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const permitted = can('agent.use');

  useEffect(() => {
    if (!permitted) { setLoading(false); return; }
    const controller = new AbortController();
    processDesignAPI.list(controller.signal).then(result => setItems(result.items ?? []))
      .catch(error => { if (!controller.signal.aborted) setError(error instanceof Error ? error.message : 'Could not load your process drafts.'); })
      .finally(() => { if (!controller.signal.aborted) setLoading(false); });
    return () => controller.abort();
  }, [permitted]);

  const create = async (event: FormEvent) => {
    event.preventDefault(); if (busy) return;
    setBusy(true); setError('');
    try {
      const process = await processDesignAPI.create(title.trim(), description.trim());
      navigate(`/u/processes/${process.id}`);
      openAgent();
    } catch (error) { setError(error instanceof Error ? error.message : 'Could not save the process.'); }
    finally { setBusy(false); }
  };

  return <WorkspacePage wide eyebrow="Build with your agent" title="Your business, in your words"
    description="Explain how work happens or upload your process documents. Review our understanding, then turn it into connected rulebooks, jobs, and entity profiles.">
    {!permitted ? <Alert type="error" message="You need agent access to design a process. Ask a workspace administrator for access." /> : <>
      {!isEnabled && <div className="mb-5"><Alert type="info" message="Enable the Threadify agent to analyze and generate. You can still review your saved process drafts." /></div>}
      {error && <div role="alert" className="mb-5"><Alert type="error" message={error} /></div>}
      <div className="grid items-start gap-7 xl:grid-cols-[minmax(0,1.3fr)_minmax(280px,1fr)]">
        <form onSubmit={create} className="space-y-5 rounded-2xl border-[3px] border-ink bg-white p-5 shadow-md sm:p-7">
          <div className="flex items-center gap-3"><span className="rounded-xl border-2 border-ink bg-cloud-light p-2"><Sparkles className="h-5 w-5" /></span><h2 className="text-xl">Start a process</h2></div>
          <ProcessField label="Process name"><input required disabled={busy} maxLength={200} className={processInput} value={title} onChange={event => setTitle(event.target.value)} placeholder="For example, supplier onboarding" /></ProcessField>
          <ProcessField label="Explain your process" hint="Include who does what, the services you use, what gets checked, and what happens when things go wrong. You can add documents on the next screen.">
            <textarea disabled={busy} className={processInput} rows={12} maxLength={1_000_000} value={description} onChange={event => setDescription(event.target.value)} placeholder="When a new supplier joins, our operations team checks their registration using…" />
          </ProcessField>
          <button disabled={busy || !title.trim()} className={`${processButton} bg-pitch px-5 py-3 text-sm`}>{busy ? <Loader2 className="h-4 w-4 animate-spin" /> : <ArrowRight className="h-4 w-4" />}Save and add documents</button>
          <p className="text-xs leading-5 text-stone-500">Your process is saved privately to your workspace account. You will confirm the understanding and review generated code before resources are created.</p>
        </form>
        <section aria-labelledby="saved-processes-heading" className="rounded-2xl border-[3px] border-ink bg-white p-5 shadow-md sm:p-6">
          <h2 id="saved-processes-heading" className="mb-4 text-xl">Continue a process</h2>
          {loading ? <p role="status" className="text-sm text-stone-500">Loading saved drafts…</p> : !items.length ? <p className="text-sm leading-6 text-stone-500">Your saved processes will appear here. You can return after closing the agent or reloading the page.</p> : <ul className="divide-y divide-stone-100">
            {items.map(item => <li key={item.id}><Link to={`/u/processes/${item.id}`} className="flex gap-3 rounded-lg py-4 focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark">
              <FileText className="mt-1 h-5 w-5 shrink-0 text-stone-400" /><div className="min-w-0 flex-1"><p className="break-words text-sm font-bold text-ink">{item.title}</p><p className="mt-1 text-xs text-stone-500">{item.run?.status === 'running' ? `${item.run.phase === 'analysis' ? 'Analysis' : 'Generation'} in progress` : item.receipts?.length ? `${item.receipts.length} resources created` : item.artifactCount ? `${item.artifactCount} files ready to review` : item.approval ? 'Understanding confirmed' : item.hasUnderstanding || item.understanding ? 'Understanding ready to review' : 'Ready for your explanation and documents'}</p></div><ArrowRight className="mt-1 h-4 w-4 shrink-0 text-stone-400" />
            </Link></li>)}
          </ul>}
        </section>
      </div>
    </>}
  </WorkspacePage>;
}
