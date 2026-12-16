# `can` and `waitFor`

Two gRPC operations (`threadify.v1.ThreadifyService/Can` and `threadify.v1.ThreadifyService/WaitFor`) coordinate work around a thread. `can` looks forward:
may this step run next? `waitFor` looks back: has this step happened, and was it
judged correct? A step is **correct** when it succeeded and every rule on it
passed. Both use the existing connection and the thread's rulebook.

## Before execution: `can`

```js
const grant = await thread.can('charge_payment', { context: { amount: 100 }, timeout: 10000 });
// Execute only after this promise resolves.
const outcome = await thread.step('charge_payment', async ctx => {
  const payment = await chargePayment();
  ctx.addContext(payment);
  return payment;
});
```

`can(stepName, { context })` checks authenticated thread write access and thread
status, runs the rulebook's `before` rules with `context` as the step's context
(the data the step will be reported with), and then atomically reserves the step
for one invocation. Known pending validations hold the request until they finish.
`deny(...)` in a `before` rule answers `denied` with the rule's message; a rule
that can't run answers `unavailable`. A rejected promise must not be treated as
permission.

The next report for that step on the same `ThreadInstance` carries the grant's
`invocationId` automatically and uses up the reservation. A grant does not record
a successful step. One unreported invocation per step is allowed: another
caller's `can` for the same step waits until the reservation is reported or
cancelled, so two callers can't act on the same "yes".

An approval is an ordinary step. To require a new approval before every
invocation, compare timestamps in a `before` rule:

```ts
import { rulebook, buildRule } from "@threadify/rules";

export default rulebook("payments", [
  buildRule("Fresh approval before each charge", {
    before: "charge_payment",
    check({ thread, deny }) {
      const approval = thread.step("approval");
      const lastCharge = thread.step("charge_payment");
      if (!approval || approval.status !== "success") {
        deny("approval must succeed first");
      } else if (lastCharge && approval.at <= lastCharge.at) {
        deny("approval must succeed after the previous charge_payment");
      }
    },
  }),
]);
```

Concurrent callers cannot share that approval: the first `can` reserves the
charge, the second waits, and once the first charge is reported the rule sees the
approval is older than it and denies.

If you decide not to execute after obtaining a grant, close it explicitly:

```js
const grant = await thread.can('charge_payment');
await grant.cancel();
```

A lost `can` response has an uncertain outcome. The error includes the
`invocationId`; repeat `can(stepName, { invocationId })` to recover the same
unreported reservation, then execute it once or cancel it. Applications
recovering after a process crash should persist the invocation ID before sending
the request. Reservations have no automatic expiry.

## Looking back: `waitFor`

```js
const result = await thread.waitFor('funds_settled', { timeout: 30000 });
```

`waitFor(stepName)` answers from the latest report of the step on the thread,
from any service. It stays pending while the step hasn't been reported or is
still being validated, and resolves `passed` once it succeeded and every rule on
it passed. A rule failure answers `violated`; a step reported as failed or error
answers `failed`; a step that can't be judged (no rulebook, validation storage
unavailable, thread ended first) answers `unvalidated` or `unavailable`. The
response carries the `stepId` it judged. `waitFor` never reserves anything and
doesn't run `before` rules. Pass `stepId` to wait on one exact event instead of
the latest report.

## After reporting an outcome

```js
const { result } = await thread.step('charge_payment', ctx => {
  ctx.addContext({ amount: 100, currency: 'GBP' });
  ctx.success('Charged');
  ctx.waitFor({ timeout: 10000 });
  return ctx;
});

console.log(result.stepId, result.validation.decision); // passed
```

The payload is sent once. The Engine holds that submission's response until the
worker produces the validation result for its **event ID** and returns the event
ID and validation together. `passed` here means the reported outcome satisfies the
rulebook; a failed execution can pass validation. A violation rejects with
`THREADIFY_VALIDATION_VIOLATED`. If the Engine accepted the event but the wait
deadline expires, the SDK rejects with that `stepId` attached. Resume without
reporting the event again:

```js
await thread.waitFor('charge_payment', { stepId: error.stepId, timeout: 30000 });
```

## OpenTelemetry funnel

When an existing exporter records the outcome, correlate the span with the
reservation rather than sending the content again:

```js
const grant = await thread.can('charge_payment');
span.setAttribute('threadify.thread_id', thread.id);
span.setAttribute('threadify.step_name', 'charge_payment');
span.setAttribute('threadify.invocation_id', grant.invocationId);
```

Standalone `threadify-otel` accepts `threadify.invocation_id` as a control
attribute, not business content, and forwards it to the Engine. The outcome must
use the same authenticated owner as the grant. Reporting a span after execution
remains observational; `can` before execution supplies the gate.

## Protocol

- `Can` (`threadify.v1.ThreadifyService/Can`): `{ threadId, stepName, invocationId (UUID), context?, await: true, timeoutMs, requestId }`.
  Decisions: `allowed`, `denied`, `unavailable`, `timed_out`, `cancelled`.
  Setting `cancel: true` with `{ threadId, stepName, invocationId }` closes an unreported reservation.
- `WaitFor` (`threadify.v1.ThreadifyService/WaitFor`): `{ threadId, stepName, stepId?, await: true, timeoutMs, requestId }`.
  Decisions: `passed`, `violated`, `failed`, `unvalidated`, `unavailable`, `timed_out`, `cancelled`,
  with the judged `stepId` and the reported `stepStatus`.
- A `RecordThreadEvent` call with `waitFor: true` receives its validation in the **original submission response**.

Pending unary RPC waits run concurrently per session, so new events can arrive
on the same session. The Engine subscribes to live state changes (PostgreSQL
LISTEN/NOTIFY) before rereading state, rechecks authoritative state on a change,
and sends one final response when ready. There is no SDK polling. Without
`await`, either RPC returns a single immediate snapshot, which may be `pending`.

Waits are bounded to 32 pending requests per session and 256 per Engine; excess
requests are rejected. Cancelling a unary RPC context cancels only that pending
request on the Engine. The Engine's wait budget starts when the RPC request is
received. Cancellation stops waiting; it does not retract an already recorded
event or undo a grant. Missing or incomplete live state fails closed.
