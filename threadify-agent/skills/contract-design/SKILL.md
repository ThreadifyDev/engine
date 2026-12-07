---
name: contract-design
description: Create, revise, review, or explain a Threadify TypeScript code rulebook (@threadify/rules) using observed workflow evidence and the connected frontend editor.
---

# Threadify rulebook design

Rulebooks are TypeScript files in the user's repo, for example
`threadify/rulebooks/refunds.rulebook.ts`. The Engine compiles and executes them
deterministically inside an isolated JavaScript sandbox.

## Gathering evidence

1. Call `get_page_context` first to recover the current page and draft revision.
2. For an existing thread or rulebook, recover its identity with
   `get_page_context` or a typed search, then read it with `get_thread` or
   `get_contract`. Do not silently choose an unrelated recent thread as the
   user's workflow. Load `references/wait-for.md` only when the user asks about
   execution waits or permission claims.
3. Propose rules and prerequisites from the user's intent and observed evidence.
   An observed sequence does not prove a strict ordering requirement. A field
   seen once does not establish that it is mandatory. Ask focused questions
   about unclear prerequisites, failure behavior, or approval semantics before
   encoding those decisions in a draft. Surface important assumptions.

## Authoring code rulebooks (`@threadify/rules`)

```ts
import { rulebook, buildRule } from "@threadify/rules";

export default rulebook(
  "refunds",
  [
    buildRule("Refund no more than paid", {
      description: "A refund can't be bigger than the payment",
      on: "issue_refund",          // string | string[] (steps or thread events); or before: "ship_order"
      severity: "critical",        // "critical" | "major" (default) | "minor" | "warning" | "info"
      check({ thread, step, violate }) {
        const paid = Number(thread.step("take_payment")?.context.amount ?? 0);
        const refund = Number(step?.context.amount ?? 0);
        if (refund > paid) {
          violate(`Refund of ${refund} is more than the ${paid} paid`, {
            evidence: { refund, paid },
          });
        }
      },
    }),
    buildRule("Require fresh approval before refund", {
      before: "issue_refund",
      check({ thread, deny }) {
        const approval = thread.step("approval");
        const lastRefund = thread.step("issue_refund");
        if (!approval || approval.status !== "success") {
          deny("approval must succeed before issue_refund");
        } else if (lastRefund && approval.at <= lastRefund.at) {
          deny("A fresh approval is required before each issue_refund");
        }
      },
    }),
    buildRule("Send receipt before closing", {
      on: "$thread.completed",
      severity: "minor",
      check({ thread, violate }) {
        if (!thread.succeeded("send_receipt")) violate("No receipt was sent");
      },
    }),
  ],
  {
    // Optional: include reusable rulebooks ("name" follows latest live; "name@3" or { name, version } pins)
    imports: ["identity_checks"],
  },
);
```

- **Triggers**: `on` runs when a step lands (`trigger === "step"`); `before` runs
  before a step executes, when code calls `can` (`trigger === "before"`);
  `after` runs after a duration (`after: "10m"` from thread start or
  `after: { step: "approval", wait: "30m" }` after a step lands, `trigger === "after"`,
  with `deadlineAt`); `on: "$thread.completed"`, `"$thread.cancelled"` or `"$thread.*"` (either)
  runs when the thread ends (`trigger === "thread_end"`); `on: "$workflow.completed"`,
  `"$workflow.failed"` or `"$workflow.*"` runs when a triggered hosted workflow finishes
  (`trigger === "workflow"`, with `ctx.workflow`). Use `$thread.completed` for "did it do
  the right things" and `$thread.cancelled` for "did it clean up" (e.g. payment taken, no refund).
  Names in `on` starting with `$` are always events, never steps.
- **`thread`**: `id`, `contract`, `status`, `startedAt`, `refs`, `tags`, `steps` (oldest first),
  `step(name)` (latest or `null`), `stepsNamed(name)`, `has(name)`, `succeeded(name)`.
- **`step`** (`Step | null`): `name`, `status`, `context`, `actor`, `service`,
  `at` (ISO-8601 time), `retries`. `null` on thread events and thread-start `after`.
  **Note:** `step.actor` is the authenticated API-key / principal ID (not the SDK
  service name or human user ID); use `step.service` for the SDK `serviceName`, and
  read human/business user IDs from `step.context` when enforcing separation of duties.
- **Verdicts & actions**: `violate(message, { severity, evidence })` records a violation —
  **only the first call in a check is recorded**, so aggregate multiple issues into
  one message or split them into separate `buildRule(...)` definitions. `deny(message)`
  blocks the step and only works in `before` rules. `closeThread(reason?, { status? })`
  ends the thread in `on` (step) and `after` rules. `triggerWorkflow(name, input?)`
  launches a hosted `@threadify/workflows` workflow asynchronously (allowed in `on`,
  `after`, `$thread.*`, and `$workflow.*` rules; disallowed in `before` rules). A check
  that calls neither `violate` nor `deny` passes.
- **Composition**: Pass `{ imports: ["payments", "fraud@3"] }` as the third
  argument to `rulebook(...)` to reuse shared rulebooks without duplicating rules.
  Unpinned imports follow the latest published `live` version (publish shared rulebooks
  before live threads depend on them); backtest a shared rulebook against a parent
  workflow with `threadify rule test <shared>.rulebook.ts --contract <parent>`.
- **Sandbox**: Checks are synchronous and deterministic with no network,
  environment, randomness, or clock: `Date.now()` and `new Date()` throw, so use
  step timestamps (`new Date(step.at)` or ISO string comparison). Only
  `@threadify/rules` may be imported. Time and memory are bounded.
- **Types**: Context values are flat primitives and may arrive stringified (for
  example `false` as `"false"`, which is truthy in JS); coerce explicitly with
  `Number(...)`, `String(...)`, and `v === true || v === "true"` for booleans.
- Keep one focused rulebook per process. Check `step.actor` or `step.service`
  only for actors/services the user names.

## Delivering the draft

Navigate to `contracts` (the Rulebooks page), read the draft revision with
`get_page_context`, and call `open_contract_draft` with the complete source and
expected revision. Preserve user edits; on a revision conflict, read again
before proposing a new draft. Tell the user to copy the file into their repo
(e.g., `threadify/rulebooks/<name>.rulebook.ts`), backtest with
`threadify rule test`, and upload with `threadify rule sync`; never say it was
validated, saved, or published. If no frontend is connected, provide a fenced
`ts` rulebook instead.
