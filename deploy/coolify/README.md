# Deploy Threadify Engine on Coolify

Coolify is self-hosted, so deployments start from your own Coolify dashboard using [docker-compose.yml](docker-compose.yml). The Compose stack bundles **Threadify Engine** (`ghcr.io/threadifydev/engine`) together with **PostgreSQL 16** and uses Coolify magic variables (`SERVICE_URL_THREADIFY_8081`, `SERVICE_USER_POSTGRES`, `SERVICE_PASSWORD_POSTGRES`) to configure HTTPS routing, browser sign-in origin, and database credentials automatically.

## Prerequisites

- A Coolify v4 instance connected to a Linux Docker VPS.
- A **[Threadify license key](https://threadify.dev/signup)** (free for self-hosting).
- A persistent hash-chain signing secret generated once:

```bash
openssl rand -hex 32
```

## Deploy from GitHub (Recommended)

1. In Coolify, open your project and click **+ New Resource → Public Repository**.
2. Enter `https://github.com/ThreadifyDev/engine` and choose **Docker Compose** as the build pack.
3. Set **Base Directory** to `/deploy/coolify` and **Docker Compose Location** to `/docker-compose.yml`.
4. Open **Environment Variables** and set:
   - `THREADIFY_LICENSE_KEY`: Your Threadify license key.
   - `HASH_CHAIN_SECRET_V1`: Your generated secret (`openssl rand -hex 32`).
   - *(Optional)* `THREADIFY_ENGINE_VERSION`: Pin a release tag instead of `latest`.
   - *(Optional)* Enable the built-in AI assistant and classifier with your license key by setting `THREADIFY_WITH_AGENT=true`, `THREADIFY_AI_GATEWAY_AUTH=threadify_license`, and `THREADIFY_CLASSIFIER_AUTH=threadify_license` (automatically resolves to `https://registry.usefused.com/api/ai/v1`).
5. Click **Deploy**. Coolify starts PostgreSQL, waits for it to become healthy, starts Threadify Engine, and provisions HTTPS on your domain.

## Deploy by Pasting Compose

1. In Coolify, click **+ New Resource → Docker Compose Empty**.
2. Paste the contents of [docker-compose.yml](docker-compose.yml) and save.
3. Set `THREADIFY_LICENSE_KEY` and `HASH_CHAIN_SECRET_V1` in **Environment Variables**, then click **Deploy**.

## Notes

- **Embedded NATS + agent cache:** Persisted on the `threadify-data` volume mounted at `/data`.
- **Backups:** Back up both the `threadify-postgres-data` volume and your `HASH_CHAIN_SECRET_V1` together so signed history chains remain verifiable after restores.
