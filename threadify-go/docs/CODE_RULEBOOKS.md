# Code rulebooks

Rulebooks are moving from Gherkin contracts to TypeScript code. Teams write a
rulebook with the rules SDK (`@threadify/rules`), keep it in their repo, and
ship it with `threadify rule sync`. The Engine runs it in a sandbox and turns
its results into the same verdicts as today (`rule.passed`, `rule.violated`
and `can` decisions).

Code rulebooks are now the default path. The Gherkin checks are disconnected
but their code is kept, and `rules.engine: gherkin` switches back to them.

## What a rulebook looks like

```ts
import { rulebook, buildRule } from "@threadify/rules";

export default rulebook("refunds", [
  buildRule("Refund no more than paid", {
    on: "issue_refund",            // runs when this step lands
    severity: "critical",
    check({ thread, step, violate }) {
      const paid = Number(thread.step("take_payment")?.context.amount ?? 0);
      if (Number(step.context.amount) > paid) violate(`Refund is more than the ${paid} paid`);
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

A rule runs `on` a step landing or a thread event (`"$thread.completed"`,
`"$thread.cancelled"`, or `"$thread.*"` for either), `before` a step runs, or
`after` a delay. Names in `on` starting with `$` are always events, never
steps (the `$` keeps them apart from step names); an unknown one fails at compile. Versions stored before thread events existed
still say `atThreadEnd: true`; the SDK reads that as `on: "$thread.*"`.
A check can `violate(message, { severity, evidence })`; a `before` rule can
also `deny(message)`. A check that does neither passes.

The CLI compiles the TypeScript to CommonJS JavaScript (for example with
esbuild, `--bundle --format=cjs --external:@threadify/rules`). The Engine only ever
receives and runs JavaScript.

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

## Choosing the engine

```yaml
rules:
  engine: code     # default for loaded configs; "gherkin" reconnects the old checks
