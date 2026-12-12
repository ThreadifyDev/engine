import { useId, useRef, useState, type ReactNode } from 'react';
import { Link2, Plus, Trash2 } from 'lucide-react';
import { GuideDisclosure } from '~/components/GettingStartedGuide';
import { userRequirement, type ArtifactKind, type ProcessDocument, type ProcessUnderstanding } from '~/lib/process-design';
import MarkdownField from './MarkdownField';
import { TabBar } from '~/components/TabBar';
import ProcessQuestions from './ProcessQuestions';
import type { DecisionKind } from '~/lib/process-questions';

type UnderstandingSection = 'overview' | 'flow' | 'contracts' | 'requirements' | 'resources' | 'questions';
const sectionLabels: Record<UnderstandingSection, string> = {
  overview: 'Overview', flow: 'Process flow', contracts: 'Contracts',
  requirements: 'Requirements', resources: 'Resources', questions: 'Questions & gaps',
};

export const processInput = 'w-full rounded-lg border-2 border-ink bg-white px-3 py-2 text-sm text-stone-900 outline-none focus:border-ink focus:ring-[3px] focus:ring-cloud-dark disabled:bg-stone-100 disabled:text-stone-500';
export const processButton = 'press inline-flex items-center justify-center gap-2 rounded-lg border-2 border-ink bg-white px-3 py-2 text-xs font-extrabold text-ink shadow-sm disabled:cursor-not-allowed disabled:opacity-40 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark';

export function ProcessField({ label, children, hint }: { label: string; children: ReactNode; hint?: string }) {
  return <label className="block space-y-1.5"><span className="text-xs font-bold text-stone-700">{label}</span>{children}{hint && <span className="block text-xs leading-5 text-stone-500">{hint}</span>}</label>;
}

type ReferencePickerProps = {
  label: string; value: string[]; options: { id: string; label: string }[]; onChange: (next: string[]) => void;
};

function ReferencePicker(props: ReferencePickerProps) {
  return <GuideDisclosure openLabel={`${props.label} (${props.value.length} selected)`} closeLabel={`Hide ${props.label.toLowerCase()}`} icon={Link2} className="rounded-lg border border-stone-200 bg-stone-50 p-3">
    <ReferenceChoices {...props} />
  </GuideDisclosure>;
}

function ReferenceChoices({ value, options, onChange }: ReferencePickerProps) {
  const missing = value.filter(id => !options.some(option => option.id === id));
  const choices = [...options, ...missing.map((id, i) => ({ id, label: `Unavailable reference ${i + 1} — remove or replace this selection` }))];
  return <div className="max-h-60 space-y-2 overflow-auto">
      {choices.map(choice => <label key={choice.id} className="flex cursor-pointer items-start gap-2 rounded p-1 text-xs leading-5 text-stone-600">
        <input type="checkbox" className="mt-1 shrink-0 accent-ink" checked={value.includes(choice.id)} onChange={event => onChange(event.target.checked ? [...value, choice.id] : value.filter(id => id !== choice.id))} />
        <span>{choice.label}</span>
      </label>)}
      {!choices.length && <p className="text-xs text-stone-500">Nothing available to link yet.</p>}
  </div>;
}

function sourceLabel(source: string, documents: ProcessDocument[]) {
  if (source === 'description' || source.startsWith('description:')) return 'Your explanation';
  if (source === 'user-defined') return 'Added by you';
  if (source === 'user-correction') return 'Corrected by you';
  const document = documents.find(item => source === item.id || source.startsWith(`${item.id}:`));
  return document ? document.name + (source.length > document.id.length ? ` · ${source.slice(document.id.length + 1)}` : '') : 'Saved source reference';
}

