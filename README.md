# Threadify

### The referee for your business processes.

A self-hosted runtime rule engine and tamper-evident ledger for distributed
workflows and AI agents. Capture steps from your SDKs or OpenTelemetry, enforce
TypeScript rulebooks, block disallowed actions before they run, and verify
history with post-quantum cryptographic seals.

[Website](https://threadify.dev) · [Documentation](https://docs.threadify.dev) · [Get a license](https://threadify.dev/signup) · [CLI](https://github.com/ThreadifyDev/cli/releases/latest) · [SDKs](#sdks-and-cli)

## Run the Engine

The Engine is one process that serves the dashboard, the SDK (WebSocket and native gRPC)
endpoints, and the GraphQL and MCP APIs. Bring PostgreSQL; the Engine starts
its own embedded NATS broker and keeps live state in PostgreSQL. OpenTelemetry
traces are bridged via the standalone `threadify-otel` binary.

### 1. Get a license

[Create your Threadify account](https://threadify.dev/signup) and save your
license key. You can also choose Threadify Cloud there instead of self-hosting.

### 2. Install

```sh
curl -fsSL --proto '=https' --proto-redir '=https' \
  https://github.com/ThreadifyDev/engine/releases/latest/download/install.sh \
  -o install.sh
sh install.sh
export PATH="$HOME/.local/bin:$PATH"
```

Available for macOS ARM64, Linux AMD64 and Windows AMD64 (Git Bash), or as the
Docker image `ghcr.io/threadifydev/engine`. Release archives are on the
[releases page](https://github.com/ThreadifyDev/engine/releases).

### 3. Configure

The installer writes `~/.config/threadify/config.yaml` (or
`$XDG_CONFIG_HOME/threadify/config.yaml`). Set these values and keep the rest of
the template:

```yaml
license_key: "$THREADIFY_LICENSE_KEY"

server:
  host: "0.0.0.0"
  port: 8081
  public_url: "http://localhost:8081"
  browser_origin: "http://localhost:8081"

postgres:
  url: "$POSTGRES_URL"
```

Values starting with `$` are read from the environment. Thread integrity signing keys (hybrid `Ed25519 + ML-DSA-65` post-quantum keys) are generated automatically in PostgreSQL on first boot; optionally set `THREADIFY_SIGNING_MASTER_KEY` to encrypt private key seeds at rest. Use top-level `license_key` and `server.browser_origin` (the legacy `registry:` config keys have been removed).

### 4. Start

```sh
threadify --config "${XDG_CONFIG_HOME:-$HOME/.config}/threadify/config.yaml"
```

Open `http://localhost:8081`, sign in, and create an API key. Point an SDK at that
address, or run `threadify otel install` to forward OpenTelemetry traces via `threadify-otel`.

For Docker, HTTPS, replicas and external NATS, see
[Run the Engine](https://docs.threadify.dev/self-hosting).

### Deploy to your VPS or cloud

Ready-to-use deployment templates live in [`deploy/`](deploy/):

| Platform | Template | Includes PostgreSQL |
| --- | --- | --- |
| **Hostlier** (VPS) | [deploy/hostlier](deploy/hostlier/README.md) (`.hostlier` / `sidecar.hostlier`) | Managed resource or bundled PostgreSQL 16 sidecar |
| **Coolify** (VPS) | [deploy/coolify](deploy/coolify/README.md) (`docker-compose.yml`) | Bundled PostgreSQL 16 |
| **Vercel Containers** | [deploy/vercel](deploy/vercel/README.md) (`vercel.json` + `Dockerfile.vercel`) | Bring external PostgreSQL 16+ |
| **Cloudflare Containers** | [deploy/cloudflare](deploy/cloudflare/README.md) (`wrangler.jsonc` + Worker proxy) | Bring external PostgreSQL 16+ |

## SDKs and CLI

| Client | Install | Repository | Docs |
| --- | --- | --- | --- |
| **CLI** (`threadify`) | [Latest release](https://github.com/ThreadifyDev/cli/releases/latest) | [ThreadifyDev/cli](https://github.com/ThreadifyDev/cli) | [CLI guide](https://docs.threadify.dev/cli) |
| **JavaScript / TypeScript & Browser** | `npm install @threadify/sdk` | [ThreadifyDev/node-sdk](https://github.com/ThreadifyDev/node-sdk) | [Quick start](https://docs.threadify.dev/quickstart) · [Browser](https://docs.threadify.dev/core-concepts/browser) |
| **Python** | `pip install threadify-sdk` | [ThreadifyDev/python-sdk](https://github.com/ThreadifyDev/python-sdk) | [Quick start](https://docs.threadify.dev/quickstart) |
| **Go** | `go get github.com/ThreadifyDev/go-sdk` | [ThreadifyDev/go-sdk](https://github.com/ThreadifyDev/go-sdk) | [Quick start](https://docs.threadify.dev/quickstart) |
| **OpenTelemetry (`threadify-otel`)** | `threadify otel install` | [ThreadifyDev/cli](https://github.com/ThreadifyDev/cli) | [OpenTelemetry](https://docs.threadify.dev/opentelemetry) |
| **MCP** | Built into the Engine (`/mcp`) | — | [MCP](https://docs.threadify.dev/core-concepts/mcp-integration) |

## What it does

- **Watch every player.** Record steps from your services with the JavaScript,
  Python or Go SDK, send the OpenTelemetry traces you already produce, capture
  actions from your web app, map external provider webhooks with
  `@threadify/webhooks`, or invite a partner into the same thread.
- **Know the rules.** Write rulebooks in TypeScript (`@threadify/rules`): which
  steps a process needs, in what order, what data they must carry, SLA `after`
  timers, and what must succeed before acting. Every step is checked against
  them, the same way every time.
- **Stop the foul.** Before an action you can't undo, your code asks Threadify
  and only continues if the rulebook allows it. Agents can ask what they're
  allowed to do next, and human approvals are part of the rulebook.
- **Act on a rule.** Subscribe to outcomes, or call `ctx.triggerStep(name, input)`
  from a rulebook to queue a trigger-only step in your service or a hosted
  TypeScript job (`@threadify/jobs`) inside Threadify.
- **Keep every player's record.** Entity profiles (`@threadify/profiles`) connect
  the threads that share a customer, partner or agent, with custom metrics and
  delivery health.
- **Trust the record.** History is chained with SHA3-256 and sealed with hybrid
  post-quantum signatures (`Ed25519 + ML-DSA-65`), so you can verify it hasn't
  been changed. Assistants can investigate it over MCP.

Your systems still do the work. Threadify checks it, gates it when you ask, and
tells you when something breaks.

## Next steps

| To | Read |
| --- | --- |
| Record your first thread | [Quick start](https://docs.threadify.dev/quickstart) |
| Send existing traces | [OpenTelemetry](https://docs.threadify.dev/opentelemetry) |
| Write a rulebook | [Write a rulebook](https://docs.threadify.dev/core-concepts/creating-rulebooks) |
| Check before acting | [Check before acting](https://docs.threadify.dev/core-concepts/execution-waits) |
| React to broken rules | [Subscribe to events](https://docs.threadify.dev/core-concepts/notifications/subscribing) |
| Run your service code when a rule fires | [Trigger-only steps](https://docs.threadify.dev/core-concepts/jobs/triggered-steps) |
| Run hosted jobs | [Hosted jobs](https://docs.threadify.dev/core-concepts/hosted-jobs) |
| Connect Fused & providers | [Connectors & Fused](https://docs.threadify.dev/connectors) |
| Map inbound webhooks | [Inbound webhooks](https://docs.threadify.dev/core-concepts/webhooks) |
| Follow a customer, partner or agent | [Entity profiles](https://docs.threadify.dev/entity-profiles/overview) |
| Record from a web app | [Browser SDK](https://docs.threadify.dev/core-concepts/browser) |
| Give an assistant access | [MCP](https://docs.threadify.dev/core-concepts/mcp-integration) |
| Manage from a terminal | [CLI](https://docs.threadify.dev/cli) |

## Developing the Engine

See [Engine development and tests](threadify-go/README.md). The
[dashboard](web/README.md) lives in `web/`; CI builds it and embeds it in the
Engine binary.

The SDKs and CLI live in their own repositories. Local checkouts in
`threadify-sdk`, `threadify-sdk-go`, `threadify-sdk-python` and `threadify-cli`
are ignored by this repository; clone and commit them separately.
