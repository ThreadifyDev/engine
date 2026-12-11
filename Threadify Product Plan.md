# Threadify product plan (Nov 2026)

The plan in priority order: what must come first, what's nice to have next, and what can come later as an improvement. The north star comes first, then the priority list, then the detail for each feature.

---

## North star: what must stay true

- **Category:** real-time process assurance: a process assurance harness for real-time work. Threadify is the referee for critical paths that cross services, agents, third-party APIs, partners and people, not only AI agents.
- **Promise:** catch the wrong step before your customer does.
- **Threadify judges, it doesn't fix.** It records steps, checks them against the rulebook for that process, and can stop a step before it runs (SDK `waitFor`). The team and their systems decide the fix.
- **Verdicts are the product.** Capture and connectors exist to feed and spread the verdicts. Comparisons: *Segment* (capture once, send anywhere) plus *Stripe Radar* (judge every event, stop the bad ones). Threadify must never become just a data pipe.
- **Threadify is infrastructure first.** Engineers write rulebooks as code and ship them from their repo. The dashboard is where people look at threads, verdicts and versions; it isn't the main place rules are built.
- **Many small rulebooks, not one big one.** Each process or type of thread gets its own small, manageable rulebook (contract), e.g. order fulfilment, refunds, onboarding. Each one keeps its steps and rules together. There are no separate "bindings" files that drift from the rules. Connector mappings only name steps and say which rulebook a thread follows; they never redefine rules.
- **Rulebooks are TypeScript code.** They're written with the rules SDK, a TypeScript-only package that ships inside the engine (it isn't published) and is separate from the capture SDKs. The engine runs them. Each rule sees the thread as it stands and can raise a violation or deny a step. One language keeps the engine to one built-in runtime.
- **Anyone can still read a rulebook.** Threadify explains a rulebook as plain Gherkin-style rules: the outline comes straight from the code, and AI describes what each check does, labelled as AI.
- **Rulebooks can import other rulebooks.** Shared rules are written once and reused, so each rulebook stays small. **Imports follow the latest published version by default; users can pin a version.**
- **Rulebooks live in the customer's repo.** `.rulebook.ts` files sit next to the code they judge. The CLI's `threadify rule` commands are the main way to compare (`rule diff`), test (`rule test`) and update (`rule sync`) them. The dashboard shows the same versions and results.
- **Test before it goes live.** Any rulebook, or any change to one, can be tested without affecting live verdicts, reactions or permission checks.
- **AI everywhere, but the engine decides.** AI explains, drafts, compares, summarises and suggests. Only the deterministic rules engine produces verdicts and permission decisions, and AI never publishes anything on its own. It runs on **Threadify AI** or the customer's own model (**BYOM**), and everything still works with AI switched off.
- **Capture from the outside where possible.** Connectors let teams thread processes without changing app code. The SDK stays the way to *gate* steps.
- **Default-safe with private data.** Private properties stay hidden, including from AI and exports, until redaction ships.
- **Honest about what's not shipped.** Timing rules are a future feature, shown as SOON.
- **After this plan:** entity profiles at scale. Users decide what matters and Threadify tracks it for every customer, account, partner or agent.

**Words to use:** process assurance, referee, catch, rulebook, verdict, thread.
**Words to avoid as the headline:** analytics or metrics platform, observability, testing, compliance. "Test" is fine inside the product, just not as the pitch.

---

## Priorities at a glance

### 1. Must come first (in this order)

