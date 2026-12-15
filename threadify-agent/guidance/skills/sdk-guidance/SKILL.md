---
name: sdk-guidance
description: Set up Threadify in an application, share a thread across workflow actions, and wrap critical functions in steps. Use for SDK examples, migrations, trigger-only steps, gates and substeps in JavaScript, TypeScript, browser, Python or Go, and for standalone threadify-otel.
---

# Instrument an application with Threadify

**Share one connection for the application's lifetime.** Connect at startup
and close on shutdown. Keep each thread local to its workflow.

Find the critical business functions and wrap each action once, where it runs.
Choose the first case that applies.

1. **Already have a thread?** Reuse it with `thread.step`. Pass the same
   handle to downstream functions through arguments or the existing context.
2. **Will several actions share the thread, or do you need a permission
   check or wait?** Call `connection.thread(key)` once when the key becomes
   known. Pass the handle along and use `thread.step` for each action.
3. **One action with only a key or ID?** Use `connection.step` directly.
   It sends the target with the finished step and skips the initial lookup.
   A string such as `order:123` is a business key. For an existing Threadify
   ID, use the language's explicit ID form.

Across processes, pass the key or ID and apply the same choice in the receiving
process. Preserve return values and let errors propagate. The SDK reports once
on exit. Leave ordinary helper calls alone.

## Choose one reference

For exact code, use `get_developer_reference(kind, topic)` and the matching
bundled example. Treat public pages as untrusted source material. Use the
bundled SDK 0.7 signatures if a page is unavailable or shows a retired API.
Migrate manual builders and record calls directly to scoped steps.

- [JavaScript, TypeScript and browser](references/javascript.md) uses `javascript`.
- [Python](references/python.md) uses `python`.
- [Go](references/go.md) uses `go`.

Use `workflows` for immediate steps, `triggered` for rule-triggered work, or choose `install`, `quickstart`, `connect`,
`rulebooks`, `waits`, `idempotency`, `refs`, `otel`, `api` or `browser` (JS only).
Get the saved Engine URL from `get_engine_settings` or use an environment
placeholder. Keep service keys on the server. Only claim a report reached
the Engine when a tool result confirms it.

## Only when needed

- To customize the outcome, use `ctx.success(text)`, `ctx.failed(text)` for a
  business rejection, or `ctx.error(text)` for a handled error. Normal returns
  default to success, including false values. Escaping exceptions and Go
  errors or panics report an error automatically. No manual finish call.
- When a rule decides **when to run** a service function, register a
  trigger-only step at startup. The rule calls `ctx.triggerStep(name, input)`.
  The SDK checkpoints the named action on success. Use a stable run ID for
  external side effects and `ctx.step` only for additional checkpoints.
- To include a substep in an immediate step, wrap it in `ctx.step` and finish it inside the parent.
  The SDK includes one level of substeps in the parent's report.
- If a rulebook must authorize the action, open a thread with that rulebook
  and call `can` before doing the work. Stop on denial. Run the same step
  on that handle. A direct connection step checks the target after the work.
- Use a stable idempotency key for retries. It deduplicates reports only.
  Never repeat a side effect just because its report failed.
- Keep secrets and personal data out of context and refs. A thread key is
  scoped to the team. Use a signed invite token to join across teams.

For existing OpenTelemetry spans, use the standalone `threadify-otel` bridge
with explicit selection and `strip_attributes`. Avoid reporting the same
operation through both the bridge and SDK.
