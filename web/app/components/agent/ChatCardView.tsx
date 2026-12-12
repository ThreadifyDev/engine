import { lazy, Suspense, useEffect, useRef, useState } from 'react';
import { Check, Copy, FileCode2, Loader2, MessageCircle, Code2, LayoutTemplate } from 'lucide-react';
import RuleList from '../rulebooks/RuleList';
import ProfileViewRenderer from '../profiles/view/ProfileViewRenderer';
import { draftProfileView, previewDraft, type ChatCard, type DraftCard, type QuestionCard } from './chat-cards';

const DraftCodeEditor = lazy(() => import('./DraftCodeEditor'));

const button = 'rounded-md px-2.5 py-1.5 text-[11px] font-semibold focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark disabled:opacity-50';

export function QuestionCardView({ card, answer, submitLabel = 'Send answer', title = 'A quick question', answeredLabel = 'Answer sent', hint, disabled = false }: {
  card: QuestionCard; answer: (id: string, value: string) => void | Promise<void>;
  submitLabel?: string; title?: string; answeredLabel?: string; hint?: string; disabled?: boolean;
}) {
  const [selected, setSelected] = useState<string[]>([]);
  const [custom, setCustom] = useState(card.status === 'pending' ? card.answer ?? '' : '');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const pending = card.status === 'pending';
  const value = [...selected, custom.trim()].filter(Boolean).join('\n');
  if (!pending) return <section aria-label="Agent question" className="rounded-xl border border-stone-200/80 bg-white/70 px-4 py-3">
    <div className="mb-2 flex items-center gap-1.5 text-[10px] font-medium text-stone-400">
      <Check className="h-3 w-3" />{card.status === 'answered' ? answeredLabel : 'Question cancelled'}
    </div>
    <p className="text-xs leading-relaxed text-stone-500">{card.question}</p>
    {card.answer && <p className="mt-2 whitespace-pre-wrap break-words text-[13px] font-medium leading-relaxed text-stone-800">{card.answer}</p>}
  </section>;
  return <form data-pending-question onSubmit={async event => {
    event.preventDefault();
    if (!pending || !value || disabled || busy) return;
    setBusy(true); setError('');
    try { await answer(card.id, value); }
    catch (cause) { setError(cause instanceof Error ? cause.message : 'Could not save your answer. Try again.'); }
    finally { setBusy(false); }
  }} className="overflow-hidden rounded-xl border border-stone-200 bg-white" aria-label="Agent question">
    <fieldset disabled={disabled || busy} className="min-w-0 p-4">
      <div className="mb-2.5 flex items-center gap-2 text-[10px] font-medium text-stone-400"><MessageCircle className="h-3.5 w-3.5" />{title}</div>
      <p id={`question-${card.id}`} className="mb-4 break-words text-[13px] font-semibold leading-relaxed text-stone-800">{card.question}</p>
        {card.options.length > 0 && <div className="mb-3 space-y-2" role="group" aria-label={card.multiple ? 'Choose any that apply' : 'Choose one'}>
          {card.options.map(option => <label key={option} className={`flex cursor-pointer items-start gap-2.5 rounded-lg border px-3 py-2.5 text-xs leading-relaxed transition-colors ${selected.includes(option) ? 'border-indigo-300 bg-indigo-50/60 text-stone-900' : 'border-stone-200 text-stone-600 hover:border-stone-300 hover:bg-stone-50'}`}>
            <input className="mt-0.5 shrink-0 accent-stone-900" type={card.multiple ? 'checkbox' : 'radio'} name={card.id} checked={selected.includes(option)} onChange={event => setSelected(card.multiple ? event.target.checked ? [...selected, option] : selected.filter(value => value !== option) : [option])} />
            <span className="min-w-0 break-words">{option}</span>
          </label>)}
        </div>}
        <label className="block text-xs text-stone-500">{card.options.length ? 'Or add your own answer' : 'Your answer'}
          <textarea value={custom} onChange={event => setCustom(event.target.value)} maxLength={3000} rows={2} className="mt-1 block w-full resize-y rounded-lg border border-stone-200 p-2 text-sm text-ink focus:border-ink focus:outline-none" />
        </label>
        {hint && <p className="mt-2 text-xs leading-5 text-stone-500">{hint}</p>}
        {error && <p role="alert" className="mt-2 text-xs text-red-700">{error}</p>}
        <div className="mt-3 flex justify-end"><button type="submit" disabled={!value || busy || disabled} className={`${button} inline-flex items-center gap-1.5 bg-ink text-white`}>{busy && <Loader2 className="h-3 w-3 animate-spin" />}{busy ? 'Saving…' : submitLabel}</button></div>
    </fieldset>
  </form>;
}