| # | What | Why it's first |
|---|---|---|
| 1 | **Homepage and site** | The story everyone meets first. The design is ready. |
| 2 | **App navigation:** Threads · Rulebooks · Connectors · Settings | Every new feature needs a home. Low risk. |
| 3 | **Rulebook page:** opens on the latest version, version dropdown, Draft → Live, imports (latest or pinned, "used by N" before publishing, no circular imports) | Many small rulebooks with imports only works if versions and imports are visible and safe. |
| 4 | **Code rulebooks and the CLI:** TypeScript rulebooks written with the rules SDK (shipped with the engine, downloaded by the CLI) and run by the engine, kept in the repo, plus `threadify rule pull`, `rule diff` (git-style), `rule test` (backtest with thread selectors) and `rule sync` | Threadify is infrastructure: teams write rules where they write code, without the limits of Gherkin. Testing and comparing happen before anything goes live. Rule generation reuses the same backtest. |
| 5 | **AI layer:** model gateway (custom BYOM by default, including self-hosted and **mTLS** connections; Cloud-hosted instances pre-configured to point to Threadify's cloud gateway), **Settings → AI**, CLI `threadify ai`, **Test connection**, and guardrails | Threadify should be AI-powered from the start. Custom-by-default with mTLS matters early because many engines are self-hosted and enterprise gateways require client certificates. |
| 6 | **Generate rules from threads:** pick threads, map the paths, score them right, wrong or unsure, the user decides, draft plus backtest, save as draft, `rule pull` it into the repo | The core differentiator and the fastest way to a first rulebook. |
| 7 | **Webhook input connector:** map webhooks to new or existing threads | Capture without code changes. The simplest connector, and many systems already send webhooks. |

### 2. Nice to have (next)

- **CI integration:** a GitHub Action (and a generic CI recipe) that runs `threadify rule diff` and `threadify rule test` on every pull request touching a `.rulebook`, posts the result as a comment, and can fail the build.
- **Explain a rulebook:** a plain Gherkin-style version of any rulebook so anyone can read it. The outline comes straight from the code, and AI describes each check, labelled as AI. In the dashboard and as `threadify rule explain`.
- **Convert existing Gherkin contracts** to code rulebooks, with a backtest showing both give the same verdicts.
- **Dashboard views of test and compare:** the same backtest and comparison in the rulebook page, for people who don't use the CLI.
- **Shadow mode:** run a draft alongside live on incoming threads, with test verdicts that never affect anything live.
- **Postgres output connector:** threads and verdicts in the customer's own database, first step of the Segment side.
- **Database change connector:** Postgres changes (change capture, with polling as a fallback) mapped to threads.
- **AI across the product:**
  - `threadify rule diff --explain` (plain-English version comparison grounded in a backtest, CLI and dashboard)
  - why a step was rejected
  - test result summaries
  - one-line summaries in the version dropdown
  - suggested connector mappings
  - explanations of path scores
  - plain-English requests to the sidebar agent
- **AI on cloud model services:** Azure OpenAI, AWS Bedrock, Google Vertex.
- **Rule generation reuses existing rules:** imports a matching shared rulebook instead of copying the rule.
- **Shared rulebook publishing:** test results across every rulebook that imports it, shown before publishing.
- **Restore an old version** as a new draft.

### 3. Improvements (later)

- **More outputs:** ClickHouse and BigQuery, plus extra delivery options (schedules, backfill controls).
- **More inputs:** webhook presets for common providers, MySQL change capture.
- **Testing extras:**
  - a separate test subscription for trying reactions
  - how long shadow verdicts are kept
- **AI extras:** a different model per feature, and AI insights on profiles.
- **Unified mapping:** move OTel and browser mapping onto the same model as webhooks and databases.
- **Rule generation extras:** detect parallel steps as `Group` blocks, and suggest pulling a repeated rule out into a new shared rulebook.
- **Private data redaction:** drop, mask, hash or keep, per field, per destination and per AI provider.
- **Timing rules.**
- **Analytics destinations** (Mixpanel, Amplitude), and possibly powering connectors through Fused. Keep that internal and out of public docs.

Rulebook work (rows 3–6) and the webhook connector (row 7) don't depend on each other and can run in parallel.

---

## Detail: Must come first

### 1. Homepage and marketing site

**Goal:** replace the current threadify.dev homepage with the referee design. The live hero currently reads "A shared referee… Execution intelligence · Early access".

**Scope**
- Homepage plus product pages: Capture, Rules, React, Entity profiles, MCP & SDK.
- Nav: Product ▾ (Capture, Rules, React, Entity profiles) · Developers ▾ (MCP & SDK, Docs, Agent skills) · Pricing · Start free.
- Until the product pages ship, the Product menu links to the matching docs pages, so no link breaks.
- Mobile: burger menu, wrapped code blocks, stacked tables.
- Motion: scroll reveals, sticker hover and press, scoreboard ticker, ref chase. Must respect reduced-motion settings and fall back cleanly in Firefox.

**Before launch, confirm or replace**
- The copy for "generate rules from a thread" must match what actually ships.
- The Rules page should show many small rulebooks, one per process, and one shared rulebook imported by several others.
- Install commands (`npm`, `go get`, `pip`), the `subscribe()` signature, the n8n/Zapier hand-off, and "agents can ask what's allowed".
- Sample data: keep the "Sample data" labels or swap in real seed data.
- Docs, Get started and signup links. Badge copy is now "REAL-TIME PROCESS ASSURANCE".
- Open Graph images, page titles and meta descriptions per page.
- Check on real phones (Android Chrome, iOS Safari).

**As features ship, add them to the site**
- **Code rulebooks:** on the Rules page and the homepage rulebook section, show a short TypeScript rulebook next to its plain-English explanation, plus "Your rulebooks live in your repo" with a `threadify rule diff` / `rule test` / `rule sync` example. Until then the site keeps the Gherkin example, because that's what ships today.
- **AI and BYOM:** "See what changed, in plain English" and "Use our AI, or bring your own model."
- **Connectors:** "Connectors" in the Product menu, plus a homepage section: "Bring in webhooks and database changes. Send threads and verdicts to your warehouse."

**Done when:** the new homepage and all five product pages are live, mobile-checked, with every flagged claim confirmed or removed.

### 2. App navigation

**Primary nav:** Threads · Rulebooks · Connectors · Settings. The sidebar agent stays available everywhere.

| Item | What lives there | Moves from |
|---|---|---|
| **Threads** | Thread list and search (by rulebook, tag, ref, status, date), thread detail (steps, verdicts, evidence, integrity check) | Current threads views |
| **Rulebooks** | All rulebooks, grouped by process, each showing its status (Draft, Testing, Live). **Generate from threads** starts a new draft | Current contracts views |
| **Connectors** | **Inputs:** OpenTelemetry, Browser, Webhooks *(new)*, Databases *(next)*. **Outputs:** Postgres *(next)*, ClickHouse and BigQuery *(later)* | OTel trace ingestion rules (from Settings), Browser mapping rules (from dashboard) |
| **Settings** | Teams and roles, API keys and service accounts, **AI** *(new)*, Engine, Plan and billing | Teams and API keys move here |

**Principles**
- Old routes redirect, so existing links keep working.
- Empty states point to the next step:
  - no threads → Connectors
  - no rulebooks → Generate from threads, or `threadify rule sync` from your repo

**Done when:** all existing pages are reachable from the four items, old routes redirect, and the empty states are in place.

### 3. The rulebook page

- **Opens on the latest version.**
- **Version dropdown at the top** to switch versions. Each entry shows:
  - version number and status
  - who published it, and when
  - where it came from: the dashboard, or `rule sync` from the CLI (with the git commit when available)

  *(Next: a one-line AI summary of what changed.)*
- **Older versions are read-only.** *(Next: Compare with… and Restore as new draft in the dashboard.)*
- **Every version has its own link,** so a verdict can link to the exact version that judged it.
- **Tabs:** Rules (the code) · Results and violations · Imports. *(Next: the plain-English explanation in the Rules tab, and a Tests tab.)*
- **Lifecycle:** Draft → Testing → Live, plus Archived.
  - Every publish creates a new version.
  - A running thread keeps the version it started with.
- **Imports:**
  - Each rulebook shows what it imports (following latest or pinned) and which rulebooks import it.
  - Imported rules show in the editor read-only, with a link to where they come from.
  - Publishing a shared rulebook first shows its reach, e.g. "4 follow latest, 1 pinned to v3".
  - Circular imports are rejected with a clear message.
- **Read-only code:** the dashboard shows rulebook code read-only. Code is always edited in the repo and shipped with `rule sync`. Drafts from **Generate from threads** come into the repo with `rule pull`.

**Done when:** a rulebook opens on its latest version with a working dropdown and per-version links, moves through Draft → Live, and shows its imports both ways with reach shown before publishing.

### 4. Code rulebooks and the CLI

**User story:** "Our rulebooks live in our repo as code. I write a rule against the real thread data, see exactly what changed, test it against real threads, and ship it to Threadify when I'm happy, without leaving the terminal."

**The rules SDK**
- TypeScript only, and separate from the capture SDKs (Node, Go, Python), which don't change. One language means the engine needs only one built-in runtime.
- Not published to npm. It ships inside the engine, next to the interpreter that runs rules.
- The CLI downloads it from the engine into the project (e.g. `threadify rule setup`). That gives the IDE types and autocomplete, and lets the CLI compile and type-check rulebooks for `rule test` and `rule sync`.
- Because it comes from the engine the user talks to, its version always matches what that engine can run.
- A rulebook is a list of rules, e.g. `rulebook('refunds', [buildRule(...)])`, and can import other rulebooks (latest by default, pin optional).
- **Each rule says when it runs:** when a step lands (`on`), before a step runs to answer `waitFor` (`before`), after a period of time from thread start or from a step (`after`), or when the thread ends (`atThreadEnd`).
- A check gets the thread as it stands (refs, tags, and every step with its status, context, actor and times) plus the step being judged. It can `violate(...)` with a message, severity and evidence, or `deny(...)` to make `waitFor` reject. Otherwise the rule passes.
- Outputs stay the same as today (`rule.violated`, `rule.passed` and `waitFor` decisions), so subscriptions, reactions and output connectors don't change.

**Checks only work out a verdict**
- They see thread data only: no network, no clock, no randomness, and short time and memory limits. That keeps `waitFor` fast and makes `rule test` and `rule diff` give the same answer every time.
- Private properties can be read by a check but are stripped from what it reports.

**In the engine**
- The CLI compiles the TypeScript to plain JavaScript with the downloaded SDK, and `rule sync` uploads it. The engine only runs JavaScript, in a sandbox.
- **Runtime: QuickJS** (`modernc.org/quickjs`, pure Go, no cgo), chosen over goja after measuring both. It adds 3.7 MB to the binary (goja 8.7 MB), evaluates a rule in about 25 µs once loaded, and can cap memory as well as time, which goja can't. It builds for every release target.
- **Sandbox:** a fresh VM for every evaluation, so nothing carries over between threads. Only standard JavaScript built-ins are available: no env, file system, network, timers or console, and no clock or randomness. Each rule gets 50 ms, and the VM 32 MB.
- **Status:** built in the engine on the `code-rulebooks` branch, and now the default path (`rules.engine: code`). Steps, `waitFor` and thread end are checked by code rulebooks, and uploads are compiled in the sandbox before they're saved. The Gherkin checks are disconnected but their code is kept (`rules.engine: gherkin` switches back). The engine serves the SDK types at `/rules/sdk`. Next: the CLI's `rule` commands, imports between rulebooks, and code equivalents of Gherkin-only features (timeouts, maximum duration, parties).

**In the customer's project**
- One file per rulebook, e.g. `threadify/rulebooks/refunds.rulebook.ts`.
- A small lock file records which version each local file is based on, so Threadify can tell when someone else has changed it since.

**Commands:** a new `rule` group in the existing CLI.

| Command | What it does |
|---|---|
| `threadify rule pull [name]` | Downloads the latest version (or `--version 3`) into the repo. Also how a rulebook made in the dashboard, or by **Generate from threads**, gets into the project. |
| `threadify rule diff [file]` | Git-style diff of the local file against live, or `--against 3`. Can also compare two published versions, e.g. `refunds@3 refunds@4`. Lists rules added, removed or changed, and import changes. |
| `threadify rule test [file]` | Backtests the **local, unsynced** file against real threads. The test runs in the engine on the same runtime as live, so thread data never leaves it. Nothing is published or saved as a version. |
| `threadify rule sync [file]` | Uploads the local file as a new **draft** version. `--publish` makes it live, after showing its reach for shared rulebooks and asking to confirm (`--yes` for CI). |

`rule sync` is the main way a changed rulebook gets into Threadify. Because it creates a draft by default, nothing goes live by accident.

**Fits with today's Gherkin contracts**
- Today's CLI is installed as `threadify-cli` and has a `contracts` group (`preview`, `create`, `list`, `get`, `update`, `versions`, `delete`) working on Gherkin `.feature` files.
- The Gherkin validation path is disconnected once code rulebooks are wired in, but its code stays for now. The `contracts` commands keep working. *(Next: convert existing contracts to code rulebooks.)*

**Choosing which threads to test against** (`rule test` selectors, combinable)
- `--contract refunds`: threads that ran under a rulebook
- `--ref customer_tier=enterprise`: threads with a ref
- `--step ship_order`: threads that include a step
- `--tag checkout`: threads with a tag
- `--status completed|failed|cancelled` and `--since 7d` (or a date range)
- `--limit 500` to cap how many threads are evaluated

**Test output**
- How many threads would pass or fail, with example threads (and links).
- The difference from live: "12 new violations, 3 fewer than live".
- `--json` for scripts, and `--fail-on new-violations>0` to set an exit code for CI.

**Imports when testing locally**
- An imported rulebook that also exists as a local file is used from the local file. So you can change a shared rulebook and test it across everything that imports it before syncing anything.
- Otherwise the CLI uses the latest published version, or the pinned one.

**Conflicts**
- If someone published a newer version in the dashboard since your last `rule pull`, `rule sync` refuses and shows the diff. Run `rule pull`, merge, then `rule sync` again. Use `--force` only on purpose.

**Safety**
- `rule test` and `rule diff` never change anything in Threadify.
- `rule sync` creates drafts by default.
- Private property values never appear in test examples.

**Done when:** the engine runs TypeScript rulebooks in its sandbox, and a developer can pull a rulebook, edit it locally, diff it against live, test it against selected threads (including a local change to an imported shared rulebook), and sync it as a draft and then publish it, all from the CLI, with conflicts caught.

### 5. The AI layer: custom model gateway (with mTLS) or Threadify Cloud gateway

**One gateway model, custom by default** (Settings → AI, with matching `threadify ai` CLI commands and `config.yaml` / env config)
1. **Custom BYOM gateway (the default).** Connects to any OpenAI-compatible model gateway — including self-hosted Ollama, vLLM, LiteLLM, or a private enterprise gateway — with:
   - optional bearer API key (encrypted at rest when configured via UI/CLI, or read from `api_key_env` in YAML), and
   - **mTLS and private CA support** (`ca_cert_pem` / `ca_file`, `client_cert_pem` / `cert_file`, encrypted `client_key_pem` / `key_file`, with strict HTTPS and hostname verification).

   Auth defaults to `custom` so a self-hosted Engine never sends its Threadify license to a third-party gateway, and Threadify makes no AI charge for BYOM.
2. **Threadify Cloud gateway (pre-configured on Cloud-hosted instances).** When Threadify hosts an Engine for a customer, the deployment sets the Engine's AI gateway config (`auth: threadify_license`, pointing to Threadify's cloud gateway and `threadify-agent` model) so AI works out of the box with no extra key. Cloud admins can still override it with their own BYOM gateway (including mTLS) in Settings → AI and reset back to the Cloud default at any time.

