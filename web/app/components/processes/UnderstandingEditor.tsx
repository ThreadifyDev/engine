import { useEffect, useRef, useState, type ReactNode } from 'react';
import { Plus, Trash2 } from 'lucide-react';
import { userRequirement, type ArtifactKind, type ProcessUnderstanding } from '~/lib/process-design';

export const processInput = 'w-full rounded-lg border border-stone-300 bg-white px-3 py-2 text-sm text-stone-900 outline-none focus:border-cloud-dark focus:ring-2 focus:ring-cloud-dark/30 disabled:bg-stone-50 disabled:text-stone-500';
export const processButton = 'press inline-flex items-center justify-center gap-2 rounded-lg border-2 border-ink bg-white px-3 py-2 text-xs font-extrabold text-ink shadow-sm disabled:cursor-not-allowed disabled:opacity-40 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark';

export function ProcessField({ label, children, hint }: { label: string; children: ReactNode; hint?: string }) {
  return <label className="block space-y-1.5"><span className="text-xs font-bold text-stone-700">{label}</span>{children}{hint && <span className="block text-xs leading-5 text-stone-500">{hint}</span>}</label>;
}

/** Preserve in-progress separators while storing normalized arrays in the draft. */
function ListInput({ value, onChange, multiline = false, placeholder }: { value: string[]; onChange: (value: string[]) => void; multiline?: boolean; placeholder?: string }) {
  const separator = multiline ? '\n' : ', ';
  const [text, setText] = useState(value.join(separator));
  const sent = useRef(value);
  useEffect(() => { if (value !== sent.current) setText(value.join(separator)); sent.current = value; }, [value, separator]);
  const change = (next: string) => {
    const items = next.split(multiline ? '\n' : ',').map(item => item.trim()).filter(Boolean);
    sent.current = items; setText(next); onChange(items);
  };
  return multiline ? <textarea className={processInput} rows={Math.max(3, value.length + 1)} value={text} onChange={e => change(e.target.value)} placeholder={placeholder} />
    : <input className={processInput} value={text} onChange={e => change(e.target.value)} placeholder={placeholder} />;
}

