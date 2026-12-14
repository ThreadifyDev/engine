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
const orderKey = \`order:\${orderId}\`;`;

  const placeOrderStep = `await conn.step(orderKey, 'order_placed', async ctx => {
  const order = await placeOrder(orderId);
  ctx.addContext({ orderId, total: order.total });
});`;

  const markup = `<button data-threadify-step="place_order_clicked" data-threadify-context-order-id="ORD-123">
  Place order
</button>`;

  const autoCapture = `const thread = await conn.thread(orderKey);
const capture = ThreadifyBrowser.autoCapture({ thread });`;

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
      title: 'Connect the browser',
      content: <CopyableCommand command={connect} compact />,
    },
    {
      title: 'Record the order when the work finishes',
      content: (
        <>
          <p className="mt-1.5 text-xs leading-5 text-stone-600">
            Wrap your order function in the step. The SDK sends one report after the function returns or throws.
          </p>
          <CopyableCommand command={placeOrderStep} compact />
        </>
      ),
    },
    {
      title: 'Optional — track a button click',
      content: (
        <>
          <p className="mt-1.5 text-xs leading-5 text-stone-600">
            Mark the button in HTML and enable capture once in JavaScript. A click records a separate event, even if the order fails later.
          </p>
          <CopyableCommand command={markup} compact />
          <CopyableCommand command={autoCapture} compact />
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
