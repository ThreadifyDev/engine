---
name: contract-design
description: Create, revise, review, or explain a Threadify TypeScript code rulebook using observed workflow evidence and the connected frontend editor.
---

# Threadify rulebook design

Rulebooks are TypeScript files in the user's repo, for example
`threadify/rulebooks/refunds.rulebook.ts`. The Engine compiles and runs them in
a sandbox.

## Gathering evidence

1. Call `get_page_context` first to recover the current page and draft revision.
2. For an existing thread or rulebook, recover its identity with
   `get_page_context` or a typed search, then read it with `get_thread` or
   `get_contract`. Do not silently choose an unrelated recent thread as the
   user's workflow. Load `references/wait-for.md` only when the user asks about
   execution waits or permission claims.
3. Propose rules and prerequisites from the user's intent and observed evidence.
   An observed sequence does not prove a strict transition. A field seen once
   does not establish that it is mandatory. Ask focused questions about unclear
   prerequisites, timing, or failure behavior before encoding those decisions in
   a draft. Surface important assumptions.

## Authoring code rulebooks

```ts
import { rulebook, buildRule } from "@threadify/rules";

export default rulebook("refunds", [
  buildRule("Refund no more than paid", {
    description: "A refund can't be bigger than the payment",
    on: "issue_refund",            // or before: "ship_order", or atThreadEnd: true
    severity: "critical",          // critical | major (default) | minor | warning | info
    check({ thread, step, violate }) {
      const paid = Number(thread.step("take_payment")?.context.amount ?? 0);
      if (Number(step.context.amount) > paid) violate(`Refund is more than the ${paid} paid`);
    },
  }),
]);
```

- `on` runs when a step lands; `before` runs when a step asks to run and answers
  `waitFor`; `atThreadEnd` runs when the thread ends.
- `thread` has `steps` (oldest first), `step(name)` (latest), `stepsNamed(name)`,
  `has(name)`, `succeeded(name)`, `refs`, `tags` and `status`. Each step has
  `name`, `status`, `context`, `actor`, `service`, `at` (ISO time) and `retries`.
- `violate(message, { severity, evidence })` records a violation. `deny(message)`
  blocks the step and only works in `before` rules. A check that does neither passes.
- Checks are synchronous and use only that thread data. There is no network,
  environment, randomness or clock: `Date.now()` and `new Date()` throw, so use
  step times (`new Date(step.at)`). The only import is `@threadify/rules`. Time
  and memory are limited.
- Context values can arrive as numbers or strings, so compare with `Number(...)`.
- Keep one small rulebook per process. Check `step.actor` only for actor IDs the
  user names.

## Delivering the draft

Navigate to `contracts` (the Rulebooks page), read the draft revision with
`get_page_context`, and call `open_contract_draft` with the complete source and
expected revision. Preserve user edits; on a revision conflict, read again
before proposing a new draft. Tell the user to copy the file into their repo and
upload it from there with the CLI; never say it was validated, saved or
published. If no frontend is connected, provide a fenced `ts` rulebook instead.
