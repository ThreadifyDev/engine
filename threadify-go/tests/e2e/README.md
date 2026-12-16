# Standalone binary E2E

`make test-e2e` in `threadify-go` builds the engine and runs the tests with
disposable PostgreSQL and embedded NATS. The Registry fixture is local.
Prepare the static dashboard first using [the dashboard build instructions](../../../web/README.md),
or set `THREADIFY_E2E_BINARY` to a release binary. CI supplies the dashboard artifact.

`TestEmbeddedDashboard` checks static assets, deep-link refreshes, API route
isolation, same-origin cookie sign-in, authenticated GraphQL and CSRF rejection.
It also exercises profile-type configuration, profile/company updates, API keys,
service accounts, immediate key revocation, and management permission checks. Job tests verify that company users can
open rulebooks created by a different service identity.
Frontend route matching and session clients are also tested in `web/tests`, and
Registry email/SSO assertions, user lifecycle, and concurrent polling are
tested with isolated PostgreSQL schemas in `shared/auth`.


Disposable top-level scenarios run concurrently, with separate services and data.
CI uses `-parallel=3`; pass `-parallel=1` to limit local resource use. Existing
instances selected with `THREADIFY_LIVE_DIR` and runs writing to an explicit
`THREADIFY_E2E_EVIDENCE_FILE` remain sequential.

To run only the multi-system test against a compiled binary, from `threadify-go/tests`:

```sh
THREADIFY_E2E_BINARY=/absolute/path/to/threadify \
go test ./e2e -run '^TestStandaloneMultiSystemJoin$' -v -count=1 -timeout=5m
```

`TestStandaloneMultiSystemJoin` creates two standard service identities with
separate expiring API keys and independent gRPC connections. It covers:

- Direct same-company joining, repeated joining and reconnecting.
- Joining with an invitation token; rejection of an invalid token.
- Alternating Orders/Warehouse contributions to one thread (four steps).
- Both connections writing concurrently to one thread (five steps each).
- Explicit completion, Postgres persistence of both participants, service-account
  and service-name attribution, and integrity verification from both identities.

`TestStandaloneMultiSystemJoin` uses rulebook-free threads. It does
not simulate separate OS processes, cross-company access, or distributed OTEL
context propagation. Rulebook and `threadKey` coverage lives in
`TestStandaloneJobs` and `TestCodeRulebooksEndToEnd`.

For an existing **local** combined engine, set `THREADIFY_LIVE_DIR` to its config
directory instead. `THREADIFY_E2E_COMPANY_ID` optionally selects an existing test
company. This creates persistent test threads and service accounts; generated
keys are revoked after the test. A passing live run saves non-secret IDs in
`multi-system-verification.json` in that directory. Do not run against production.

The repeated-join persistence regression also uses real Postgres:

```sh
# From threadify-go, using an explicitly supplied test database:
THREADIFY_TEST_DATABASE_URL='<test-dsn>' \
go test ./internal/archiver -run '^TestWriteThreadAccess_RepeatedJoins$' -v
```

That regression creates and drops a private schema. It checks duplicate updates,
multiple threads/participants, latest-state preservation and batch retries.

## Management CLI

`TestStandaloneJobs/management_cli` runs the independently compiled client
selected by `THREADIFY_E2E_CLI_BINARY` against a disposable Engine selected by
`THREADIFY_E2E_BINARY`. It skips when the client path is not provided. It creates rulebooks and profile types, explicitly
creates/updates profiles, derives a profile from thread refs, finds and closes a
thread, and verifies its hash chain. It also completes a CLI login with real
cookie/CSRF approval requests, rejects approval replay, and checks logout.
See [CLI guide](../../docs/CLI.md).

### Python and Go SDK parity

The `sdk_parity` subtest initializes a rulebook-bound thread in Python using
`await conn.thread(thread_key, {"rulebook": rulebook, ...})`, with
`parity:<THREADIFY_PARITY_ID>` as its durable key. A separate Go service account
resumes with `conn.Thread(ctx, threadKey)` and reports a charge after receiving
permission. Python then resumes by the same key without repeating the rulebook,
validates the Go event, and completes the thread. Both clients also exercise
reference-map lookup against the Engine. The test compares internal thread IDs
to verify that both SDKs resolved the same thread; callers resume using the key.
Service identities are seeded by the fixture; rulebooks, keyed resolution,
steps, waits, and queries use public APIs.

```sh
# Build the Go participant from the sibling SDK checkout:
(cd ../../threadify-sdk-go && go build -o /tmp/threadify-go-parity ./tests/live)
# Use a Python >=3.10 environment with the Python SDK's dependencies installed.
THREADIFY_E2E_BINARY=/absolute/path/to/threadify-engine \
THREADIFY_E2E_PYTHON=/absolute/path/to/venv/bin/python \
THREADIFY_E2E_GO_SDK_BINARY=/tmp/threadify-go-parity \
  go test ./e2e -run '^TestStandaloneJobs$/^sdk_parity$' -v -count=1
```

Run these commands from `threadify-go/tests`. The test uses the Python source
checkout through `PYTHONPATH`, and skips when either SDK executable setting is
missing. The same disposable PostgreSQL and Registry fixture used by the
other standalone tests is required. The parent repository must have its SDK
submodules checked out at revisions containing the parity clients.
