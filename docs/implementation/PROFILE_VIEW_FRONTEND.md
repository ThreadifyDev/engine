# Entity profile Overview

## Publishing an Overview

Define the optional `overview` in the profile’s `.profile.ts` file. It sets the
title, description, column count, default time range and ordered blocks. Use
metric keys from the same profile for configured metric blocks. Run
`threadify profile test <file>` to check the definition against entity data.

`threadify profile sync <file>` creates a draft. Add `--publish` to make it live
or run `threadify profile publish <slug> --version <number>` to publish a
synced version. Publishing resolves metric keys to IDs and validates the layout
and sources in `shared/domain/profile_view.go`. The Engine saves the references,
metrics, Overview and compiled data requests in one transaction.

`threadify-go/shared/database/entity_profile_type.go` defines the storage for
the published Overview on `entity_profile_type`. The `view_definition` and
`view_requests` JSONB columns hold the layout and request plan. Publication
increments `view_revision` and records `view_updated_at` and `view_updated_by`.

## Rendering an entity

`SavedProfileOverview` loads `entityProfileView(typeId: ID!)` using the profile
type UUID. The query requires `entity_profile_type.read` and restricts reads to
unarchived types in the caller’s company and permitted teams. The response
includes `data` with the definition, requests and revision metadata, plus
`can_manage` based on `entity_profile_type.update`.

The dashboard validates the definition and adds presentations for metrics
that the layout does not already display. With metrics alone, it uses the
default layout. With neither metrics nor a definition, it renders the
standard Overview. A load error also displays a notice. Thread history has
its own tab.

Both delivery charts use the authenticated delivery-health query for the
selected entity and time range.

- `deliveryHealthChart` compares completion, failure, error and recovery
  percentages for the whole period. Zero is a valid rate. Missing or invalid
  rates display as unavailable.
- `deliveryTrendChart` groups threads by UTC creation date and plots their
  current completed and failed or cancelled counts. Each matching thread
  counts once across reference keys. The query fills empty days with zero
  for 7, 30 or 90 days, including today. If `daily_outcomes` is unavailable,
  the chart cannot infer daily counts from the aggregate rates.

## Local checks

Run these commands from the repository root. Set `THREADIFY_TEST_DATABASE_URL`
to a disposable PostgreSQL database for the repository test.

```sh
(cd web && npm run typecheck && node --test tests/profile-view.test.mjs tests/permissions.test.mjs)
(cd threadify-go/shared && go test ./domain ./management/handlers)
(cd threadify-go/shared && go test -v -count=1 ./repository -run '^TestProfileViewPostgres$')
```
