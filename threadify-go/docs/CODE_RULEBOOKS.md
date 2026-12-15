# TypeScript rulebooks

Write a `.rulebook.ts` file with `@threadify/rules`, keep it in your repo,
and upload it with `threadify rule sync`. The CLI compiles the TypeScript
to JavaScript. The Engine runs the compiled rules in a sandbox to evaluate
steps, decide whether work can proceed, and respond to thread events.

## What a rulebook looks like

```ts
import { rulebook, buildRule } from "@threadify/rules";

export default rulebook("refunds", [
  buildRule("Refund no more than paid", {
    on: "issue_refund",            // runs when this step lands
    severity: "critical",
    check({ thread, step, violate }) {
      const paid = Number(thread.step("take_payment")?.context.amount ?? 0);
      if (Number(step?.context.amount) > paid) violate(`Refund is more than the ${paid} paid`);
    },
  }),
  buildRule("Ship only after payment", {
    before: "ship_order",          // answers can before the step runs
    check({ thread, deny }) {
      if (!thread.succeeded("authorize_payment")) deny("Payment not authorised yet");
    },
  }),
]);
```

Use `on` for a step, a thread event or a run outcome, `before` for a permission
check, and `after` for a timer. A rule can call `ctx.triggerStep(name, input)`
to queue a registered trigger-only SDK step or a hosted job. A `before` rule
cannot queue work. Inspect `ctx.job` in `$job.completed` or `$job.failed`
rules to react to the final result. See the [rule reference](../../documentation/core-concepts/rulebook-rules.mdx).

Names beginning with `$` identify events. Use `on: "$thread.*"` to run a
check whenever a thread ends, or `on: "$thread.completed"` to run it only
when the thread completes.

A check can `violate(message, { severity, evidence })`; a `before` rule can
also `deny(message)`. A check that does neither passes.

The CLI bundles the JavaScript as CommonJS with esbuild and leaves
`@threadify/rules` external. The Engine supplies that module in the sandbox.

## Tracking dependencies in a check

Use `require` when you want a lookup to appear in **Previous Steps**.
Its methods return booleans. Write the decision in JavaScript.

```ts
buildRule("Checkout approval", {
  before: "Approve order",
  on: "Approve order",
  check({ require, trigger, deny, violate }) {
    const ready = require.succeeded("Reserve stock") &&
      (require.succeeded("Card payment") || require.succeeded("Cash payment"));

    if (!ready) {
      if (trigger === "before") deny("Stock and payment needed");
      else violate("Order approved without stock or payment");
    }
  },
});
```

- `require.has(name)` returns true for any recorded status, including a failure.
- `require.succeeded(name)` returns true when the latest report has status `success`.
- `thread.has(name)` and `thread.succeeded(name)` return the same booleans without
  adding dependencies.

Only evaluated calls are recorded. If the card succeeds, JavaScript skips the
cash lookup. If it fails and cash succeeds, both payments appear and the rule
passes. A missing report returns false and has no link. Repeating a lookup
keeps its first recorded occurrence for that predicate, including the one
evaluated when [thread.can](WAIT_FOR.md) granted permission.

For checks like the one above, **Previous Steps** shows **All of** for `&&`
and **Any of** for `||`. A skipped alternative appears as **Skipped** with
no link. A failed card still links to its report when cash satisfies the group.

The engine parses the compiled check with `tdewolff/parse` to identify
triggers, next targets, thread lookups and dependency groups. It groups
literal `require` calls when a negated condition guards a denial or violation
and the observed calls match JavaScript's evaluation order. Dynamic names,
ambiguous expressions and older records keep the flat list. JavaScript
continues to decide the outcome.

**Migration** — A standalone `require.succeeded("Payment")` records a lookup
without enforcing a decision. To block work, call `deny` in a `before` check
and ask for permission before starting. To flag a reported step, call
`violate` in an `on` check. Return early to skip any later actions.

Try the [card and cash checkout demo](../../examples/checkout-sequence/README.md).

## The runtime: `pkg/rulebook`

| File | What it does |
| --- | --- |
| `rulebook.go` | `Compile` checks code and prepares it; `(*Rulebook).Evaluate` judges a thread |
| `sdk.js` | The rules SDK and evaluator, run inside the sandbox before the rulebook code |
| `rules.d.ts` | TypeScript types the CLI downloads for editor autocomplete (`TypeDefinitions()`) |
| `rulebook_test.go` | Verdicts, triggers, sandbox, limits, isolation, private values |

