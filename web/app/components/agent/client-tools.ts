import type { HarnestClientTool } from '~/lib/harnest';

export type ContractDraft = {
  source: string;
  revision: number;
  open: boolean;
};

export type ClientToolHost = {
  getContext: () => unknown;
  getEngineSettings: () => Promise<{ public_url: string; config_public_url: string; source: 'config' | 'ui' | 'unset' }>;
  navigate: (path: string) => Promise<void>;
  getDraft: () => ContractDraft;
  writeDraft: (source: string) => ContractDraft;
  can?: (permission: string) => boolean;
};

/** A code rulebook imports the rules SDK and exports rulebook(...). */
export function isCodeRulebookSource(source: string): boolean {
  return /['"]@threadify\/rules['"]/.test(source) && /\brulebook\s*\(/.test(source);
}

const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export function navigationPath(args: Record<string, unknown>): string {
  const routes: Record<string, string> = { dashboard: '/u/dashboard', threads: '/u/threads', contracts: '/u/rulebooks', profiles: '/u/profiles', trace_settings: '/u/connectors?tab=opentelemetry' };
  const page = typeof args.page === 'string' ? args.page : '';
  if (Object.hasOwn(routes, page)) return routes[page];
  if ((page === 'thread' || page === 'contract') && typeof args.id === 'string' && uuid.test(args.id)) return page === 'thread' ? `/u/threads/${args.id}` : `/u/rulebooks/${args.id}`;
  if (page === 'profile_designer' && typeof args.profile_type === 'string' && args.profile_type.trim() && args.profile_type.length <= 500 && !['.', '..'].includes(args.profile_type)) return `/u/profile-views/${encodeURIComponent(args.profile_type)}`;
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
  contracts: 'contract.read.*',
  contract: 'contract.read.*',
  profiles: 'entity_profile_type.read',
  entity_profile: 'entity_profile_type.read',
  profile_designer: 'entity_profile_type.update',
  trace_settings: 'ingestion_rules.read',
};

export async function executeFrontendTool(call: HarnestClientTool, host: ClientToolHost, signal: AbortSignal): Promise<unknown> {
  signal.throwIfAborted();
  const args = call.arguments;
  const permitted = (permission: string) => (host.can ? host.can(permission) : true);
  try {
    if (!args || typeof args !== 'object' || Array.isArray(args)) throw new Error('Tool arguments must be an object.');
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
    if (call.name !== 'open_contract_draft') throw new Error('Unknown frontend tool.');
    if (!permitted('contract.create') && !permitted('contract.update.*')) {
      return { ok: false, error: 'Insufficient permissions: contract.create or contract.update.* required.' };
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
