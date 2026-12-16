# OpenTelemetry span attributes, correlation, and config reference

Detailed reference for `threadify-otel` span mapping, thread identity,
completion semantics, span-marking snippets, and `threadify-otel.toml` (plus per-service `threadify/otel/*.toml` files).

## `threadify.*` span attributes

`threadify-otel` reads these 13 attributes from span and resource attributes
(span attributes override resource attributes). All remaining non-`threadify.*`
attributes not listed in `strip_attributes` are forwarded as `step.context`
strings, with `threadify.context.<key>` taking precedence (still subject to
`strip_attributes`).

| Attribute | Marks span? | Purpose |
| --- | --- | --- |
| `threadify.thread_token` | Yes (on span) | Signed invitation token to join another team's or partner's thread (redeemed via `joinThread`). |
| `threadify.thread_id` | Yes (on span) | Existing Threadify thread ID within your own team (cross-team requires `threadify.thread_token`). |
| `threadify.thread_key` | Yes (on span) | Caller-defined team-scoped run key (max 1024 bytes); interoperates with SDK `connection.thread(key)`. |
| `threadify.rulebook` | Yes (on span) | Rulebook to enforce (`name` or `name:version`) on thread start; overrides row `rulebook`. |
| `threadify.step_name` | Yes (on span) | Step name for the span; used unless an explicit `rows` entry overrides `step_name`. |
| `threadify.label` | No | Human-readable thread label (defaults to the normalized operation name). |
| `threadify.role` | No | Rulebook role reporting the step (defaults to `"owner"`). |
| `threadify.service` | No | Service name override (falls back to `service.name`, then instrumentation scope name, then `"unknown-service"`). |
| `threadify.tags` | No | String or string array of thread tags. |
| `threadify.ref.<key>` | No | Attaches a Threadify entity reference (e.g. `threadify.ref.customer_id`); overrides global `refs` for the same key. (`otel_trace_id` is added automatically when absent.) |
| `threadify.context.<key>` | No | Sets explicit step context (e.g. `threadify.context.region`); overrides generic span attributes for `<key>`. |
| `threadify.invocation_id` | No | Links the span to a pre-execution SDK `can()` reservation. |
| `threadify.run.complete` | No | Set to `true` (`"true"`) on the final span (span-level attribute) to complete a multi-trace keyed run. |

Span-level `threadify.step_name`, `threadify.thread_key`, `threadify.thread_id`,
`threadify.thread_token`, or `threadify.rulebook` marks the span so it is
captured without a `rows` entry — unless an explicit `rows` entry for that
`(service, operation)` sets `ticked: false`.

## OpenTelemetry to Threadify concept mapping

| OpenTelemetry | Threadify |
| --- | --- |
| Correlated trace / run | Thread |
| Span | Step (named from row `step_name`, `threadify.step_name`, or normalized operation; idempotency key `otel:<trace_id>:<span_id>`) |
| Span event | Sub-step (event named `"exception"` maps to status `failed`; other events map to `success`; event attributes respect `strip_attributes`) |
| Status `OK` or `UNSET` | `success` |
| Status `ERROR` | `failed` (non-empty status message is stored in `step.context.error`) |

## Thread correlation precedence

Spans are correlated into a Threadify thread using the first matching identifier:

1. `threadify.thread_token` — redeems a cross-team/partner invitation token.
2. `threadify.thread_id` — appends to an existing thread in your own team (other teams fail with `invite_required`).
3. `threadify.thread_key` — team-scoped caller key (max 1024 bytes); interoperates with SDK `connection.thread(key)`.
4. `workflow.run_id` — team-scoped fallback (`workflow:<run_id>`) when `use_workflow_run_id` is `true` (default).
5. Matching `rows` entry's `thread_key_attribute` — strips trailing `.id` or `_id` to build `<prefix>:<value>` (for example `order.id = 12345` becomes `order:12345`, `workspace.id = acme` becomes `workspace:acme`).
6. Span `trace_id` — default fallback (`trace:<trace_id>`). When a single explicit key resolves for one span in a trace, `threadify-otel` caches `trace_id -> thread_key` locally (10-minute LRU) so sibling spans in the same trace follow that key.

