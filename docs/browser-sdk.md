# Browser SDK access

The JavaScript SDK package exports `@threadify/sdk/browser`. The browser connects
directly to the Engine using a short-lived grant; it never receives a service
API key. WebSocket remains the default. Pass `transport: 'grpc'` to use gRPC-Web
with the same public SDK methods and grant restrictions. See
[SDK gRPC transport](grpc-sdk.md) for deployment and migration details.

Set `THREADIFY_BROWSER_ORIGINS` to the exact allowed application origins,
separated by commas. HTTPS is required except for loopback development.
Same-origin Engine pages are allowed automatically. Restart the Engine after
changing the environment variable.

An authenticated application backend creates a grant with
`POST /v1/browser-tokens`, sending its service key in `X-API-Key` and a JSON
body such as:

```json
{
  "origin": "http://localhost:5173",
  "actions": ["startThread", "recordThreadEvent", "can", "waitFor"],
  "thread_keys": ["order:123"],
  "thread_ids": [],
  "ttl_seconds": 300
}
```

The response contains `token` and `expires_at`. The backend must decide which
thread keys and actions the signed-in user may access. Grants last at most five
minutes. `startThread` requires a listed thread key, including when resuming a
thread. A single `connection.step(key, name, fn)` report needs both `startThread`
and `recordThreadEvent` on a listed key. An ID report needs `recordThreadEvent`
and a listed ID or an ID opened in the same SDK session. Revoking the source service key invalidates its
grants. Browser-origin requests cannot mint grants directly.

Allowed actions are `startThread`, `recordThreadEvent`, `can`, `waitFor`, `addRefs`,
`closeThread`, and `threadEnd`. Heartbeat, wait cancellation, connection close,
and grant renewal are available for the connected session. Global
notifications and direct GraphQL reads are outside browser grant scope.

For a local smoke test, start the Engine with
`THREADIFY_BROWSER_ORIGINS=http://localhost:5173`, create a grant using a
service key from your backend, then connect a page at that origin with
`ThreadifyBrowser.connect(engineUrl, { getAccessToken })`. With the grant above,
run a step by key. The SDK waits for the callback to finish before sending the
key and outcome to the Engine.

```js
await connection.step('order:123', 'checkout_opened', ctx => {
  ctx.addContext({ orderId: '123' });
});
```

Test a different key and an unlisted action. Both should receive a grant denial.
The service key must stay in your backend's environment.

Every browser step is declared in code. Call `thread.step(name, fn)` as with the
server SDKs, or mark an element with `data-threadify-step="name"` and enable
`ThreadifyBrowser.autoCapture({ thread })`. Auto capture records marked elements
only; clicks and changes on anything else are ignored, and there are no
dashboard mappings to maintain. Grant only the actions a page needs.
