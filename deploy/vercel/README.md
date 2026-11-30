# Deploy Threadify Engine with Vercel

[![Deploy with Vercel](https://vercel.com/button)](https://vercel.com/new/clone?repository-url=https%3A%2F%2Fgithub.com%2FThreadifyDev%2Fengine%2Ftree%2Fmain%2Fdeploy%2Fvercel&project-name=threadify-engine&repository-name=threadify-engine&env=POSTGRES_URL,THREADIFY_LICENSE_KEY,HASH_CHAIN_SECRET_V1&envDescription=PostgreSQL%2016%2B%20DSN%2C%20Threadify%20license%20key%2C%20and%20hash-chain%20signing%20secret%20(openssl%20rand%20-hex%2032)&envLink=https%3A%2F%2Fdocs.threadify.dev%2Fself-hosting)

Runs `ghcr.io/threadifydev/engine` on **Vercel Containers (Fluid Compute)** via [Dockerfile.vercel](Dockerfile.vercel) and [vercel.json](vercel.json).

> **Note:** Vercel's one-click button requires connecting GitHub, GitLab, or Bitbucket and clones `deploy/vercel` into a new repo in your account. To deploy without Git, use [CLI deploy](#cli-deploy-no-git) below.

## Prerequisites

- **PostgreSQL 16+** reachable from Vercel (Neon, Supabase, or Vercel Marketplace Postgres).
- **[Threadify license key](https://threadify.dev/signup)** (free for self-hosting).
- **Hash-chain signing secret** generated once: `openssl rand -hex 32`

## Environment Variables

The Deploy button prompts for the required variables; you can also manage them in **Project Settings → Environment Variables**.

| Variable | Required | Description |
| --- | --- | --- |
| `POSTGRES_URL` | Yes | PostgreSQL 16+ DSN (`postgres://...?sslmode=require`). |
| `THREADIFY_LICENSE_KEY` | Yes | Threadify Engine license key. |
| `HASH_CHAIN_SECRET_V1` | Yes | Persistent hash-chain signing secret (`openssl rand -hex 32`). |
| `THREADIFY_PUBLIC_URL` | Recommended | Public HTTPS URL (`https://threadify-engine.vercel.app`) for SDKs and exporters. |
| `THREADIFY_BROWSER_ORIGIN` | Recommended | Exact browser sign-in origin (`https://threadify-engine.vercel.app`). |
| `POSTGRES_MAX_CONNECTIONS` | Optional | Connection pool ceiling (default: `10`). |
| `POSTGRES_MAX_IDLE_CONNECTIONS` | Optional | Idle connection ceiling (default: `2`). |
| `THREADIFY_WITH_AGENT` | Optional | Set `true` with `THREADIFY_AI_GATEWAY_AUTH=threadify_license` (and optional `THREADIFY_CLASSIFIER_AUTH=threadify_license`) to use Fused Registry's `/api/ai/v1` gateway with your license key. |

Threadify Engine automatically binds to Vercel's injected `$PORT`.

## CLI Deploy (No Git)

```bash
cd deploy/vercel
npx vercel env add POSTGRES_URL production
npx vercel env add THREADIFY_LICENSE_KEY production
npx vercel env add HASH_CHAIN_SECRET_V1 production
npx vercel deploy --prod
```

Pin a specific Engine version by changing `ARG THREADIFY_ENGINE_VERSION` in [Dockerfile.vercel](Dockerfile.vercel).

## Notes

- **Scale-to-zero & persistent state:** Vercel Containers run as stateless Fluid Compute instances without a persistent `/data` disk. For always-on WebSocket subscribers, embedded JetStream persistence, and zero cold starts, use [Hostlier](../hostlier/README.md) or [Coolify](../coolify/README.md) on your VPS (or connect an external NATS JetStream cluster via `NATS_MODE=external` and `NATS_URL`).
- **Signing secret:** Keep the same `HASH_CHAIN_SECRET_V1` across redeployments so historical activity hash chains remain verifiable.
