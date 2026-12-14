# Using profiles in rulebook decisions

Publish a profile with the existing `@threadify/profiles` query builder. Applications record steps and attach refs as usual. Threadify resolves counts when a rule or an application requests them.

```ts
import { profile, query, col, agg } from "@threadify/profiles";

export default profile("customers", {
  name: "Customers",
  refs: ["customer_id"],
  metrics: {
    refund_count: {
      label: "Refunded orders",
      query: query.steps("issue_refund")
        .where(col.status.eq("success"))
        .select({ count: agg.countDistinct(col.threadId) }),
    },
  },
});
```

Use the metric directly in a rulebook. Publishing the rulebook pins the profile version and validates the literal read against the profile's team and query definition.

```ts
buildRule("Review frequent refunds", {
  before: "issue_refund",
  check({ profiles, thread, deny }) {
    const customer = profiles.customers;
    if (customer.refund_count.within("45d") >= 5 && !thread.succeeded("manual_review")) {
      deny("Manual review required");
    }
  },
})
```

Decision reads support a single scalar `count` or `countDistinct` over `query.steps(...)`. Use positive whole hours or days up to 3,650 days, or `.allTime()` for retained history. The window includes both endpoints and uses the step's last update time. A thread opened last year can contribute a refund from yesterday.

## Query and store a snapshot

```graphql
query CustomerRefunds($id: String!) {
  profileValues(input: {
    slug: "customers"
    refValue: $id
    metrics: [{ metric: "refund_count", window: "45d" }]
  }) {
    slug version refValue asOf
    values { metric window startTime value }
  }
}
```

Store the returned version, time, and values together. An explicit `asOf` filters current retained rows by timestamp. Later status or ref changes can affect a repeated query. For exact replay, use the inputs and verdicts recorded in `thread_profile_decisions` and exposed by `Thread.profileDecisions`.

## How the Engine counts steps

- On a fresh PostgreSQL database, [step ingestion](../../threadify-go/internal/repository/postgres/live_thread.go) commits the ledger, refs, live step, and any grant binding and wait barrier in one statement. A failed insert rolls back the whole statement. The key is `(thread_id, step_name, idempotency_key)`.
- Steps requiring validation start as pending. [Rulebook validation](../../threadify-go/internal/repository/postgres/live_step_state.go) finalizes the same row alongside the verdict, step log, and job outbox. Replaying a committed step ID leaves the count unchanged. A pending step stays outside decision counts until validation commits.
- [Decision queries](../../threadify-go/shared/metricbuilder/decision_query.go) read only `thread_live_step_states`, scoped by team and ref. Archival can lag or contain the same steps without affecting the result. There is no historical import or schema upgrade path.
- Matching reads share a read-only repeatable-read transaction and a default 250 ms query budget. PostgreSQL plans each query for its actual ref and time bounds. Rules with no matching profile reads issue no profile queries.

Concurrent threads can see the same committed count when checking the same entity. [Cross-thread limits](PROFILE_CONCURRENCY_PLAN.md) are deferred.

## Rollout and verification

The default is `RULES_PROFILE_DECISIONS=observe`. Review `observed_denied` and `observed_unavailable` records before opting in to `RULES_PROFILE_DECISIONS=enforce`. Ordinary rules continue to enforce in both modes. In enforcement mode an unavailable profile input returns `unavailable`. A valid zero is a count.

Use `threadify_profile_decision_duration_seconds` grouped by `mode` and `outcome` to track evaluation latency and rates for allowed, denied, and unavailable profile checks. Its duration excludes grant and decision persistence.

From `threadify-go`, point `THREADIFY_TEST_DATABASE_URL` at a disposable PostgreSQL database and run the following checks.

```sh
go test -count=1 ./internal/service ./internal/repository/postgres
go test ./internal/service -run '^$' -bench '^BenchmarkProfileCanPostgres$' -benchtime=100x
```

The benchmark includes fresh grants and evidence writes. It compares a plain check with customers having 10 and 10,000 matching refunds among 20,000 historical steps.
