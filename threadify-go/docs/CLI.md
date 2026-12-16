# Threadify CLI

The CLI is maintained in its own repository, `ThreadifyDev/cli`, checked out
alongside the Engine and SDKs at `threadify-cli/` in the Threadify workspace.
See [the CLI guide](../../threadify-cli/README.md) in a source checkout, or
download [Threadify CLI v0.1.0](https://github.com/ThreadifyDev/cli/releases/tag/v0.1.0).

The Engine binary runs the server. The client-only binary is `threadify` (also available via the `threadify-cli` symlink):

```sh
threadify config set api-url https://threadify.example.com
threadify login
threadify rule sync ./threadify/rulebooks/refunds.rulebook.ts
threadify profile sync ./threadify/profiles/customers.profile.ts
```

The Engine exposes `/auth/cli/*`, profile management, rulebooks, GraphQL and
gRPC (`threadify.v1.ThreadifyService`) endpoints. The CLI owns its Go module, unit tests, native-platform
smoke tests, packaging and release CI. It builds without Engine source.

Engine-side compatibility checks accept a separately built client:

```sh
# From threadify-go/tests:
THREADIFY_E2E_BINARY=/absolute/path/to/threadify \
THREADIFY_E2E_CLI_BINARY=/absolute/path/to/threadify \
  go test ./e2e -run '^TestStandaloneJobs$/^management_cli$' -v -count=1
```

The CLI job can perform this compatibility test when Engine integration is
enabled with its private module deploy key. Interactive login uses the
Engine's embedded dashboard served at `server.browser_origin`.

## Optional agent commands

```sh
threadify serve --config ./config.yaml --with-agent
threadify agent install-runtime --agent-cache-dir /var/lib/threadify/agent
```

`--with-agent` enables local AI. `agent install-runtime` only prepares its cache
and requires no Engine configuration or database. Both accept
`--agent-runtime-archive` for a matching offline release archive.
See [agent setup](AGENT.md) for external agents and configuration.
