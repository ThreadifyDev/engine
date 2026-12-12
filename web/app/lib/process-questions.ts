import { userRequirement, type ProcessUnderstanding } from './process-design';

export type DecisionKind = 'question' | 'gap';
export type ConfirmedDecision = { id: string; kind: DecisionKind; question: string; answer: string };

/** Decisions are requirements, so the existing save path preserves them as source evidence. */
export function confirmedDecisions(value: ProcessUnderstanding): ConfirmedDecision[] {
  return value.requirements.flatMap(requirement => {
    const kind = requirement.id.startsWith('answer_question_') ? 'question' : requirement.id.startsWith('answer_gap_') ? 'gap' : undefined;
    if (!kind) return [];
    const match = /^(?:Question|Gap): ([\s\S]+?)\n(?:Answer|Resolution): ([\s\S]+)$/.exec(requirement.text);
    return match ? [{ id: requirement.id, kind, question: match[1], answer: match[2] }] : [];
  });
}

export function recordProcessAnswer(value: ProcessUnderstanding, kind: DecisionKind, question: string, answer: string): ProcessUnderstanding {
  const response = answer.trim();
  if (!response || response.length > 3000) throw new Error('Enter an answer of up to 3,000 characters.');
  const field = kind === 'question' ? 'questions' : 'gaps';
  const prior = confirmedDecisions(value).find(item => item.kind === kind && item.question === question);
  if (!value[field].includes(question) && !prior) throw new Error('This question changed. Refresh the process before answering.');
  const text = `${kind === 'question' ? 'Question' : 'Gap'}: ${question}\n${kind === 'question' ? 'Answer' : 'Resolution'}: ${response}`;
  if (text.length > 8000) throw new Error('The question and answer are too long. Shorten them before confirming.');
  if (!prior && value.requirements.length >= 1000) throw new Error('This process has reached its requirement limit. Split it before adding another decision.');
  const existing = prior && value.requirements.find(item => item.id === prior.id);
  const requirement = userRequirement(text, existing || undefined);
  if (!existing) requirement.id = `answer_${kind}_${crypto.randomUUID().replaceAll('-', '')}`;
  return {
    ...value,
    [field]: value[field].filter(item => item !== question),
    requirements: existing ? value.requirements.map(item => item.id === existing.id ? requirement : item) : [...value.requirements, requirement],
    // Every specialist receives the confirmed process decision, including corrections
    // that supersede provisional text in the earlier flow/contracts.
    artifacts: value.artifacts.map(item => ({ ...item, requirementIds: [...new Set([...item.requirementIds, requirement.id])] })),
  };
}
