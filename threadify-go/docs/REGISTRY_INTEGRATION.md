# Threadify and Fused Registry

## Ownership and provisioning

A Registry account selects `fused`, `threadify`, or both. One license key can
serve both products; each product has separate access, suspension, entitlements,
and runtime verification. The account `plan` selects allowances for both
products; there is no separate Threadify plan selector.

Threadify connects directly to Registry, using:

- `GET /api/threadify/handshake`
- `POST /api/threadify/heartbeat`
- `POST /api/threadify/usage-reports`

Requests carry the license as a Bearer token and a stable
`X-Threadify-Installation-ID`. POST bodies are signed using HMAC-SHA256 with the
license key and `X-Threadify-Signature: sha256=<hex>`. Reports have stable IDs;
Registry accepts identical retries without incrementing totals and rejects
conflicting reuse of an ID.

## Configure a deployment

Provision a Threadify-enabled key in Registry. Supply the same license key to
the Engine and any standalone archiver sharing its database:

```sh
export THREADIFY_LICENSE_KEY='<the provisioned license>'
```

Equivalent configuration:

```yaml
license_key: "$THREADIFY_LICENSE_KEY"
```

The production Registry endpoint is built in (`https://registry.usefused.com`).
For local testing only, set `THREADIFY_REGISTRY_URL` to the fixture endpoint.
An explicit `registry.url` override takes precedence over that environment
variable. Overrides never bypass license verification or signed requests.

On first startup, the Engine binds its database to a single company. Set
`THREADIFY_COMPANY_ID` (or `registry.company_id`) to bind a specific company ID;
otherwise, the Engine uses Registry's account ID. Once bound, the database
rejects changes to its account or company identity.

The Engine's built-in auth routes let Registry's owner email sign in to the
bound company; additional users join through Engine-owned invitations (see
[BROWSER_AUTH.md](BROWSER_AUTH.md)).

## Limits and measurements

The full handshake and heartbeat snapshots supply:

| Field | Meaning |
| --- | --- |
| `input_bandwidth_bytes` | Admitted input body/frame bytes per UTC calendar month |
| `output_bandwidth_bytes` | Admitted output body/frame bytes per UTC calendar month |
| `input_requests_per_second` | Incoming HTTP and gRPC requests per second |
| `entity_profile_limit` | Current stored entity-profile count |

Bandwidth measures bytes per month; rate limits count incoming requests/messages per second.
There is no outgoing response/message rate limit, per-second byte allowance, or
per-thread/thread-size quota; retained history is bounded by database capacity
and configured thread retention. Live Registry entitlements are readable through
the `billingPlan` GraphQL query (`POST /graphql`).

`-1` means unlimited; `0` means no allowance. Values are configured through
Registry plan definitions. They are held only in process memory, refreshed by
heartbeat, and never written to Threadify's database. Missing production
licensing configuration fails startup. Heartbeat failures never expire a running
Threadify instance: it continues enforcing its last verified in-memory limits
and retries Registry in the background. Registry's grace/freshness status is
informational. Explicit suspension or license revocation denies access.
A fresh process needs one successful handshake because limits are not persisted;
a failed subsequent initial heartbeat does not invalidate that handshake.
Health and metrics endpoints remain available for diagnosis.

Traffic counters are reserved atomically in file-backed JetStream KV before
application admission or output. One conditional update records both the allowance
decision and cumulative usage. Request/byte pairs are admitted together, or neither
is charged. No PostgreSQL query runs in this traffic accounting path. Limits
come from the in-memory Registry snapshot; KV contains observations and identity,
never entitlements or license secrets.

Each process serializes its own admissions and reuses its last acknowledged KV
revision. Every accepted debit requires a conditional broker write. Another
process's update forces a conflict and reload; an uncertain acknowledgement clears
the cached state. This avoids repeated reads and local retry storms without granting
unrecorded allowances. Callers can cancel while queued for the local writer.

A background worker checkpoints cumulative totals to PostgreSQL every 250 ms.
Changed counters and positive reporting-outbox deltas are batched in one SQL
transaction; unchanged historical months are not rewritten.
Revision checks make concurrent workers and retries idempotent; skipped KV
revisions retain their usage in cumulative totals. Registry delivery uses the
acknowledged outbox. A PostgreSQL outage delays checkpointing/reporting
without resetting allowances or blocking traffic accounting. Other application
operations that need PostgreSQL fail during that outage.

Engine replicas and standalone archiver processes sharing one database must also
share the same JetStream server and persisted `THREADIFY_USAGE` bucket. The
combined Engine uses its embedded broker and configured data directory. Separate
databases/installations have separate accounting; this is not a global spending
reservation service. Counters survive restarts and license-key rotation. Rejected
operations do not refund already admitted traffic. HTTP headers and transport
overhead are not included.

Durable KV state in JetStream is required across restarts. Missing or corrupt KV
state, a broker backup that lags a PostgreSQL reporting checkpoint, or a broker
outage denies traffic accounting rather than granting a fresh allowance. Back up
PostgreSQL and JetStream together, and restore JetStream data alongside
PostgreSQL if broker storage is lost. An uncertain broker acknowledgement
returns an error and may have consumed allowance; the coordinator does not retry
it as a second debit.

Every Engine HTTP request (except `/health` and `/metrics`) and gRPC SDK session
is metered at the transport boundary, including requests that fail validation.
Authenticated dashboard browser sessions bypass the request-rate limit while
remaining subject to bandwidth metering. Request-rate checks and payload-byte
checks are evaluated separately. An initial quota denial returns HTTP 429;
streaming output can stop mid-stream if a limit is reached after headers or body
chunks have been committed.

Profile creation is serialized against the count in the same database transaction
as insertion. Existing profiles can be updated after a plan downgrade. Explicit
creation is rejected at the cap. Automatic profile materialization skips new
profiles when full while retaining the thread and updating existing profiles.

## Validation

Run the `shared` and Engine suites in their respective Go modules. The
`shared/registry` database integration tests use an explicitly supplied disposable
PostgreSQL URL (`THREADIFY_REGISTRY_TEST_DATABASE_URL`), an isolated schema, and a
disposable JetStream server (`THREADIFY_REGISTRY_TEST_NATS_URL`). Compiled-binary
tests in `cmd/server` and `tests/e2e` run against a local signed Registry fixture.
The standalone restart test asserts persisted threads and durable bandwidth
counters. It also supports an isolated real Registry handler fixture through
`THREADIFY_SMOKE_REGISTRY_URL`; its test account and license key must match the
fixture.

## Browser identity

The Engine serves `/auth/session`, `/auth/api-key/exchange`,
`/auth/managed/start`, `/auth/managed/poll`, and `/auth/logout` backed by
PostgreSQL sessions and HttpOnly cookies. Browser JavaScript never stores
bearer tokens.

Managed identity uses the Threadify entitlement gate at
`/api/threadify/identity/transactions`,
`/api/threadify/identity/transactions/{id}/exchange`, and
`/api/threadify/identity/logout`. These routes integrate with Registry's
managed identity provider while enforcing account and installation binding. See
[BROWSER_AUTH.md](BROWSER_AUTH.md) for deployment and membership rules.
