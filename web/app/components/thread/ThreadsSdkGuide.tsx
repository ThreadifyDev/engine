import { useId, useState } from 'react';
import { Link } from 'react-router';
import { getConfig } from '~/config.client';
import CopyableCommand from '~/components/CopyableCommand';
import { GuideStepsPanel } from '~/components/GettingStartedGuide';
import { TabBar } from '~/components/TabBar';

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
  if (lang === 'python') {
    return `from threadify import Threadify\n\nconn = await Threadify.connect("${engineUrl}", "${apiKey}", service_name="my-service")\nthread = await conn.thread("order:123")\nawait thread.step("order_received").add_context({"order_id": "123"}).success()`;
  }
  if (lang === 'go') {
    return `conn, _ := threadify.Connect(ctx, "${engineUrl}", "${apiKey}", threadify.WithServiceName("my-service"))\ndefer conn.Close()\nthread, _ := conn.Thread(ctx, "order:123", threadify.ThreadOptions{})\n_, _ = thread.Step("order_received").Success(ctx)`;
  }
  return `import { Threadify } from '@threadify/sdk';\n\nconst conn = await Threadify.connect('${engineUrl}', '${apiKey}', 'my-service');\nconst thread = await conn.thread('order:123');\nawait thread.step('order_received').addContext({ order_id: '123' }).success();`;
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
      title: 'Send your first thread',
      content: (
        <div id={panelId} role="tabpanel">
          <CopyableCommand command={snippetFor(lang, engineUrl, displayKey)} compact={embedded} />
          <p className="mt-2 text-xs leading-5 text-stone-500">
            Run this once and refresh the Threads page to inspect the recorded run and step timeline.
          </p>
        </div>
      ),
    },
  ];

  return (
    <GuideStepsPanel
      ariaLabel="Record your first thread with an SDK"
      title="Record your first thread"
      headerRight={
        <TabBar
          label="SDK language"
          value={lang}
          items={SDK_OPTIONS}
          onChange={setLang}
          panelId={panelId}
          surface={false}
        />
      }
      intro="Connect your service to this Engine and emit your first workflow step."
      steps={steps}
      footerLink={{
        href: 'https://docs.threadify.dev/quickstart',
        label: 'SDK quickstart and examples',
      }}
      embedded={embedded}
    />
  );
}
