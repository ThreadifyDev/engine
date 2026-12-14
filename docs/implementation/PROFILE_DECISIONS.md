# Using profiles in rulebook decisions

**Proposed first release · 4–6 engineer-weeks** for one engineer familiar with the Engine and CLI. Start with a 2–4 day prototype included in that estimate. Revisit the estimate after measuring the cost of a decision on a customer with a long history.

Keep existing `@threadify/profiles` definitions. Developers record steps and refs as usual. Threadify derives values from committed activity, with no profile writes for applications to maintain.

```ts
// Proposed rulebook syntax. The existing customers profile declares customer_id.
buildRule("Review frequent refunds", {
  before: "issue_refund",
  check({ profiles, thread, deny }) {
    const customer = profiles.customers;
    if (customer.refund_count.within("45d") >= 5 && !thread.succeeded("manual_review")) {
      deny("Manual review required");
    }
  }
})
```

## What we can reuse

| Existing component | Change needed |
| --- | --- |
| [Profile builder](../../threadify-go/pkg/profiledef/profiles.d.ts) and [versioned definitions](../../threadify-go/internal/service/profile_code_api.go) | Keep the query syntax. Pin the published profile version and metric key when publishing a rulebook. |
| [SQL compiler](../../threadify-go/shared/metricbuilder/query_ast.go) and [PostgreSQL batching](../../threadify-go/internal/repository/postgres/metrics.go) | Reuse parameter binding and team/ref filters. Add live reads, explicit time semantics and a decision deadline. |
| [Rulebook sandbox](../../threadify-go/pkg/rulebook/rulebook.go) and [permission checks](../../threadify-go/internal/service/code_rulebooks_flow.go) | Pass a frozen snapshot into matching checks. Reuse the existing `unavailable` decision on resolution errors. |
| CLI type generation for hosted jobs and Engine GraphQL | Generate profile autocomplete and expose the same values to applications for storage elsewhere. |

## Delivery order

1. **Prove correctness and cost** (2–4 days). Count distinct threads with successful refund steps using [live step state](../../threadify-go/internal/repository/postgres/live_step_state.go). Verify immediate cross-thread visibility with archival paused. Compare results after archival catches up. Measure p95 latency and query plans against an ordinary `can` check.
2. **Bind rule dependencies** (4–6 days). Parse literal reads and simple aliases from compiled rules. Validate scalar results, team access, private fields and ref resolution. Reject dynamic or unsupported reads at publish time. Generate CLI types from the same definitions.
3. **Resolve values on demand** (5–8 days). Start with `before` rules and step counts, including distinct thread counts. Resolve only matching rules’ dependencies in one consistent PostgreSQL snapshot. Use the step’s last update for rolling hours and days, independent of thread creation. Define `.allTime()` as retained history. Bypass dashboard caches. Rules without profile reads add no queries.
4. **Record and test decisions** (4–6 days). Save authorized inputs, versions and evaluation time for replay. Never substitute current values for missing historical evidence. Test retries, expiry, team boundaries, imported rules, missing or conflicting refs and timeouts. Distinguish a valid zero from unavailable data.
5. **Expose reads and roll out** (4–6 days). Return values keyed by metric, version and `asOf` through GraphQL. Verify parity with rule inputs on the same snapshot. Pilot in observation mode before enabling enforcement.

## Boundaries

A snapshot supports review decisions. Two concurrent threads can both see four previous refunds. A strict five-refund cap needs an atomic reservation per customer across threads, beyond today's per-thread grants.

Estimate other query shapes, triggers, absolute date ranges and SDK wrappers after the pilot. Add incremental aggregation only where measurements justify it. No dashboard redesign or new infrastructure is required for the pilot.
