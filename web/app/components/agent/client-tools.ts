import type { HarnestClientTool } from '~/lib/harnest';
import { questionSpec, type DraftKind, type QuestionSpec } from './chat-cards';

export type ClientToolHost = {
  getContext: () => unknown;
  getEngineSettings: () => Promise<{ public_url: string; config_public_url: string; source: 'config' | 'ui' | 'unset' }>;
  navigate: (path: string) => Promise<void>;
  can?: (permission: string) => boolean;
  previewDraft?: (kind: DraftKind, source: string) => Promise<unknown>;
  getChatDrafts?: () => unknown;
  askQuestion?: (question: QuestionSpec) => Promise<string>;
};

const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export function navigationPath(args: Record<string, unknown>): string {
  const routes: Record<string, string> = { dashboard: '/u/dashboard', threads: '/u/threads', rulebooks: '/u/rulebooks', profiles: '/u/profiles', trace_settings: '/u/connectors?tab=opentelemetry' };
  const page = typeof args.page === 'string' ? args.page : '';
  if (Object.hasOwn(routes, page)) return routes[page];
  if ((page === 'thread' || page === 'rulebook') && typeof args.id === 'string' && uuid.test(args.id)) return page === 'thread' ? `/u/threads/${args.id}` : `/u/rulebooks/${args.id}`;
  if (page === 'entity_profile' && typeof args.profile_type === 'string' && typeof args.ref_key === 'string'
    && args.profile_type.trim() && args.ref_key.trim() && args.profile_type.length <= 500 && args.ref_key.length <= 500
    && !['.', '..'].includes(args.profile_type) && !['.', '..'].includes(args.ref_key)) {
    return `/u/profiles/${encodeURIComponent(args.profile_type)}/${encodeURIComponent(args.ref_key)}`;
  }
  throw new Error('Unsupported page or missing resource identifier.');
}

const pagePermissions: Record<string, string> = {
  threads: 'query.execution.read',
  thread: 'query.execution.read',
  rulebooks: 'rulebook.read.*',
  rulebook: 'rulebook.read.*',
  profiles: 'entity_profile_type.read',
  entity_profile: 'entity_profile_type.read',
};

export async function executeFrontendTool(call: HarnestClientTool, host: ClientToolHost, signal: AbortSignal): Promise<unknown> {
  signal.throwIfAborted();
  const args = call.arguments;
  const permitted = (permission: string) => (host.can ? host.can(permission) : true);
  try {
    if (!args || typeof args !== 'object' || Array.isArray(args)) throw new Error('Tool arguments must be an object.');
    if (call.name === 'ask_question') {
      if (!host.askQuestion) throw new Error('Question cards are unavailable.');
      const answer = await host.askQuestion(questionSpec(args));
      signal.throwIfAborted();
      return { ok: true, answer };
    }
    if (call.name === 'get_chat_drafts') return { ok: true, drafts: host.getChatDrafts?.() ?? [] };
    if (call.name === 'preview_draft') {
      if (!host.previewDraft) throw new Error('Draft previews are unavailable.');
      if (args.kind !== 'rulebook' && args.kind !== 'profile') throw new Error('Choose rulebook or profile.');
      if (typeof args.source !== 'string' || !args.source.trim() || new TextEncoder().encode(args.source).length > 100_000) throw new Error('Provide TypeScript source of up to 100000 bytes.');
      const preview = await host.previewDraft(args.kind, args.source);
      signal.throwIfAborted();
      return { ok: true, preview, saved: false, published: false, message: 'Shown as an editable preview card in this chat. Definition compiled; behavior, dependencies, and live data have not been tested.' };
    }
    if (call.name === 'get_page_context') {
      const context = await host.getContext();
      signal.throwIfAborted();
      return { ok: true, context };
    }
    if (call.name === 'get_engine_settings') {
      if (!permitted('engine_settings.read')) {
        return { ok: false, error: 'Insufficient permissions: engine_settings.read required.' };
      }
      const settings = await host.getEngineSettings();
      signal.throwIfAborted();
      return { ok: true, read_from: 'engine_settings_api', public_url: settings.public_url, config_public_url: settings.config_public_url, source: settings.source, unsaved_form_values_included: false };
    }
    if (call.name === 'navigate_ui') {
      const page = typeof args.page === 'string' ? args.page : '';
      const requiredPerm = pagePermissions[page];
      if (requiredPerm && !permitted(requiredPerm)) {
        return { ok: false, error: `Insufficient permissions: ${requiredPerm} required.` };
      }
      const path = navigationPath(args);
      await host.navigate(path);
      return { ok: true, path };
    }
    throw new Error('Unknown frontend tool.');
  } catch (error) {
    signal.throwIfAborted();
    return { ok: false, error: error instanceof Error ? error.message : 'Frontend action failed.' };
  }
}
