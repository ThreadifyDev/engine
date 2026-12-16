import { useId, useState } from 'react';
import { ChevronDown } from 'lucide-react';
import { Link } from 'react-router';
import { getConfig } from '~/config.client';
import CopyableCommand from '~/components/CopyableCommand';
import { GuideStepsPanel } from '~/components/GettingStartedGuide';
import { TabBar } from '~/components/TabBar';
import samples from '../../../../threadify-go/internal/app/code_samples.json';

type SdkLang = 'javascript' | 'python' | 'go';

const SDK_OPTIONS: Array<{ value: SdkLang; label: string; install: string }> = [
  { value: 'javascript', label: 'JS / TS', install: 'npm install @threadify/sdk' },
  { value: 'python', label: 'Python', install: 'pip install threadify-sdk' },
  { value: 'go', label: 'Go', install: 'go get github.com/ThreadifyDev/go-sdk' },
];

function singleQuoteShell(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

function snippetFor(lang: SdkLang, engineUrl: string, apiKey: string): string {
  // Use the same complete programs the Engine serves on the Getting Started page.
  return samples.basic_instrumentation[lang]
    .replaceAll('YOUR_ENGINE_URL', () => engineUrl)
    .replaceAll('YOUR_API_KEY', () => apiKey)
    .trimEnd();
}

export function TriggerOnlyStepGuide() {
  const [lang, setLang] = useState<SdkLang>('javascript');
  const panelId = useId();
  const examples = samples.trigger_only;
  return (
    <details className="mx-auto mt-4 max-w-3xl text-left text-sm text-stone-700">
      <summary className="cursor-pointer text-center font-bold text-ink">Show a trigger-only step and rule</summary>
      <p className="my-3">
        Register your email function once at service startup. Keep the connection open.
        Only a rule can start this step.
      </p>
      <TabBar label="Service language" value={lang} items={SDK_OPTIONS} onChange={setLang} panelId={panelId} surface={false} />
      <div id={panelId} role="tabpanel">
        {lang === 'python' && (
          <p className="my-3">
            Call <code>conn = await connect_orders(engine_url, api_key)</code> at startup.
          </p>
        )}
        {lang === 'go' && (
          <p className="my-3">
            Import <code>threadify "github.com/ThreadifyDev/go-sdk"</code> and add this code to your startup function.
          </p>
        )}
        <CopyableCommand key={lang} command={examples[lang]} compact />
      </div>
      <p className="mt-5">
        Attach the orders rulebook to a thread with an <code>order_id</code> reference.
        A successful payment queues <code>send_receipt</code>. The SDK records it when the callback succeeds.
      </p>
      <CopyableCommand command={examples.rulebook} compact />
    </details>
  );
}

export default function ThreadsSdkGuide({
  embedded = false,
  apiKey,
  showApiKeyStep = true,
}: {
  embedded?: boolean;
  apiKey?: string;
  showApiKeyStep?: boolean;
}) {
  const [lang, setLang] = useState<SdkLang>('javascript');
  const panelId = useId();
  const engineUrl = getConfig().engineUrl;
  const active = SDK_OPTIONS.find(option => option.value === lang) ?? SDK_OPTIONS[0];
  const displayKey = apiKey || 'YOUR_API_KEY';

  const steps = [
    ...(showApiKeyStep
      ? [
          {
            title: 'Create an API key',
            content: (
              <>
                <p className="mt-1.5 text-xs leading-5 text-stone-600">
                  Generate a key in{' '}
                  <Link to="/u/settings?tab=api-keys" className="font-bold text-ink underline underline-offset-2">
                    Settings → API keys
                  </Link>{' '}
                  and set it alongside your Engine URL:
                </p>
                <CopyableCommand
                  command={`export THREADIFY_URL=${singleQuoteShell(engineUrl)} THREADIFY_API_KEY='YOUR_API_KEY'`}
                  compact={embedded}
                />
              </>
            ),
          },
        ]
      : []),
    {
      title: `Install the ${active.label} SDK`,
      content: <CopyableCommand command={active.install} compact={embedded} />,
    },
    {
      title: 'Record your first step',
      content: (
        <div id={panelId} role={embedded ? undefined : 'tabpanel'}>
          <CopyableCommand command={snippetFor(lang, engineUrl, displayKey)} compact={embedded} />
          <p className="mt-2 text-xs leading-5 text-stone-500">
            The SDK sends one report when the step finishes. The Engine creates or resumes the thread using the order key. Refresh Threads to see the step.
          </p>
        </div>
      ),
    },
  ];

  return (
    <GuideStepsPanel
      ariaLabel="Record your first thread with an SDK"
      title="Record your first thread"
      headerRight={embedded ? (
        <label className="flex w-full flex-wrap items-center justify-between gap-2 text-xs font-semibold text-stone-600">
          SDK language
          <span className="relative">
            <select
              value={lang}
              onChange={event => setLang(event.target.value as SdkLang)}
              className="h-9 min-w-24 cursor-pointer appearance-none rounded-lg border border-stone-300 bg-white pl-3 pr-8 text-sm font-semibold text-ink hover:border-stone-500 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark"
            >
              {SDK_OPTIONS.map(option => (
                <option key={option.value} value={option.value}>{option.label}</option>
              ))}
            </select>
            <ChevronDown aria-hidden="true" className="pointer-events-none absolute right-2.5 top-1/2 h-4 w-4 -translate-y-1/2 text-stone-600" />
          </span>
        </label>
      ) : (
        <TabBar
          label="SDK language"
          value={lang}
          items={SDK_OPTIONS}
          onChange={setLang}
          panelId={panelId}
          surface={false}
        />
      )}
      intro={!embedded && 'Connect your service to this Engine and emit your first workflow step.'}
      steps={steps}
      footerLink={{
        href: 'https://docs.threadify.dev/quickstart',
        label: 'SDK quickstart and examples',
      }}
      embedded={embedded}
    />
  );
}