- **Test connection** runs a live HTTP(S)/mTLS probe from the Engine and reports clear errors (CA trust, mTLS client cert, auth, model availability, or reachability).
- Saving or resetting settings reloads the bundled agent in place without restarting the Engine.
- *Next: `threadify rule diff --explain`, cloud model services (Azure OpenAI, AWS Bedrock, Google Vertex). Later: a different model per feature.*

**Guardrails (apply to every AI feature, now and later)**
- **AI suggests, the engine decides.** Verdicts and `waitFor` decisions are always deterministic.
- **Always labelled.** AI output is marked as AI and cites the rules, versions and threads it's based on.
- **Never acts alone.** AI never publishes, syncs, changes a verdict or saves a mapping without the user confirming.
- **Private properties never go to any model.**
- **Works without AI.** With AI off, `rule diff` and every other core workflow still work.

**Done when:** an Engine defaults to custom gateway auth with mTLS support, Cloud-hosted deployments point at Threadify's cloud gateway via config/env, and an admin can view, configure (with mTLS), test, and reset the gateway from Settings → AI or `threadify ai`.

### 6. Generate rules from threads

**User story:** "I have threads that already show how this process should run. Draft a rulebook for this process, show me where it goes wrong, and let me decide before anything is saved."

**Flow**
1. **Pick a cohort.** Filter threads by refs (e.g. `customer_tier=enterprise`), tags, rulebook, step name, outcome and date. These are the same selectors as `threadify rule test`. A cohort should be one process. If it mixes processes, Threadify suggests splitting it. *(Next: ask in plain English through the sidebar agent.)*
2. **Map the cohort.** Show the process map: the steps, the paths threads actually took, and how often each was taken. This also closes the "no process map yet" gap.
3. **Score the paths.**
   - **Most likely right:** common, completes, reaches the expected final step, few failures.
   - **Most likely wrong:** rare, and fails, gets cancelled, ends on the wrong step, retries heavily or breaks existing rules.
   - **Unsure:** the signals conflict or the sample is too small.
