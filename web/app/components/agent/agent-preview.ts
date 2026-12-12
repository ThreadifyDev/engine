import { matchPath } from 'react-router';
import { pages } from '~/routes';
import type { ChatCard } from './chat-cards';

export type AgentContext = { title: string; path: string; detail?: string; resource?: Record<string, string | undefined> };

export function supportsAgent(pathname: string): boolean {
  return pages.some(page => page.path.startsWith('/u/') && matchPath(page.path, pathname));
}
export type PreviewTask = 'process' | 'rulebook' | 'extraction' | 'investigation';
export type AgentMessage = {
  id: string;
  role: 'user' | 'assistant';
  text: string;
  context?: AgentContext;
  cards?: ChatCard[];
  phase?: 'working' | 'waiting' | 'continuing' | 'completed' | 'failed' | 'stopped';
  continuingFrom?: string;
  tools?: { id: string; name: string; status: 'running' | 'completed' | 'failed' | 'stopped' }[];
};

export const previewTasks: { id: PreviewTask; title: string; description: string; prompt: string; requiredPermission: string }[] = [
  { id: 'process', title: 'Design a business process', description: 'Explain it or upload your process documents', prompt: 'Open the process designer so I can explain my company process or upload documents. Help me review your understanding before generating rulebooks, jobs, and entity profiles.', requiredPermission: 'agent.use' },
  { id: 'rulebook', title: 'Write a rulebook', description: 'Turn a workflow into rules', prompt: 'Help me write a rulebook for a refund workflow.', requiredPermission: 'rulebook.create' },
  { id: 'extraction', title: 'Set up OpenTelemetry', description: 'Configure the threadify-otel collector', prompt: 'Open the OpenTelemetry connector guide and explain how to configure threadify-otel.yaml.', requiredPermission: 'agent.use' },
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
    const detail = match.params.designID ? undefined : match.params.id
      ? `${match.params.id}${match.params.version ? ` · v${match.params.version}` : ''}`
      : pathname === '/u/settings' && tab ? ({ engine: 'Engine', team: 'Team', 'api-keys': 'API keys', 'service-accounts': 'Service accounts', company: 'Company', billing: 'Plan & AI credits' }[tab] ?? 'Settings tab')
      : pathname === '/u/connectors' && tab ? ({ opentelemetry: 'OpenTelemetry', browser: 'Browser', providers: 'Providers', webhooks: 'Webhooks' }[tab] ?? 'Connectors tab') : undefined;
    return { title, detail, path: pathname + search, resource: { ...params, tab: tab ?? undefined } };
  }
  return { title: 'Workspace', path: pathname + search };
}
