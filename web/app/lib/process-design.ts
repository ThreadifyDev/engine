import { getConfig } from '../config.client';
import { browserHeaders, purgeLegacyToken } from './browser-session';

export type ArtifactKind = 'rulebook' | 'job' | 'profile' | 'webhook';
export type ArtifactPlan = {
  id: string; kind: ArtifactKind; name: string; area: string; purpose: string;
  requirementIds: string[]; dependsOn: string[];
};
export type ProcessRequirement = { id: string; text: string; sources: string[] };
export type ProcessUnderstanding = {
  summary: string; process: string; contracts: string;
  requirements: ProcessRequirement[];
  artifacts: ArtifactPlan[]; questions: string[]; gaps: string[];
};
export type ProcessArtifact = ArtifactPlan & { source: string; summary?: string; notes?: string };
export type ProcessDocument = {
  id: string; name: string; mediaType: string; size: number; text: string;
  sections: { label: string; text: string }[]; warnings: string[];
  status: 'ready' | 'partial';
};
export type ProcessTask = {
  id: string; role: string; label: string;
  status: 'queued' | 'running' | 'completed' | 'failed' | 'cancelled';
  result?: unknown; error?: string; leaseExpiresAt?: string;
};
export type ProcessRun = {
  id: string; phase: 'analysis' | 'generation';
  status: 'running' | 'completed' | 'failed' | 'cancelled';
  approvalHash?: string; tasks: ProcessTask[];
};
export type ProcessReceipt = { artifactId: string; kind: ArtifactKind; name: string; id: string; version: number };
export type ProcessDesign = {
  id: string; title: string; description: string; revision: number;
  documents: ProcessDocument[]; understanding?: ProcessUnderstanding;
  approval?: { id: string; hash: string; revision: number; approvedAt: string };
  artifacts: ProcessArtifact[]; run?: ProcessRun; receipts: ProcessReceipt[];
  review?: string; updatedAt: string;
  hasUnderstanding?: boolean; artifactCount?: number;
};
export type ProcessUpdate = {
  revision: number; title?: string; description?: string;
  understanding?: ProcessUnderstanding; artifacts?: ProcessArtifact[];
};
export type ProcessValidation = {
  valid: boolean; artifacts: { id: string; valid: boolean; errors: string[] }[];
};
export type ProcessProgress = Pick<ProcessDesign, 'id' | 'revision' | 'run' | 'updatedAt'>;

/** User edits are evidence too; retain document references alongside the correction. */
export function userRequirement(text = '', existing?: ProcessRequirement): ProcessRequirement {
  const source = !existing || existing.sources.includes('user-defined') ? 'user-defined' : 'user-correction';
  return {
    id: existing?.id ?? `requirement_${crypto.randomUUID().slice(0, 8)}`,
    text,
    sources: [...new Set([...(existing?.sources ?? []), source])],
  };
}

export class ProcessDesignError extends Error {
  constructor(message: string, readonly status: number) { super(message); this.name = 'ProcessDesignError'; }
}

const segment = (id: string) => encodeURIComponent(id);

async function request<T>(path: string, options: RequestInit = {}): Promise<T> {
  purgeLegacyToken();
  const headers: Record<string, string> = { Accept: 'application/json', ...browserHeaders() };
  if (!(options.body instanceof FormData)) headers['Content-Type'] = 'application/json';
  const response = await fetch(`${getConfig().engineUrl.replace(/\/+$/, '')}/v1/process-designs${path}`, {
    ...options, credentials: 'include', headers,
  });
  let result;
  try { result = await response.json(); } catch { /* HTTP errors can be plain text. */ }
  if (!response.ok) {
    if (response.status === 401 || response.status === 403) throw new ProcessDesignError('The Engine rejected access to this process operation.', response.status);
    if (response.status === 404 || response.status === 405) throw new ProcessDesignError(
      path === '' ? 'The process service is unavailable on this Engine.' : 'This process or the process service is unavailable.', response.status);
    const message = typeof result?.message === 'string' ? result.message : typeof result?.error === 'string' ? result.error : `The process request failed (HTTP ${response.status}).`;
    throw new ProcessDesignError(response.status === 409 ? `This process changed. ${message}` : message, response.status);
  }
  if (!result || typeof result !== 'object' || Array.isArray(result)) throw new ProcessDesignError('The Engine returned an unreadable process response. Check saved processes before retrying a save.', response.status);
  return result;
}