4. **The user decides the unsure branches,** and can override any score. *(Next: AI explains each score.)*
5. **Draft the rulebook** as code, with its plain-English explanation alongside:
   - Steps, with required context taken from fields that are always present.
   - Order rules, and which steps can start or end a thread.
   - `owner must be` from consistent actors.
   - Field checks inferred from the data: not empty, number greater than 0, `one of`, regex.
   - Timing suggestions appear greyed out as SOON and are left out.
   - AI names and describes the rules when it's switched on.
   - *Next: import matching shared rulebooks instead of copying the rule.*
6. **Preview:** backtest the draft against the cohort: "This would have flagged 37 of 412 threads."
7. **Save as a draft.** Then `threadify rule pull` brings it into the repo, where the team edits, tests and syncs it like any other rulebook. Nothing goes live until someone publishes.

**Rules for the build**
- Path scoring is deterministic statistics.
- Set a minimum cohort size, and make the confidence thresholds configurable.
- Private property values never appear in the UI, the draft, the examples or anything sent to AI.
- Agents can request drafts over the API and MCP. They get drafts only, never a publish.

**Done when:** a user can go from cohort to a draft rulebook with every unsure branch resolved and the backtest shown, then pull it into their repo.

### 7. Webhook input connector

**Goal:** thread processes from systems teams can't or won't instrument, without code changes. Works alongside the SDK, OTel and the browser on the same threads.

