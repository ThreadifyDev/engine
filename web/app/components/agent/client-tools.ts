import { parser } from '@lezer/javascript';
import type { HarnestClientTool } from '~/lib/harnest';
import { questionSpec, type DraftKind, type QuestionSpec } from './chat-cards';

export type RulebookDraft = {
  source: string;
  revision: number;
  open: boolean;
};

export type ClientToolHost = {
  getContext: () => unknown;
  getEngineSettings: () => Promise<{ public_url: string; config_public_url: string; source: 'config' | 'ui' | 'unset' }>;
  openProcessSetup: () => void;
  navigate: (path: string) => Promise<void>;
  getDraft: () => RulebookDraft;
  writeDraft: (source: string) => RulebookDraft;
  can?: (permission: string) => boolean;
  previewDraft?: (kind: DraftKind, source: string) => Promise<unknown>;
  getChatDrafts?: () => unknown;
  askQuestion?: (question: QuestionSpec, designId?: string) => Promise<string>;
};

const typescript = parser.configure({ dialect: 'ts' });

/** Filter draft previews without running user code. Compilation stays authoritative. */
export function isCodeRulebookSource(source: string): boolean {
  const tree = typescript.parse(source);
  const factories = new Set<string>();
  const calls = new Set<string>();
  const text = (node?: { from: number; to: number } | null) => node ? source.slice(node.from, node.to) : '';
  const rulesSDK = (literal: string) => literal.slice(1, -1) === '@threadify/rules';
  tree.iterate({
    enter({ name, node }) {
      if (name === 'ImportDeclaration' && rulesSDK(text(node.getChild('String'))) && !node.getChild('type')) {
        const group = node.getChild('ImportGroup');
        for (const binding of group?.getChildren('VariableDefinition') ?? []) {
          const imported = binding.prevSibling?.name === 'as' ? binding.prevSibling.prevSibling : binding;
          if (text(imported) === 'rulebook' && imported?.prevSibling?.name !== 'type') factories.add(text(binding));
        }
        if (node.getChild('Star')) factories.add(text(node.getChild('VariableDefinition')) + '.rulebook');
      }
      if (name === 'CallExpression') {
        const callee = text(node.firstChild);
        if (callee === 'require' && rulesSDK(text(node.getChild('ArgList')?.getChild('String')))) {
          factories.add('rulebook');
          const binding = node.parent?.getChild('VariableDefinition');
          if (binding) factories.add(text(binding) + '.rulebook');
        }
        calls.add(callee);
      }
    },
  });
  return [...factories].some(factory => calls.has(factory));
}

const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export function navigationPath(args: Record<string, unknown>): string {
  const routes: Record<string, string> = { dashboard: '/u/dashboard', threads: '/u/threads', rulebooks: '/u/rulebooks', profiles: '/u/profiles', processes: '/u/processes', trace_settings: '/u/connectors?tab=opentelemetry' };
  const page = typeof args.page === 'string' ? args.page : '';
  if (Object.hasOwn(routes, page)) return routes[page];
  if (page === 'process' && typeof args.id === 'string' && uuid.test(args.id)) return `/u/processes/${args.id}`;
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
  processes: 'agent.use',
  process: 'agent.use',
};

export async function executeFrontendTool(call: HarnestClientTool, host: ClientToolHost, signal: AbortSignal): Promise<unknown> {
  signal.throwIfAborted();
  const args = call.arguments;
  const permitted = (permission: string) => (host.can ? host.can(permission) : true);
  try {
    if (!args || typeof args !== 'object' || Array.isArray(args)) throw new Error('Tool arguments must be an object.');
    if (call.name === 'ask_question') {
      if (!host.askQuestion) throw new Error('Question cards are unavailable.');
      if (args.design_id && (!permitted('agent.use') || typeof args.design_id !== 'string' || !uuid.test(args.design_id))) {
        throw new Error('Invalid process for this question.');
      }
      const answer = await host.askQuestion(questionSpec(args), typeof args.design_id === 'string' && args.design_id ? args.design_id : undefined);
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
      if (page === 'processes') {
        host.openProcessSetup();
        return { ok: true, view: 'Process setup in the agent sidebar' };
      }
      const path = navigationPath(args);
      await host.navigate(path);
      return { ok: true, path };
    }
    if (call.name !== 'open_rulebook_draft') throw new Error('Unknown frontend tool.');
    if (!permitted('rulebook.create') && !permitted('rulebook.update.*')) {
      return { ok: false, error: 'Insufficient permissions: rulebook.create or rulebook.update.* required.' };
    }
    const draft = host.getDraft();
    if (!Number.isInteger(args.expected_revision) || args.expected_revision !== draft.revision) {
      return { ok: false, error: 'DRAFT_CONFLICT', revision: draft.revision, message: 'Read the current draft before changing it.' };
    }
    const source = args.source;
    if (typeof source !== 'string' || source.length > 100_000 || !isCodeRulebookSource(source)) {
      throw new Error('Provide a complete TypeScript rulebook that imports from "@threadify/rules" and exports rulebook(...), up to 100000 characters.');
    }
    const updated = host.writeDraft(source);
    await host.navigate('/u/rulebooks');
    return { ok: true, revision: updated.revision, published: false, format: 'code', next_step: 'The user copies this rulebook into their repo and uploads it from there. It is not saved in the dashboard.' };
  } catch (error) {
    signal.throwIfAborted();
    return { ok: false, error: error instanceof Error ? error.message : 'Frontend action failed.' };
  }
}
