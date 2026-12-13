import { Sparkles } from 'lucide-react';
import { useAgent } from '~/components/agent/agent-context';
import { usePermissions } from '~/components/SessionProvider';

export default function ProcessDesignLink({ label = 'Set up a process with AI', context }: { label?: string; context?: string }) {
  const { isEnabled, openProcessSetup } = useAgent();
  const { can } = usePermissions();
  if (!isEnabled || !can('agent.use')) return null;
  return <button type="button" aria-controls="threadify-agent" onClick={() => openProcessSetup(context)}
    className="press inline-flex items-center gap-2 rounded-lg border-[2.5px] border-ink bg-cloud-light px-4 py-2.5 text-sm font-extrabold text-ink shadow-sm focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark">
    <Sparkles className="h-4 w-4" aria-hidden="true" />{label}
  </button>;
}
