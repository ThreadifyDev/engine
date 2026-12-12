import { useId, useState } from 'react';
import { CheckCircle2 } from 'lucide-react';
import { QuestionCardView } from '../agent/ChatCardView';
import { confirmedDecisions, type DecisionKind } from '~/lib/process-questions';
import type { ProcessUnderstanding } from '~/lib/process-design';

export default function ProcessQuestions({ value, disabled, onAnswer }: {
  value: ProcessUnderstanding; disabled?: boolean;
  onAnswer: (kind: DecisionKind, question: string, answer: string) => Promise<void>;
}) {
  const id = useId();
  const [editing, setEditing] = useState('');
  const [selected, setSelected] = useState('');
  const active = Math.max(0, value.questions.indexOf(selected));
  const decisions = confirmedDecisions(value);
  const confirm = async (kind: DecisionKind, question: string, answer: string) => {
    await onAnswer(kind, question, answer);
    setEditing('');
  };
  return <div className="space-y-6">
    <section aria-label="Open questions" className="space-y-3">
      <div><h3 className="font-sans text-sm font-bold">Questions to resolve <span className="font-normal text-stone-400">({value.questions.length})</span></h3>
        <p className="mt-1 text-xs leading-5 text-stone-500">Answer a card, then confirm. Your decision is saved immediately, along with any other draft edits.</p></div>
      {!value.questions.length && <p className="flex items-center gap-2 text-sm text-stone-600"><CheckCircle2 className="h-4 w-4" />All questions answered.</p>}
      {value.questions.length > 1 && <div className="flex items-center justify-between gap-3 text-xs text-stone-500">
        <button type="button" disabled={active === 0} className="rounded px-2 py-1 font-semibold disabled:opacity-30" onClick={() => setSelected(value.questions[active - 1])}>Previous question</button>
        <span>{active + 1} of {value.questions.length}</span>
        <button type="button" disabled={active === value.questions.length - 1} className="rounded px-2 py-1 font-semibold disabled:opacity-30" onClick={() => setSelected(value.questions[active + 1])}>Next question</button>
      </div>}
      {value.questions.map((question, index) => <div key={question} hidden={index !== active}><QuestionCardView card={{ id: `${id}-question-${index}`, type: 'question', question, options: [], multiple: false, status: 'pending' }}
        title={`Question ${index + 1} of ${value.questions.length}`} submitLabel="Confirm answer" disabled={disabled} answer={(_, answer) => confirm('question', question, answer)} /></div>)}
    </section>
    <section aria-label="Open gaps" className="space-y-3">
      <div><h3 className="font-sans text-sm font-bold">Connections and capabilities <span className="font-normal text-stone-400">({value.gaps.length})</span></h3>
        <p className="mt-1 text-xs leading-5 text-stone-500">Record how each gap is resolved. Leave it open if the connection or capability is still missing.</p></div>
      {!value.gaps.length && <p className="text-sm text-stone-500">No open gaps.</p>}
      {value.gaps.map((question, index) => <details key={question} className="group rounded-xl border border-stone-200 bg-white">
        <summary className="cursor-pointer px-4 py-3 text-sm font-medium leading-6 text-stone-700">{question}</summary>
        <div className="border-t border-stone-100 p-3"><QuestionCardView card={{ id: `${id}-gap-${index}`, type: 'question', question, options: [], multiple: false, status: 'pending' }}
          title="Resolve this gap" submitLabel="Confirm resolution" disabled={disabled} answer={(_, answer) => confirm('gap', question, answer)} /></div>
      </details>)}
    </section>
    {!!decisions.length && <details className="rounded-xl border border-stone-200 bg-stone-50/50 p-4">
      <summary className="cursor-pointer text-sm font-semibold text-stone-700">Confirmed decisions ({decisions.length})</summary>
      <div className="mt-3 space-y-3">{decisions.map(decision => <div key={decision.id}>
        <QuestionCardView key={`${decision.id}-${editing === decision.id}`} card={{ ...decision, type: 'question', options: [], multiple: false, status: editing === decision.id ? 'pending' : 'answered' }}
          title="Update your decision" answeredLabel="Confirmed and saved" submitLabel="Save answer" disabled={disabled} answer={(_, answer) => confirm(decision.kind, decision.question, answer)} />
        <button type="button" disabled={disabled} className="mt-2 text-xs font-semibold text-stone-500 underline disabled:opacity-40" onClick={() => setEditing(editing === decision.id ? '' : decision.id)}>{editing === decision.id ? 'Cancel editing' : 'Edit answer'}</button>
      </div>)}</div>
    </details>}
  </div>;
}