```go
rb, err := rulebook.Compile(jsCode, rulebook.DefaultLimits) // errors wrap ErrInvalidRulebook
res, err := rb.Evaluate(ctx, rulebook.Input{
	Trigger: rulebook.TriggerStep, // or TriggerBefore, TriggerThreadEnd
	Step:    &landedStep,
	Thread:  threadWithStepsOldestFirst,
	PrivateKeys: []string{"card_number"},
})
// res.Verdicts: one per matching rule (passed, violated, denied or error)
// res.Decision: allow, deny or error, for TriggerBefore only
```

### Why QuickJS

We compared goja and QuickJS (`modernc.org/quickjs`, pure Go, no cgo):

| | goja | QuickJS |
| --- | --- | --- |
| Binary size added | 8.7 MB | 3.7 MB |
| Fresh VM, load, evaluate | 0.22 ms | 0.56 ms |
| Evaluate in a loaded VM | 28 µs | 25 µs |
| Time limit | yes | yes |
| Memory limit | no | yes |

QuickJS is lighter and can cap memory, which goja can't. It builds with
`CGO_ENABLED=0` for every release target (macOS arm64, Linux amd64 and arm64,
Windows amd64).

### The sandbox

- **Nothing outside the rulebook.** A fresh QuickJS VM has only standard
  JavaScript built-ins: no file system, environment, network, timers or
  console. `sdk.js` also removes `Atomics`, `SharedArrayBuffer`, `WeakRef` and
  `FinalizationRegistry`. The only import allowed is `@threadify/rules`.
- **Repeatable verdicts.** `Date.now()`, `new Date()` and `Math.random()` throw.
  Checks use step times (`step.at`) instead, and `new Date(value)` still works.
- **Fresh VM per evaluation.** Nothing carries over between threads. Thread
  data given to checks is frozen.
- **Limits.** Each rule gets 50 ms; the VM gets 32 MB of memory and a 512 KB
  stack (`DefaultLimits`). A rule that throws, runs too long or uses too much
  memory gets an `error` verdict, and the other rules still run.
- **Checks must be synchronous.** Returning a promise is an error.
- **Private values.** Checks can read private context values, but they're
  replaced with `[private]` in messages and evidence.

A full evaluation in a fresh VM takes about 0.57 ms (`BenchmarkEvaluate`).

## How the Engine evaluates rules

| Moment | What happens | Where |
| --- | --- | --- |
| Sync | The CLI sends the TypeScript source and compiled JavaScript to `POST /v1/rulebooks/sync`. The Engine validates the bundle in the sandbox before saving a version. | `RulebookAPIService.SyncRulebook` |
| Storage | Each version stores the authored `source`, compiled `content`, and rule metadata in `graph`. | `codeRulebookGraphJSON` |
| Thread start | The Engine resolves the rulebook and its imports and pins the version for the thread. | `ThreadService.startThread` |
| Step recorded | Matching `on` rules run. The Engine records the step and its verdicts for history, notifications and `waitFor`. | `NotificationService.PerformCodeRulebookValidation` |
| Permission check | `can` runs matching `before` rules with the request context. A denial includes the rule's message. If the checks pass, the Engine reserves the step for the invocation. | `ThreadService.handleCodeCan` |
| Thread end | Rules matching the final status or `"$thread.*"` run. | `ThreadService.publishThreadEndVerdicts` |
| Editor types | `threadify rule setup` downloads the TypeScript definitions from the Engine. | GraphQL `rulesSdk { etag types }` |

A finding has type `rule_violated` when a check reports a violation or
`rule_error` when a check cannot run. It includes the rule's severity,
message and details with `rule`, `rulebook`, `outcome` and any `evidence`.
A `critical` violation prevents the step from counting as a success.

### What rules see

Rules see the thread's most recent 2,000 steps in chronological order.
Each step includes its name, status, typed context, actor, service, finish
time and retry count. `LiveRuleStepRepository` reads this history from
PostgreSQL (`thread_live_steps`) and caches it in the Engine.

## Declarative imports

