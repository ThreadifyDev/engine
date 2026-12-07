# Check before acting, wait for what happened

This resource is bundled with the contract-design skill. Load it only when a
user asks about guarding an action or waiting for a step. The authoritative
Engine guide is `threadify-go/docs/WAIT_FOR.md` in the Threadify source tree.

Two SDK calls, one looking forward and one looking back:

- `can(stepName, { context })` asks whether the step may run next. It evaluates
  the rulebook's `before` rules with `context` (the data the step will carry)
  and, when allowed, atomically reserves the step for this invocation before an
  external side effect. Another caller's `can` for the same step waits until the
  reservation is used or cancelled. A successful `can` does not record a step;
  report the action's actual outcome afterwards, which uses up the reservation.
- `waitFor(stepName)` waits until the step has happened and been judged
  correct: it succeeded and every rule on it passed. It looks at the latest
  report of the step from any service; pass `{ stepId }` to wait on one exact
  event. It throws `THREADIFY_VALIDATION_VIOLATED`, `THREADIFY_STEP_FAILED` or
  `THREADIFY_VALIDATION_UNAVAILABLE` when the step isn't correct.

In the JavaScript SDK:

```js
const grant = await thread.can('charge_payment', { context: { amount }, timeout: 10000 });
const outcome = await chargePayment();
await thread.step('charge_payment').addContext(outcome).success();

await thread.waitFor('funds_settled', { timeout: 30000 }); // another service's step
```

Use `.success(message, { waitFor: true })` or `.failed(message, { waitFor: true })`
to await validation of that exact reported event. If that response times out
after the event was accepted, recover with
`thread.waitFor(stepName, { stepId: error.stepId })`; do not report the event
again. Cancel an unreported reservation with `grant.cancel()` when abandoning it.

An approval is an ordinary step. To require a new approval for every attempt,
compare timestamps in a `before` rule (latest approval newer than the latest
action); there is no special approval handling.

The Python and Go SDKs have their own method names and timeout units. Load the
SDK guidance skill and its language reference before giving those examples.
