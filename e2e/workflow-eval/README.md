# Real-World Threadify E2E Suite (`e2e/workflow-eval`)

End-to-end verification of Threadify **doing actual engineering work** — from MCP 2026-07-28 skill discovery and focused Engine contract checks to live gRPC workflow execution on Threadify Engine.

## What this suite tests

Every mode runs against a live Threadify Engine and verifies:

1. **MCP 2026-07-28 protocol & skills (`verify_mcp_protocol.py`):**
   - `server/discover` advertises `io.modelcontextprotocol/skills`
   - `tools/list` exposes read-only tools (`readOnlyHint: true`)
   - `skills/list`, `skills/get`, and `resources/read` match exact byte sizes and SHA-256 digests; unknown URI returns `-32602`
   - `skill_overview` and `search_skill` surface SDK stub versions (`v0.8.0`) and current SDK APIs (`triggered_step`)
   - `query` rejects GraphQL mutations
2. **Real business workflow execution (`verify_workflow.py`):**
   - **Pre-action permission gate (`can` + `before` rule):** an over-limit charge (`60000` cents) is blocked before side effects run (`CHARGED_ORDERS` untouched).
   - **Allowed charge + hosted job (`on: "charge_payment"` -> `ctx.http`):** a valid charge (`25000` cents) triggers the hosted receipt job targeting a local mock Stripe server (`http://127.0.0.1:<port>/v1/receipts`).
   - **Shared order thread (`conn.step`):** `check_invoice` and `refund_order` land on the same `order:<id>` thread.
   - **Engine-dispatched `triggered_step` over gRPC (`on: "refund_order"` failed > $500):** the Engine dispatches the service-registered `triggered_step` back into the running Python process, freezing the customer in `billing.ledger._FROZEN_ACCOUNTS` idempotently and marking the job run `completed`.
   - **Persisted ledger read via MCP (`search_threads` + `get_thread`):** verifies all 4 steps and order/customer refs landed on the thread.

## Modes

From the repository root:

```sh
# Fast deterministic live Engine E2E (zero LLM cost, ~30s)
make e2e-engine

# Focused Engine contract suites only (~6s, zero LLM cost)
make e2e-focused
python3 e2e/workflow-eval/run_e2e.py --mode focused --suite teams-isolation

# Core billing workflow + unhappy paths only (~25s, zero LLM cost)
make e2e-workflow

# Live MCP 2026-07-28 protocol + skill digest checks only (~1s)
make e2e-mcp-protocol
```

### Focused Engine contract suites (`--mode focused` / `--suite <name>`)

| Suite | File | Guards |
|---|---|---|
| `graphql-auth` | `verify_graphql_auth.py` | Unauth 401s across GraphQL/MCP/REST, GraphQL query/filter/negative-offset parity, 10 management GraphQL reads + 15 retired REST GET 404s, `reader` RBAC 403s |
| `billing-oauth` | `verify_billing_oauth.py` | `billingPlan`, `/v1/pricing`, `checkCredits`, RFC 9728/8414 OAuth metadata (PKCE S256), signed-out MCP `WWW-Authenticate`, invalid Bearer 401s, Dynamic Client Registration (`POST /oauth/register`) |
| `teams-isolation` | `verify_teams_isolation.py` | Cross-team GraphQL & MCP read denial, per-team `threadKey` isolation, direct/bad-token join rejection, valid invite-token join |
| `thread-lifecycle` | `verify_thread_lifecycle.py` | Manual end 200/400/409, GraphQL status consistency, hard delete + `thread_deleted` tombstone, `threadKey` reuse, running-thread delete + late write rejection, `standard_service` 403 |
| `rulebook-lifecycle` | `verify_rulebook_lifecycle.py` | Draft-only rulebook rejects live threads, publish, pinned `@1` imports + `rulebookReach`, imported `before` deny, `ctx.closeThread` auto-close, `rule test` backtest regression detection |
| `profiles-integrity` | `verify_profiles_integrity.py` | `/.well-known/threadify-keys.json`, code profile sync + auto-materialization + `entityProfileHistory`, PQ seal verification (`sha3-256+ed25519+mldsa65`), adversarial Postgres context & status tamper detection |
| `sdk-parity` | `verify_sdk_parity.py` | Live cross-language continuity (Python -> Node/JS -> Go SDK) over a single `threadKey` |

## Configuration

| Variable | Default | Purpose |
|---|---|---|
| `THREADIFY_ENGINE_URL` / `THREADIFY_API_KEY` | `~/.config/threadify/cli.yaml` | Target Engine and API key |
| `THREADIFY_CLI_BIN` | `~/.local/bin/threadify` or `PATH` | `threadify` CLI binary |
| `THREADIFY_PYTHON_SDK_PATH` | `./threadify-sdk-python` | Local SDK checkout overlaid into temp venv (set `E2E_USE_PYPI_SDK=1` to use PyPI) |
| `E2E_FLAGS` | *(empty)* | Extra flags passed to `run_e2e.py` (e.g. `E2E_FLAGS="--strict-http --keep-workdir"`) |

### Strict loopback HTTP delivery (`--strict-http`)

Hosted jobs block loopback (`127.0.0.1`) by default for SSRF safety. To verify full hosted-job HTTP delivery into the local mock Stripe server, add `jobs.http.allowed_hosts: ["127.0.0.1"]` to the test Engine's `config.yaml` and pass `E2E_FLAGS="--strict-http"`.

## Git pre-commit hook

`.githooks/pre-commit` automatically runs `e2e/workflow-eval/run_e2e.py --mode engine` (~30s, zero LLM cost) whenever staged files touch `threadify-go/`, `threadify-agent/`, `e2e/workflow-eval/`, or `scripts/sync-sdk-types.*`:

- Override the pre-commit mode with `THREADIFY_PRECOMMIT_E2E_MODE=focused|workflow|engine`
- Skip explicitly when committing offline with `THREADIFY_SKIP_E2E=1 git commit ...`

## Unhappy paths

`verify_unhappy.py` runs after the happy path in every mode (skip with `E2E_FLAGS=--no-unhappy`):

| Scenario | Asserts |
|---|---|
| `denied_charge_records_nothing` | A denied charge leaves no `charge_payment` step on its thread |
| `missing_rulebook_fails_closed` | Charging against a rulebook that does not exist raises and does not charge |
| `closed_thread_rejects_charge` | A completed thread rejects a further charge |
| `failing_triggered_step_alerts` | A triggered step that keeps failing is retried, the run ends `failed`, the rulebook's `$job.failed` rule records a violation, and the account stays unfrozen |

## Does the E2E have teeth? (mutation check)

```sh
python3 e2e/workflow-eval/mutation_check.py /tmp/mutation.json            # all 12 mutants
python3 e2e/workflow-eval/mutation_check.py --no-go /tmp/mutation.json    # E2E-only fast pass
python3 e2e/workflow-eval/mutation_check.py /tmp/mutation.json no_retry   # one mutant
```

It breaks one Engine behavior at a time (ignored deny, no retries, skipped `$job.failed` rules,
lost triggers, steps stuck pending, closed-thread gates, team read isolation, team-scoped
`threadKey`, RBAC write guard, delete tombstones, draft-rulebook live gate, integrity tamper
verification), reinstalls the local Engine, and checks that its targeted E2E suite fails. It
also records which Go tests fail, so a test is only deleted when the E2E demonstrably covers
everything it guards. It restarts the local dev Engine, so don't run it while using that Engine
for other work.
