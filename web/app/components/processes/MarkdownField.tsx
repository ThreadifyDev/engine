import { useEffect, useId, useState } from 'react';
import { Eye, Pencil } from 'lucide-react';
import ProcessMarkdown from './ProcessMarkdown';

/** View controls never rewrite the controlled source or bypass the page's save. */
export default function MarkdownField({ label, value, onChange, hint, disabled, rows = 18, maxLength }: {
  label: string; value: string; onChange: (value: string) => void;
  hint?: string; disabled?: boolean; rows?: number; maxLength?: number;
}) {
  const id = useId();
  const [editing, setEditing] = useState(false);
  useEffect(() => { if (disabled) setEditing(false); }, [disabled]);
  return <section aria-labelledby={`${id}-label`} className="min-w-0 space-y-2">
    <div className="flex flex-wrap items-center justify-between gap-2">
      <h3 id={`${id}-label`} className="font-sans text-xs font-bold text-stone-700">{label}</h3>
      <div role="group" aria-label={`${label} display`} className="inline-flex shrink-0 items-center rounded-lg bg-stone-100 p-0.5">
        {[false, true].map(edit => <button key={String(edit)} type="button" aria-label={`${edit ? 'Edit' : 'Preview'} ${label}`} aria-pressed={editing === edit} disabled={edit && disabled}
          onClick={() => setEditing(edit)} className={`inline-flex items-center gap-1.5 rounded-md px-2.5 py-1.5 text-[11px] font-semibold transition focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark disabled:opacity-40 ${editing === edit ? 'bg-white text-stone-800 shadow-sm' : 'text-stone-500 hover:text-stone-800'}`}>
          {edit ? <Pencil className="h-3 w-3" /> : <Eye className="h-3 w-3" />}{edit ? 'Edit' : 'Preview'}
        </button>)}
      </div>
    </div>
    {editing ? <textarea aria-label={label} aria-describedby={hint ? `${id}-hint` : undefined} autoFocus value={value} onChange={event => onChange(event.target.value)} disabled={disabled} rows={rows} maxLength={maxLength}
      className="block w-full resize-y rounded-xl border-2 border-ink bg-white px-4 py-3 font-mono text-xs leading-6 text-stone-800 outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark disabled:bg-stone-100" />
      : <div role="region" aria-label={`${label} preview`} className="min-w-0 rounded-xl border border-stone-200 bg-white p-4 sm:p-6">
        {value.trim() ? <ProcessMarkdown>{value}</ProcessMarkdown> : <p className="text-sm text-stone-400">No details yet.</p>}
      </div>}
    {hint && <p id={`${id}-hint`} className="text-xs leading-5 text-stone-500">{hint}</p>}
  </section>;
}
