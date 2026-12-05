# Correlating traces into threads

A thread remains the unit that owns a contract. Multiple OTel traces can contribute steps to that thread without changing its internal UUID.

## Identity selection

The Engine's OTLP/HTTP endpoint and the updated Threadify SDK exporters select identity in this order:

1. `threadify.thread_token`: a signed invitation token (from `inviteParty` or Dashboard **Invite a team / party**). Ingestion redeems the token, grants the encoded role/access level, adds the caller's team to `thread_teams`, and binds the trace to that thread. If `threadify.thread_id` is also present and does not match the token's thread, the trace is rejected.
2. `threadify.thread_id`: an existing internal Threadify thread ID belonging to a team the caller is in (same team only). Targeting another team's thread by `threadify.thread_id` without an invite token is permanently rejected with `invite_required`.
3. `threadify.thread_key`: your reference for one logical run, such as `order-123/payment-attempt-2` (scoped per team).
4. `workflow.run_id`: used by default when no explicit thread key is present (scoped per team).
5. OTel trace ID: one trace maps to one thread (scoped per team).

References are case-sensitive strings, trimmed at the edges, with a maximum of 1024 UTF-8 bytes. Explicit thread keys must not be blank; blank workflow run IDs fall through to the trace ID. Explicit thread keys and workflow run IDs use the same identity namespace: within the same team, the same value selects the same thread. Trace IDs use a separate namespace.

All derived identities (`threadify.thread_key`, `workflow.run_id`, and OTel trace IDs) are scoped by company **and team**:
- **Non-default teams** derive thread IDs using UUIDv5 (`NameSpaceOID`) over `companyId:team:<teamId>:<correlationId>` and store correlation rows under `team:<teamId>:<correlationId>`.
- **Default team** keeps the legacy `companyId:<correlationId>` input (and unscoped `<correlationId>` keys) so existing keyed threads and OTel trace IDs do not move on upgrade.

Because derivation is per team, two different teams exporting the same `threadify.thread_key` or trace ID get isolated threads and never silently merge. Use `threadify.thread_token` whenever spans from another team (or an external party) need to attach to an existing thread.

Set the reference on every relevant span, or as an OTel resource attribute when the resource belongs to one workflow run. Do not use a category such as `payments` as the reference for unrelated runs. A request-dependent run ID should not be put on a process-wide resource.

The first accepted trace binding is retained. If later telemetry supplies a conflicting reference or contract, ingestion rejects it instead of moving existing steps. Missing attributes cannot retroactively identify an earlier uncorrelated trace. Existing stored threads are not merged by this change.

## Opt out of the workflow fallback

For a standard OTLP/HTTP exporter, configure this traces URL:

```text
http://127.0.0.1:8086/v1/traces?use_workflow_run_id=false
```

The endpoint still requires `X-API-Key` and OTLP Protobuf. The query value must be exactly `true` or `false`; repeated or invalid values are rejected. `false` ignores only `workflow.run_id`, so `threadify.thread_token`, `threadify.thread_id`, and an explicit `threadify.thread_key` still work.

For the JavaScript SDK exporter:

```js
const exporter = new ThreadifySpanExporter(connection, {
  useWorkflowRunId: false,
});
```

For Python:

```python
exporter = ThreadifySpanExporter(connection, options={"useWorkflowRunId": False})
```

For Go:

```go
useWorkflow := false
exporter := otel.NewSpanExporter(connection, otel.SpanExporterOptions{
    UseWorkflowRunID: &useWorkflow,
})
```

Omit the option to enable workflow correlation. These SDK changes require the matching updated Engine; release them together. The SDK exporters continue to use WebSockets, while standard OTLP exporters use `/v1/traces` over HTTP/Protobuf. Both paths resolve identity in the Engine.

## Concurrency, retries and lifetime

Replicas use PostgreSQL live-state tables and correlation mappings. A thread key deterministically selects the internal UUID, allowing lookup of the existing thread across replicas and restarts. Storage failures are propagated instead of treating an unavailable database as an absent thread. Existing authorization and rulebook checks still apply; changing a bound rulebook or its explicit version is rejected.

Each span retains its original trace ID and span ID in step context. Its idempotency key contains both IDs, so two distinct spans with identical names/content remain distinct, while retries do not append duplicate steps. The shared reference is stored as `threadify.thread_key`; unrelated `threadify.ref.*` attributes remain ordinary searchable references.

A root span ends one trace, which may be only part of a shared run. Shared, contract-free threads therefore remain open until a span explicitly sets the Boolean attribute `threadify.run.complete = true`, or the application completes the thread. Spans attached via `threadify.thread_token` or `threadify.thread_id` never trigger automatic root completion. Trace-only threads retain automatic root completion. Contract-bound threads retain their contract lifecycle.

## Validation

Coverage includes reference precedence, workflow opt-out, invalid references, conflicting contracts and versions, company scoping, retries, missing attributes on later spans, lookup failure, and concurrent creation. Multi-engine parity tests (`scripts/test-postgres-parity.sh`) exercise two replicas sharing PostgreSQL, real HTTP/Protobuf exports, WebSocket sessions, execution waits, and restart recovery using disposable services.

Terminal threads reject further writes. Initialize contracted sessions before reporting spans; resuming uses the stored contract version, and a different supplied contract is rejected.
