# Threadify Engine

Threadify is a Go engine for TypeScript code rulebooks, threads, validation, real-time events, and
activity history. The `threadify` executable runs the engine, embedded NATS
JetStream, and PostgreSQL persistence workers together. PostgreSQL is the sole
external database.

The dashboard is embedded in release binaries and served at the Engine URL. CI
builds its static assets before Go compilation. Fused Registry
provides identity, Threadify licensing, and live allowances; the Engine manages
its local users and invitations.

**Clients & SDKs:** [CLI](https://github.com/ThreadifyDev/cli) ([latest release](https://github.com/ThreadifyDev/cli/releases/latest)) · [JavaScript / Browser SDK](https://github.com/ThreadifyDev/node-sdk) · [Python SDK](https://github.com/ThreadifyDev/python-sdk) · [Go SDK](https://github.com/ThreadifyDev/go-sdk) · [Docs](https://docs.threadify.dev)

## Self-hosting

Download a verified release binary without a Go toolchain:

```sh
curl --fail --show-error --location --proto '=https' --proto-redir '=https' \
  https://github.com/ThreadifyDev/engine/releases/latest/download/install.sh \
  --output install.sh
sh install.sh
```

The installer supports Apple Silicon macOS, x86-64 Linux and Windows through
Git Bash. It preserves existing config files; use `--version vX.Y.Z` to pin a
published release. Follow the [quick start](../README.md#run-the-engine)
to supply your license and PostgreSQL settings (signing keys are auto-generated in PostgreSQL on first boot), then start:

```sh
"$HOME/.local/bin/threadify" --config "${XDG_CONFIG_HOME:-$HOME/.config}/threadify/config.yaml"
```

See [SELF_HOSTING.md](SELF_HOSTING.md) for configuration, persistent storage,
external-broker deployments, container commands, and migration from a separate
engine and archiver.

To build from source instead:

```sh
make build
# Copy config/config.selfhost.yaml to your deployment as config.yaml and configure it.
./bin/threadify --config /absolute/path/to/config.yaml
```

The binary embeds RBAC definitions and the GraphQL schema. It does
not need a checkout or Node runtime at deployment. `--mode combined` is the
normal single-process mode; `--mode engine` and `--mode writer` retain split
operation with an external broker.

## CLI

```sh
threadify config set api-url https://threadify.example.com
threadify login
threadify whoami
threadify rule sync ./threadify/rulebooks/refunds.rulebook.ts
threadify profile sync ./threadify/profiles/customers.profile.ts
```

The management CLI lives in the separate [ThreadifyDev/cli](https://github.com/ThreadifyDev/cli)
repository (local checkout: `../threadify-cli`, [latest release](https://github.com/ThreadifyDev/cli/releases/latest)).
See [CLI.md](docs/CLI.md) for profiles, thread queries, and automation with
service-account keys.

Thread history is retained indefinitely unless [thread retention](docs/THREAD_RETENTION.md) is enabled for the Engine's company.
Each installation serves [one company](docs/SINGLE_COMPANY_ENGINE.md).

## Repository structure

```text
cmd/server/          Combined executable entry point
config/              Engine configuration templates
internal/app/        Application assembly and HTTP routing
internal/archiver/   Persistence consumers and batching
internal/database/   PostgreSQL schema initialization
internal/graphql/    GraphQL schema, generated server, and resolvers
internal/service/    Engine business logic
internal/repository/ PostgreSQL and NATS repositories
shared/              Shared module: authentication, billing, RBAC, configuration
tests/               Integration test module
```

## Development

Install `golangci-lint` v2 and run these commands from the repository root
once per clone to enable and test the pre-push hook.

```sh
git config --local core.hooksPath .githooks
make -C threadify-go lint
```

The hook lints the committed Engine and shared Go sources at each outgoing
branch or tag tip. It also runs `go mod tidy -diff` in the separate test module
to catch missing dependencies and checksums. A failed check blocks the push.
To refresh the test module, run `go -C threadify-go/tests mod tidy` from the
repository root. The Make target checks your working tree before you commit.

Use the Go version in `go.mod`. Release builds use the checked-in GraphQL
generated code. Regenerate it only when changing the schema.

```sh
make build
make generate-graphql
make test-archiver
make test-engine
make test-shared
```

Some tests need PostgreSQL or NATS; see [tests/README.md](tests/README.md)
for the integration setup. Run `make help` for the existing API, archiver, Docker,
and multi-architecture publishing targets.

## OpenTelemetry traces

OpenTelemetry ingestion is provided by the standalone `threadify-otel` binary (`threadify otel install`), which filters OTLP/gRPC and OTLP/HTTP traces locally and forwards selected job steps over gRPC (`threadify.v1.ThreadifyService`). See [OTLP Trace Ingestion](../docs/OTLP_INGESTION.md) for details.
