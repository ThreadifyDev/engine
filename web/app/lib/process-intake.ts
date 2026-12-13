import { processDesignAPI, type IntakeDraft, type IntakeQuestion, type ProcessDesign } from './process-design';

export function intakeDraft({ id, revision, title }: IntakeDraft): IntakeDraft {
  return { id, revision, title };
}

export function canContinueIntake(process: ProcessDesign) {
  return !process.hasUnderstanding && !process.understanding && !process.approval
    && !process.artifactCount && !process.artifacts?.length && !process.receipts?.length
    && (!process.run || process.run.status === 'cancelled');
}

// Use a short, editable working title. The Engine limits titles by UTF-8 byte count.
export function intakeTitle(text: string, files: File[]) {
  const line = text.trim().slice(0, 100).split(/[\n.!?]/, 1)[0].trim() || files[0]?.name.replace(/\.[^.]+$/, '') || 'New process';
  const chars = Array.from(line);
  return chars.slice(0, 48).join('') + (chars.length > 48 ? '…' : '');
}

export async function saveIntakeQuestion(draft: IntakeDraft | undefined, designId: string | undefined, question: IntakeQuestion) {
  if (draft && designId && designId !== draft.id) throw new Error('This question belongs to another process.');
  const current = draft ?? (designId ? await processDesignAPI.get(designId) : undefined);
  if (!current) return;
  const saved = await processDesignAPI.update(current.id, { revision: current.revision, intakeQuestion: question });
  if (!saved.intakeQuestion) throw new Error('This Engine could not save the question. Reopen the process to continue.');
  return intakeDraft(saved);
}

export async function saveIntakeAnswer(draft: IntakeDraft, answer: string) {
  return processDesignAPI.update(draft.id, { revision: draft.revision, intakeAnswer: answer });
}
