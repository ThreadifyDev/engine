import { matchPath } from 'react-router';
import type { ProfileViewTarget } from '../profiles/view/profile-view';
import { pages } from '~/routes';

export type AgentContext = { title: string; path: string; detail?: string; resource?: Record<string, string | undefined> };

export function supportsAgent(pathname: string): boolean {
  return pages.some(page => page.path.startsWith('/u/') && matchPath(page.path, pathname));
}
export type PreviewTask = 'contract' | 'extraction' | 'investigation';
export type AgentMessage = {
  id: string;
  profileViewTarget?: ProfileViewTarget;
  role: 'user' | 'assistant';
  text: string;
  context?: AgentContext;
  tools?: { id: string; name: string; status: 'running' | 'completed' | 'failed' | 'stopped' }[];
};

export const previewTasks: { id: PreviewTask; title: string; description: string; prompt: string; requiredPermission: string }[] = [
  { id: 'contract', title: 'Write a rulebook', description: 'Turn a workflow into rules', prompt: 'Help me write a rulebook for a refund workflow.', requiredPermission: 'contract.create' },
  { id: 'extraction', title: 'Shape your trace data', description: 'Understand trace ingestion filters', prompt: 'Open trace settings and explain how to configure span ingestion filters.', requiredPermission: 'ingestion_rules.read' },
  { id: 'investigation', title: 'Understand a workflow', description: 'Inspect steps, owners, and dependencies', prompt: 'Help me understand the workflow on this page, or help me find a thread to inspect.', requiredPermission: 'query.execution.read' },
];

export function getAgentContext(pathname: string, search: string): AgentContext {
  for (const page of pages) {
    const match = matchPath(page.path, pathname);
    if (!match) continue;
    const params = Object.fromEntries(Object.entries(match.params).map(([key, value]) => {
      try { return [key, value ? decodeURIComponent(value) : value]; } catch { return [key, value]; }
    }));
    const title = typeof page.title === 'function' ? page.title(params) : page.title;
    const tab = new URLSearchParams(search).get('tab');
    const detail = match.params.id
      ? `${match.params.id}${match.params.version ? ` · v${match.params.version}` : ''}`
      : pathname === '/u/settings' && tab ? ({ engine: 'Engine', team: 'Team', 'api-keys': 'API keys', 'service-accounts': 'Service accounts', company: 'Company', billing: 'Plan & AI credits' }[tab] ?? 'Settings tab')
      : pathname === '/u/connectors' && tab ? ({ opentelemetry: 'OpenTelemetry', browser: 'Browser' }[tab] ?? 'Connectors tab') : undefined;
    return { title, detail, path: pathname + search, resource: { ...params, tab: tab ?? undefined } };
  }
  return { title: 'Workspace', path: pathname + search };
}
