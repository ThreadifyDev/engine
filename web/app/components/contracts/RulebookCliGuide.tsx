import { ExternalLink, Terminal } from 'lucide-react';
import { getConfig } from '~/config.client';
import CopyableCommand from '~/components/CopyableCommand';

export default function RulebookCliGuide({ fromEditor = false, embedded = false }: { fromEditor?: boolean; embedded?: boolean }) {
  const engineUrl = `'${getConfig().engineUrl.replaceAll("'", "'\\''")}'`;
  return (
    <section aria-label={fromEditor ? 'Upload your draft with the CLI' : 'Create a rulebook with the CLI'} className={embedded ? 'min-w-0 border-t border-stone-200 pt-4' : 'rounded-xl border-2 border-ink bg-cream p-5 sm:p-6'}>
      <div className="flex flex-wrap items-center justify-between gap-3">
        {!embedded && <h3 className="flex items-center gap-2 text-base font-semibold text-ink"><Terminal className="h-5 w-5" />{fromEditor ? 'Upload your draft with the CLI' : 'Start in your repo with the CLI'}</h3>}
        <a href="https://docs.threadify.dev/cli#install" target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 text-xs font-bold text-stone-600 underline underline-offset-2">Install or update the CLI <ExternalLink className="h-3 w-3" /></a>
      </div>
      <p className="mt-2 text-sm leading-6 text-stone-600">Run these commands from your repo. Replace <code className="font-mono text-xs">checkout</code> with your rulebook name.</p>
      <ol className="mt-5 space-y-5 text-sm text-stone-700">
        <li>
          <p className="font-bold">1. Sign in</p>
          <CopyableCommand command={`threadify login --api-url ${engineUrl}`} compact={embedded} />
          <p className="mt-2 text-xs leading-5 text-stone-500">Approve the login in your browser.</p>
        </li>
        <li>
          <p className="font-bold">2. {fromEditor ? 'Save your code in your repo' : 'Create an empty foundation, then write your first rule'}</p>
          {fromEditor ? (
            <p className="mt-2 text-xs leading-5">Copy the code above into <code className="break-all font-mono">threadify/rulebooks/checkout.rulebook.ts</code>.</p>
          ) : (
            <>
              <CopyableCommand command="threadify rule init checkout" compact={embedded} />
              <p className="mt-2 text-xs leading-5">Creates <code className="break-all font-mono">threadify/rulebooks/checkout.rulebook.ts</code> locally. Open it in your editor and add your first check; the file includes an example to copy into the rule list. This command also works before login.</p>
            </>
          )}
          <p className="mt-2 text-xs leading-5 text-stone-500">An empty foundation needs at least one rule or import before it can be uploaded.</p>
        </li>
        <li>
          <p className="font-bold">3. Upload a draft</p>
          <CopyableCommand command="threadify rule sync threadify/rulebooks/checkout.rulebook.ts" compact={embedded} />
          <p className="mt-2 text-xs leading-5 text-stone-500">Sync creates a draft version. Refresh the library, open the rulebook, then review and publish it when ready.</p>
        </li>
      </ol>
      <a href="https://docs.threadify.dev/core-concepts/creating-contracts" target="_blank" rel="noreferrer" className="mt-5 inline-flex items-center gap-1 text-xs font-bold text-stone-700 underline underline-offset-2">Rulebook examples and reference <ExternalLink className="h-3 w-3" /></a>
    </section>
  );
}
