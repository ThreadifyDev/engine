# Optional cross-thread limits for entity profiles

**Status — Deferred.** Keep [profile decisions](PROFILE_DECISIONS.md) snapshot-based. Revisit this feature if customers need Threadify to coordinate a shared limit across independent threads.

## When it would help

Consider a promotion that allows five rewards per customer in 45 days. A customer has received four rewards and two orders arrive together. With an explicit limit, only one `can("issue_reward")` should grant the last reward. If that attempt fails, the other order can try again.

This guarantee would cover actions authorized through Threadify. If other systems can issue rewards independently, the service that issues them must still enforce the limit.

## Proposed scope

- Start with an explicit, opt-in limit on successful executions of one step. Keep the existing profile query builder and `can` → `step` flow. Threadify would manage capacity internally.
- Leave ordinary `before` checks and GraphQL `profileValues` unchanged. A rule that requests manual review after five rewards should continue to see committed history.
- Defer distinct-thread counts and arbitrary predicates until their effect on available capacity is well defined.

## Design to evaluate

1. Read committed usage, outstanding grants and a revision for the same team, entity and limit in one PostgreSQL snapshot.
2. Evaluate the rule, then atomically [claim the invocation](../../threadify-go/internal/repository/postgres/live_wait.go) and advance the revision if it still matches. Retry conflicts within the existing decision deadline. Reuse the same grant on invocation retries.
3. Advance the revision on every change to usage. [Finalize the step](../../threadify-go/internal/repository/postgres/live_step_state.go) and replace its outstanding grant with committed usage in one transaction. Release capacity on confirmed failure or unused cancellation.

Before shipping, define how to distinguish an unused grant from a lost execution report. A timeout alone cannot prove that a reward was never issued.

## Acceptance checks

Race two Engines for the final reward. Verify one grant, safe retries, cancellation, crash recovery and rolling window expiry. Benchmark both shared and unrelated customers, and verify that ordinary `can` calls issue no additional queries.