export default function UnderstandingEditor({ value, onChange, onAnswer, disabled, documents = [] }: {
  value: ProcessUnderstanding; onChange: (next: ProcessUnderstanding) => void; disabled?: boolean; documents?: ProcessDocument[];
  onAnswer: (kind: DecisionKind, question: string, answer: string) => Promise<void>;
}) {
  const [section, setSection] = useState<UnderstandingSection>('overview');
  const panelId = useId();
  const editor = useRef<HTMLDivElement>(null);
  const selectSection = (next: UnderstandingSection) => {
    const scrolled = (editor.current?.getBoundingClientRect().top ?? 0) < 56;
    setSection(next);
    if (scrolled) requestAnimationFrame(() => editor.current?.scrollIntoView({ block: 'start', behavior: 'instant' }));
  };
  const change = <K extends keyof ProcessUnderstanding>(key: K, next: ProcessUnderstanding[K]) => onChange({ ...value, [key]: next });
  return <div ref={editor} className="min-w-0 scroll-mt-20 space-y-5">
    <div className="sticky top-14 z-20 border-b border-stone-200 bg-white pt-1">
      <TabBar<UnderstandingSection> label="Understanding sections" value={section} onChange={selectSection} panelId={panelId} surface={false} subtle selectOnMobile items={[
        { value: 'overview', label: sectionLabels.overview },
        { value: 'flow', label: sectionLabels.flow },
        { value: 'contracts', label: sectionLabels.contracts },
        { value: 'requirements', label: `Requirements (${value.requirements.length})` },
        { value: 'resources', label: `Resources (${value.artifacts.length})` },
        { value: 'questions', label: `Questions & gaps (${value.questions.length + value.gaps.length})` },
      ]} />
    </div>
    <div id={panelId} role="tabpanel" aria-label={sectionLabels[section]}>
      {/* Keep inactive editors mounted so unsaved text, separators and Preview/Edit
          state survive navigation. Only the active section is visible/focusable. */}
      <fieldset hidden={section !== 'overview'} disabled={disabled} className="min-w-0 space-y-6">
        <MarkdownField label="Summary" rows={8} hint="Keep this to 3–4 short bullets. Use the other tabs for details." disabled={disabled} value={value.summary} onChange={next => change('summary', next)} />
      </fieldset>
      <fieldset hidden={section !== 'flow'} disabled={disabled} className="min-w-0 space-y-6">
        <MarkdownField label="How your business process works" hint="Use short steps and an If → Then decision table. Mark unresolved branches as pending."
          disabled={disabled} value={value.process} onChange={next => change('process', next)} />
      </fieldset>
      <fieldset hidden={section !== 'contracts'} disabled={disabled} className="min-w-0 space-y-6">
        <MarkdownField label="Shared events and entity references" hint="Define shared fields once. Keep exact names and types; list each job’s differences."
          rows={14} disabled={disabled} value={value.contracts} onChange={next => change('contracts', next)} />
      </fieldset>
      <fieldset hidden={section !== 'requirements'} disabled={disabled} className="min-w-0 space-y-6">
        <section aria-labelledby="requirements-heading" className="space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2"><h3 id="requirements-heading" className="text-base font-semibold">Requirements and evidence</h3>
            <button type="button" className={processButton} onClick={() => change('requirements', [...value.requirements, userRequirement()])}><Plus className="h-3.5 w-3.5" />Add requirement</button></div>
          {value.requirements.map((requirement, index) => <div key={index} className="rounded-xl border border-stone-200 bg-stone-50/60 p-3">
            <div className="mb-2 flex items-center justify-between gap-2"><span className="text-xs font-semibold text-stone-500">Requirement {index + 1}</span>
              <button type="button" className="rounded p-1 text-stone-500 hover:text-red-700" aria-label={`Remove requirement ${index + 1}`} onClick={() => change('requirements', value.requirements.filter((_, i) => i !== index))}><Trash2 className="h-3.5 w-3.5" /></button></div>
            <textarea aria-label={`Requirement ${index + 1}`} className={processInput} rows={2} value={requirement.text} onChange={e => change('requirements', value.requirements.map((item, i) => i === index ? userRequirement(e.target.value, item) : item))} />
            <p className="mt-2 break-words text-xs text-stone-500">Sources: {requirement.sources.map(source => sourceLabel(source, documents)).join(' · ')}</p>
          </div>)}
        </section>
      </fieldset>
      <fieldset hidden={section !== 'resources'} disabled={disabled} className="min-w-0 space-y-6">
        <section aria-labelledby="artifact-plan-heading" className="space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2"><h3 id="artifact-plan-heading" className="text-base font-semibold">Proposed resources</h3>
            <button type="button" className={processButton} onClick={() => change('artifacts', [...value.artifacts, { id: `artifact_${crypto.randomUUID().slice(0, 8)}`, kind: 'rulebook', name: '', area: '', purpose: '', requirementIds: [], dependsOn: [] }])}><Plus className="h-3.5 w-3.5" />Add resource</button></div>
          <p className="text-xs leading-5 text-stone-500">Separate resources by business responsibility and purpose. Shared entity profiles can span several areas.</p>
          {value.artifacts.map((artifact, index) => {
            const edit = (patch: Partial<typeof artifact>) => change('artifacts', value.artifacts.map((item, i) => i === index ? { ...item, ...patch } : item));
            return <div key={index} className="space-y-3 rounded-xl border border-stone-200 p-4">
              <div className="flex items-center justify-between gap-2"><span className="text-xs font-semibold text-stone-500">{artifact.name || `Resource ${index + 1}`}</span><button type="button" className="rounded p-1 text-stone-500 hover:text-red-700" aria-label={`Remove resource ${artifact.name || index + 1}`} onClick={() => change('artifacts', value.artifacts.filter((_, i) => i !== index))}><Trash2 className="h-3.5 w-3.5" /></button></div>
              <div className="grid gap-3 sm:grid-cols-2"><ProcessField label="Resource name"><input className={processInput} value={artifact.name} onChange={e => edit({ name: e.target.value })} /></ProcessField>
                <ProcessField label="Kind"><select className={processInput} value={artifact.kind} onChange={e => edit({ kind: e.target.value as ArtifactKind })}><option value="rulebook">Rulebook</option><option value="job">Job</option><option value="profile">Entity profile</option><option value="webhook">Webhook</option></select></ProcessField></div>
              <ProcessField label="Business area / owner"><input className={processInput} value={artifact.area} onChange={e => edit({ area: e.target.value })} /></ProcessField>
              <ProcessField label="Purpose"><textarea className={processInput} rows={2} value={artifact.purpose} onChange={e => edit({ purpose: e.target.value })} /></ProcessField>
              <div className="grid gap-3 sm:grid-cols-2"><ReferencePicker label="Linked requirements" value={artifact.requirementIds} options={value.requirements.map((item, i) => ({ id: item.id, label: item.text || `Requirement ${i + 1}` }))} onChange={requirementIds => edit({ requirementIds })} />
                <ReferencePicker label="Depends on" value={artifact.dependsOn} options={value.artifacts.filter(item => item.id !== artifact.id).map((item, i) => ({ id: item.id, label: item.name || `Resource ${i + 1}` }))} onChange={dependsOn => edit({ dependsOn })} /></div>
            </div>;
          })}
        </section>
      </fieldset>
      <fieldset hidden={section !== 'questions'} disabled={disabled} className="min-w-0 space-y-6">
        <ProcessQuestions value={value} disabled={disabled} onAnswer={onAnswer} />
      </fieldset>
    </div>
  </div>;
}
