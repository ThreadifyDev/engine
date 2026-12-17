---
name: otel-guidance
description: "Configure and operate Threadify's standalone OpenTelemetry bridge (threadify-otel) and its install command: install, connect OTLP/gRPC or OTLP/HTTP traces and OpenTelemetry Collector, author threadify-otel.toml and per-service threadify/otel/*.toml capture/stripping/ref policies, mark spans with threadify.* attributes, and pair OTel steps with @threadify/rules rulebooks."
---

# Threadify OpenTelemetry bridge (`threadify-otel`)

Use this skill when the user wants to ingest OpenTelemetry traces into Threadify,
configure `threadify-otel`, `threadify-otel.toml`, or per-service files under
`threadify/otel/*.toml`, run `threadify otel install` / `threadify-otel` commands, mark spans with
`threadify.*` attributes, or build `@threadify/rules` rulebooks on top of
OpenTelemetry spans. Load `references/attributes.md` for the full 13-attribute
`threadify.*` table, concept mapping, thread correlation and completion rules,
language snippets (JS/TS, Go, Python), and annotated TOML examples.

## Architecture

- OpenTelemetry ingestion runs via the lightweight, standalone **`threadify-otel`**
  add-on binary — **not** inside the core Threadify Engine. Never invent Engine
  endpoints such as `POST /v1/traces` or `/api/v1/otel/operations`.
- Run `threadify-otel` next to your services or downstream of an OpenTelemetry
  Collector. It listens locally on:
  - **OTLP/gRPC**: `:4317`
  - **OTLP/HTTP protobuf**: `:4318/v1/traces` (`application/x-protobuf`,
    optional `gzip`, returns `X-Threadify-Filtered-Spans` header; also serves
    `GET /healthz`)
  - **Loopback Admin API**: `127.0.0.1:4319` (`GET /status`, `GET /operations`)
- `threadify-otel` enforces **default-deny** span capture and local PII/secret
  stripping (`strip_attributes`) via TOML config (`threadify-otel.toml` and
  optional per-service `threadify/otel/*.toml` / `include` files) before anything
  leaves your network, then forwards only matched workflow steps over gRPC
  (`threadify.v1.ThreadifyService`) to the Threadify Engine with deterministic
  idempotency keys (`otel:<trace_id>:<span_id>`).

## Commands (`threadify otel install`, then the standalone `threadify-otel` binary)

```sh
# 1. Install the standalone threadify-otel binary (SHA-256 verified, default ~/.local/bin)
threadify otel install [--version VERSION] [--bin-dir DIR]

# 2. Generate a starter threadify-otel.toml (includes threadify/otel/*.toml)
threadify-otel init [--file threadify-otel.toml] [--force]

# 2b. Optional: scaffold a service-scoped TOML file in threadify/otel/<service>.toml
threadify-otel init [SERVICE] [--service NAME] [--dir threadify/otel] [--file PATH] [--force]

# 3. Validate TOML syntax, includes, rows, and advanced patterns offline
threadify-otel validate [--config PATH] [--json]

# 4. Start receiving OTLP/gRPC (:4317) and OTLP/HTTP (:4318)
threadify-otel start [--config PATH] [--grpc-addr :4317] [--http-addr :4318] [--admin-addr 127.0.0.1:4319] [--api-url URL] [--key KEY]

# 5. Inspect observed (service, operation) pairs, span counts, ticked state, and seen attribute NAMES (never values)
threadify-otel operations [--admin-url http://127.0.0.1:4319] [--json]

# 6. Check bridge health, Engine gRPC connectivity, and span counters
threadify-otel status [--admin-url http://127.0.0.1:4319] [--json]
```

- When `--config` is omitted, `threadify-otel` loads `threadify-otel.toml` (and
  its `include` globs/paths) if present, or falls back to scanning `threadify/otel/`.
  Pass `--config PATH` to target a specific file or directory (`--config threadify/otel`).
- `threadify otel install` is the only `threadify` subcommand for the bridge; init,
  validate, start, operations, status and version are all `threadify-otel <cmd>`
  (`--engine-url` is accepted as an alias for `--api-url`). The binary also runs on
  machines without `threadify`.
