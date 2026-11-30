# Deploy Threadify Engine to Cloudflare Containers

[![Deploy to Cloudflare](https://deploy.workers.cloudflare.com/button?paid=true)](https://deploy.workers.cloudflare.com/?url=https://github.com/ThreadifyDev/engine/tree/main/deploy/cloudflare&paid=true)

Runs `ghcr.io/threadifydev/engine` on **Cloudflare Containers** behind a thin Worker + Durable Object proxy ([src/index.ts](src/index.ts), [wrangler.jsonc](wrangler.jsonc)).

> **Note:** Cloudflare's one-click button requires connecting GitHub or GitLab because Cloudflare clones this template into a repo in your account for Workers Builds. To deploy without Git, use [CLI deploy](#cli-deploy-no-git) below.

## Prerequisites

- **Cloudflare Workers Paid** plan (required for Containers).
- **PostgreSQL 16+** reachable from Cloudflare (Neon, Supabase, etc.).
- **[Threadify license key](https://threadify.dev/signup)** (free for self-hosting).
- **Hash-chain signing secret** generated once: `openssl rand -hex 32`

## Secrets & Variables

The Deploy button prompts for the required secrets from [.dev.vars.example](.dev.vars.example). You can also manage them in **Workers & Pages → threadify-engine → Settings → Variables and Secrets**.

- **Required secrets:** `POSTGRES_URL`, `THREADIFY_LICENSE_KEY`, `HASH_CHAIN_SECRET_V1`
- **Optional vars:**
  - `THREADIFY_PUBLIC_URL` / `THREADIFY_BROWSER_ORIGIN` — Public HTTPS origin for SDKs, exporters, and dashboard sign-in.
  - `POSTGRES_MAX_CONNECTIONS` / `POSTGRES_MAX_IDLE_CONNECTIONS` — Pool bounds (defaults: `10`, `2`).
  - `THREADIFY_WITH_AGENT` / `THREADIFY_AI_GATEWAY_AUTH` / `THREADIFY_CLASSIFIER_AUTH` — Set `THREADIFY_WITH_AGENT=true`, `THREADIFY_AI_GATEWAY_AUTH=threadify_license`, and `THREADIFY_CLASSIFIER_AUTH=threadify_license` to use Fused Registry's `/api/ai/v1` gateway with your license key.
  - `NATS_MODE` / `NATS_URL` — Set `NATS_MODE=external` and `NATS_URL=nats://...` when scaling `max_instances > 1` or when you need JetStream messages persisted across container sleep.

## CLI Deploy (No Git)

```bash
cd deploy/cloudflare
npm install
npx wrangler deploy
npx wrangler secret put POSTGRES_URL
npx wrangler secret put THREADIFY_LICENSE_KEY
npx wrangler secret put HASH_CHAIN_SECRET_V1
```

Pin a specific Engine version by changing `ARG THREADIFY_ENGINE_VERSION` in [Dockerfile](Dockerfile).

## Notes

- **Container sleep:** Sleeps after `15m` idle (`sleepAfter` in [src/index.ts](src/index.ts)); use an external NATS JetStream cluster or deploy on a VPS via [Hostlier](../hostlier/README.md) or [Coolify](../coolify/README.md) for always-on embedded JetStream storage.
- **Signing secret:** Keep the same `HASH_CHAIN_SECRET_V1` across redeployments so historical activity hash chains remain verifiable.
