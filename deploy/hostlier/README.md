# Deploy Threadify Engine on Hostlier

This directory provides ready-to-validate Hostlier v2 deployment manifests for **Threadify Engine** (`ghcr.io/threadifydev/engine`) with persistent `/data` storage (embedded NATS JetStream + optional agent runtime cache), streaming HTTP / WebSocket / MCP support, and either **Hostlier-managed PostgreSQL** ([.hostlier](.hostlier)) or a **bundled PostgreSQL 16 sidecar** ([sidecar.hostlier](sidecar.hostlier)).

## Prerequisites

- The `hostlier` CLI connected to your Hostlier VPS controller (`hostlier connect https://your-controller --name production`).
- A **[Threadify license key](https://threadify.dev/signup)** (free for self-hosting).
- For Option 1 (managed PostgreSQL), the Hostlier `postgres` resource package installed on your controller (`hostlier package list --server production`).

## Option 1: Deploy with Managed PostgreSQL (Recommended)

[.hostlier](.hostlier) provisions a dedicated PostgreSQL resource in the same deployment plan and injects its DSN into `POSTGRES_URL` automatically via `bindings`.

### 1. Store your Engine secrets on the controller

```bash
export THREADIFY_LICENSE_KEY='<your-license-key>'
hostlier secret set threadify-license-key --from-env THREADIFY_LICENSE_KEY --server production
openssl rand -hex 32 | hostlier secret set threadify-hash-chain-v1 --stdin --server production
```

Keep a secure offline backup of `threadify-hash-chain-v1` so activity hash chains remain verifiable across restores.

### 2. Update the public origin and deploy

Set `env.THREADIFY_PUBLIC_URL` and `env.THREADIFY_BROWSER_ORIGIN` in [.hostlier](.hostlier) to match your route, then validate and deploy:

```bash
cd deploy/hostlier
hostlier app validate --file .hostlier
hostlier app deploy --file .hostlier \
  --route https://threadify.apps.example.com \
  --server production
```

## Option 2: Deploy with Bundled PostgreSQL 16 Sidecar

If your Hostlier controller does not have the `postgres` resource package installed, use [sidecar.hostlier](sidecar.hostlier). Hostlier starts `postgres:16-alpine` on loopback (`127.0.0.1:5432`) with persistent storage before starting Engine.

```bash
export THREADIFY_LICENSE_KEY='<your-license-key>'
PG_PASS="$(openssl rand -hex 24)"

hostlier secret set threadify-license-key --from-env THREADIFY_LICENSE_KEY --server production
openssl rand -hex 32 | hostlier secret set threadify-hash-chain-v1 --stdin --server production
printf '%s' "$PG_PASS" | hostlier secret set threadify-postgres-password --stdin --server production
printf 'postgres://threadify:%s@127.0.0.1:5432/threadify?sslmode=disable' "$PG_PASS" \
  | hostlier secret set threadify-postgres-url --stdin --server production

cd deploy/hostlier
hostlier app validate --file sidecar.hostlier
hostlier app deploy --file sidecar.hostlier \
  --route https://threadify.apps.example.com \
  --server production
```

## Optional: Built-in AI Agent & Classifier

Uncomment `THREADIFY_WITH_AGENT: "true"`, `THREADIFY_AI_GATEWAY_AUTH: threadify_license`, and `THREADIFY_CLASSIFIER_AUTH: threadify_license` in your manifest to route both the bundled AI assistant and `systemone` decision classifier through Fused Registry's consolidated `/api/ai/v1` gateway using your existing license key and prepaid AI credits—or configure your own OpenAI-compatible gateway (with optional mTLS) in **Settings → AI**.

## Notes

- **Pin a release tag:** Replace `ghcr.io/threadifydev/engine:latest` with a release tag or immutable digest before deploying to production.
- **Hosted Threadify Cloud:** Per-tenant Threadify Cloud provisioning manifests live under [threadify-cloud/](threadify-cloud/README.md).
