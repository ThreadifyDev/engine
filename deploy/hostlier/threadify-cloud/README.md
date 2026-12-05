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
- **Per-package resource & storage sizing:** `.hostlier` carries the lowest
  hosted tier (`starter`) defaults, and [`provisionThreadify`](./provision.mjs)
  exposes `CLOUD_TIERS` (`starter` and `scale`, plus optional overrides):

  | Tier | NATS JetStream store | PostgreSQL storage | PG pool (max / idle) | Container RAM / `/data` |
  | --- | --- | --- | --- | --- |
  | `starter` (lowest) | `125 MiB` (`8 MiB` per archival stream, `32 MiB` notif, `16 MiB` DLQ) | `256 MiB` | `10` / `2` | `1024Mi` / `1Gi` |
  | `scale` (scale-up) | `512 MiB` (`32 MiB` per archival stream, `128 MiB` notif, `64 MiB` DLQ) | `5 GiB` | `25` / `5` | `2048Mi` / `2Gi` |

  There are seven archival streams. Starter reserves 104 MiB in total and scale
  reserves 416 MiB, leaving 21 MiB and 96 MiB respectively for outbox traffic.
  `NATS_ARCHIVAL_MAX_BYTES` is a per-stream limit, not an aggregate budget.

  Enterprise deployments typically self-host using the Engine release binary or
  Docker image (`ghcr.io/threadifydev/engine:latest`) with operator-managed
  PostgreSQL and NATS limits.
- **Managed AI gateway defaults:** `.hostlier` and `provision.mjs` set
  `THREADIFY_WITH_AGENT=true`, `THREADIFY_AI_GATEWAY_AUTH=threadify_license`,
  `THREADIFY_AI_GATEWAY_URL=https://registry.usefused.com/api/ai/v1`, and
  `THREADIFY_AI_GATEWAY_MODEL=threadify-agent`. Workspace admins can override
  the gateway (including BYOM + optional mTLS) in **Settings → AI**.

## Secrets and provisioning

The shared Engine/archiver configuration loader explicitly reads these variables
without requiring callers to enable Viper environment handling:

- `NATS_MODE`, `NATS_URL`, `NATS_STORE_DIR`
- `NATS_MAX_MEMORY_BYTES`, `NATS_MAX_STORE_BYTES`, `NATS_ARCHIVAL_MAX_BYTES`
- `NATS_NOTIFICATIONS_MAX_BYTES`, `NATS_DLQ_MAX_BYTES`
- `NATS_ARCHIVAL_MAX_AGE_HOURS`, `NATS_NOTIFICATIONS_RETENTION_DAYS`, `NATS_DLQ_RETENTION_DAYS`
- `POSTGRES_URL`, `POSTGRES_MAX_CONNECTIONS`, `POSTGRES_MAX_IDLE_CONNECTIONS`

Environment values override YAML and defaults; malformed numeric values fail
configuration loading. Viper's explicit programmatic/flag overrides retain their
normal precedence. Use a release built from code containing these bindings and
the configurable notification/DLQ stream limits: v0.2.7 hard-codes a 100 MiB DLQ
and cannot honor the hosted limits. Pin the tested image digest when rolling out.

The provisioner registers a per-instance Threadify license using
`setInstanceSecret` (and optionally `THREADIFY_SIGNING_MASTER_KEY` when
encrypting auto-generated Ed25519 + ML-DSA-65 signing key seeds at rest in
PostgreSQL). Supply only those instance secret references at `ensure()`; do not
copy a local operator license. Preserve the generated `.hostlier` project, SDK
state directory, and Registry-to-Hostlier identity mapping durably. The SDK
retains a pending record after an uncertain operation and requires
reconciliation before retrying.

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
That legacy worker does not provide online software updates.

Registry-managed Hostlier placements use the separate Hostlier backend. Once
the Registry software-update API is deployed, **Settings → Engine** can roll an
existing placement to the operator-approved image while retaining its route,
database, secrets, volumes, and capacity. This updates only the Engine image;
full bundle or configuration changes remain operator-managed. The update action
requires an immutable `image@sha256:<digest>` in the Registry's Threadify image
configuration and deployed bundle. The checked-in `:latest` bundle cannot
enable that action until an operator pins a release digest. Legacy
`fused-provisioner` placements still need an operator-assisted update.
