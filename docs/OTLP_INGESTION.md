# OTLP Trace Ingestion

Threadify accepts OpenTelemetry traces directly over OTLP/HTTP. Direct ingestion
uses the same thread, step, validation, billing, hash-chain, archival, and
notification paths as the Threadify SDKs, but it does not require a WebSocket
connection or a Threadify-specific span exporter.

## Endpoint

```http
POST /v1/traces
Content-Type: application/x-protobuf
X-API-Key: YOUR_API_KEY
```

The endpoint accepts binary `ExportTraceServiceRequest` protobuf messages,
including requests with `Content-Encoding: gzip`. OTLP JSON, OTLP/gRPC, logs,
metrics, and profiles are not currently supported.

Standard OpenTelemetry environment configuration:

```bash
export OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=https://your-threadify-host/v1/traces
export OTEL_EXPORTER_OTLP_TRACES_PROTOCOL=http/protobuf
export OTEL_EXPORTER_OTLP_TRACES_HEADERS=X-API-Key=YOUR_API_KEY
export OTEL_SERVICE_NAME=checkout-service
```

When `OTEL_EXPORTER_OTLP_ENDPOINT` is used instead, configure the Threadify host
as the base URL and allow the SDK to append `/v1/traces`.

## Mapping

| OpenTelemetry | Threadify |
| --- | --- |
| Thread key (or fallback trace ID) | Thread |
| Span | Step |
| Span event | Sub-step |
| Resource/span attributes | Context or refs |
| `UNSET` or `OK` status | Successful step |
| `ERROR` status | Failed step |

Identity is scoped by company **and team**, and selected in this order:

1. `threadify.thread_token`: a signed invitation token (from `inviteParty` or
   Dashboard **Invite a team / party**). The Engine redeems the token during
   ingestion, grants the encoded role and access level, records the caller's
   team on the thread, and binds the trace to that thread. If
   `threadify.thread_id` is also present with a different thread ID, the trace
   is rejected.
2. `threadify.thread_id`: an existing thread ID belonging to a team the caller is
   in (same team only). Targeting another team's thread without
   `threadify.thread_token` is permanently rejected with `invite_required`.
3. `threadify.thread_key`: application-owned run key, scoped per team.
4. `workflow.run_id`: optional fallback, scoped per team.
5. OTel trace ID: fallback when no token, thread ID, or shared key applies,
   scoped per team.

The application key uses the same resolver as JavaScript `connection.thread(key)`,
Python `await connection.thread(key)`, and Go `connection.Thread(ctx, key)`.
Non-default teams derive deterministic thread IDs using UUIDv5 (`NameSpaceOID`)
over `companyId:team:<teamId>:<correlationId>` (with correlation keys
`team:<teamId>:<correlationId>`). The `Default` team keeps the legacy
`companyId:<correlationId>` derivation (and unscoped `<correlationId>` keys) so
existing keyed threads and trace IDs do not move on upgrade. Two different teams
exporting the same `threadify.thread_key` or trace ID therefore get isolated
threads and never merge silently; use `threadify.thread_token` for cross-team
span joining.

Thread keys are trimmed, nonblank strings of at most 1024 UTF-8 bytes. Set the
same key on every span or on a resource dedicated to that run; several traces
within the same team can contribute to one thread. Disable only the workflow
fallback with `/v1/traces?use_workflow_run_id=false`.

Span retries are deduplicated using the company, trace ID, and span ID. Invalid spans
are reported using OTLP partial-success responses; temporary backend failures
return a retryable `503` response.

Shared free-form threads remain open when a root span ends. Complete the run
explicitly with the Boolean attribute `threadify.run.complete = true` or through
the SDK after its work has arrived. Spans attached via `threadify.thread_token`
or `threadify.thread_id` never auto-complete the thread on root export.
Trace-only threads complete on root export; contracted threads complete
according to their contract. Closed threads reject further writes, including
delayed spans, and their keys cannot create replacements.

Resuming loads the stored contract and pinned version; subsequent spans can omit
`threadify.contract`. A conflicting contract or version is rejected. Initialize
contracted runs before telemetry begins: a new key without a contract creates a
free-form thread and cannot acquire a contract later.

## Threadify attributes

Threadify directives can be set as resource or span attributes:

| Attribute | Effect |
| --- | --- |
| `threadify.tags` | Thread tags; string or string array |
| `threadify.contract` | Contract used when creating the Thread |
| `threadify.label` | Thread label |
| `threadify.thread_token` | Redeem a signed invite token to join another team's or external party's Thread and attach the trace |
| `threadify.thread_id` | Attach the trace to an existing writable Thread in the caller's team (`invite_required` across teams) |
| `threadify.thread_key` | Create or resume using the application session/process key (scoped per team) |
| `workflow.run_id` | Shared-key fallback when no explicit thread key is supplied (scoped per team) |
| `threadify.run.complete` | Explicitly complete a shared free-form run |
| `threadify.role` | Contract role used for Thread creation |
| `threadify.service` | Override `service.name` for the step actor service |
| `threadify.step_name` | Override the current span's step name |
| `threadify.ref.<key>` | Store the value as Threadify ref `<key>` |
| `threadify.context.<key>` | Store the value as context `<key>` |