**Mapping:** Source → Match → Thread → Step → Refs → Context → Idempotency
- **Match:** the event type or a field condition.
- **Thread:** a key template (e.g. `order:{data.order_id}`), a mode (*join existing*, *create new* or *join or create*), and which rulebook a new thread follows.
- **Step:** the name, plus success or failed taken from a field.
- **Refs and context:** picked from fields, each marked private or not.
- **Idempotency:** the source's own event ID, so retries never double-count.

**Build**
- A URL per connector with signature verification (HMAC shared secret).
- Paste or capture a sample payload and click fields to map it. *(Next: AI suggests the mapping.)*
- A delivery log showing accepted, rejected (with the reason), duplicate and late events, plus replay.

**Behaviours to get right**
- **Connectors are passive.** They record and flag; they can't block. Stopping a step needs the SDK's `waitFor`. Say this plainly in the UI and the docs.
- **No duplicates across sources,** thanks to idempotency keys.
- **Late events:** a finished thread rejects late steps, shown in the delivery log.
- **Mappings name steps and pick the rulebook;** they never redefine rules.

**Done when:** a Stripe-style webhook can create or join a thread and trigger rule checks, with a working delivery log.

---

## Detail: Nice to have (next)

### CI integration
- A GitHub Action, plus a short recipe for other CI systems.
- Runs `threadify rule diff` and `threadify rule test` on every pull request that touches a `.rulebook`.
- Posts the diff, the test result and, with AI on, the plain-English explanation as a PR comment.
- Fails the build on the team's own threshold, e.g. any new violations.
- Optionally runs `threadify rule sync --publish` when the PR merges to the main branch.

