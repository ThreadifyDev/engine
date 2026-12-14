# Code Entity Profiles (`@threadify/profiles`) — Architecture & Implementation Plan

## 1. Goals

Move Entity Profile definitions (identity `refs`, custom metrics, and Overview layout) into versioned TypeScript code that lives in the customer's repo, mirroring code rulebooks (`threadify-go/docs/CODE_RULEBOOKS.md`):

- **Separate lightweight authoring package (`@threadify/profiles`)**: shipped inside the Engine alongside (not merged into) `@threadify/rules`, and completely disjoint from the npm capture SDK (`@threadify/sdk`).
- **Auto-installed editor types**: `threadify profile init` (and any connected `threadify profile` command) automatically installs `.threadify/profiles.d.ts` and `threadify/profiles/tsconfig.json` when missing. `threadify profile setup` remains optional for explicit refreshes.
- **Typed Query Builder → safe Query AST → parameterized Postgres SQL**: users write expressive metrics in TypeScript (boolean logic, JSONB `step.context` / `substep.payload` fields, percentiles, conditional rates, rule-level violation breakdowns, top-N limits) compiled safely in Go with mandatory entity (`@ref_value`, `@ref_keys`), team (`@team_ids`), and time-window (`@start_time`, `@end_time`) scoping plus `EXPLAIN` validation.
- **Backtest before going public (`threadify profile test`)**: run unsynced `.profile.ts` code read-only against historical threads/entities in the Engine, inspecting matched entities, computed metrics, live-vs-candidate deltas, and compiled SQL before syncing or publishing.
- **Draft → Live lifecycle**: `threadify profile sync` creates a `draft` version by default (invisible to the archiver until published). `--publish` or `threadify profile publish` atomically promotes a version to `live`, updating `entity_profile_type`, `entity_profile_type_metrics`, and `view_definition`/`view_requests` in one transaction.

---

## 2. Module & Package Isolation (Zero Clash with `@threadify/sdk` or `@threadify/rules`)

| Package | Where it lives | How it's resolved |
|---|---|---|
| `@threadify/sdk` | npm (`node_modules/@threadify/sdk`) | App runtime code (`src/**`) |
| `@threadify/rules` | Engine embedded (`threadify-go/pkg/rulebook/rules.d.ts`) → `.threadify/rules.d.ts` | `threadify/rulebooks/tsconfig.json` |
| `@threadify/profiles` | Engine embedded (`threadify-go/pkg/profiledef/profiles.d.ts`) → `.threadify/profiles.d.ts` | `threadify/profiles/tsconfig.json` |

Rules enforced to prevent collisions:
1. Every TypeScript declaration in `profiles.d.ts` lives strictly inside `declare module "@threadify/profiles" { ... }` (zero global declarations).
2. `threadify/profiles/tsconfig.json` includes only `../../.threadify/profiles.d.ts` and `./**/*.profile.ts`, and is only created in a folder that contains no non-profile `.ts`/`.js` app code.
3. CLI `esbuild` marks `External: ["@threadify/profiles"]` and explicitly rejects imports of `@threadify/sdk` or `@threadify/rules` inside `.profile.ts` with a clear error message.

---

## 3. Canonical Rulebooks Between Slices

### 3.1 TypeScript Authoring API (`@threadify/profiles`)

```ts
import { profile, query, agg, col, and, or, not, view } from "@threadify/profiles";

const dailyRefundVolume = query
  .steps("issue_refund")
  .where(and(col.status.eq("success"), col.context("currency").eq("USD")))
  .select({
    period: col.thread.createdAt.bucket("day"),
    value: agg.sum(col.contextNumber("amount")),
  })
  .groupBy("period")
  .orderBy("period", "asc");

export default profile("customers", {
  name: "Customers",
  description: "Customer delivery and refund health",
  refs: ["customer_id", "crm_contact_id"],
  metrics: {
    daily_refund_volume: {
      label: "Daily refund volume (USD)",
      unit: "USD",
      query: dailyRefundVolume,
    },
  },
  overview: view({
    title: "Customer Overview",
    range: "30d",
    columns: 2,
    blocks: [
      { source: "totalDeliveries", title: "Total deliveries" },
      { metric: "daily_refund_volume", display: "line" },
      { source: "details", title: "Profile details" },
    ],
  }),
});
```

### 3.2 Canonical Query AST JSON Schema (Shared by Slice 1 & Slice 2)

