import { createContext, useContext } from 'react';
import type { AgentContext, AgentMessage } from './agent-preview';
import type { RulebookDraft } from './client-tools';
import type { AgentStatus } from './agent-status';

type AgentState = {
  isEnabled: boolean;
  agentStatus: AgentStatus;
  checkingAgentStatus: boolean;
  refreshAgentStatus: () => void;
  isOpen: boolean;
  isSupported: boolean;
  isCompact: boolean;
  openAgent: () => void;
  closeAgent: () => void;
  context: AgentContext;
  setContextDetail: (path: string, detail?: string) => void;
  includeContext: boolean;
  setIncludeContext: (include: boolean) => void;
  detailed: boolean;
  setDetailed: (detailed: boolean) => void;
  waitingForAnswer: boolean;
  answerQuestion: (id: string, answer: string) => Promise<void>;
  editChatDraft: (id: string, source: string) => void;
  messages: AgentMessage[];
  composer: string;
  setComposer: (value: string) => void;
  attachments: File[];
  setAttachments: (files: File[]) => void;
  sendMessage: (text: string, options?: { displayText?: string; context?: AgentContext; files?: File[] }) => void;
  newConversation: () => void;
  isSending: boolean;
  error: string;
  stop: () => void;
  rulebookDraft: RulebookDraft;
  editRulebookDraft: (source: string) => void;
  setRulebookEditorOpen: (open: boolean) => void;
};

export const AgentStateContext = createContext<AgentState | null>(null);

export function useAgent() {
  const state = useContext(AgentStateContext);
  if (!state) throw new Error('useAgent must be used inside AgentProvider');
  return state;
}
