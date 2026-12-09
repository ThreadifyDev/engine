import { Link } from 'react-router';
import { Code2, ExternalLink, Plug, Sparkles } from 'lucide-react';
import { AgentSkillGuide, GettingStartedCard, GettingStartedGrid } from '~/components/GettingStartedGuide';
import ThreadsSdkGuide from './ThreadsSdkGuide';

export default function ThreadsGettingStarted() {
  return (
    <div className="rounded-2xl border-[3px] border-ink bg-white shadow-md">
      <GettingStartedGrid
        title="Record your first thread"
        description="No threads have been recorded in this workspace yet. Pick how you want to start sending workflow runs."
      >
        <GettingStartedCard
          icon={Code2}
          title="Instrument with an SDK"
          description="Connect with JS/TS, Python, or Go and emit your first workflow step."
          highlighted
          expandLabel="Show SDK steps"
          collapseLabel="Hide SDK steps"
          expandedContent={<ThreadsSdkGuide embedded />}
        />
        <GettingStartedCard
          icon={Plug}
          title="OpenTelemetry Bridge"
          description="Already emitting OTel spans? Run the lightweight threadify-otel binary locally to filter and forward steps."
          action={
            <div className="mt-auto flex flex-wrap items-center gap-3">
              <Link
                to="/u/connectors?tab=opentelemetry"
                className="inline-flex items-center gap-2 rounded-lg border-[2.5px] border-ink bg-pitch px-4 py-2.5 text-sm font-extrabold text-ink shadow-sm press focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark"
              >
                <Plug className="h-4 w-4" />
                OpenTelemetry setup
              </Link>
              <a
                href="https://docs.threadify.dev/opentelemetry"
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-1 text-xs font-bold text-stone-700 underline underline-offset-2"
              >
                Docs <ExternalLink className="h-3 w-3" />
              </a>
            </div>
          }
        />
        <GettingStartedCard
          icon={Sparkles}
          title="Use an AI coding agent"
          description="Install the Threadify skill so Claude Code, Codex, Cursor, or Copilot can instrument your app."
          expandLabel="Show agent steps"
          collapseLabel="Hide agent steps"
          expandedContent={
            <AgentSkillGuide
              embedded
              note={
                <>
                  Then ask your agent to instrument your workflow using an API key from{' '}
                  <Link to="/u/settings?tab=api-keys" className="font-bold text-ink underline underline-offset-2">
                    Settings → API keys
                  </Link>
                  .
                </>
              }
            />
          }
        />
      </GettingStartedGrid>
    </div>
  );
}
