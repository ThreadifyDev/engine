import { AgentBot } from '~/components/Mascots';
import { useAgent } from './agent-context';

export default function AgentToggleButton() {
  const { isEnabled, agentStatus, isOpen, isSupported, openAgent } = useAgent();
  if (!isEnabled || !isSupported || isOpen) return null;
  return (
    <button data-agent-launcher onClick={openAgent}
      aria-label="Ask agent"
      aria-controls="threadify-agent" aria-expanded={isOpen}
      title={agentStatus.status === 'ready' ? 'Ask agent (⌘/Ctrl+J)' : agentStatus.status === 'starting' ? 'Agent is starting' : 'Agent is unavailable — check connection'}
      className="press fixed bottom-[max(1rem,env(safe-area-inset-bottom))] right-4 z-30 flex h-14 w-14 items-center justify-center rounded-full border-[3px] border-ink bg-cloud-light shadow-md focus-visible:outline focus-visible:outline-[3px] focus-visible:outline-offset-2 focus-visible:outline-cloud-dark sm:right-6">
      <AgentBot className="h-10 w-auto" />
    </button>
  );
}
