// Harnest outputText concatenates narration across tool calls, while output
// preserves message boundaries. Only render the root agent's final public text.
// Thinking, tool results, and specialist messages never enter the chat reply.
export function finalResponseText(fallback: string, output: unknown): string {
  if (!Array.isArray(output) || !output.length) return fallback.trim();
  const items = output.filter(item => item && typeof item === 'object');
  let boundary = -1;
  items.forEach((item, index) => { if (item.type === 'tool_call' || item.type === 'tool_result') boundary = index; });
  const messages = items.slice(boundary + 1).filter(item => item.type === 'message' && item.role === 'assistant' && (!item.agent || item.agent === 'threadify_agent'));
  if (!messages.length) return boundary >= 0 ? '' : fallback.trim();
  return messages.map(message => Array.isArray(message.content) ? message.content
    .filter((part: unknown): part is { type: string; text: string } => !!part && typeof part === 'object' && 'type' in part && part.type === 'output_text' && 'text' in part && typeof part.text === 'string')
    .map((part: { text: string }) => part.text).join('') : '').filter(Boolean).join('\n\n').trim();
}