A rulebook can include other reusable rulebooks alongside its own rules using the
optional third argument to `rulebook(...)`:

```ts
export default rulebook(
  "refunds",
  [/* process-specific rules */],
  { imports: ["payments", "fraud@3"] }, // latest live by default, or pinned with @version
);
```

Imported rulebooks run in the same sandboxed evaluation pipeline and keep their
own `sourceRulebook` and `sourceVersion` attribution on verdicts. Circular
imports are rejected on sync and publish.

### Sharing, deprecation, and deletion guards

Rulebooks have a `sharing` visibility setting: `private` (default), `teams`
(shared with listed teams via `rulebook_shares`), or `engine` (every team in the
company; admin-only). Sharing is for **imports only** — recipient teams can read
the shared rulebook (code, versions, explanation) and run `rule test`, but
sharing never grants thread access and never changes who acts. If a shared rule
calls `ctx.triggerStep` for an owning-team job, that trigger is skipped
on an importer's thread because the owning team isn't on the thread.

- **Edge-by-edge sharing check:** Every import edge (including transitive ones)
  is checked against the importing rulebook's owning team on sync, publish,
  status transitions, backtests, and thread start (`WithCheckSharing()`). Admins
  do not bypass it. Per-step evaluation (`ForThread`) does not re-check sharing,
  so threads already running finish cleanly after an unshare.
- **Caching:** Sharing state is cached on `CodeRulebookService` alongside live
  versions and invalidated via `rulebookMutateNotifier` whenever sharing,
  ownership, or teams change.
- **Unsharing:** Blocks new threads (including OTel/Fused ingestion) and
  publishing/syncing while the import remains; active running threads finish.
- **Deprecation:** Owning teams or admins can mark a rulebook deprecated with a
  required message and optional `YYYY-MM-DD` date (`PUT`/`DELETE
  /v1/rulebooks/:name/deprecation`). Deprecation is notice-only — it surfaces in
  the dashboard, GraphQL, and CLI warnings (`--fail-on deprecated-imports` exits
  non-zero in CI).
- **Delete guard:** Deleting a rulebook or a referenced version fails with `409`
  (`rulebook_has_importers`) in the same transaction while any active importer
  version (`live`, `testing`, or `draft`) still imports it (`archived` and
  `replaced` versions do not block deletion).

## Rulebook APIs and CLI (`threadify rule`)

The CLI, the dashboard and the agent use the same APIs: every read is a GraphQL
query (`POST /graphql`) and every write is a REST call. Both need the same
permission: `rulebook.read.*` for reads, `rulebook.update.*` for writes.

**Reads (GraphQL).** None of these save anything.

| Query | Purpose |
| --- | --- |
| `rulesSdk { etag types }` | The `@threadify/rules` TypeScript definitions (`rules.d.ts`) that ship with this Engine |
| `rulebooks(search, limit, offset)` | Company rulebooks with `latestVersion` and `liveVersion` (limit defaults to 50, at most 200) |
| `rulebook(id \| name, version, status)` | One version, by id or name: `version`, or `status: "live"`, otherwise the latest. Includes the TypeScript `source`, the `compiled` CommonJS, `rules`, `imports`, status, origin, `gitCommit`, who uploaded and published it, `sharing`, `sharedWith`, `deprecation`, `deprecatedImports`, `unsharedImports`, and the rulebook's `reach` |
| `rulebookVersions(id \| name)` | Every version newest-first, with the rulebook's `reach` |
| `rulebookReach(name)` | Importers (`followingLatest` and `pinned`, with `team` visible to owning team and admins) of a shared rulebook |
| `rulebookSharingImpact(name, sharing, teams)` | Read-only preview of active importers (`live`, `testing`, `draft`) that would lose access under the proposed sharing setting |
| `rulebookTest(input)` | Backtest unsynced compiled JS (plus local import `overrides`) on recorded threads selected by rulebook, refs, step, tag, status and date range (`since`/`until` as RFC 3339 strings); includes `deprecatedImports` and `warnings` |
| `rulebookResults(name, version, days)` | What one version caught on real threads over the last `days` (default 30, up to 365): threads checked, split into broke a rule, finished clean and still running, plus how many ended failed; rules broken most; the 20 latest violations with thread IDs. Without `version`: the live version, otherwise the latest |
| `rulebookPaths(selectors, thresholds)` | Map the paths a set of finished threads took (same selectors as `rulebookTest`) and score each as `right`, `wrong` or `unsure`, with reasons. Needs at least `thresholds.minThreads` finished threads (default 20) |
| `rulebookDraft(input)` | Draft a rulebook (TypeScript `source` and CommonJS `compiled`) from the paths that are right, after every unsure path is decided in `decisions` (`[{pathId, decision}]`), and backtest it on the same threads. Save it with `/sync` and `origin: "generated"` |