```

A `Config` built in code (as in tests) has an empty value and keeps the
Gherkin checks, so existing tests still cover the old path.

## How code rulebooks are connected

| Moment | What happens | Where |
| --- | --- | --- |
| Upload | `POST /contracts` with the compiled JavaScript as `source` creates a rulebook; `PUT /contracts/:id` adds the next version. Code is compiled in the sandbox first, so a broken rulebook is rejected. The rulebook's name must match the contract's | `ContractService.createCodeRulebook`, `updateCodeRulebook` |
| Storage | A contract version holds the JavaScript in `content` and `source`, and `graph` holds `{"format":"code", ...}` with the rule list. Version DTOs report `sourceFormat: "code"` | `contract_code_rulebooks.go`, `mapper/contract.go` |
| Thread start | The contract name resolves to a code rulebook and the version is pinned. A Gherkin-only version is rejected with a clear message | `ThreadService.startThread` |
| Step lands | The Gherkin checks (entry points, owner role, step context) are skipped. `on` rules run, and their failures become the step's violations. The existing step-state script still records the step, with an open contract (no transitions, prerequisites, terminal steps or retry limits), so history, snapshots, `waitFor` results and notifications work as before | `NotificationService.PerformCodeRulebookValidation` |
| `can` | `before` rules run with the request's `context` as the step's context. `deny` makes the decision `denied` with the rule's message; a rule that can't run makes it `unavailable`; otherwise the step is reserved for the invocation | `ThreadService.handleCodeCan` |
| Thread ends | Rules `on` `"$thread." + status` or `"$thread.*"` run and publish `rule.violated` per failing rule, or one `rule.passed`. Threads linked to a rulebook can be completed manually, since rulebooks have no terminal steps | `ThreadService.publishThreadEndVerdicts`, `EndThread` |
| Editor types | `GET /rules/sdk` (under the API group, contract read permission) returns `rules.d.ts`; the ETag changes when the SDK does | `handlers.RulesSDKTypes` |

Verdicts use the same notification shapes as before: violation type
`rule_violated` (or `rule_error` when a check couldn't run), the rule's
severity and message, and `details` with `rule`, `rulebook`, `outcome` and
any `evidence`. As with Gherkin, a `critical` violation stops the step
counting as a success in the engine's step history.

### What rules see

Rules get every step of the thread from a step log kept for rulebooks:
`thread:<id>:rule_steps` in Valkey, oldest first, capped at 2,000 steps, and
expiring with the thread's own keys (`RuleStepRepository`). Each step has its
name, status, context (typed the same way as elsewhere in the engine), actor,
service, finish time and retry count. The legacy step state only keeps
successful steps and the latest context per step name, which isn't enough for
rules.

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

## Rulebook APIs and CLI (`threadify rule`)

The CLI, the dashboard and the agent use the same APIs: every read is a GraphQL
query (`POST /graphql`) and every write is a REST call. Both need the same
permission: `contract.read.*` for reads, `contract.update.*` for writes.

**Reads (GraphQL).** None of these save anything.

| Query | Purpose |
| --- | --- |
| `rulesSdk { etag types }` | The `@threadify/rules` TypeScript definitions (`rules.d.ts`) that ship with this Engine |
| `rulebooks(search, limit, offset)` | Company rulebooks with `latestVersion` and `liveVersion` (limit defaults to 50, at most 200) |
| `rulebook(id \| name, version, status)` | One version, by id or name: `version`, or `status: "live"`, otherwise the latest. Includes the TypeScript `source`, the `compiled` CommonJS, `rules`, `imports`, status, origin, `gitCommit`, who uploaded and published it, and the rulebook's `reach` |
| `rulebookVersions(id \| name)` | Every version newest-first, with the rulebook's `reach` |
| `rulebookReach(name)` | Importers (`followingLatest` and `pinned`) of a shared rulebook |
| `rulebookTest(input)` | Backtest unsynced compiled JS (plus local import `overrides`) on recorded threads selected by contract, refs, step, tag, status and date range (`since`/`until` as RFC 3339 strings) |
| `rulebookResults(name, version, days)` | What one version caught on real threads over the last `days` (default 30, up to 365): threads checked, split into broke a rule, finished clean and still running, plus how many ended failed; rules broken most; the 20 latest violations with thread IDs. Without `version`: the live version, otherwise the latest |
| `rulebookPaths(selectors, thresholds)` | Map the paths a set of finished threads took (same selectors as `rulebookTest`) and score each as `right`, `wrong` or `unsure`, with reasons. Needs at least `thresholds.minThreads` finished threads (default 20) |
| `rulebookDraft(input)` | Draft a rulebook (TypeScript `source` and CommonJS `compiled`) from the paths that are right, after every unsure path is decided in `decisions` (`[{pathId, decision}]`), and backtest it on the same threads. Save it with `/sync` and `origin: "generated"` |

**Writes (REST).**

| Endpoint | Purpose |
| --- | --- |
| `POST /v1/rulebooks/sync` | Compile-check and upload TS `source` + compiled JS as a `draft` by default (`publish: true` goes `live`), with optimistic `baseVersion` conflict detection (`409`) |
| `POST /v1/rulebooks/:name/versions/:version/status` | Transition version status (`draft` → `testing` → `live` → `archived`). Publishing marks the previous live version `replaced`, which can go live again to roll back; the live version can't be archived |
| `DELETE /v1/contracts/:id` | Delete a rulebook |
| `DELETE /v1/contracts/:id/versions/:version` | Delete one version |

The CLI (`threadify`, with `threadify-cli` symlinked) embeds `esbuild` in-process
(no Node.js required) and provides:
- `threadify rule setup` — downloads `.threadify/rules.d.ts` and starter `.threadify/tsconfig.json`
- `threadify rule pull [name] [--version N]` — downloads `.rulebook.ts` files and updates `.threadify/rulebooks.lock.json`
- `threadify rule diff [file | name@v1 name@v2] [--against N]` — git-style unified diff plus rule/import summary
- `threadify rule test <file> [selectors...] [--fail-on new-violations>0]` — backtests unsynced code (auto-detecting local sibling import overrides)
- `threadify rule sync [file | folder] [--publish] [--y] [--force]` — syncs as draft by default, warns on shared reach before publish; a folder (default `threadify/rulebooks`) previews every changed rulebook and its new version, then asks onceing, catches remote conflicts

## Not done yet

- **Private properties.** The runtime can hide private values in verdicts
  (`Input.PrivateKeys`), but the Engine has no private-property marker to pass
  in yet.
- **Gherkin-only features with no code equivalent yet:** step timeouts and
  maximum thread duration, contract parties and role checks, and trace input
  classification. These are off while code rulebooks are on.
- **Dashboard:** contract views show code rulebooks without a graph; the
  read-only code view, version dropdown, Imports tab, and plain-English
  explanation come with the rulebook page.

## Tests

- `pkg/rulebook`: verdicts, triggers, sandbox, limits, isolation, private
  values, concurrency, and a benchmark.
- `internal/service/code_rulebooks_test.go`: version resolution and caching,
  step history and retries, `before` and thread-end decisions, verdict
  mapping, the open step-state call, and uploads.
- `internal/config/rules_test.go`: the engine setting.
