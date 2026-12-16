# SDK gRPC transport

Threadify uses native HTTP/2 gRPC (`threadify.v1.ThreadifyService`) for the
Node, Go, and Python SDKs and binary gRPC-Web for the browser SDK. An RPC
failure never silently replays a write.

The public thread, step, permission, wait, and notification APIs run over this
transport. Archived reads use GraphQL; in the browser those reads require an
authenticated application endpoint enforcing the user's thread access.

## Connect

Node:

```js
import { Threadify } from '@threadify/sdk';

const connection = await Threadify.connect(
  engineUrl,
  process.env.THREADIFY_API_KEY,
  'orders-service',
);
await connection.step('order:123', 'received', ctx => ctx.addContext({ orderId: '123' }));
```

Go:

```go
connection, err := threadify.Connect(ctx, engineURL, apiKey,
    threadify.WithServiceName("orders-service"),
)
if err != nil {
    return err
}
defer connection.Close()
if err := connection.Step("order:123", "received").Run(ctx, func(step *threadify.StepContext) error {
    step.AddContext(map[string]any{"orderId": "123"})
    return nil
}); err != nil {
    return err
}
```

Python:

```python
connection = await Threadify.connect(
    engine_url,
    api_key,
    service_name="orders-service",
)
try:
    async with connection.step("order:123", "received") as ctx:
        ctx.add_context({"orderId": "123"})
finally:
    await connection.close()
```

Browser:

```js
import { ThreadifyBrowser } from '@threadify/sdk/browser';

const connection = await ThreadifyBrowser.connect(engineUrl, {
  getAccessToken: async () => {
    const response = await fetch('/api/threadify/browser-token', {
      credentials: 'same-origin'
    });
    if (!response.ok) throw new Error('Could not obtain Threadify access');
    return response.json(); // { token, expires_at }
  }
});
await connection.step('order:123', 'received', ctx => ctx.addContext({ orderId: '123' }));
```

The application's backend issues short-lived grants through
`POST /v1/browser-tokens`, after authorizing the signed-in user's requested
thread keys and actions. The keyed step above requires `startThread` and
`recordThreadEvent` for `order:123`. Configure `THREADIFY_BROWSER_ORIGINS` as described in
[Browser SDK access](browser-sdk.md). The browser sends its scoped grant to the
Engine and renews it through `getAccessToken`; it never receives the service key.
RPC requests omit browser cookies. The application token endpoint can use the
application's own cookie session, as in the example above.

## RPC contract and compatibility

The canonical schema is [sdk.proto](../proto/threadify/v1/sdk.proto). Methods
are under `/threadify.v1.ThreadifyService/`, with a separate RPC for each
operation. `Can` and `WaitFor` are unary calls that can remain pending until a
decision, deadline, or cancellation. Cancelling one RPC does not close the
session. Application-level idempotency keys and invocation IDs control
deduplication and correlation; transport retries do not replace them.

Native clients use the server-streaming `Watch` method for notifications and
job deliveries. Acknowledgements, job heartbeats, checkpoints, and completions
use separate unary methods. The current browser grant scope does not permit
global notifications or job workers, so the browser only needs unary RPCs.

Core request fields are protobuf types. Dynamic context and job values use
protobuf `Struct`/`Value`. Response and delivery payloads use
`OperationResponse.data` (`google.protobuf.Struct`) to match the SDK object
shapes rather than separate typed protobuf response messages.

## Deploy the transport

The Engine serves RPCs on the same port as its HTTP API, GraphQL, MCP, and
embedded dashboard. Its RPC handler speaks native gRPC and gRPC-Web; a separate
gRPC-Web translation proxy is not required.

- Terminate public TLS at the ingress. Native clients require HTTP/2 both from
  client to ingress and from ingress to Engine. The Engine accepts cleartext
  HTTP/2 on its internal listener alongside HTTP/1. Keep that listener on a
  trusted internal network.
- gRPC-Web unary requests also work over HTTP/1.1 between the ingress and
  Engine. Preserve `Origin`, `Content-Type`, `X-Grpc-Web`, `Grpc-Timeout`, and
  `X-Threadify-Session` headers. Let the Engine answer RPC CORS preflights.
- Preserve streaming responses and gRPC trailers. Disable response buffering
  for native `Watch` streams, and configure proxy timeouts to permit long waits
  and long-lived notification/job streams. A fixed 30-second response timeout
  will interrupt valid operations.
- Forward the RPC service path, including any externally configured Engine
  base-path prefix. A proxy that mounts the Engine at `/threadify` must strip
  that prefix before forwarding `/threadify.v1.ThreadifyService/...` upstream,
  just as it does for `/graphql`.

The RPC handler manages long response deadlines separately from ordinary HTTP
routes. Engine shutdown stops accepting new sessions and closes active RPC
streams before waiting for HTTP shutdown and persistence cleanup.

## Multiple Engine replicas

RPC sessions currently live in the Engine process that accepted `Connect`.
The client supplies the returned opaque session identifier in
`X-Threadify-Session` on subsequent calls. All calls and the `Watch` stream for
that session must reach that same process.

Use a stable Engine endpoint assigned to a replica, or configure an ingress
that records the backend selected by `Connect` and routes subsequent session
headers to it. Hashing only the session header is insufficient: the initial
`Connect` request has no session identifier, so its chosen backend may differ
from the hash result. Reusing one HTTP/2 connection also does not guarantee
affinity through a proxy that balances individual requests.

