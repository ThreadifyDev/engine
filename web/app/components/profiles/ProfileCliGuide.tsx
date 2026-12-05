import { getConfig } from '~/config.client';
import CopyableCommand from '~/components/CopyableCommand';
import { CliInstallLink, GuideStepsPanel } from '~/components/GettingStartedGuide';

export default function ProfileCliGuide({ embedded = false }: { embedded?: boolean }) {
  const engineUrl = `'${getConfig().engineUrl.replaceAll("'", "'\\''")}'`;
  return (
    <GuideStepsPanel
      ariaLabel="Create an entity profile with the CLI"
      title="Start in your repo with the CLI"
      headerRight={<CliInstallLink />}
      intro={
        <>
          Run these commands from your repo. Replace <code className="font-mono text-xs">customers</code> with your entity name.
        </>
      }
      steps={[
        {
          title: 'Sign in',
          content: (
            <>
              <CopyableCommand command={`threadify login --api-url ${engineUrl}`} compact={embedded} />
              <p className="mt-2 text-xs leading-5 text-stone-500">Approve the login in your browser.</p>
            </>
          ),
        },
        {
          title: 'Scaffold a profile type',
          content: (
            <>
              <CopyableCommand command="threadify profile init customers" compact={embedded} />
              <p className="mt-2 text-xs leading-5">
                Creates <code className="break-all font-mono">threadify/profiles/customers.profile.ts</code> locally with editor types. Define the entity refs, metrics, and overview layout you want to track.
              </p>
            </>
          ),
        },
        {
          title: 'Backtest against recorded threads',
          content: (
            <>
              <CopyableCommand command="threadify profile test threadify/profiles/customers.profile.ts" compact={embedded} />
              <p className="mt-2 text-xs leading-5 text-stone-500">
                Runs your queries read-only against historical threads so you can check matched entities and metrics before publishing.
              </p>
            </>
          ),
        },
        {
          title: 'Upload and publish',
          content: (
            <>
              <CopyableCommand command="threadify profile sync threadify/profiles/customers.profile.ts --publish" compact={embedded} />
              <p className="mt-2 text-xs leading-5 text-stone-500">
                Omit <code className="font-mono">--publish</code> to upload a draft first. Refresh this page once published to browse tracked entities.
              </p>
            </>
          ),
        },
      ]}
      footerLink={{
        href: 'https://docs.threadify.dev/entity-profiles/overview',
        label: 'Entity profile examples and reference',
      }}
      embedded={embedded}
    />
  );
}
