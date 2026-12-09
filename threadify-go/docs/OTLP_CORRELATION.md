# Thread Key Correlation

A thread remains the unit that owns a contract. Multiple services, SDK connections, or `threadify-otel` bridges can contribute steps to the same logical run via a shared `threadKey` without needing to pass around the internal UUID.

## Team scoping

All derived `threadKey` identities are scoped by company **and team**:

- **Non-default teams** derive thread IDs using UUIDv5 (`NameSpaceOID`) over `companyId:team:<teamId>:<key>` and store correlation rows under `team:<teamId>:<key>`.
- **Default team** keeps the legacy `companyId:<key>` input (and unscoped `<key>` rows) so existing keyed threads do not move on upgrade.

Because derivation is per team, two different teams using the same `threadKey` get isolated threads and never silently merge. Use signed invitation tokens (`inviteParty` + `join(token)`, or `threadify.thread_token` in `threadify-otel`) whenever another team or external party needs to attach steps to an existing thread.

For OpenTelemetry span ingestion and mapping, see `threadify-cli/otel/` and `documentation/opentelemetry.mdx`.
