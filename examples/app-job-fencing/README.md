# App job fencing test

This small order-fulfillment app runs with the local JavaScript SDK. The integration
harness starts a real Engine and two worker processes against disposable PostgreSQL:

1. A payment rule triggers the app job. Worker v1 checkpoints the inventory reservation.
2. Worker v1 pauses inside shipping. The harness suspends the process and expires its lease.
3. Worker v2 takes over, replays the reservation, and completes shipping.
4. Worker v1 resumes and submits its late result. The Engine returns `lease_lost`.
5. Assertions check that the checkpoint, thread ledger, final output, and attempt history
   retain worker v2's result, and that the reservation callback ran only on v1.

From `threadify-go`, with a **disposable** database and the local `threadify-sdk` checkout:

```sh
go build -o /tmp/threadify-fencing-engine ./cmd/server
THREADIFY_SMOKE_BINARY=/tmp/threadify-fencing-engine \
THREADIFY_SMOKE_POSTGRES_URL='postgres://postgres@127.0.0.1:55439/postgres?sslmode=disable' \
go test ./cmd/server -run '^TestStandaloneAppJobFencing$' -v -count=1 -timeout=2m
```

The test creates its own local license fixture and temporary API key. It does not use
an existing Engine or license. `THREADIFY_SMOKE_SDK_DIR` optionally selects another SDK
checkout. Install that checkout's dependencies before running.

For the database race regressions:

```sh
THREADIFY_TEST_DATABASE_URL='postgres://postgres@127.0.0.1:55439/postgres?sslmode=disable' \
go test ./internal/repository/postgres \
  -run 'TestJobCheckpointFencingPostgres|TestAppJobsPostgresLifecycleAndFencing' -v -count=1
```
