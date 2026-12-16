# OTLP Trace Ingestion (`threadify-otel`)

OpenTelemetry trace ingestion runs in the standalone **`threadify-otel`** add-on binary (`threadify-cli/otel/`), deployed next to your services or downstream of an OpenTelemetry Collector.

## Architecture

`threadify-otel` exposes three listeners by default:

- **OTLP/gRPC** (`:4317`) — receives OpenTelemetry traces over gRPC.
- **OTLP/HTTP** (`:4318/v1/traces`, plus `GET /healthz`) — receives protobuf OTLP traces over HTTP (with optional `gzip`).
- **Loopback admin API** (`127.0.0.1:4319`) — serves local health, Engine gRPC connection status, span counters, and recently observed operations.

Incoming spans are evaluated locally against default-deny capture and PII-stripping policies defined in TOML (`threadify-otel.toml` and optional per-service files in `threadify/otel/*.toml`). Only matched workflow steps are forwarded to the Engine over gRPC (`threadify.v1.ThreadifyService`). Send `SIGHUP` to hot-reload configuration without dropping connections.

## Quick start

```sh
threadify otel install
threadify-otel init
threadify-otel validate --config threadify-otel.toml
threadify-otel start --config threadify-otel.toml
```

While running, inspect status and discovered operations against the loopback admin API (`127.0.0.1:4319`):

```sh
threadify-otel status
threadify-otel operations
```

See:
- `documentation/opentelemetry.mdx` for full user documentation.
- `threadify-cli/otel/` for the collector implementation.
