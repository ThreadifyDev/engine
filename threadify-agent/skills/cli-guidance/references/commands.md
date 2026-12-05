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
threadify rule setup                                  # Download .threadify/rules.d.ts
threadify rule pull [name] [--version N]              # Pull rulebooks into threadify/rulebooks/
threadify rule test threadify/rulebooks/refunds.rulebook.ts --since 7d --fail-on new-violations>0
threadify rule diff threadify/rulebooks/refunds.rulebook.ts
threadify rule sync threadify/rulebooks/refunds.rulebook.ts            # Uploads Draft (own team, or Default for admins)
threadify rule sync threadify/rulebooks/refunds.rulebook.ts --team payments # Admins: assign new rulebook to a team slug
threadify rule sync threadify/rulebooks/refunds.rulebook.ts --publish  # Promotes Live
threadify rule sync threadify/rulebooks --y                              # Syncs every changed rulebook in the folder
```

## Resources

```sh
threadify teams list [--include-deleted] [--json]
threadify contracts list
threadify contracts get --id CONTRACT_ID
threadify contracts versions --id CONTRACT_ID
threadify threads list --status active
threadify threads get --id THREAD_ID
threadify profiles list --type Customers
threadify ingestion-rules get
```

Use `threadify help` or the public command guide for flags beyond these.
The CLI emits resource JSON to stdout and errors to stderr. It does not record
runtime step events; use a Threadify SDK or OTEL exporter for those.