- Policy edits to `threadify-otel.toml` and included/folder TOML files hot-reload
  automatically within ~2 seconds of saving (`kill -HUP <pid>` also triggers an
  immediate reload) without dropping active listeners or connections. Restart
  only when changing `[listen]` ports or Engine credentials.

## Credential precedence

`threadify-otel` resolves the Engine URL and API key in this order (highest wins):

1. CLI flags (`--api-url` / `--engine-url`, `--key`)
2. Environment variables (`THREADIFY_API_URL` > `THREADIFY_ENGINE_URL`, and `THREADIFY_API_KEY`)
3. `threadify-otel.toml` (`engine_url`, `api_key` — **never commit `api_key` secrets to TOML**; prefer env vars or `threadify login`)
4. `~/.config/threadify/cli.yaml` (created by `threadify login`; its `api_key` is reused when its `engine_url` matches the resolved Engine URL)

The API key only needs `thread.write` permission. Never request or expose API keys.

## Connecting apps and OpenTelemetry Collector

Point application OTLP exporters or an existing OpenTelemetry Collector at the
local `threadify-otel` listeners:

```sh
# OTLP/HTTP protobuf
export OTEL_EXPORTER_OTLP_TRACES_ENDPOINT='http://127.0.0.1:4318/v1/traces'
export OTEL_EXPORTER_OTLP_TRACES_PROTOCOL='http/protobuf'
```

```sh
# OTLP/gRPC
export OTEL_EXPORTER_OTLP_ENDPOINT='http://127.0.0.1:4317'
export OTEL_EXPORTER_OTLP_PROTOCOL='grpc'
```

```yaml
# OpenTelemetry Collector exporter pipeline
exporters:
  otlp/threadify:
    endpoint: 127.0.0.1:4317
    tls:
      insecure: true

service:
  pipelines:
    traces:
      receivers: [otlp]
      processors: [batch]
      exporters: [otlp/threadify]
```

## Verified `threadify-otel.toml` schema (TOML only)

Always use TOML (YAML config files are rejected) and put top-level scalar/array
keys (`engine_url`, `include`, `use_workflow_run_id`, `thread_key_attributes`,
`thread_key_name`, `use_thread_key_header`, `strip_attributes`)
**before** the first `[table]` header. Quote dotted attribute keys under `[refs]`
so TOML treats them as flat keys instead of nested tables:

```toml
# engine_url = "https://threadify.example.com"

# Optional per-service TOML files (paths, directories, or globs relative to this file)
include = ["threadify/otel/*.toml"]

# Default true: fall back to workflow.run_id ("workflow:<id>") when no explicit thread key is set
use_workflow_run_id = true

# Optional global correlation attributes (first non-empty wins) and canonical prefix
thread_key_attributes = ["order.id", "app.order_id"]
thread_key_name = "order"

# Optional opt-in correlation via the X-Threadify-Thread-Key header / gRPC metadata
# (off by default — only enable when each OTLP export request is a single run/session)
# use_thread_key_header = true

# Attribute keys stripped locally (case-insensitive) before forwarding or tallying
strip_attributes = [
  "http.request.header.authorization",
  "http.request.header.cookie",
  "db.statement",
]

[listen]
grpc = ":4317"
http = ":4318"
admin = "127.0.0.1:4319"

# Global span attribute -> Threadify entity ref mappings (quote dotted keys!)
[refs]
"customer.id" = "customer_id"

# Explicit per-(service, operation) capture rules (unique by service + operation)
[[rows]]
service = "payments"
operation = "POST /refunds"
ticked = true
step_name = "issue_refund"
thread_key_attribute = "order.id"
rulebook = "refund_review"

# Optional operation-name patterns (exact, single trailing *, or regex:<expr>; exclude wins)
[advanced]
include = []
exclude = ["GET /health*"]
```

### Per-service TOML files (`threadify/otel/<service>.toml` or `include`)

