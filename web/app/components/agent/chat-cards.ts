import type { CodeRule, RulebookImport } from '../rulebooks/rulebook';
import { defaultView, type ProfileView, type ProfileViewBlock } from '../profiles/view/profile-view';
import { browserHeaders } from '~/lib/browser-session';

export type DraftKind = 'rulebook' | 'profile';
export type DraftPreview =
  | { kind: 'rulebook'; name: string; rules: CodeRule[] | null; imports: RulebookImport[] | null; maxDuration: string }
  | { kind: 'profile'; definition: {
    slug: string; name: string; description?: string; refs: string[];
    metrics: { key: string; label: string; unit?: string }[];
    overview?: Omit<ProfileView, 'blocks'> & { blocks: (Pick<ProfileViewBlock, 'id' | 'title' | 'display' | 'accent' | 'width' | 'goal'> & { source: string; metricKey?: string })[] };
  } };
export type DraftCard = { id: string; type: 'draft'; kind: DraftKind; source: string; preview: DraftPreview; revision: number };
export type QuestionCard = { id: string; type: 'question'; question: string; options: string[]; multiple: boolean; status: 'pending' | 'answered' | 'cancelled'; answer?: string };
export type ChatCard = DraftCard | QuestionCard;
export type QuestionSpec = Pick<QuestionCard, 'question' | 'options' | 'multiple'>;

export function questionSpec(args: Record<string, unknown>): QuestionSpec {
  if (typeof args.question !== 'string' || !args.question.trim() || args.question.length > 600) throw new Error('Use a question of 1–600 characters.');
  const options = args.options ?? [];
  if (!Array.isArray(options) || options.length > 8 || options.some(option => typeof option !== 'string' || !option.trim() || option.length > 200)) throw new Error('Provide up to eight short text choices.');
  const trimmed: string[] = options.map(option => option.trim());
  if (new Set(trimmed).size !== trimmed.length) throw new Error('Choices must be unique.');
  if (args.multiple !== undefined && typeof args.multiple !== 'boolean') throw new Error('multiple must be a boolean.');
  return { question: args.question.trim(), options: trimmed, multiple: args.multiple === true };
}

export async function previewDraft(kind: DraftKind, source: string, signal?: AbortSignal): Promise<DraftPreview> {
  const response = await fetch('/v1/agent/draft-preview', {
    method: 'POST', credentials: 'include', signal,
    headers: { 'Content-Type': 'application/json', ...browserHeaders() },
    body: JSON.stringify({ kind, source }),
  });
  const body = await response.json();
  if (!response.ok) throw new Error(body.error || 'Could not preview this draft.');
  return body as DraftPreview;
}

// A draft has metric keys, not saved metric IDs. With profile=null the shared
// renderer shows layout placeholders and never requests fabricated entity data.
export function draftProfileView(preview: Extract<DraftPreview, { kind: 'profile' }>): ProfileView {
  const { definition } = preview;
  const view = definition.overview;
  if (!view) return { ...defaultView(), title: definition.name };
  return { ...view, blocks: view.blocks.map(block => ({
    id: block.id, source: (block.metricKey ? 'configuredMetric' : block.source) as ProfileView['blocks'][number]['source'],
    title: block.title || definition.metrics?.find(metric => metric.key === block.metricKey)?.label || block.metricKey || block.source,
    ...(block.metricKey ? { metricId: block.metricKey, display: block.display } : {}),
    ...(block.accent ? { accent: block.accent } : {}),
    ...(block.width ? { width: block.width } : {}),
    ...(block.goal !== undefined ? { goal: block.goal } : {}),
  })) };
}

/** Await a user action without losing the suspended client-tool invocation. */
export function waitForAnswer(signal: AbortSignal, present: (answer: (value: string) => void) => void): Promise<string> {
  signal.throwIfAborted();
  return new Promise((resolve, reject) => {
    const cancel = () => { signal.removeEventListener('abort', cancel); reject(new DOMException('Question cancelled', 'AbortError')); };
    signal.addEventListener('abort', cancel, { once: true });
    present(value => {
      if (!value.trim() || signal.aborted) return;
      signal.removeEventListener('abort', cancel);
      resolve(value.trim().slice(0, 5000));
    });
  });
}