export const processDesignAPI = {
  list: (signal?: AbortSignal) => request<{ items: ProcessDesign[] }>('', { signal }),
  create: (title: string, description: string) => request<ProcessDesign>('', { method: 'POST', body: JSON.stringify({ title, description }) }),
  get: (id: string, signal?: AbortSignal) => request<ProcessDesign>(`/${segment(id)}`, { signal }),
  progress: (id: string, signal?: AbortSignal) => request<ProcessProgress>(`/${segment(id)}?progress=1`, { signal }),
  update: (id: string, update: ProcessUpdate) => request<ProcessDesign>(`/${segment(id)}`, { method: 'PUT', body: JSON.stringify(update) }),
  upload: (id: string, revision: number, file: File) => {
    const body = new FormData(); body.append('file', file); body.append('revision', String(revision));
    return request<ProcessDesign>(`/${segment(id)}/documents`, { method: 'POST', body });
  },
  removeDocument: (id: string, documentID: string, revision: number) => request<ProcessDesign>(`/${segment(id)}/documents/${segment(documentID)}`, { method: 'DELETE', body: JSON.stringify({ revision }) }),
  approve: (id: string, revision: number) => request<ProcessDesign>(`/${segment(id)}/approve`, { method: 'POST', body: JSON.stringify({ revision }) }),
  cancel: (id: string, runID: string) => request<ProcessDesign>(`/${segment(id)}/runs/${segment(runID)}/cancel`, { method: 'POST', body: '{}' }),
  validate: (id: string, revision: number) => request<ProcessValidation>(`/${segment(id)}/validate`, { method: 'POST', body: JSON.stringify({ revision }) }),
  apply: (id: string, revision: number) => request<ProcessDesign>(`/${segment(id)}/apply`, { method: 'POST', body: JSON.stringify({ revision }) }),
};

export type ProcessEditorState = { remote: ProcessDesign; working: ProcessDesign; baseRevision: number; dirty: boolean; conflict: boolean };
export function openProcessEditor(process: ProcessDesign): ProcessEditorState {
  return { remote: process, working: process, baseRevision: process.revision, dirty: false, conflict: false };
}

/** Polling may update progress, but never replace a user's unsaved changes. */
export function receiveProcess(state: ProcessEditorState | null, process: ProcessDesign): ProcessEditorState {
  if (!state || state.remote.id !== process.id) return openProcessEditor(process);
  if (process.revision < state.remote.revision) return state;
  if (!state.dirty) return openProcessEditor(process);
  return { ...state, remote: process, conflict: state.baseRevision !== process.revision };
}

export function receiveProcessProgress(state: ProcessEditorState, progress: ProcessProgress): ProcessEditorState {
  // A changed revision needs a full read; never attach progress to different source.
  if (state.remote.id !== progress.id || state.remote.revision !== progress.revision) return state;
  return receiveProcess(state, { ...state.remote, run: progress.run, updatedAt: progress.updatedAt });
}

export function taskReview(task: ProcessTask): string | undefined {
  if (!['review_artifact', 'review_synthesis'].includes(task.role) || !task.result || typeof task.result !== 'object' || Array.isArray(task.result)) return undefined;
  const value = (task.result as Record<string, unknown>).review;
  return typeof value === 'string' && value.trim() ? value : undefined;
}

export function processChanges(state: ProcessEditorState): ProcessUpdate {
  const update: ProcessUpdate = { revision: state.baseRevision };
  for (const key of ['title', 'description', 'understanding', 'artifacts'] as const) {
    if (JSON.stringify(state.working[key]) !== JSON.stringify(state.remote[key])) {
      Object.assign(update, { [key]: state.working[key] });
    }
  }
  return update;
}

export function artifactFilename(artifact: Pick<ProcessArtifact, 'name' | 'kind'>): string {
  return `${artifact.name.replace(/[^A-Za-z0-9_.-]/g, '_')}.${artifact.kind}.ts`;
}

export function artifactDisplayName(artifact: Pick<ProcessArtifact, 'name'>): string {
  return artifact.name.split(/[_-]+/).filter(Boolean)
    .map(word => word.charAt(0).toUpperCase() + word.slice(1)).join(' ');
}

export function processAgentPrompt(phase: 'analysis' | 'generation', id: string): string {
  const tool = phase === 'analysis' ? 'analyze_process' : 'generate_process_resources';
  return `Please call ${tool} with design_id=${JSON.stringify(id)}. Use the saved process and report progress here. ${phase === 'analysis' ? 'Analyze all saved explanations and documents, splitting large content among specialists, then save the understanding for my review.' : 'Use only the approved understanding as fresh context and run independent resource specialists concurrently. Generate reviewable drafts; I will approve resource creation separately.'}`;
}

export function processAgentLabel(phase: 'analysis' | 'generation', title: string): string {
  const name = title.trim() || 'this process';
  return phase === 'analysis'
    ? `Analyze ${name} and prepare an understanding for my review.`
    : `Generate the resources for ${name} from the confirmed understanding, and correct validation errors before my review.`;
}