**Writes (REST).**

| Endpoint | Purpose |
| --- | --- |
| `POST /v1/rulebooks/sync` | Compile-check and upload TS `source` + compiled JS as a `draft` by default (`publish: true` goes `live`), with optimistic `baseVersion` conflict detection (`409`) and `deprecatedImports` warnings |
| `POST /v1/rulebooks/:name/versions/:version/status` | Transition version status (`draft` → `testing` → `live` → `archived`). Publishing marks the previous live version `replaced`, which can go live again to roll back; the live version can't be archived |
| `PUT /v1/rulebooks/:name/sharing` | Update rulebook sharing (`private`, `teams` with team slugs/IDs, or admin-only `engine`) |
| `PUT /v1/rulebooks/:name/deprecation` | Mark a rulebook deprecated with a required `message` and optional `date` (`YYYY-MM-DD`) |
| `DELETE /v1/rulebooks/:name/deprecation` | Remove a rulebook's deprecation notice |
| `DELETE /v1/rulebooks/:id` | Delete a rulebook (returns `409 rulebook_has_importers` if active importers exist) |
| `DELETE /v1/rulebooks/:id/versions/:version` | Delete one version (returns `409 rulebook_has_importers` if pinned by an active importer or live while an active importer follows live) |

The CLI (`threadify`, with `threadify-cli` symlinked) embeds `esbuild` in-process
(no Node.js required) and provides:
- `threadify rule setup` — downloads `.threadify/rules.d.ts` and starter `.threadify/tsconfig.json`
- `threadify rule pull [name] [--version N]` — downloads `.rulebook.ts` files and updates `.threadify/rulebooks.lock.json`
- `threadify rule diff [file | name@v1 name@v2] [--against N]` — git-style unified diff plus rule/import summary
- `threadify rule test <file> [selectors...] [--fail-on new-violations>0] [--fail-on deprecated-imports]` — backtests unsynced code (auto-detecting local sibling import overrides) and warns on deprecated imports
- `threadify rule sync [file | folder] [--publish] [--y] [--force] [--fail-on deprecated-imports]` — syncs as draft by default, warns on shared reach and deprecated imports; a folder (default `threadify/rulebooks`) previews every changed rulebook and its new version, then asks once, catching remote conflicts
- `threadify rule share <name> --private | --teams <slug,...> | --engine [--yes]` — updates sharing visibility (previews affected active importers before narrowing/unsharing)
- `threadify rule deprecate <name> --message "..." [--date YYYY-MM-DD] | --remove` — marks or clears deprecation on a rulebook
- `threadify rule delete <name> [--version N] [--yes]` — deletes a rulebook or version and lists blocking active importers on `409`

## Not done yet

- **Private properties.** The runtime can hide private values in verdicts
  (`Input.PrivateKeys`), but the Engine has no private-property marker to pass
  in yet.

## Tests

- `pkg/rulebook`: verdicts, triggers, sandbox, limits, isolation, private
  values, concurrency, and a benchmark.
- `internal/service/code_rulebooks_test.go`: version resolution and caching,
  step history and retries, `before` and thread-end decisions, verdict
  mapping, step-state updates, and uploads.
- `internal/service/rulebook_sharing_test.go`: sharing matrix, admin no-bypass,
  transitive edges, unsharing and cache invalidation, running-thread completion,
  shared reads vs writes, delete guards, ingestion refusal, deprecation, and
  job trigger skipping on importer threads.
- `internal/handlers/rulebooks_test.go` and
  `internal/repository/postgres/rulebook_sharing_pg_test.go`: REST/GraphQL
  sharing & deprecation endpoints, `RulebookReadClause` vs `RulebookClause`,
  and PostgreSQL transactional delete guards.
- `internal/config/rules_test.go`: the engine setting.
