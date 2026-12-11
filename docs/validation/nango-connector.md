# Nango connector validation

Validated on 2026-12-11 against a real local Nango engine, version 0.72.8, upstream commit `d620ec17e1d048877e295ca3e25cded1bc2599af`.

## Final integration

- Authentication uses an environment API key and Nango's REST API. No Nango MCP client or admin OAuth routes, UI, or token storage remain.
- `ctx.nango(name, input, options)` calls `POST /connections/{connectionId}/tools/{name}/calls`, with the integration in `Provider-Config-Key`. This endpoint supports current tools and existing deployed actions. Nango rejects new legacy-action deployments for new accounts.
- Required runtime key scopes are `environment:tools:call` and `environment:integrations:list` (the settings connection check).
- API and webhook signing keys use the existing AES-256-GCM credential cipher with random nonces and Nango-specific derived key material. Settings responses expose presence flags only. The database contained `enc:v1:` ciphertext for both credentials.
- This verifies encryption at rest, not post-quantum TLS negotiation.

## Live checks

The isolated test stack used PostgreSQL 16, Valkey 9, Nango server/dashboard/orchestrator/persist/jobs and its local runner, plus Threadify with the repository's Registry test fixture. No production account or provider credentials were used. The temporary test API key expires after 24 hours.

1. Opened Threadify in the visible in-app browser. Saved the environment API key and separate webhook signing key through Connectors → Providers → Nango. **Test saved connection** returned **Nango connection verified**.
2. Deployed a Nango `createTool` echo function. Executed a Threadify job with `liveNango: true`; the `ctx.nango` call returned HTTP 200 and the step result was `{ "text": "Threadify REST end-to-end", "verified": true }`. No mock or simulated response was used.
3. Published a `nango.auth` webhook handler, then created a Nango connection using the `unauthenticated` provider. Nango generated and signed its native notification. Threadify returned HTTP 200, matched one handler, and created the **Nango live webhook verification** thread and its `nango_connected` step.
4. Replayed the actual signed body: HTTP 200 with `duplicate: true`. Modified the body without changing its signature: HTTP 401. Omitted the signature: HTTP 401.

Nango unconditionally rejects loopback webhook destinations. The native-delivery check therefore used a temporary listener on this machine's private address, accepting only requests sourced from the same address and forwarding to Threadify over loopback. Nango outbound access was restricted to that host. No public tunnel was used for webhook payloads.

## Automated checks

```sh
cd threadify-go
THREADIFY_TEST_DATABASE_URL='<isolated PostgreSQL test database>' go test -p 1 \
  ./internal/service ./internal/handlers ./internal/app \
  ./internal/repository/postgres ./internal/database \
  ./pkg/job ./pkg/webhook ./internal/graphql -parallel 1 -count=1

cd ../web
npm run typecheck
node --test tests/nango-connector.test.mjs tests/fused-connector.test.mjs tests/routes.test.mjs
npm run build
```

Coverage includes credential redaction, encryption, team isolation, atomic settings changes, REST response limits and redirect refusal, job simulation/live calls/replay, webhook signatures, duplicate delivery and retry behavior, settings permissions, and explicit team scope in UI mutations.
