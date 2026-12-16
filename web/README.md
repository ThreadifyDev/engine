# Threadify dashboard

A Vite/React single-page app embedded in the Threadify Engine. Open the Engine's
URL (default `http://localhost:8081`) to sign in. Production needs no Node server.
The [public website](https://threadify.dev) and Registry signup are maintained separately.
The dashboard calls the Engine at its serving origin for authentication, REST,
GraphQL and HTTP/gRPC-Web requests. Its optional agent UI calls Harnest through the
Engine's `/api/harnest` route.

## Develop

Requires Node.js 24 LTS and a running Engine:

```sh
nvm install
nvm use
npm ci
THREADIFY_DEV_ENGINE_URL=http://127.0.0.1:8083 npm run dev -- --host 127.0.0.1
```

Open `http://127.0.0.1:3000`. Vite proxies API, authentication and HTTP/gRPC-Web
requests to the Engine. Set `registry.browser_origin` to that exact development
origin. Keep browser and Engine hostnames consistent.

## Build and test

```sh
npm run test:routes
npm run test:engine-routing
npm run test:auth
```

`test:auth` builds `build/client` and checks the static shell and browser session
client. Engine CI runs these checks once, uploads the assets, and reuses that
artifact for validation and release compilation. UI changes trigger Engine releases.

For a local binary containing your UI changes, from the repository root:

```sh
(cd web && npm run build)
cp -R web/build/client/. threadify-go/internal/dashboard/dist/
python3 threadify-go/scripts/check-dashboard.py
(cd threadify-go && make build)
```

Generated assets are ignored by Git. Plain Go development builds still compile
without them; UI routes then return 503 with instructions. GoReleaser and source
Docker builds require prepared assets. The Engine Docker image runs the same
binary; there is no separate dashboard container.

For production, serve the Engine at the root of an HTTPS origin and set
`registry.browser_origin` to that origin. `server.public_url` advertises the
client address; it does not change the dashboard's serving origin. See
[browser authentication](../threadify-go/docs/BROWSER_AUTH.md) and
[agent setup](../threadify-agent/README.md) for deployment details.

## Entity profiles

Profile types, metrics, and shared Overview presentations are managed as code in
your repository via `threadify profile init` and `threadify profile sync`. The
dashboard provides read-only profile browsing, saved Overview rendering,
Delivery Health, Metrics, History, and team/archive management.

Computed metric responses retain legacy named results and include
`__metricResults`, an ID-to-rows map used by individual presentation blocks. All
blocks share a query scoped by workspace, type, current entity and date range.
An unavailable result never silently binds to another metric.

Run `npm run typecheck`, `npm run test:profile-views`, and `npm run build` for the
frontend checks. Backend reference and revision tests live in
`threadify-go/shared/domain` and `threadify-go/shared/repository`.
