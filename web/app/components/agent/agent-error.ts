const aiCreditMessage = 'AI credits are unavailable. Check your balance or monthly limit.';

export function isFusedAICreditError(message: string): boolean {
  return message === aiCreditMessage || /\b(?:insufficient|not enough)\s+fused\s+ai\s+credits\b/i.test(message);
}

export function agentError(cause: unknown): { message: string; reply: string } {
  const message = cause instanceof Error ? cause.message : 'The agent could not complete this request.';
  if (isFusedAICreditError(message)) {
    // The gateway uses the same error for an empty wallet and a reached spending limit.
    return {
      message: aiCreditMessage,
      reply: 'AI credits need attention. Your conversation and draft are still here.',
    };
  }
  return { message, reply: 'I couldn’t complete that request. You can try again.' };
}
