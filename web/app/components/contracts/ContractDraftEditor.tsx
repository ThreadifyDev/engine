import { useEffect, useRef, useState, type ChangeEvent, type FormEvent } from 'react';
import { AlertCircle, ArrowLeft, ArrowUpFromLine, CheckCircle2, Copy, FileCode2, Sparkles, X } from 'lucide-react';
import { useAgent } from '~/components/agent/agent-context';
import ContractEditor from '~/components/ContractEditor';

const codeExample = `import { rulebook, buildRule } from "@threadify/rules";

export default rulebook("payment_processing", [
  buildRule("Charge a positive amount", {
    on: "charge",
    severity: "critical",
    check({ step, violate }) {
      if (!(Number(step.context.amount) > 0)) violate("The charge amount must be more than 0");
    },
  }),
  buildRule("Ship only after payment", {
    before: "ship_order",
    check({ thread, deny }) {
      if (!thread.succeeded("charge")) deny("The payment hasn't succeeded yet");
    },
  }),
]);
`;
const focus = 'focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-emerald-700';

export default function ContractDraftEditor() {
  const { isEnabled: agentEnabled, contractDraft: draft, editContractDraft, setContractEditorOpen, isOpen: agentOpen, openAgent } = useAgent();
  const [copied, setCopied] = useState(false);
  const [error, setError] = useState('');
  const fileInput = useRef<HTMLInputElement>(null);
  const revision = useRef(draft.revision);
  revision.current = draft.revision;
  useEffect(() => { setError(''); setCopied(false); }, [draft.revision]);
  const hasSource = Boolean(draft.source.trim());

  const copyCode = async (event: FormEvent) => {
    event.preventDefault();
    if (!hasSource) return;
    try {
      await navigator.clipboard.writeText(draft.source);
      setCopied(true);
    } catch {
      setError("Couldn't copy the code. Select it and copy it yourself.");
    }
  };

  const importFile = async (event: ChangeEvent<HTMLInputElement>) => {
    const file = event.target.files?.[0];
    event.target.value = '';
    if (!file) return;
    setError('');
    if (file.size > 100_000) { setError('Choose a rulebook file smaller than 100 KB.'); return; }
    const currentRevision = revision.current;
    try {
      const source = await file.text();
      if (revision.current !== currentRevision) { setError('Your draft changed while the file was opening. Import it again to replace the current draft.'); return; }
      editContractDraft(source);
    } catch { setError('Could not read that file. Try again or paste its contents below.'); }
  };

  return (
    <section aria-labelledby="contract-editor-title" className="mx-auto max-w-5xl">
      <button type="button" onClick={() => setContractEditorOpen(false)}
        className={`mb-6 inline-flex items-center gap-2 rounded-md text-xs font-medium text-stone-500 hover:text-stone-900 ${focus}`}>
        <ArrowLeft className="h-3.5 w-3.5" /> Rulebooks
      </button>
      <div className="mb-6 flex items-start justify-between gap-4">
        <div>
          <div className="mb-2 flex items-center gap-2"><h1 id="contract-editor-title" className="text-2xl font-semibold tracking-tight text-stone-900">Rulebook draft</h1><span className="rounded-md border border-stone-200 px-2 py-0.5 text-[10px] font-medium text-stone-500">Draft</span></div>
          <p className="max-w-lg text-sm leading-relaxed text-stone-500">
            Write a rulebook here or with the agent, then copy it into your repo, for example as <code className="rounded bg-white px-1 font-mono text-stone-700">threadify/rulebooks/{'<name>'}.rulebook.ts</code>. Rulebooks are uploaded from your repo, not saved here.
          </p>
        </div>
        <button type="button" aria-label="Close rulebook editor" onClick={() => setContractEditorOpen(false)} className={`shrink-0 rounded-lg p-2 text-stone-400 hover:bg-stone-50 hover:text-stone-700 ${focus}`}><X className="h-4 w-4" /></button>
      </div>
      <form onSubmit={copyCode}>
        <div className="overflow-hidden rounded-xl border border-stone-200 bg-white shadow-sm">
          <div className="flex flex-wrap items-center justify-between gap-3 border-b border-stone-200 bg-stone-50/70 px-4 py-3">
            <div className="flex min-w-0 items-center gap-2.5"><FileCode2 className="h-4 w-4 shrink-0 text-stone-400" /><span className="text-xs font-medium text-stone-700">Rulebook code</span><span className="text-[10px] text-stone-400">TypeScript</span></div>
            <div className="flex items-center gap-3">
              {!hasSource && <button type="button" onClick={() => editContractDraft(codeExample)} className={`rounded text-xs text-stone-500 hover:text-stone-900 ${focus}`}>Use an example</button>}
              <button type="button" onClick={() => fileInput.current?.click()} className={`inline-flex items-center gap-1.5 rounded-md text-xs font-medium text-stone-600 hover:text-stone-900 ${focus}`}><ArrowUpFromLine className="h-3.5 w-3.5" />Import file</button>
              <input ref={fileInput} type="file" accept=".ts,.js,.txt" onChange={importFile} aria-label="Import rulebook file" className="hidden" />
            </div>
          </div>
          <ContractEditor appearance="soft" value={draft.source} onChange={editContractDraft}
            placeholder={'import { rulebook, buildRule } from "@threadify/rules";\n\nWrite your rules here…'} height="clamp(280px, 48dvh, 540px)" />
          <div className="flex flex-wrap items-center justify-between gap-2 border-t border-stone-100 bg-stone-50/50 px-4 py-2.5 text-[11px] text-stone-400">
            <span>TypeScript · .rulebook.ts</span><span>{hasSource ? `${draft.source.split('\n').length} lines` : 'Start with a file, an example, or your own rules'}</span>
          </div>
        </div>
        {(error || copied) && <div role={error ? 'alert' : 'status'} className={`mt-4 flex items-start gap-2.5 rounded-lg border px-4 py-3 text-xs leading-relaxed ${error ? 'border-red-100 bg-red-50 text-red-700' : 'border-emerald-100 bg-emerald-50/60 text-emerald-800'}`}>
          {error ? <AlertCircle className="mt-0.5 h-4 w-4 shrink-0" /> : <CheckCircle2 className="mt-0.5 h-4 w-4 shrink-0" />}
          <div className="min-w-0 whitespace-pre-wrap">{error || 'Copied. Save it in your repo and upload it from there.'}</div>
        </div>}
        <div className="mt-5 flex flex-wrap items-center justify-between gap-4 pb-4">
          <div className="text-xs text-stone-400">{agentEnabled && !agentOpen ? <button type="button" onClick={openAgent} className={`inline-flex items-center gap-1.5 rounded text-stone-500 hover:text-stone-800 ${focus}`}><Sparkles className="h-3.5 w-3.5" strokeWidth={1.5} />Get help with your draft</button> : "Drafts aren't saved to the Engine."}</div>
          <div className="flex w-full items-center gap-2 sm:w-auto">
            <button type="submit" disabled={!hasSource} className={`inline-flex flex-1 items-center justify-center gap-2 rounded-lg bg-stone-900 px-4 py-2.5 text-xs font-medium text-white transition hover:bg-stone-700 disabled:cursor-not-allowed disabled:opacity-40 sm:flex-none ${focus}`}>
              <Copy className="h-3.5 w-3.5" />{copied ? 'Copied' : 'Copy code'}
            </button>
          </div>
        </div>
      </form>
    </section>
  );
}
