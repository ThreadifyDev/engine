# Testing & Mocks

See [`.agents/testing.md`](../.agents/testing.md) for the full decision guide on when to write a focused E2E test vs. a unit test.

## Run tests

From repository root:

- Focused Engine contract E2E (~6s, zero LLM cost): `make e2e-focused`
- Full zero-LLM Engine E2E (MCP + focused + workflow + unhappy paths): `make e2e-engine`
- Mutation check: `python3 e2e/workflow-eval/mutation_check.py --no-go /tmp/mut.json`
- Lint & complexity checks: `scripts/lint-engine.sh threadify-go`

From `threadify-go/`:

- Engine unit tests: `make test-engine`
- Archiver tests: `make test-archiver`
- Shared module (`shared/`): `make test-shared`
- Everything (engine + archiver + shared): `make test-all`
- Fused OAuth & signed webhook E2E: `THREADIFY_E2E_BINARY=... THREADIFY_E2E_CLI_BINARY=... THREADIFY_E2E_POSTGRES_URL=... go test -v ./cmd/server -run '^TestFusedIntegrationEndToEnd$' -count=1`
- MCP OAuth Postgres tests: `THREADIFY_AUTH_TEST_DATABASE_URL=... go test -v ./internal/app -run MCP -count=1`

## Generate GoMock mocks

Prefer hand-rolled fakes for new unit tests. When regenerating existing mocks from `threadify-go/`:

- Shared mocks: `make mocks-shared`
- Engine and shared mocks: `make mocks-all`
