import { getConfig } from '~/config.client';
import CopyableCommand from '~/components/CopyableCommand';
import { GuideStepsPanel } from '~/components/GettingStartedGuide';

/**
 * How to connect a web app. Browser steps are declared in code, the same way as
 * the server SDKs, so there is nothing to configure here beyond setup.
 */
export default function BrowserSetupGuide() {
  const engineUrl = getConfig().engineUrl;

  const grant = `// Authenticated backend route, e.g. GET /api/threadify/browser-token
const res = await fetch('${engineUrl}/v1/browser-tokens', {
  method: 'POST',
  headers: { 'Content-Type': 'application/json', 'X-API-Key': process.env.THREADIFY_API_KEY },
  body: JSON.stringify({
    origin: 'https://app.example.com',
    actions: ['startThread', 'recordThreadEvent'],
    thread_keys: [\`order:\${orderId}\`],
    ttl_seconds: 300,
  }),
});
// Return { token, expires_at } to the browser`;

  const connect = `import { ThreadifyBrowser } from '@threadify/sdk/browser';

const conn = await ThreadifyBrowser.connect('${engineUrl}', {
  getAccessToken: () => fetch('/api/threadify/browser-token').then(res => res.json()),
});
const thread = await conn.thread(\`order:\${orderId}\`);
await thread.step('order_placed').addContext({ orderId }).success();`;

  const markup = `<button data-threadify-step="order_placed" data-threadify-context-order-id="ORD-123">
  Place order
</button>

// Once per page or component:
ThreadifyBrowser.autoCapture({ thread });`;

  const steps = [
    {
      title: 'Install the SDK',
      content: <CopyableCommand command="npm install @threadify/sdk" compact />,
    },
    {
      title: "Allow your web app's origin on the Engine",
      content: <CopyableCommand command="THREADIFY_BROWSER_ORIGINS=https://app.example.com" compact />,
    },
    {
      title: 'Mint a short-lived grant on your backend',
      content: (
        <>
          <p className="mt-1.5 text-xs leading-5 text-stone-600">
            Your service API key stays on the server. The browser only ever sees a grant for the threads you allow.
          </p>
          <CopyableCommand command={grant} compact />
        </>
      ),
    },
    {
      title: 'Record steps from the browser',
      content: <CopyableCommand command={connect} compact />,
    },
    {
      title: 'Or mark elements instead of writing JavaScript',
      content: (
        <>
          <p className="mt-1.5 text-xs leading-5 text-stone-600">
            Only marked elements are recorded. Clicks on anything else are ignored.
          </p>
          <CopyableCommand command={markup} compact />
        </>
      ),
    },
  ];

  return (
    <GuideStepsPanel
      ariaLabel="Connect a web app"
      title="Connect a web app"
      intro="Browser steps are declared in your code, just like the server SDKs. There's nothing to map here."
      steps={steps}
      footerLink={{ href: 'https://docs.threadify.dev/core-concepts/browser', label: 'Browser SDK reference' }}
    />
  );
}
