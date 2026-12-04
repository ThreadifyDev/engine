# Workflow Rulebooks (Contracts)

Rulebooks define runtime checks, pre-action gates (`before`), step validations (`on`), and end-of-thread invariants (`on: "$thread.completed"`, `"$thread.cancelled"` or `"$thread.*"`) using TypeScript (`@threadify/rules`).

## Example

```ts
import { rulebook, buildRule } from "@threadify/rules";

export default rulebook("payment_flow", [
  buildRule("Require payment_id on request", {
    description: "Every payment request must include payment_id and positive amount.",
    on: "requested",
    severity: "critical",
    check({ step, violate }) {
      if (!step.context.payment_id) violate("payment_id is required");
      if (!(Number(step.context.amount) > 0)) violate("amount must be greater than 0");
    },
  }),
  buildRule("Settle only after request", {
    before: "settled",
    check({ thread, deny }) {
      if (!thread.succeeded("requested")) deny("requested must succeed before settled");
    },
  }),
]);
```

## Sync and publish

- `POST /v1/rulebooks/sync` uploads a compiled rulebook and TypeScript source as a new draft version (used by `threadify rule sync`).
- `POST /v1/rulebooks/{name}/versions/{version}/status` promotes a version to `testing`, `live`, or `archived`.
- Reads are GraphQL queries shared by the CLI, the dashboard and the agent: `rulebook(id | name, version, status)` returns the TypeScript source, compiled code and rules; `rulebooks`, `rulebookVersions`, `rulebookReach`, `rulebookTest` and `rulesSdk` cover the rest (see `threadify-go/docs/CODE_RULEBOOKS.md`).
