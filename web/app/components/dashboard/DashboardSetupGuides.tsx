import { BookOpen, Code2, ExternalLink, Fingerprint } from 'lucide-react';
import RulebookCliGuide from '~/components/rulebooks/RulebookCliGuide';
import ProfileCliGuide from '~/components/profiles/ProfileCliGuide';
import ThreadsSdkGuide from '~/components/thread/ThreadsSdkGuide';
import AgentSetupOptions from '~/components/AgentSetupOptions';
import {
  DOCS_URL,
  GettingStartedCard,
  GettingStartedGrid,
} from '~/components/GettingStartedGuide';

export default function DashboardSetupGuides() {
  return (
    <section
      aria-labelledby="setup-guides-heading"
      className="mt-8 overflow-hidden rounded-2xl border-[3px] border-ink bg-white shadow-md"
    >
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-stone-200 px-5 py-4 sm:px-6">
        <div>
          <h2 id="setup-guides-heading" className="text-sm font-semibold text-stone-900">
            Setup &amp; CLI guides
          </h2>
          <p className="mt-1 text-xs text-stone-500">
            Skipped onboarding or wiring up a new service? Follow the commands below anytime.
          </p>
        </div>
        <a
          href={DOCS_URL}
          target="_blank"
          rel="noreferrer"
          className="inline-flex items-center gap-1 text-xs font-bold text-stone-700 underline underline-offset-2"
        >
          Full documentation <ExternalLink className="h-3 w-3" />
        </a>
      </div>

      <div className="p-5 sm:p-6">
        <GettingStartedGrid className="">
          <GettingStartedCard
            icon={Code2}
            title="Record your first thread"
            description="Use the SDK, Threadify CLI Agent, or Skills to instrument your app."
            highlighted
            expandLabel="Show setup options"
            collapseLabel="Hide setup options"
            expandedContent={
              <AgentSetupOptions embedded task="onboarding" skillNote="Ask your coding agent to instrument your first workflow in your repo.">
                <ThreadsSdkGuide embedded />
              </AgentSetupOptions>
            }
          />
          <GettingStartedCard
            icon={BookOpen}
            title="Create a rulebook"
            description="Scaffold a rulebook in your repo with the CLI and upload your first draft."
            expandLabel="Show CLI steps"
            collapseLabel="Hide CLI steps"
            expandedContent={<RulebookCliGuide embedded />}
          />
          <GettingStartedCard
            icon={Fingerprint}
            title="Track entity profiles"
            description="Define entity profile metrics in code, backtest them, and sync them live."
            expandLabel="Show CLI steps"
            collapseLabel="Hide CLI steps"
            expandedContent={<ProfileCliGuide embedded />}
          />
        </GettingStartedGrid>
      </div>
    </section>
  );
}
