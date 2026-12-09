# OTLP Trace Ingestion (`threadify-otel`)

OpenTelemetry ingestion has been extracted out of the core Threadify Engine into the standalone **`threadify-otel`** add-on binary in `threadify-cli/otel/`.

The core Engine no longer exposes `POST /v1/traces` or `/api/v1/otel/operations`. Instead, teams that want OpenTelemetry ingestion install and run `threadify-otel` locally (or downstream of an OpenTelemetry Collector):

```sh
threadify otel install
threadify otel init
threadify otel start --config threadify-otel.yaml
```

`threadify-otel` receives OTLP/gRPC (`:4317`) and OTLP/HTTP protobuf (`:4318/v1/traces`), evaluates default-deny capture & PII-stripping rules locally from `threadify-otel.yaml`, and forwards only selected workflow steps to the Engine over its standard WebSocket API (`/threads`).

See:
- `documentation/opentelemetry.mdx` for full user documentation.
- `threadify-cli/otel/` for the collector implementation.