export default function UnderstandingEditor({ value, onChange, disabled }: {
  value: ProcessUnderstanding; onChange: (next: ProcessUnderstanding) => void; disabled?: boolean;
}) {
  const change = <K extends keyof ProcessUnderstanding>(key: K, next: ProcessUnderstanding[K]) => onChange({ ...value, [key]: next });
  return <fieldset disabled={disabled} className="space-y-6">
    <ProcessField label="Summary"><textarea className={processInput} rows={3} value={value.summary} onChange={e => change('summary', e.target.value)} /></ProcessField>
    <ProcessField label="How your business process works" hint="Correct the steps, owners, decisions, exceptions, and completion conditions before confirming.">
      <textarea className={processInput} rows={12} value={value.process} onChange={e => change('process', e.target.value)} />
    </ProcessField>
    <ProcessField label="Shared events and entity references" hint="These agreements keep the independently generated rulebooks, jobs, and profiles connected.">
      <textarea className={`${processInput} font-mono text-xs`} rows={6} value={value.contracts} onChange={e => change('contracts', e.target.value)} />
    </ProcessField>
    <section aria-labelledby="requirements-heading" className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2"><h3 id="requirements-heading" className="text-base font-semibold">Requirements and evidence</h3>
        <button type="button" className={processButton} onClick={() => change('requirements', [...value.requirements, userRequirement()])}><Plus className="h-3.5 w-3.5" />Add requirement</button></div>
      {value.requirements.map((requirement, index) => <div key={index} className="rounded-xl border border-stone-200 bg-stone-50/60 p-3">
        <div className="mb-2 flex items-center justify-between gap-2"><span className="font-mono text-xs text-stone-500">{requirement.id}</span>
          <button type="button" className="rounded p-1 text-stone-500 hover:text-red-700" aria-label={`Remove requirement ${requirement.id}`} onClick={() => change('requirements', value.requirements.filter((_, i) => i !== index))}><Trash2 className="h-3.5 w-3.5" /></button></div>
        <textarea aria-label={`Requirement ${requirement.id}`} className={processInput} rows={2} value={requirement.text} onChange={e => change('requirements', value.requirements.map((item, i) => i === index ? userRequirement(e.target.value, item) : item))} />
        <p className="mt-2 break-words text-xs text-stone-500">Sources: {requirement.sources.map(source => source === 'user-defined' ? 'Added by you' : source === 'user-correction' ? 'Corrected by you' : source).join(' · ')}</p>
      </div>)}
    </section>
    <section aria-labelledby="artifact-plan-heading" className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2"><h3 id="artifact-plan-heading" className="text-base font-semibold">Proposed resources</h3>
        <button type="button" className={processButton} onClick={() => change('artifacts', [...value.artifacts, { id: `artifact_${crypto.randomUUID().slice(0, 8)}`, kind: 'rulebook', name: '', area: '', purpose: '', requirementIds: [], dependsOn: [] }])}><Plus className="h-3.5 w-3.5" />Add resource</button></div>
      <p className="text-xs leading-5 text-stone-500">Separate resources by business responsibility and purpose. Shared entity profiles can span several areas.</p>
      {value.artifacts.map((artifact, index) => {
        const edit = (patch: Partial<typeof artifact>) => change('artifacts', value.artifacts.map((item, i) => i === index ? { ...item, ...patch } : item));
        return <div key={index} className="space-y-3 rounded-xl border border-stone-200 p-4">
          <div className="flex items-center justify-between gap-2"><span className="font-mono text-xs text-stone-400">{artifact.id}</span><button type="button" className="rounded p-1 text-stone-500 hover:text-red-700" aria-label={`Remove resource ${artifact.name || artifact.id}`} onClick={() => change('artifacts', value.artifacts.filter((_, i) => i !== index))}><Trash2 className="h-3.5 w-3.5" /></button></div>
          <div className="grid gap-3 sm:grid-cols-2"><ProcessField label="Resource name"><input className={processInput} value={artifact.name} onChange={e => edit({ name: e.target.value })} /></ProcessField>
            <ProcessField label="Kind"><select className={processInput} value={artifact.kind} onChange={e => edit({ kind: e.target.value as ArtifactKind })}><option value="rulebook">Rulebook</option><option value="job">Job</option><option value="profile">Entity profile</option><option value="webhook">Webhook</option></select></ProcessField></div>
          <ProcessField label="Business area / owner"><input className={processInput} value={artifact.area} onChange={e => edit({ area: e.target.value })} /></ProcessField>
          <ProcessField label="Purpose"><textarea className={processInput} rows={2} value={artifact.purpose} onChange={e => edit({ purpose: e.target.value })} /></ProcessField>
          <div className="grid gap-3 sm:grid-cols-2"><ProcessField label="Requirement IDs" hint="Separate IDs with commas."><ListInput value={artifact.requirementIds} onChange={requirementIds => edit({ requirementIds })} /></ProcessField>
            <ProcessField label="Depends on resource IDs"><ListInput value={artifact.dependsOn} onChange={dependsOn => edit({ dependsOn })} /></ProcessField></div>
        </div>;
      })}
    </section>
    <ProcessField label="Questions to resolve" hint="Record each answer in the understanding above, then remove its question. Confirmation is available when this list is empty.">
      <ListInput multiline value={value.questions} onChange={questions => change('questions', questions)} placeholder="One unresolved question per line" />
    </ProcessField>
    <ProcessField label="Missing capabilities or connections" hint="Keep unresolved integrations visible. They are not evidence that the process is ready to run.">
      <ListInput multiline value={value.gaps} onChange={gaps => change('gaps', gaps)} placeholder="One gap per line" />
    </ProcessField>
  </fieldset>;
}