```toml
# Optional file-level service: inherited by every [[rows]] entry in this file.
# Optional thread_key_attributes, thread_key_name, strip_attributes, [refs], and [advanced]
# apply only to this service.
service = "payments"
thread_key_attributes = ["payment.order_id"]
strip_attributes = ["card.last4"]

[refs]
"payment.id" = "payment_id"

[[rows]]
operation = "POST /refunds"
ticked = true
step_name = "issue_refund"
thread_key_attribute = "order.id"
rulebook = "refund_review"

[advanced]
include = []
exclude = ["GET /payments/health*"]
```

- `rows[].service` matches `threadify.service` → `service.name` → scope name.
- `rows[].operation` matches normalized `METHOD /route` (with dynamic IDs/UUIDs
  collapsed to `:id`) or normalized span name.
- `rows[].ticked = false` explicitly suppresses capture even if the span is marked
  with `threadify.*` attributes in code.
- `rows[].thread_key_attribute` overrides service/global `thread_key_attributes`
  and strips trailing `.id` or `_id` for the key prefix (`order.id = 123` → `order:123`).
- Global/service `thread_key_attributes` (and optional `thread_key_name`) apply
  to every span—including `[advanced] include` matches and unticked parent spans
  (propagating to child spans in the same trace).
- Bridge-level fields (`[listen]`, `engine_url`, `api_key`, `use_workflow_run_id`,
  `use_thread_key_header`, `include`) are only allowed in the root `threadify-otel.toml`.

## Important invariants

- **Report each operation once:** Report a workflow step either via
  `threadify-otel` **or** via a direct Threadify SDK step, never both.
- **Post-execution only (cannot block):** OTel spans arrive *after* execution
  finishes and cannot gate an action. To authorize or block an operation before
  it runs (`before:` rules), call `can()` / `waitFor()` from a Threadify SDK and
  attach `threadify.invocation_id` to the span.
- **Default-deny capture precedence:** Spans are dropped locally unless matched by:
  1. An explicit `[[rows]]` entry (`ticked = true` captures; `ticked = false` drops),
  2. Explicit markers (`threadify.step_name`, `threadify.thread_key`,
     `threadify.thread_id`, `threadify.thread_token`, or `threadify.rulebook` on
     the span; or `threadify.thread_key`, `threadify.thread_id`,
     `threadify.thread_token` on the resource), or
  3. Service-scoped or global `[advanced] include` (unless matched by service-scoped or global `[advanced] exclude`).
- **Stringified context values:** Remaining unstripped span/resource attributes
  are forwarded into `step.context` as strings (`threadify.context.<key>` takes
  precedence). In `@threadify/rules`, coerce numbers and booleans explicitly
  (`Number(...)`, `v === true || v === "true"`).

## CLI repository workflow for OTel setup

When running in `threadify-cli` against the user's local repository:

1. Inspect the codebase (`repo_list_files`, `repo_search`, `repo_read_file`) for
   existing OpenTelemetry tracers, spans, and config (`startSpan`,
   `startActiveSpan`, `otel.Tracer`, `opentelemetry`, `threadify-otel.toml`,
   `threadify/otel/*.toml`, OTel Collector YAML, and service/route definitions).
2. Give exact setup commands (`threadify otel install`, then `threadify-otel init`, `init --service`,
   `validate`, `test`, `start`, `operations`, `status`) and exporter environment variables
   or Collector config.
3. Draft concrete `threadify-otel.toml` and/or per-service `threadify/otel/<service>.toml`
   entries (`thread_key_attributes`, `thread_key_name`, `use_thread_key_header`, `rows`,
   `strip_attributes`, `refs`, `advanced`) and/or file-grounded
   `span.setAttributes(...)` snippets without claiming to edit application source
   files directly.
4. When the user also wants rules, load `rulebook-design` as needed, validate the
   TypeScript draft with `test_rulebook_draft`, and propose a matching
   `@threadify/rules` `.rulebook.ts` via `propose_rulebook` using the exact
   `step_name`s, `refs`, and `step.context` keys emitted by their OTel setup.

Load `references/attributes.md` whenever you need the exact `threadify.*` span
attribute definitions, correlation/completion rules, language snippets, or full
annotated `threadify-otel.toml` and per-service TOML examples.
