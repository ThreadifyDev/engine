# Workflow Rulebooks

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
      if (!step?.context.payment_id) violate("payment_id is required");
      if (!(Number(step?.context.amount) > 0)) violate("amount must be greater than 0");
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

Use `ctx.triggerStep(name, input)` in an `on` or `after` rule to queue work.
Register [a trigger-only step](../documentation/core-concepts/jobs/triggered-steps.mdx) on the service’s shared SDK connection, or publish a [hosted job](../documentation/core-concepts/hosted-jobs.mdx). The rule uses the same name in either case. React to the final outcome in `$job.completed` or `$job.failed` rules.

## Sync and publish

- `POST /v1/rulebooks/sync` uploads a compiled rulebook and TypeScript source as a new draft version (used by `threadify rule sync`).
- `POST /v1/rulebooks/{name}/versions/{version}/status` promotes a version to `testing`, `live`, or `archived`.
- Reads are GraphQL queries shared by the CLI, the dashboard and the agent: `rulebook(id | name, version, status)` returns the TypeScript source, compiled code, rules, sharing state (owner/admin), deprecation notice, and deprecated/unshared import references; `rulebooks`, `rulebookVersions`, `rulebookReach`, `rulebookSharingImpact`, `rulebookTest` and `rulesSdk` cover the rest.

## Sharing, deprecation, and deleting

Teams can share a rulebook so other teams can import it. Sharing is for **imports only** — it never grants access to threads and never changes who acts.

- **Sharing modes** (`PUT /v1/rulebooks/{name}/sharing` or `threadify rule share <name> --private | --teams a,b | --engine`):
  - `private` (default): only the owning team can read and import it.
  - `teams`: shared with specific teams in the company (settable by the owning team or an admin).
  - `engine`: shared with every team in the company (admins only).
- **Import checks** run edge-by-edge (including transitive imports) against each importing rulebook's owning team at sync, publish, status transition to `live`, and thread start. Admins do not bypass the sharing check.
- **Unsharing / narrowing** is a hard cut-off for new work: new threads under rulebooks that import it are refused at start, and those rulebooks cannot sync or publish until the import is removed. Already-running threads finish cleanly.
- **Deprecation** (`PUT /v1/rulebooks/{name}/deprecation` / `DELETE /v1/rulebooks/{name}/deprecation` or `threadify rule deprecate <name> --message "..." [--date YYYY-MM-DD]` / `--remove`) is notice-only: it surfaces warnings in the dashboard, GraphQL, `rule sync`, and `rule test` without blocking traffic. Pass `--fail-on deprecated-imports` in CI to exit non-zero when a rulebook imports a deprecated dependency.
- **Delete guard:** deleting a rulebook (`DELETE /v1/rulebooks/{id}` or `threadify rule delete <name>`) or a version pinned/followed by an active (`live`, `testing`, or `draft`) importer returns `409` with `{ "error": "rulebook_has_importers", "importers": [...] }`. Remove the active imports first.
