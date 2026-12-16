import { useId, useState, type ReactNode } from 'react';
import { getConfig } from '~/config.client';
import CopyableCommand from './CopyableCommand';
import { AgentSkillGuide, CliInstallLink } from './GettingStartedGuide';
import { TabBar } from './TabBar';

const tasks = {
  onboarding: {
    description: 'Run this in your app’s repository to find a workflow and plan what to record.',
    command: 'threadify agent "Help me instrument my first workflow"',
  },
  threads: {
    description: 'Find the steps to record in your app and review the proposed instrumentation patch.',
    command: 'threadify agent "Propose a patch to record my first thread"',
  },
  rulebooks: {
    description: 'Draft a TypeScript rulebook from your code. Add --doc followed by a policy or diagram path to include it.',
    command: 'threadify agent "Draft a rulebook for a workflow in this repo"',
  },
};

type Method = 'manual' | 'agent' | 'skills';

export default function AgentSetupOptions({ task, skillNote, children, embedded = false }: {
  task: keyof typeof tasks;
  skillNote: ReactNode;
  children: ReactNode;
  embedded?: boolean;
}) {
  const [method, setMethod] = useState<Method>('manual');
  const panelId = useId();
  const { description, command } = tasks[task];
  const engineUrl = `'${getConfig().engineUrl.replaceAll("'", "'\\''")}'`;
  const manual = task === 'rulebooks' ? 'CLI' : 'SDK';
  const labels = { manual, agent: 'Threadify CLI Agent', skills: 'Threadify Skills' };

  return (
    <>
      <div className={`flex flex-wrap items-center justify-between gap-x-3 gap-y-2 ${embedded ? '' : 'px-4 py-3'}`}>
        <TabBar<Method>
          label="Setup method"
          value={method}
          items={[
            { value: 'manual', label: manual },
            { value: 'agent', label: embedded ? 'CLI Agent' : labels.agent, shortLabel: 'CLI Agent' },
            { value: 'skills', label: embedded ? 'Skills' : labels.skills, shortLabel: 'Skills' },
          ]}
          onChange={setMethod}
          panelId={panelId}
          surface={false}
          subtle={embedded}
        />
        {method !== 'manual' && <CliInstallLink />}
      </div>
      <div id={panelId} role="tabpanel" aria-label={labels[method]}>
        {method === 'manual' ? children : (
          <div className={embedded ? 'mt-3' : 'border-t border-stone-200 p-5'}>
            {method === 'agent' ? (
              <>
                <p className="text-sm leading-5 text-stone-700">{description}</p>
                <CopyableCommand command={command} compact={embedded} />
                <details className="mt-3 text-xs leading-5 text-stone-700">
                  <summary className="cursor-pointer font-bold underline underline-offset-2">CLI sign-in and setup</summary>
                  <p className="mt-2">Sign in to an Engine with the agent enabled. Then run the command above from your app’s repository.</p>
                  <CopyableCommand command={`threadify login --api-url ${engineUrl}`} compact={embedded} />
                </details>
              </>
            ) : (
              <AgentSkillGuide note={skillNote} compact={embedded} />
            )}
          </div>
        )}
      </div>
    </>
  );
}