### Dashboard views of test and compare
- **Tests tab** on the rulebook page: the same selectors and results as `threadify rule test`.
- **Compare with…** from the version dropdown: the same diff as the CLI, side by side, with the AI explanation.
- **Restore an old version** as a new draft.

### Shadow mode
- Run a draft alongside live on incoming threads for as long as the user wants.
- Test verdicts are stored separately and labelled **test**. They fire no reactions, never cause `waitFor` to reject (only "would have rejected"), and aren't exported.
- A side-by-side view shows live and test verdicts on the same threads.
- Test verdicts appear over the API and MCP, always labelled, so agents never mistake them for live ones.

### Postgres output connector
- **What's sent:**
  - The SDK's event set: `thread.completed`, `thread.cancelled`, `step.success`, `step.failed`, `rule.passed`, `rule.violated`.
  - The verdict content: rule, result, severity, message, evidence.
  - Both **the thread's rulebook** and **the rule's source rulebook**, with versions. They differ when the rule was imported.
- **Tables:** `threads`, `steps`, `rule_results`, `refs`.
- **When:** near real time in small batches, or when a thread completes.
- **Filters:** by rulebook, tag, ref and event type.
- **Reliability:** delivered at least once, writes keyed by ID so a resent row can't duplicate, checkpoint and resume, retries, an error log.
- **Schema:** documented and versioned; changes only add columns or tables.
- **Exclusions:** test verdicts are off by default (opt in, labelled). Private properties are never exported until redaction ships.