```json
{
  "version": 1,
  "from": "threads | steps | violations | substeps",
  "stepName": "optional string (for from=steps or substeps)",
  "substepName": "optional string (for from=substeps)",
  "where": {
    "op": "and | or | not | eq | neq | in | gt | gte | lt | lte | isNull | isNotNull | contains | hasTag | hasStep | hasViolation",
    "children": [],
    "expr": { "$expr": "..." },
    "value": "any scalar or scalar array",
    "tag": "string (for hasTag)",
    "step": "string (for hasStep)",
    "status": "optional string (for hasStep)",
    "severity": "optional string (for hasViolation)"
  },
  "select": [
    {
      "alias": "period | label | value | <safe_ident>",
      "expr": {
        "kind": "col | context | payload | bucket | agg | lit | arith",
        "name": "column name (for kind=col)",
        "path": ["nested", "keys"],
        "cast": "text | number | bool",
        "granularity": "hour | day | week | month",
        "arg": { "$expr": "..." },
        "fn": "count | countDistinct | sum | avg | min | max | rate | percentile",
        "predicate": { "$pred": "..." },
        "percentile": 0.95,
        "op": "add | sub | mul | div | round",
        "left": { "$expr": "..." },
        "right": { "$expr": "..." },
        "precision": 2,
        "value": "scalar (for kind=lit)"
      }
    }
  ],
  "groupBy": ["alias_or_col"],
  "having": { "$pred": "..." },
  "orderBy": [{ "field": "alias_or_col", "dir": "asc | desc" }],
  "limit": 100
}
```

#### Allowed Columns per `from` Root

- **`threads`** (`threads t`):
  - `id`, `rulebook`, `rulebookVersion`, `status`, `owner`, `createdAt`, `completedAt`, `durationMs`
- **`steps`** (`thread_step_states s JOIN threads t ON s.thread_id = t.id`):
  - `id`, `threadId`, `stepName`, `status`, `retries`, `actor`, `service`, `startedAt`, `finishedAt`, `durationMs`, `firstSeenAt`, `lastUpdatedAt`
  - Thread columns via `thread.id`, `thread.rulebook`, `thread.rulebookVersion`, `thread.status`, `thread.owner`, `thread.createdAt`, `thread.completedAt`, `thread.durationMs`
  - JSONB context via `kind: "context"`, `path: [...]`, `cast: "text" | "number" | "bool"` (reads `s.latest_context`)
- **`violations`** (`thread_notifications v JOIN threads t ON v.thread_id = t.id` with `v.notification_type = 'rule.violated'`):
  - `id`, `threadId`, `stepId`, `stepName`, `severity`, `violationType`, `rule` (`v.details->>'rule'`), `rulebook` (`v.details->>'rulebook'`), `timestamp`
  - Thread columns via `thread.*`
- **`substeps`** (`step_substeps ss JOIN thread_step_states s ON ss.step_id = s.id JOIN threads t ON ss.thread_id = t.id`):
  - `id`, `threadId`, `stepId`, `name`, `status`, `recordedAt`
  - Step columns via `step.*` and thread columns via `thread.*`
  - JSONB payload via `kind: "payload"`, `path: [...]`, `cast: "text" | "number" | "bool"` (reads `ss.payload`)

#### Mandatory SQL Compilation Guarantees (`shared/metricbuilder`)

1. Always injects:
   - `EXISTS (SELECT 1 FROM thread_refs tr WHERE tr.thread_id = t.id AND tr.ref_value = @ref_value AND tr.ref_key = ANY(@ref_keys))`
   - `EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))`
   - `t.created_at >= @start_time AND t.created_at <= @end_time`
2. All user literals bind as named args (`@p1`, `@p2`, ...) returned in `CompiledQuery.Params` (never interpolated).
3. Safe JSONB numeric/bool casting:
   - `number`: `CASE WHEN (col #>> @pN) ~ '^-?[0-9]+(\.[0-9]+)?$' THEN (col #>> @pN)::numeric END`
   - `bool`: `CASE WHEN LOWER(col #>> @pN) IN ('true','false') THEN (col #>> @pN)::boolean END`
4. Bounds: max AST depth 8, max predicates 32, max select fields 10, max JSONB path depth 6, `limit` clamped to `1..1000`, `percentile` strictly in `(0, 1)`.
5. Optional `PrivateKeys` check rejects any `context`/`payload` path referencing a private key.

### 3.3 Profile Manifest JSON (Emitted by `pkg/profiledef.Compile`)

```json
{
  "slug": "customers",
  "name": "Customers",
  "description": "Customer delivery and refund health",
  "refs": ["customer_id", "crm_contact_id"],
  "metrics": [
    {
      "key": "daily_refund_volume",
      "label": "Daily refund volume (USD)",
      "unit": "USD",
      "query": { "...QueryAST..." }
    }
  ],
  "overview": {
    "schemaVersion": 1,
    "title": "Customer Overview",
    "description": "",
    "range": "30d",
    "columns": 2,
    "blocks": [
      { "id": "totalDeliveries", "source": "totalDeliveries", "title": "Total deliveries" },
      { "id": "metric_daily_refund_volume", "source": "configuredMetric", "metricKey": "daily_refund_volume", "title": "Daily refund volume (USD)", "display": "line" }
    ]
  }
}
```

### 3.4 Engine REST & GraphQL API Contract (Shared by Slice 3 & Slice 4)

#### GraphQL Queries (Reads & Read-Only Backtest)