Span attributes override resource attributes with the same name. Put immutable
Thread creation attributes—especially tags, contract, role, and label—on the
resource so they are present in every batch. Conflicting immutable directives
within one OTLP request are rejected rather than applied nondeterministically.
After a trace is correlated, later creation directives do not mutate the Thread.

Contract validation follows the normal Threadify rules. Spans in one request
are applied in start-time order, but collectors do not guarantee ordering across
separate OTLP batches; contract workflows should therefore export dependent
spans together or otherwise preserve their delivery order.

`threadify.step_name` is span-scoped. All other non-directive resource and span
attributes are added to step context. Explicit `threadify.context.*` values take
precedence over ordinary attributes that resolve to the same context key.

SDK exporter options such as `filters` and the exporter-level `refs` mapping do
not apply to direct OTLP ingestion. Use `threadify.ref.*` attributes for direct
ref mapping.

## Team operations list

Each team decides what `/v1/traces` turns into threads in **Connectors ->
OpenTelemetry**. The team comes from the API key that sends the spans, never from
span attributes. Contract and contract-free traffic go through the same list.

Every span is first reduced to an operation: `http.route` with its method
(`http.request.method`, or `http.method`) when present, otherwise the span name,
with IDs replaced by `:id` (UUIDs, numeric and long hex or token segments). Rows
are keyed by `service.name` and operation, so the same operation from two
services is two rows.

For each span, in order:

1. **A saved row** for the (service, operation) decides: ticked spans are
   captured, unticked ones are dropped. A row can rename the step and name a
   thread key attribute.
2. **Marked spans** are captured when no row says otherwise. A span is marked
   when the span itself carries `threadify.step_name`, `threadify.thread_key`,
   `threadify.thread_id`, `threadify.thread_token` or `threadify.contract`.
   Resource-level `threadify.*` attributes don't mark spans.
3. **Advanced patterns** (exact, trailing `*`, or `regex:` on the operation
   name, with include and exclude lists) can capture unmarked operations that
   have no row.
4. **Everything else is dropped.** A new team captures nothing.

Dropped spans are acknowledged so exporters don't retry them, and
`X-Threadify-Filtered-Spans` reports how many each request dropped.

Captured spans are recorded under the row's step name, otherwise the span-level
`threadify.step_name`, otherwise the operation shown in the list.

Thread keys, after `threadify.thread_token` and `threadify.thread_id`: the
span's `threadify.thread_key`, then `workflow.run_id` (when enabled), then the
row's thread key attribute (`order.id = ORD-1` -> `order:ORD-1`; a trailing
`.id` or `_id` is dropped from the prefix), then the trace. When one key is found
in a trace, the trace is bound to that thread and its other spans follow it.
When a trace carries several different keys, each keyed span goes to its own
thread and unkeyed spans stay on a thread for the trace.

### Tallies

The Engine counts every span (captured or not) per team, service and operation
in hourly buckets over a rolling 24 hours: span count, trace count, last seen,
whether any span was marked, and how often each attribute **name** appears.
Attribute values are never stored. Each team tallies at most 500 operations and
64 attribute names per operation; marked operations count towards the cap.

The daily thread estimate is an upper bound: it sums traces per ticked
operation, so thread keys and traces that hit several ticked operations make the
real number lower.

### APIs

- Read: GraphQL `otelOperations(team: String)`.
- Save: `PUT /v1/engine/otel-operations` with `team` (optional), `revision`,
  `rows` (`service`, `operation`, `ticked`, `step_name`,
  `thread_key_attribute`) and `advanced` (`include`, `exclude`). A stale
  `revision` returns `409`.
- Preview: `POST /v1/engine/otel-operations/preview` with `team`, `rows`,
  `advanced` and optional `sample_spans`; nothing is saved.

Saving needs `ingestion_rules.update` and previewing needs
`ingestion_rules.read`. The CLI wraps all three as `threadify otel-operations
get|set|preview`.

## Collector example

```yaml
receivers:
  otlp:
    protocols:
      grpc: {}
      http: {}

exporters:
  otlphttp/threadify:
    endpoint: https://your-threadify-host
    headers:
      X-API-Key: ${env:THREADIFY_API_KEY}

service:
  pipelines:
    traces:
      receivers: [otlp]
      exporters: [otlphttp/threadify]
```
