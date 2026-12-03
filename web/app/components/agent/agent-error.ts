export function isFusedAICreditError(message: string): boolean {
  return /\b(?:insufficient|not enough)\s+fused\s+ai\s+credits\b/i.test(message);
}

export function agentError(cause: unknown): { message: string; reply: string } {
  const message = cause instanceof Error ? cause.message : 'The agent could not complete this request.';
  if (isFusedAICreditError(message)) {
    return {
      message: 'Not enough Fused AI credits to complete this request.',
      reply: 'This request needs more AI credits. Your conversation and draft are still here.',
    };
  }
  return { message, reply: 'I couldn’t complete that request. You can try again.' };
}