- `profilesSdk: ProfilesSdk!` → `{ etag: String!, types: String! }`
- `profileDefinitions(search: String, team: String, limit: Int, offset: Int): ProfileDefinitionList!`
  - `items`: `[{ id, slug, name, description, refs, status, latestVersion, liveVersion, team { id name slug }, createdAt, updatedAt }]`, `totalCount`
- `profileDefinition(slug: String!, version: Int, status: String): ProfileDefinitionWithVersion!`
  - `profile`: `ProfileDefinition!`, `version`: `ProfileDefinitionVersion!` (`id`, `slug`, `version`, `status`, `origin`, `gitCommit`, `source`, `compiled`, `contentHash`, `refs`, `metrics` `[{ key, label, unit, queryAst }]`, `overview`, `createdAt`, `createdBy`, `publishedAt`, `publishedBy`)
- `profileVersions(slug: String!): ProfileDefinitionWithVersions!`
- `profileTest(input: ProfileTestInput!): ProfileBacktest!`
  - `ProfileTestInput`: `{ compiled: String!, source: String, refValue: String, range: String, limit: Int, includeSql: Boolean }`
  - `ProfileBacktest`:
    - `slug`, `name`, `refs`, `range`, `liveVersion`
    - `entitiesMatched` (total distinct entity ref values matching `refs` in team-scoped threads)
    - `existingProfiles` (already materialized in `entity_profile`)
    - `wouldCreateProfiles` (net-new profiles that would materialize once published)
    - `metrics`: `[{ key, label, unit, sql, explainOk, explainError }]`
    - `entities`: `[{ refValue, profileId, existsInLive, name, metrics: [{ key, label, value, liveValue, changed, error }] }]`
    - `overviewValid: Boolean!`, `warnings: [String!]!`

#### REST Endpoints (Writes)

- `POST /v1/profiles/sync` (RBAC: `entity_profile_type.update`):
  - Request: `{ source, compiled, baseVersion?, publish?, force?, team?, origin?, gitCommit? }`
  - Response `200`/`201`: `{ profile: {...}, version: {...}, created: bool, unchanged: bool }`
  - Conflict `409`: `{ message, expectedBaseVersion, remoteLatestVersion, remoteLiveVersion, remoteSource, remoteContentHash, remoteStatus, remoteOrigin, remoteCreatedBy, remoteGitCommit }`
- `POST /v1/profiles/:slug/versions/:version/status` (RBAC: `entity_profile_type.update`):
  - Request: `{ status: "live" | "archived" }`
  - Response `200`: `{ profile: {...}, version: {...} }`

### 3.5 CLI Commands (`threadify profile ...`)

- `threadify profile init <slug> [--dir threadify/profiles] [--json]` — creates local `<slug>.profile.ts` scaffold and auto-installs `.threadify/profiles.d.ts` + `tsconfig.json` when connected (gracefully defers if offline).
- `threadify profile setup [--dir .] [--json]` — optional explicit refresh of `.threadify/profiles.d.ts` and `tsconfig.json`.
- `threadify profile pull [slug] [--version N] [--dir threadify/profiles] [--force] [--json]` — downloads the selected version’s synced TypeScript source to `<slug>.profile.ts` and updates `.threadify/profiles.lock.json`.
- `threadify profile diff [file | slug@v1 slug@v2] [--against N] [--json]` — unified diff + refs/metrics/overview change summary.
- `threadify profile test <file> [--ref VALUE] [--range 7d|30d|90d] [--limit 5] [--show-sql] [--json]` — backtests unsynced `.profile.ts` on real entities before publishing.
- `threadify profile sync [file | folder] [--team SLUG] [--publish] [--yes] [--force] [--json]` — syncs one file or `threadify/profiles` folder as draft by default (or `--publish` to go live).
- `threadify profile publish <slug> --version N [--json]` — promotes an existing draft/replaced version to `live`.

---

## 4. Implementation Slices

1. **Slice 1 — Query AST & SQL Compiler (`threadify-go/shared`)**: `shared/metricbuilder/query_ast.go`, `query_ast_test.go`, additive fields on `shared/domain/entity_profile.go`.
2. **Slice 2 — Profiles QuickJS SDK & Compiler (`threadify-go/pkg/profiledef`)**: `profiles.d.ts`, `sdk.js`, `profiledef.go`, `profiledef_test.go`.
3. **Slice 3 — Engine DB, Sync/Publish Service, Backtest, REST & GraphQL (`threadify-go`)**: schema definitions in `shared/database/entity_profile_type.go` and `internal/database/postgres.go`, archiver live-only filter, `internal/service/profile_code_api.go`, `internal/handlers/profile_code.go`, GraphQL schema + `gqlgen` + `internal/graphql/profile_reads.go`, wiring in `internal/app/app.go`, tests.
4. **Slice 4 — CLI `threadify profile` (`threadify-cli`)**: `profile_compile.go`, `profile_setup.go`, `profile_init.go`, `profile_lock.go`, `profile_graphql.go`, `profile_diff.go`, `profile_sync_folder.go`, `profile.go`, wiring in `cli.go`, unit tests.

