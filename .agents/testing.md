# Threadify Testing Guide (for Coding Agents)

Default to **high-signal, focused E2E tests** for Engine behavior and **mock-free unit tests** for pure logic and tricky state machines. Do **not** add mock-heavy unit tests that merely mirror implementation call order.

## 1. Decision Guide: Unit Test vs. E2E Test

| What you are testing | Put it here | Why |
|---|---|---|
| Any cross-layer Engine contract: GraphQL, REST, MCP, gRPC, SDKs, CLI, auth/401, RBAC/403, team isolation, thread lifecycle/delete, rulebook lifecycle/imports/backtest, entity profiles, PQ integrity/tamper, billing/OAuth, workflows & unhappy paths | **Focused E2E** in `e2e/workflow-eval/` (add to an existing `verify_*.py` suite or create a focused one) | Tests the real Engine, Postgres, NATS, CLI, and SDKs in ~0.5–2s per suite with zero LLM cost and zero mock drift. |
| Pure compilers, parsers, query builders, search/ranking, formatting, UI view helpers | **Unit test** (mock-free) in `pkg/rulebook`, `pkg/profiledef`, `pkg/job`, `shared/metricbuilder`, `internal/mcpskills`, `web/tests/` | Fast, deterministic, covers combinatorial edge cases that would be noisy in E2E. |
| Security/crypto edge cases & tricky concurrency/timing state machines that can't be reliably triggered over HTTP/gRPC (e.g., JWT wrong secret/expiry, API key singleflight, JetStream `NakWithDelay` & reused-`threadKey` tombstone races, `-race` refcounting, hash-chain input construction) | **Unit test** (minimal hand-rolled fake; avoid `gomock`) in `threadify-go/internal/...` or `shared/...` | Guards subtle security/distributed invariants E2E cannot deterministically reach. |
| Multi-Engine coordination (`pg_notify`, failover), process restarts/SIGTERM drain, `SIGSTOP` worker lease fencing, live Registry billing quotas/outages, Fused OAuth PKCE + mock Fused server, browser gRPC-Web proxy | **Standalone binary integration** in `threadify-go/cmd/server/*_test.go` | Requires process control, multiple Engine instances, or mock external servers. |

## 2. What NOT to Write

- **No gomock pass-through tests:** Never write a test that mocks `repo.Foo()` returning `404`/`403`/`500` and asserts `service.Foo()` returns `404`/`403`/`500`. That tests the mock, not Threadify.
- **No trivial plumbing tests:** Don't test getters, constructors, fluent builders, or methods with zero production callers.
- **No duplicate Go E2E harnesses:** Do not recreate a separate `threadify-go/tests/` Go module. Extend `e2e/workflow-eval/` (or `cmd/server/` for binary/multi-process cases).
- **No speculative happy-path-only coverage:** Whenever you add an E2E behavior, include the fail-closed / unhappy path (denied, missing, wrong team, wrong role, tampered, exhausted retries).

## 3. Rules Before Adding or Deleting Tests

1. **Before adding a test:** Ask *"What real bug could ship if this test didn't exist, and does `make e2e-engine` already catch it?"* If `make e2e-engine` already catches it, don't add a duplicate unit test.
2. **Keep E2E focused and fast:** Prefer adding a targeted assertion to the matching suite in `e2e/workflow-eval/` (`graphql-auth`, `billing-oauth`, `teams-isolation`, `thread-lifecycle`, `rulebook-lifecycle`, `profiles-integrity`, `sdk-parity`, `verify_unhappy.py`) and clean up every temporary team, service account, rulebook, profile, and thread in `finally:`.
3. **Prove teeth with mutations:** For high-value Engine invariants, add a mutant to `e2e/workflow-eval/mutation_check.py` and verify the targeted E2E kills it (`python3 e2e/workflow-eval/mutation_check.py --no-go /tmp/mut.json <mutant>`).
4. **Before deleting a test:** Never delete based on filename alone. Read the test and check whether it guards a unique security, billing, lease-fencing, multi-engine, or state-machine invariant that `make e2e-engine` does not cover.

## 4. Test Commands

From the repository root:

```sh
# Focused Engine contract suites (~6s, zero LLM cost)
make e2e-focused
python3 e2e/workflow-eval/run_e2e.py --mode focused --suite teams-isolation

# Full zero-LLM Engine E2E (MCP protocol + 7 focused suites + workflow + 4 unhappy paths, ~35s)
# Runs automatically in .githooks/pre-commit (skip offline with THREADIFY_SKIP_E2E=1)
make e2e-engine

# Mutation check (verifies E2E kills broken Engine behaviors)
python3 e2e/workflow-eval/mutation_check.py --no-go /tmp/mut.json
```

Go & Web checks:

```sh
# Lint + cyclomatic complexity (non-test Go functions must stay <= 10)
scripts/lint-engine.sh threadify-go

# Go unit & Postgres tests
(cd threadify-go && go test ./... -count=1)
(cd threadify-go/shared && go test ./... -count=1)

# Postgres OAuth E2E (MCP authorization code + DCR)
(cd threadify-go && THREADIFY_AUTH_TEST_DATABASE_URL='postgres://...' go test -v ./internal/app -run MCP -count=1)

# Fused OAuth PKCE + signed webhook E2E (compiled Engine + CLI + disposable PG DB)
(cd threadify-go && THREADIFY_E2E_BINARY=~/.local/bin/threadify-engine THREADIFY_E2E_CLI_BINARY=~/.local/bin/threadify THREADIFY_E2E_POSTGRES_URL='postgres://...' go test -v ./cmd/server -run '^TestFusedIntegrationEndToEnd$' -count=1)

# Web typecheck & unit tests
(cd web && npm run typecheck && node --test tests/thread-comparison.test.mjs tests/thread-sequence.test.mjs tests/rulebook-results.test.mjs)
```
