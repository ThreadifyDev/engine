import { useEffect } from 'react';
import { useNavigate, useSearchParams } from 'react-router';
import { useAgent } from '~/components/agent/agent-context';
import { usePermissions } from '~/components/SessionProvider';
import SavedProcesses from '~/components/processes/SavedProcesses';
import WorkspacePage from '~/components/WorkspacePage';
import Alert from '~/components/Alert';

// Old bookmarks still open setup. Keep saved reviews accessible on Engines
// where the agent has since been switched off.
export default function Processes() {
  const navigate = useNavigate();
  const [params] = useSearchParams();
  const { can } = usePermissions();
  const { isEnabled, checkingAgentStatus, openProcessSetup } = useAgent();
  const permitted = can('agent.use');
  useEffect(() => {
    if (!permitted || !isEnabled) return;
    openProcessSetup(params.get('context') ?? undefined);
    navigate('/u/dashboard', { replace: true });
  }, [isEnabled, permitted, navigate, openProcessSetup, params]);

  if (isEnabled || checkingAgentStatus) return <p role="status">Opening process setup…</p>;
  return <WorkspacePage eyebrow="Threadify agent" title="Saved processes" description="Open a saved process to review your work.">
    {permitted ? <div className="max-w-lg space-y-5">
      <Alert type="info" message="Enable the agent to start a new process. You can still review saved work." />
      <SavedProcesses />
    </div> : <Alert type="error" message="You need agent access to view saved processes." />}
  </WorkspacePage>;
}
