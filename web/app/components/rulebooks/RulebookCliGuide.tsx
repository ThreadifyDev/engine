import { getConfig } from '~/config.client';
import CopyableCommand from '~/components/CopyableCommand';
import { CliInstallLink, GuideStepsPanel } from '~/components/GettingStartedGuide';

export default function RulebookCliGuide({ fromEditor = false, embedded = false }: { fromEditor?: boolean; embedded?: boolean }) {
  const engineUrl = `'${getConfig().engineUrl.replaceAll("'", "'\\''")}'`;
  return (
    <GuideStepsPanel
      ariaLabel={fromEditor ? 'Upload your draft with the CLI' : 'Create a rulebook with the CLI'}
      title={fromEditor ? 'Upload your draft with the CLI' : 'Start in your repo with the CLI'}
      headerRight={<CliInstallLink />}
      intro={
        <>
          Run these commands from your repo. Replace <code className="font-mono text-xs">checkout</code> with your rulebook name.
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
          title: fromEditor ? 'Save your code in your repo' : 'Create an empty foundation, then write your first rule',
          content: (
            <>
              {fromEditor ? (
                <p className="mt-2 text-xs leading-5">
                  Copy the code above into <code className="break-all font-mono">threadify/rulebooks/checkout.rulebook.ts</code>.
                </p>
              ) : (
                <>
                  <CopyableCommand command="threadify rule init checkout" compact={embedded} />
                  <p className="mt-2 text-xs leading-5">
                    Creates <code className="break-all font-mono">threadify/rulebooks/checkout.rulebook.ts</code> locally. Open it in your editor and add your first check; the file includes an example to copy into the rule list. This command also works before login.
                  </p>
                </>
              )}
              <p className="mt-2 text-xs leading-5 text-stone-500">
                An empty foundation needs at least one rule or import before it can be uploaded.
              </p>
            </>
          ),
        },
        {
          title: 'Upload a draft',
          content: (
            <>
              <CopyableCommand command="threadify rule sync threadify/rulebooks/checkout.rulebook.ts" compact={embedded} />
              <p className="mt-2 text-xs leading-5 text-stone-500">
                Sync creates a draft version. Refresh the library, open the rulebook, then review and publish it when ready.
              </p>
            </>
          ),
        },
      ]}
      footerLink={{
        href: 'https://docs.threadify.dev/core-concepts/creating-rulebooks',
        label: 'Rulebook examples and reference',
      }}
      embedded={embedded}
    />
  );
}