## Thread completion rules

- **Explicit completion:** Setting `threadify.run.complete: true` on a span sends `threadEnd` (`status: "completed"`).
- **Single-trace threads without a rulebook:** Auto-complete when the root span (no `parent_span_id`) arrives, provided correlation used the default `trace:<trace_id>` key (no `thread_id`, `thread_token`, explicit key, or rulebook).
- **Multi-trace keyed runs:** Stay open across traces until a span sets `threadify.run.complete: true`.
- **Threads with a rulebook, or with an explicit `threadify.thread_id` / `threadify.thread_token`:** Never auto-complete on root span export; rulebook threads complete via rulebook logic (`closeThread()` / terminal rules / `maxDuration`) or an explicit `threadify.run.complete: true`.

## Marking spans in code

### JavaScript / TypeScript

```ts
span.setAttributes({
  "threadify.step_name": "workspace_provisioned",
  "threadify.thread_key": `workspace:${workspaceId}`,
  "threadify.rulebook": "customer_onboarding",
  "threadify.ref.crm_account_id": crmAccountId,
  "threadify.context.seats": 40,
});
```

### Go

```go
span.SetAttributes(
	attribute.String("threadify.step_name", "workspace_provisioned"),
	attribute.String("threadify.thread_key", "workspace:"+workspaceID),
	attribute.String("threadify.rulebook", "customer_onboarding"),
	attribute.String("threadify.ref.crm_account_id", crmAccountID),
	attribute.Int("threadify.context.seats", 40),
)
```

### Python

```python
span.set_attributes({
    "threadify.step_name": "workspace_provisioned",
    "threadify.thread_key": f"workspace:{workspace_id}",
    "threadify.rulebook": "customer_onboarding",
    "threadify.ref.crm_account_id": crm_account_id,
    "threadify.context.seats": 40,
})
```

To gate an action *before* execution with a `before:` rule, call `can()` /
`waitFor()` using a Threadify SDK first, stop on denial, and attach the returned
reservation ID to the span as `threadify.invocation_id`.

## Complete annotated `threadify-otel.toml` example

```toml
# Optional Engine URL (prefer THREADIFY_API_URL or `threadify login`; never commit api_key)
# engine_url = "https://threadify.example.com"

# Include per-service TOML files from the CLI folder (or custom globs)
include = ["threadify/otel/*.toml"]

# Use workflow.run_id -> "workflow:<id>" fallback when no explicit thread key is set
use_workflow_run_id = true

# Strip secrets and PII locally before forwarding or tallying attribute names
strip_attributes = [
  "http.request.header.authorization",
  "http.request.header.cookie",
  "user.email",
  "customer.ssn",
  "db.statement",
]

[listen]
grpc = ":4317"
http = ":4318"
admin = "127.0.0.1:4319"

# Global span attribute -> Threadify entity ref mappings (quote dotted keys!)
[refs]
"customer.id" = "customer_id"
"workspace.id" = "workspace_id"

# Explicit operation rules (unique per service + operation)
[[rows]]
service = "provisioning"
operation = "POST /workspaces"
ticked = true
step_name = "workspace_provisioned"
thread_key_attribute = "workspace.id"
rulebook = "customer_onboarding"

[[rows]]
service = "mailer"
operation = "send_welcome_email"
ticked = true
step_name = "welcome_sent"
thread_key_attribute = "workspace.id"

[[rows]]
service = "payments"
operation = "GET /internal/ping"
ticked = false

# Optional fallback patterns for unmarked operations (exact, trailing *, or regex:<expr>)
[advanced]
include = []
exclude = ["GET /health*", "regex:^internal\\."]
```

## Optional per-service file example (`threadify/otel/payments.toml`)

```toml
# Optional service scope: rows inherit `service`, and strip_attributes / [refs] / [advanced]
# apply only to spans from "payments" (merged with global bridge settings).
service = "payments"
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