### Database change connector
- Postgres first, via change capture, with polling on `updated_at` as a fallback.
- Map "when column X changes to Y on table Z" to a step, using the same mapping model as webhooks.
- Runs inside the engine's network, which fits self-hosted engines.

### AI across the product
- Why a step was rejected.
- Test result summaries (CLI and dashboard).
- One-line summaries in the version dropdown.
- Suggested connector mappings.
- Explanations of path scores.
- Plain-English requests to the sidebar agent.
- Cloud model services for BYOM.

### Rulebook extras
- Rule generation imports matching shared rulebooks instead of copying rules.
- Test results across every importer before a shared rulebook is published.

---

## Decisions made
- Rulebooks are many and small, one per process, and can import each other.
- Imports follow the latest published version by default; users can pin.
- Threadify is infrastructure first, a process assurance harness for real-time work: rules are written and shipped as code, and the dashboard is mainly for looking.
- Rulebook code is read-only in the dashboard; it's always edited in the repo.
- The engine runs rulebooks on QuickJS, sandboxed: a fresh VM per evaluation, nothing outside the rulebook, with time and memory limits.
- Code rulebooks become the only validation path. The Gherkin path is disconnected, and its code stays until a later clean-up.
- Rulebooks are TypeScript, written with the rules SDK (TypeScript only, separate from the capture SDKs, shipped with the engine rather than published, and downloaded by the CLI) and run by the engine. Gherkin becomes a readable explanation that Threadify generates, at a lower priority.
- Rulebooks live in the customer's repo as `.rulebook.ts` files. The CLI's `rule` group handles `threadify rule pull`, `rule diff` (git-style), `rule test` (backtest with thread selectors) and `rule sync` (new draft version; `--publish` to go live).
- Rulebooks can be tested before going live; tests never affect anything live.
- A rulebook opens on its latest version in the dashboard, with a version dropdown at the top.
- Threadify is AI-powered throughout via one OpenAI-compatible model gateway model: custom BYOM (with mTLS) by default, and Cloud-hosted instances pre-configured to point at Threadify's cloud gateway. Verdicts stay deterministic.

## Open questions for Creative
1. **Entity profiles in the nav:** a tab under Threads for now, then its own top-level item once profiles become the main focus?
2. **BYOM providers:** start with OpenAI, Anthropic and any OpenAI-compatible endpoint?
3. **`rule sync` default:** create a draft by default (`--publish` to go live), as planned, or publish straight away?
4. **Webhook presets** (later): which providers first?
5. **Database connector** (next): self-hosted engines only, or Cloud too? Cloud needs network access to the customer's database.
6. **Rule generation:** when there are several valid paths, several rules in the rulebook or one rule with alternatives?
7. **CLI command name:** the CLI installs as `threadify-cli` today, so the new commands would read `threadify rule sync`. Rename the binary to `threadify` (keeping `threadify-cli` as an alias), or keep the current name?