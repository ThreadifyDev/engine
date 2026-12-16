import type { AgentMessage } from './agent-preview';

type ToolActivity = NonNullable<AgentMessage['tools']>[number];

export function toolResult(id: string, name: string, result: unknown): ToolActivity {
  const data = result && typeof result === 'object' ? result as Record<string, unknown> : {};
  const failed = data.ok === false || data.status === 'error' || data.status === 'needs_retry';
  return { id, name, status: failed ? 'failed' : 'completed' };
}

// These already have explicit browser-side lifecycle entries, whose IDs differ
// from the model call IDs. Do not duplicate them from a JSON continuation.
const clientTools = new Set(['ask_question', 'preview_draft', 'get_chat_drafts', 'get_page_context', 'get_engine_settings', 'navigate_ui', 'open_rulebook_draft']);

export function completedToolActivities(tools: ToolActivity[] = [], output: unknown): ToolActivity[] {
  if (!Array.isArray(output)) return tools;
  for (const item of output) {
    if (!item || typeof item !== 'object' || item.type !== 'tool_result' || (item.agent && item.agent !== 'threadify_agent')) continue;
    const id = item.callId ?? item.id;
    if (typeof id !== 'string' || typeof item.name !== 'string' || clientTools.has(item.name)) continue;
    tools = updateToolActivity(tools, toolResult(id, item.name, item.output ?? item.result));
  }
  return tools;
}

export function updateToolActivity(
  tools: ToolActivity[] = [],
  activity: ToolActivity,
  claimStreamedCall = false,
): ToolActivity[] {
  let index = tools.findIndex(tool => tool.id === activity.id);
  // Harnest's client request ID differs from its streamed model tool ID.
  // Adopt that pending entry once; subsequent continuations keep unique IDs.
  if (index < 0 && claimStreamedCall) {
    index = tools.findIndex(tool => tool.status === 'running' && tool.name === activity.name);
  }
  return index < 0 ? [...tools, activity] : tools.map((tool, at) => at === index ? { ...tool, ...activity } : tool);
}
