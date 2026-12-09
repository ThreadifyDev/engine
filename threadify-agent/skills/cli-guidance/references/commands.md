# Threadify CLI fallback

Download and verify a `threadify` (`threadify-cli`) release from the official
CLI repository. It is installed separately from the `threadify` Engine server.

```sh
threadify config set api-url https://threadify.example.com
threadify login
threadify whoami
```

For remote terminals, use `threadify login --no-browser`. For automation,
set `THREADIFY_API_KEY` in the process environment. Avoid passing keys as
command arguments.

## Code rulebooks (`@threadify/rules`)

```sh
threadify rule setup                                  # Download .threadify/rules.d.ts & rulebook-workflows.d.ts
threadify rule pull [name] [--version N]              # Pull rulebooks into threadify/rulebooks/
threadify rule test threadify/rulebooks/refunds.rulebook.ts --since 7d --fail-on new-violations>0
threadify rule test threadify/rulebooks/refunds.rulebook.ts --fail-on deprecated-imports
threadify rule diff threadify/rulebooks/refunds.rulebook.ts
threadify rule sync threadify/rulebooks/refunds.rulebook.ts            # Uploads Draft (own team, or Default for admins)
threadify rule sync threadify/rulebooks/refunds.rulebook.ts --team payments # Admins: assign new rulebook to a team slug
threadify rule sync threadify/rulebooks/refunds.rulebook.ts --publish  # Promotes Live
threadify rule sync threadify/rulebooks --y                              # Syncs every changed rulebook in the folder
threadify rule share payments --teams checkout,billing                  # Share read-only for cross-team imports (--private | --teams | --engine)
threadify rule deprecate payments --message "Use payments-v2" --date 2027-01-31 # Notice-only deprecation (--remove to clear)
threadify rule delete payments --yes                                    # Delete rulebook (blocked if active importers exist)
```

## Hosted workflows (`@threadify/workflows`)

```sh
threadify workflow init refund_notify                 # Scaffold threadify/workflows/refund_notify.workflow.ts & install types
threadify workflow pull [name] [--version N]          # Pull workflows into threadify/workflows/
threadify workflow test threadify/workflows/refund_notify.workflow.ts [--payload JSON] [--mock-fused mocks.json]
threadify workflow diff threadify/workflows/refund_notify.workflow.ts [--against N]
threadify workflow sync threadify/workflows/refund_notify.workflow.ts [--team <slug>] [--publish]
threadify workflow publish refund_notify --version 1
threadify workflow runs [name] [--thread-id ID] [--status STATUS]
threadify workflow graph [--contract <name>] [--include-drafts]
```

## Inbound webhooks (`@threadify/webhooks`)

```sh
threadify webhook init stripe-charges                 # Scaffold threadify/webhooks/stripe-charges.webhook.ts & webhook-events.d.ts
threadify webhook pull [name] [--version N]           # Pull webhook handlers into threadify/webhooks/
threadify webhook test threadify/webhooks/stripe-charges.webhook.ts --event stripe.charge.disputed --payload '{"id":"ch_1"}'
threadify webhook diff threadify/webhooks/stripe-charges.webhook.ts [--against N]
threadify webhook sync threadify/webhooks/stripe-charges.webhook.ts [--team <slug>] [--publish]
threadify webhook publish stripe-charges --version 1
threadify webhook list [--team <slug>]
```

## Code entity profiles (`@threadify/profiles`)

```sh
threadify profile init customers                                             # Scaffold threadify/profiles/customers.profile.ts
threadify profile setup                                                      # Refresh .threadify/profiles.d.ts (auto-installed by connected commands)
threadify profile pull [slug] [--version N]                                  # Pull profile definitions into threadify/profiles/
threadify profile test threadify/profiles/customers.profile.ts --range 30d --limit 5 [--show-sql]
threadify profile diff threadify/profiles/customers.profile.ts [--against N]
threadify profile sync threadify/profiles/customers.profile.ts               # Uploads Draft (own team, or Default for admins)
threadify profile sync threadify/profiles/customers.profile.ts --team growth # Admins: assign new profile definition to a team slug
threadify profile sync threadify/profiles/customers.profile.ts --publish     # Uploads and promotes Live
threadify profile publish customers --version 1                              # Promotes an existing Draft version to Live
threadify profile sync threadify/profiles --yes                              # Syncs every changed .profile.ts in the folder
```

## Resources

```sh
threadify teams list [--include-deleted] [--json]
threadify contracts list
threadify contracts get --id CONTRACT_ID
threadify contracts versions --id CONTRACT_ID
threadify threads list --status active
threadify threads get --id THREAD_ID
threadify profiles create --type-id TYPE_ID --ref-value CUST-001 --name "Jane Doe"
threadify profiles list --type Customers
threadify profiles get --type Customers --ref-value CUST-001
threadify profiles history --id PROFILE_ID
threadify otel install
threadify otel init
threadify otel start --config threadify-otel.yaml
threadify otel operations
threadify otel status
```

Use `threadify help` or the public command guide for flags beyond these.
The CLI emits resource JSON to stdout and errors to stderr. It does not record
runtime step events directly; use a Threadify SDK or `threadify-otel` for those.
