import { Link } from 'react-router';
import { ExternalLink, GitBranch, Sparkles, Terminal } from 'lucide-react';
import CopyableCommand from '~/components/CopyableCommand';
import { AgentSkillGuide, CliInstallLink, GettingStartedCard, GettingStartedGrid } from '~/components/GettingStartedGuide';
import ProfileCliGuide from './ProfileCliGuide';

export default function ProfileGettingStarted() {
  return (
    <GettingStartedGrid
      title="Create your first entity profile"
      description="Entity profiles live in your repo as TypeScript code and aggregate metrics across every thread referencing an entity (like customers, couriers, or agents)."
    >
      <GettingStartedCard
        icon={Terminal}
        title="Use the CLI"
        description="Scaffold a typed profile definition in your repo, backtest it, and sync it live."
        highlighted
        expandLabel="Show CLI steps"
        collapseLabel="Hide CLI steps"
        expandedContent={<ProfileCliGuide embedded />}
      />
      <GettingStartedCard
        icon={GitBranch}
        title="Tag threads with refs"
        description={
          <>
            Profiles populate automatically when threads attach matching entity refs like{' '}
            <code className="font-mono text-xs">customer_id</code>.
          </>
        }
        expandLabel="Show ref example"
        collapseLabel="Hide ref example"
        expandedContent={
          <section aria-label="Attach entity refs to threads" className="min-w-0 border-t border-stone-200 pt-4">
            <p className="text-xs leading-5 text-stone-600">
              Pass entity references when starting or updating a thread in the SDK:
            </p>
            <CopyableCommand command="await thread.addRefs({ customer_id: 'cust_42' });" compact />
            <div className="mt-4 flex flex-wrap items-center gap-3">
              <Link to="/u/threads" className="text-xs font-bold text-ink underline underline-offset-2">
                Inspect recorded threads
              </Link>
              <a
                href="https://docs.threadify.dev/entity-profiles/overview"
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-1 text-xs font-bold text-stone-700 underline underline-offset-2"
              >
                Entity profile docs <ExternalLink className="h-3 w-3" />
              </a>
            </div>
          </section>
        }
      />
      <GettingStartedCard
        icon={Sparkles}
        title="Author with an AI agent"
        description="Install the Threadify skill so your coding agent can design, backtest, and sync profiles."
        expandLabel="Show agent steps"
        collapseLabel="Hide agent steps"
        expandedContent={
          <div className="space-y-2 border-t border-stone-200 pt-4">
            <CliInstallLink />
            <AgentSkillGuide
              compact
              note={<>Then ask your agent to scaffold and backtest a <code className="font-mono">.profile.ts</code> file against your recorded threads.</>}
            />
          </div>
        }
      />
    </GettingStartedGrid>
  );
}