function Draft({ card, edit }: { card: DraftCard; edit: (id: string, source: string) => void }) {
  const [result, setResult] = useState({ preview: card.preview, source: card.source });
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [copied, setCopied] = useState(false);
  const [tab, setTab] = useState<'preview' | 'code'>('preview');
  const request = useRef<AbortController | null>(null);
  const source = useRef(card.source);
  source.current = card.source;
  useEffect(() => () => request.current?.abort(), []);
  const stale = result.source !== card.source;
  const refresh = async () => {
    request.current?.abort();
    const controller = new AbortController();
    request.current = controller;
    const candidate = card.source;
    setBusy(true); setError('');
    try {
      const preview = await previewDraft(card.kind, candidate, controller.signal);
      if (!controller.signal.aborted && source.current === candidate) setResult({ preview, source: candidate });
    } catch (cause) {
      if (!controller.signal.aborted && source.current === candidate) setError(cause instanceof Error ? cause.message : 'Preview failed.');
    } finally { if (request.current === controller) setBusy(false); }
  };
  const copy = async () => {
    try { await navigator.clipboard.writeText(card.source); setCopied(true); setError(''); }
    catch { setError('Could not copy. Select and copy the source below.'); }
  };
  const preview = result.preview;
  const title = preview.kind === 'rulebook' ? preview.name : preview.definition.name;
  return <section aria-label={`${card.kind === 'rulebook' ? 'Rulebook' : 'Entity profile'} draft`} className="overflow-hidden rounded-xl border border-stone-200 bg-white">
    <header className="flex items-start gap-2.5 px-4 pb-3 pt-4">
      <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-stone-50 text-stone-500"><FileCode2 className="h-4 w-4" strokeWidth={1.5} /></div>
      <div className="min-w-0 flex-1">
        <p className="text-[10px] text-stone-400">{card.kind === 'rulebook' ? 'Rulebook' : 'Entity profile'} · Draft</p>
        <h3 className="mt-0.5 break-words text-[13px] font-bold text-stone-800">{title}</h3>
      </div>
      <button type="button" onClick={copy} title="Copy draft source" className={`${button} inline-flex items-center gap-1.5 text-stone-500 hover:bg-stone-50`}>{copied ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}{copied ? 'Copied' : 'Copy'}</button>
    </header>
    <div className="flex items-center gap-4 border-b border-stone-100 px-4" role="group" aria-label="Draft display">
      {(['preview', 'code'] as const).map(value => <button key={value} type="button" aria-pressed={tab === value} onClick={() => setTab(value)} className={`-mb-px inline-flex items-center gap-1.5 border-b-2 pb-2 text-[11px] font-semibold focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark ${tab === value ? 'border-stone-700 text-stone-800' : 'border-transparent text-stone-400 hover:text-stone-600'}`}>
        {value === 'preview' ? <LayoutTemplate className="h-3 w-3" /> : <Code2 className="h-3 w-3" />}{value === 'preview' ? 'Preview' : 'Code'}
      </button>)}
      <span className="ml-auto pb-2 text-[10px] text-stone-400">{stale ? 'Edited' : 'Compiled'}</span>
    </div>
    {tab === 'preview' ? <div className="max-h-[26rem] overflow-auto p-4" aria-label="Draft preview">
      {preview.kind === 'rulebook' ? <>
        <RuleList rules={preview.rules ?? []} compact />
        {!!preview.imports?.length && <p className="mt-3 text-[10px] text-stone-400">Imports: {preview.imports.map(item => item.name + (item.version ? `@${item.version}` : '')).join(', ')} · not resolved</p>}
        {preview.maxDuration && <p className="mt-2 text-[10px] text-stone-400">Maximum duration · {preview.maxDuration}</p>}
      </> : <>
        <ProfileViewRenderer definition={draftProfileView(preview)} profile={null} type={preview.definition.slug} draft />
        <p className="mt-2 truncate text-[10px] text-stone-400" title={preview.definition.refs.join(', ')}>Identity · {preview.definition.refs.join(', ')}</p>
      </>}
    </div> : <div className="p-3">
      <Suspense fallback={<p role="status" className="p-3 text-xs text-stone-400">Loading code editor…</p>}>
        <DraftCodeEditor source={card.source} label={`${card.kind === 'rulebook' ? 'Rulebook' : 'Profile'} draft source`} onChange={value => { edit(card.id, value); setCopied(false); setError(''); }} />
      </Suspense>
      <p className="mt-2 text-[10px] text-stone-400">Copy to your repo to test and sync. Nothing is saved here.</p>
    </div>}
    {(error || stale) && <div className="border-t border-stone-100 px-4 py-3">
      {error && <p role="alert" className="mb-2 break-words text-xs text-red-700">{error}</p>}
      {stale && <div className="flex items-center justify-between gap-2"><p className="text-[10px] text-stone-400">Preview shows the last compiled version.</p><button type="button" disabled={busy} onClick={refresh} className={`${button} flex shrink-0 items-center gap-1.5 bg-stone-100 text-stone-700`}>{busy && <Loader2 className="h-3 w-3 animate-spin" />}Refresh preview</button></div>}
    </div>}
  </section>;
}

export default function ChatCardView({ card, answer, edit }: { card: ChatCard; answer: (id: string, value: string) => void; edit: (id: string, source: string) => void }) {
  return card.type === 'question' ? <QuestionCardView card={card} answer={answer} /> : <Draft card={card} edit={edit} />;
}
