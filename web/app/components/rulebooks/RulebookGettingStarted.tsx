import { Link } from 'react-router';
import { Code2, Route, Terminal } from 'lucide-react';
import { GettingStartedCard, GettingStartedGrid } from '~/components/GettingStartedGuide';
import AgentSetupOptions from '~/components/AgentSetupOptions';
import RulebookCliGuide from './RulebookCliGuide';

export default function RulebookGettingStarted({ onWriteCode, hasDraft }: { onWriteCode: () => void; hasDraft: boolean }) {
  return (
    <GettingStartedGrid title="Create your first rulebook">
      <GettingStartedCard
        icon={Terminal}
        title="Use the CLI"
        description="Start from a template, use the CLI Agent, or install Threadify Skills."
        highlighted
        expandLabel="Show setup options"
        collapseLabel="Hide setup options"
        expandedContent={
          <AgentSetupOptions embedded task="rulebooks" skillNote="Ask your coding agent to draft and test a rulebook in your repo.">
            <RulebookCliGuide embedded />
          </AgentSetupOptions>
        }
      />
      <GettingStartedCard
        icon={Code2}
        title="Write in the browser"
        description="Draft from scratch or an example, then upload with the CLI."
        action={
          <button
            type="button"
            onClick={onWriteCode}
            className="mt-auto inline-flex items-center gap-2 rounded-lg border-[2.5px] border-ink bg-pitch px-4 py-2.5 text-sm font-extrabold text-ink shadow-sm press focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark"
          >
            <Code2 className="h-4 w-4" />
            {hasDraft ? 'Continue draft' : 'Write code'}
          </button>
        }
      />
      <GettingStartedCard
        icon={Route}
        title="Use existing threads"
        description="Turn recorded steps into a rulebook draft."
        action={
          <Link
            to="/u/rulebooks/generate"
            className="mt-auto inline-flex items-center gap-2 rounded-lg border-2 border-ink bg-white px-4 py-2.5 text-sm font-extrabold text-ink shadow-sm press focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark"
          >
            <Route className="h-4 w-4" />
            Generate from threads
          </Link>
        }
      />
    </GettingStartedGrid>
  );
}
