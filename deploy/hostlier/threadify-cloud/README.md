# Threadify customer instances on Hostlier

This `.hostlier` file is the vendor bundle for `@hostlier/cloud-sdk`. Fused
Registry owns subscriptions, account binding, and Threadify licenses. A trusted
provisioner calls Hostlier after Registry authorizes a workspace. Threadify
continues to verify its license with Fused Registry at startup.

Install the SDK into the provisioner's Node.js 24+ project with
`hostlier sdk install cloud --directory /path/to/provisioner`. Enroll a dedicated
Hostlier service device and export its credential to a private file. The
provisioner passes that file and a durable private state directory to
[`provisionThreadify`](./provision.mjs).

For each workspace, the provisioner must use an immutable workspace identifier
to derive a stable Hostlier application name and a PostgreSQL identifier of at
most 48 characters (`^[a-z][a-z0-9_]{0,47}$`). It supplies the customer HTTPS
route and sets both `THREADIFY_PUBLIC_URL` and `THREADIFY_BROWSER_ORIGIN` to that
origin. The hostname must be reserved for that workspace before provisioning.

Check the controller's route allowlist with `hostlier server domains list
--server <server-name>` and set `THREADIFY_BASE_DOMAIN` to an allowed domain on
that controller. Customer routes then take the form
`https://<tenant_slug>.<base_domain>`. This is Threadify's public domain; its
outbound Fused Registry endpoint remains a separate setting.

## Runtime dependencies

The Engine runs as a single combined process with an embedded NATS JetStream
broker and an optional bundled AI agent:

- **PostgreSQL only (no Valkey or Redis):** live thread state, rulebooks, and
  durable history all live in PostgreSQL. The bundled `database` workflow uses
  the Hostlier `postgres` package in `new-database` mode against one shared
  PostgreSQL server using the controller-wide `threadify-postgres-admin`
  verified-TLS secret. The package creates a dedicated database and restricted
  application role per workspace and binds only that scoped URL to
  `POSTGRES_URL`. The admin connection is never exposed to the application.
- **Persistent `/data` volume (`1Gi` base):** the release image sets
  `GO_ENV=production`, `NATS_STORE_DIR=/data/jetstream`, and
  `THREADIFY_AGENT_CACHE_DIR=/data/agent`. Archival streams use
  `WorkQueuePolicy` and delete messages as soon as the archiver flushes them to
  PostgreSQL, so JetStream stays small under normal load.
- **Per-package resource & storage sizing:** `.hostlier` defines starter
  defaults (`1Gi` volume, `1024Mi` RAM, bounded `NATS_*` caps, and
  `POSTGRES_MAX_CONNECTIONS=10`). [`provisionThreadify`](./provision.mjs)
  accepts optional `nats`, `postgres`, `resources`, and `volumes` overrides so
  the cloud provisioner can size Engine memory/CPU, JetStream limits, volume
  size, and PostgreSQL connection/database tiers based on the customer's
  payment package.
- **Managed AI gateway defaults:** `.hostlier` and `provision.mjs` set
  `THREADIFY_WITH_AGENT=true`, `THREADIFY_AI_GATEWAY_AUTH=threadify_license`,
  `THREADIFY_AI_GATEWAY_URL=https://ai.threadify.dev/v1`, and
  `THREADIFY_AI_GATEWAY_MODEL=threadify-agent`. Workspace admins can override
  the gateway (including BYOM + optional mTLS) in **Settings → AI**.

## Secrets and provisioning

The provisioner registers a per-instance Threadify license and a cryptographically
random hash-chain secret using `setInstanceSecret`. Store or deterministically
recover the hash-chain secret before starting a retry. Supply only those instance
secret references at `ensure()`; do not copy a local operator license. Preserve
the generated `.hostlier` project, SDK state directory, and Registry-to-Hostlier
identity mapping durably. The SDK retains a pending record after an uncertain
operation and requires reconciliation before retrying.

The checked-in bundle references `ghcr.io/threadifydev/engine:latest` (published
by the Engine release workflow for `linux/amd64`). The route and application
secret references are template values. `ensure()` supplies an explicit database
name derived from the immutable workspace ID. If a caller omits it, the
PostgreSQL package can derive a database name from the stable workflow key; the
template deliberately contains no literal database name. The SDK compares repeat
`ensure()` calls with the retained project and live controller state before
returning status. An uncertain pending operation still needs explicit
reconciliation.

The Hostlier SDK and PostgreSQL package changes are in the Hostlier checkout;
install a CLI build containing both before using this bundle. The Fused
provisioner now has an opt-in Node Cloud SDK worker for Registry's Threadify
create and status requests. Its local tests cover the Registry-shaped request,
retry, dynamic route, and database name. The worker has not been packaged into
the provisioner deployment or exercised against a live Hostlier controller.
Updates after the first generation and suspend, resume, retain, and purge are
not supported on this Hostlier path yet.