For cross-origin browser deployments, prefer an assigned Engine URL. The
browser RPC transport deliberately omits cookies, so a cookie-only affinity
configuration will not work for it. Pass the assigned URL to
`ThreadifyBrowser.connect` and allow the application origin on that Engine.

An expired session, Engine restart, or call routed to the wrong process fails
explicitly. Reconnect deliberately and resume threads by their application
keys; resolve uncertain writes using their existing idempotency keys before
repeating them. Session identifiers are bearer credentials and must not appear
in access logs.

## Verification

After editing the canonical schema, run `make sdk-protocol` from the workspace
root to regenerate the Engine and all three SDKs, then `make sdk-protocol-check`
to verify the checked-in bindings. For byte-for-byte checks, maintainers need
`protoc` 34.1 (`libprotoc 34.1`), the JavaScript
SDK's locked development dependencies, and Python with the pinned
`grpcio-tools==1.86.0`. Set `THREADIFY_PROTO_PYTHON` when that Python is outside
`threadify-sdk-python/.venv`. The script uses the Engine's pinned Go protobuf
generator. SDK consumers use the shipped bindings and need no generators.

SDK unit suites cover RPC behavior and error handling. The Engine also has a
standalone integration test using the real Node, Go, and Python packages and
gRPC-Web requests. It checks shared thread identity, validation, cancellation,
and browser grant restrictions.

Build the Engine, then supply a disposable PostgreSQL instance explicitly:

```sh
# From threadify-go:
go build -o /tmp/threadify-grpc-engine ./cmd/server
THREADIFY_SMOKE_BINARY=/tmp/threadify-grpc-engine \
THREADIFY_SMOKE_POSTGRES_URL='postgres://user@127.0.0.1:5432/disposable?sslmode=disable' \
THREADIFY_E2E_PYTHON=/absolute/path/to/sdk-venv/bin/python \
go test ./cmd/server -run '^TestStandaloneGRPCSDKs$' -count=1 -timeout=5m
```

Install each SDK's dependencies first. The fixture starts its own Engine and
local Registry and uses the provided database for test data. The browser wire
test runs fetch in Node with explicit Origin and CORS preflight assertions;
it does not replace testing the deployed application in a real browser. The
same scenarios run through an HTTP/2 reverse proxy with a URL prefix, and a
browser wait exceeds the ordinary HTTP server's 30-second write timeout.

The broader feature suite runs the same feature scenarios through the real
JavaScript, Go and Python SDKs over native gRPC against the compiled Engine,
PostgreSQL and NATS. The Go runs use the race detector. Domain features call
public SDK methods, and assertions check persisted data as well as replies and
callbacks:

```sh
THREADIFY_SMOKE_BINARY=/tmp/threadify-grpc-engine \
THREADIFY_SMOKE_POSTGRES_URL='postgres://user@127.0.0.1:5432/fresh_disposable?sslmode=disable' \
go test ./cmd/server -run '^TestStandaloneSDKFeatureParity$' -count=1 -timeout=5m
```

Use a fresh database for each standalone test: its temporary JetStream store
must match the database's durable accounting state. This requires all three
SDK checkouts and their dependencies; a missing runtime fails the selected
scenario. Python defaults to `threadify-sdk-python/.venv/bin/python`; override
it with `THREADIFY_E2E_PYTHON`. To run only one SDK, select
`-run '^TestStandaloneSDKFeatureParity/python/'` (or `go/`, `javascript/`). The
Go live test skips ordinary unit runs unless the Engine fixture supplies its
explicit connection environment; the Python live script is also run separately
from pytest.

| Feature | Coverage |
| --- | --- |
| Session connection, heartbeat, close | Real Engine over native gRPC; SDK failure and cancellation tests |
| Keyed creation/resume and unkeyed start | Real Engine; concurrent resumes keep one identity |
| Record events and atomic keyed records | Real Engine; idempotency, metadata, substeps, null/false/numeric values and persisted reads |
| Permission grants and validation | Real Engine; allow, deny, grant cancellation, passed/violated/failed results, exact event IDs, deadlines and aborts |
| References, linked threads and terminal states | Real Engine; completion/cancellation and rejection of later writes |
| Invitations and joins | Real Engine; same-team joins, cross-team invitation requirement, token redemption and invalid tokens |
| Notifications | Real Engine; step/global subscriptions, callbacks, ACK and unsubscribe; Go/Python also check rule wildcards and successful thread notification waits; SDK fixtures cover batches and deduplication |
| App-worker protocol | Real Engine; registration/schema conflicts, dispatch, heartbeat, checkpoint save/load, lease fencing, completion, terminal failure, retries, release and disconnect recovery |
| Browser grants | Real gRPC-Web wire requests with Origin/preflight; scope denial and long waits; SDK/handler fixtures cover renewal and identity/origin checks |
| Stream lifecycle | Handler tests cover ready handshake, cancellation, backpressure and shutdown; live Go/Python runs reject pending notification waits on abrupt disconnect and check acknowledged close |

The trigger-only step checks exercise the public worker API across all three
SDKs (JavaScript `step(..., { triggerOnly: true })` / `steps`, Go
`StepDefinition{TriggerOnly: true}` / `WithSteps`, Python `step(..., trigger_only=True)` / `steps`).
This matrix summarizes automated feature coverage rather than exhaustive
combinations. Real-browser verification, production ingress/replica failover,
and sustained load/soak tests are run as deployment checks. Archived reads use
GraphQL.
