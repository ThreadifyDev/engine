# Threadify Agent

The workspace assistant uses the pinned Harnest 0.4.0 release in
[`runtime/vendor`](runtime/vendor/README.md), managed ADK, and the Engine YAML
model gateway configuration. The docked sidebar streams responses and executes typed
`client_tool` requests while users continue working in the page.

## Runtime flow

```text
Browser cookie + CSRF -> Engine /api/harnest -> Threadify Agent
                           |                    |
                    verified bearer             +-> Engine /v1/agent/identity
                                                +-> authenticated GraphQL/REST reads
                                                +-> client_tool request -> browser
                                                    -> result -> resume same turn
```

The Engine validates the browser session and forwards only the required headers.
Harnest verifies opaque, revocable sessions through `/v1/agent/identity` on every
request. History is scoped to company and user. Bearer credentials remain private
and are resolved through audience-scoped credential providers, never tool arguments,
page context, or model messages. The browser does not handle bearer tokens.

## Available tools

| Tools | Capability |
| --- | --- |
| `get_page_context` | Read the current route, resource identifiers, and connected page data when page context is enabled. Settings → Engine includes the saved URL; rendered text and unsaved edits are unavailable. |
| `get_engine_settings` | Read the saved public Engine URL from the authenticated Settings API; it cannot read unsaved form edits. |
| `navigate_ui` | Navigate to allowlisted Threadify screens and selected resources. |
| `preview_draft`, `get_chat_drafts` | Compile rulebook/profile definitions and show editable React preview cards inside chat; recover manual edits before revising. No resource is saved. |
| `ask_question` | Show single-choice, multiple-choice or free-text question cards and resume the same suspended turn after the user's answer. |
| `list_rulebooks`, `get_rulebook` | Read rulebook source and versions. |
| `search_threads`, `get_oldest_thread`, `get_thread`, `get_rulebook_violations` | Inspect observed execution and validation failures. |
| `list_entity_profile_types`, `list_entity_profiles`, `get_entity_profile` | Discover profile types and inspect entities. |
| `search_docs`, `get_developer_reference` | Search and fetch live Mintlify documentation pages from `docs.threadify.dev` (`llms.txt` + `.md`) and pinned SDK READMEs; fails soft with an unavailable status when offline. |
| `fetch_url` *(CLI only)* | Perform a read-only local HTTP `GET` from the user's machine for exact `http://`/`https://` URLs sent in the user's own messages (no auth headers, no automatic redirects, 32 KiB body cap). |

Server tools use fixed GraphQL documents or REST paths; they do not expose arbitrary
queries or mutations. Frontend tools use an allowlist of shared handlers, not DOM
selectors or arbitrary JavaScript. Each preview adds a new chat card and
never overwrites an earlier one. Nothing is saved from the browser: copy approved
drafts into your repository and sync them with the CLI.

### Process onboarding and rulebook design

The [process-design skill](../threadify-go/skills/process-design/SKILL.md) guides
conversational process onboarding in chat. Ask the agent to map a business
process into entity profiles and rulebooks, and use **Attach documents** in any
chat to include PDF, DOCX, Markdown or plain text files. The agent chooses
skills based on the request, clarifies requirements with `ask_question`, and
renders compiled rulebook and profile cards inline with `preview_draft`. Uploaded
documents and chat drafts are not persisted on the server; copy or sync approved
TypeScript files from your repository with the CLI.

The [process-audit skill](../threadify-go/skills/process-audit/SKILL.md) compares one
process's design documents, code, rulebooks and recorded threads, and reports
where they disagree with evidence from each side. It is read-only until the user
chooses a fix. Auditing code needs `threadify agent` in the repository, because
the browser has no repository tools.

The [job-design skill](../threadify-go/skills/job-design/SKILL.md) designs the work a
rule triggers: whether it runs in the service or in Threadify, how it stays safe
to retry, and what happens when it fails.

The [connector-guidance skill](../threadify-go/skills/connector-guidance/SKILL.md)
covers connecting external systems via Fused, Nango, or direct HTTP — both outbound
calls from hosted jobs and connector-backed inbound webhooks (`@threadify/webhooks`).

Replies are concise by default. **Detailed replies** in the composer opts into
longer explanations and is remembered in this browser. Markdown tables render
inside a horizontally scrollable container.

Chat drafts use the same rule list and profile overview components as the
workspace. `POST /v1/agent/draft-preview` compiles TypeScript inside the existing
bounded Engine sandboxes and returns typed definitions, never executable UI.
Profile previews show layout placeholders until real entity data is available;
they do not invent metrics. Each card supports source edits, preview refresh and
copying into the repository. Drafts and question cards live in the current browser
conversation; reloading or starting a new conversation clears them.

Rulebook design drafts TypeScript `@threadify/rules` rulebooks for the user to
copy into their repository and upload via CLI. OpenTelemetry ingestion uses the
standalone `threadify-otel` collector configured via `threadify otel` (explained
in **Connectors → OpenTelemetry**). There is no WebMCP adapter yet; it can later
expose these same frontend handlers.

## Configuration and startup

### Local model gateway in Engine YAML

For a walkthrough covering personal gateways, containers, keys, certificates and
troubleshooting, see [Configure a personal AI gateway](../docs/PERSONAL_AI_GATEWAY.md).

For bundled local mode, the Engine supplies its configuration path and connection
settings automatically. For a separately launched agent, set
`THREADIFY_CONFIG_PATH` on that process to the absolute path of the Engine YAML. The agent reads its `ai` section and, only for hosted license authentication, the Registry credential settings. Both processes
must receive the same configuration file; the Engine does not distribute keys or
certificate files to Harnest over HTTP.

```yaml
ai:
  enabled: true
  gateway:
    base_url: http://127.0.0.1:11434/v1
    model: qwen3.5:cloud
    # api_key_env: THREADIFY_AI_GATEWAY_KEY
```

The gateway must support OpenAI-compatible `/chat/completions`, streaming, and
function tools. The model is the gateway's exact model ID, including any namespace.
The protocol adapter does not select OpenAI as a provider: all inference goes to
the explicit `base_url`. A path prefix such as `/custom/v1` is preserved.

For a gateway with a private CA and/or client certificate, use HTTPS:

```yaml
ai:
  enabled: true
  gateway:
    base_url: https://gateway.example.com/v1
    model: preferred-model
    api_key_env: THREADIFY_AI_GATEWAY_KEY
    tls:
      ca_file: certs/gateway-ca.pem
      cert_file: certs/client.pem
      key_file: certs/client-key.pem
```

`api_key_env` is optional and names a variable in the agent's environment. If
specified, an unset/empty variable is an error. Without it, no Authorization
header is sent, even if unrelated provider keys exist in the environment.
CA and client certificates are optional independently; a client certificate and
unencrypted PEM private key must be supplied together. Certificate paths resolve
relative to the YAML file and must be readable by Harnest (mount them in that container when
needed). Server certificate and hostname verification stay enabled. Redirects
and environment HTTP proxies are disabled for this model transport.

The URL, model, and certificate paths support the Engine's `$VAR:default` syntax.
Gateway settings take precedence over `LITELLM_MODEL`/Ollama environment settings.
Invalid configuration fails startup; requests never fall back to another provider.
`ai.enabled: false` disables the Engine's agent proxy and prevents the configured
agent from starting. Restart the Engine and agent after changing this file or
rotating certificates/keys. Without `THREADIFY_CONFIG_PATH`, the legacy Ollama
environment setup below remains supported. Custom gateways bypass the hosted service entirely.

```bash
export THREADIFY_CONFIG_PATH=/absolute/path/to/engine/config.yaml
```

### Hosted Threadify gateway

With `--with-agent` and no gateway configured, the licensed Engine supplies
Registry's `/api/ai/v1` endpoint and the `threadify-agent` alias to Harnest.
Registry selects the model and charges prepaid AI credits. A saved workspace
gateway takes precedence. A custom gateway uses its own credentials.

For explicit hosted configuration, set `ai.gateway.auth` to `threadify_license`.
The Engine uses `license_key` or `THREADIFY_LICENSE_KEY` and supplies the installation
ID. This mode requires HTTPS except on loopback and cannot be combined with
`api_key_env`.

### Production activation

```bash
threadify serve --config ./config.yaml --with-agent
```

Every Engine embeds the compiled agent. The local flag installs the matching
checksum-verified runtime if absent, then manages the agent process. Without the
flag or `ai.agent.url`, agentic features are hidden. External mode uses:

```yaml
ai:
  agent:
    url: http://127.0.0.1:8090
```

Each Engine using `--with-agent` owns its agent and temporary sessions. Route a
conversation’s requests to the same Engine. The external URL points directly to
a compatible agent service, not another Engine.

`THREADIFY_AGENT_URL` remains an environment override. Local and external mode
cannot be combined. See [Engine agent setup](../threadify-go/docs/AGENT.md) for
persistent caches, offline installation, Docker, and startup diagnostics.

Production workspace tools authenticate as the signed-in caller and need no SDK
service key. The proxy exposes only conversation/session/client-tool routes and
the Engine provides `/v1/agent/identity` for caller verification.

### Manual development

The following workflow launches the source tree. Use a CLI compatible with the
pinned runtime snapshot. Its default uses Qwen through Ollama; `qwen3.5:cloud`
is cloud-backed and requires Ollama sign-in. Set
`LITELLM_MODEL=ollama_chat/<model>` for another installed tool-capable model:

```bash
export LITELLM_MODEL=ollama_chat/qwen3.5:cloud
export OLLAMA_API_BASE=http://127.0.0.1:11434
export THREADIFY_ENGINE_URL=http://127.0.0.1:8081
export THREADIFY_AUTH_MODE=engine
export THREADIFY_MCP_URL=http://127.0.0.1:8081/mcp
```

Existing `.env` configuration can supply these values. Do not place secrets in
`config.yaml`. Connection settings are inherited from the process environment;
literal `spec.environment` entries can override exported values.

For deployments using externally issued JWTs, explicitly set
`THREADIFY_AUTH_MODE=jwks` and configure `THREADIFY_JWKS_URL`,
`THREADIFY_JWKS_AUDIENCE`, and `THREADIFY_JWKS_ISSUER`. Browser sessions require
`engine` mode; there is no fallback from failed Engine verification to JWKS.

Use Go 1.25 or later and the Harnest 0.4.0 CLI built with the
[pinned wheel](runtime/vendor/README.md). Run from the repository root.
Harnest restarted versioning at 0.3.1 after 2.9.0. Install the matching CLI
and runtime together. On Windows, use `Scripts/python.exe` in place of `bin/python`.

```bash
harnest env sync threadify-agent --profile runtime --frozen
harnest env sync threadify-agent --profile development --frozen
python_bin=threadify-agent/.harnest/environments/eval/bin/python
"$python_bin" threadify-agent/runtime/build.py --tools-only
go test -C threadify-agent/native ./...
harnest test threadify-agent --smoke
harnest compile threadify-agent --output /tmp/threadify-agent-compiled
harnest serve threadify-agent --port 8090 --reload
```

After changing dependencies, refresh both Harnest profiles. The project enables
uv’s universal resolution so each lock includes platform-specific dependencies
such as Windows’ `colorama`.

```bash
harnest env sync threadify-agent --profile runtime
harnest env sync threadify-agent --profile development
```

The [Go program](native/) implements the 10 server tools,
authentication and gateway configuration. Python binds Harnest to the model,
caller credentials, private sessions, skills and 14 client tools. Rerun
`--tools-only` after editing Go code or [agent guidance](guidance/). Harnest loads the program from
`bin/threadify-tools.exe` on each platform. The suffix lets the same config
work on Windows. Each build uses the target's native executable format.

The build validates [skills](../threadify-go/skills/) with Harnest and embeds them,
their references and the [root instructions](guidance/instructions.md) in the
Go executable. Harnest requires a nonempty project `instructions.md` even with
an explicit instruction. Keep that file as a placeholder. The runtime reads
each selected skill in memory. Anyone with the binary can recover the text.

`harnest test --smoke` runs the unit and authentication smoke suites against
the compiled application. Harnest 0.4.0 exposes the Python browser tools and
compiled Go tools together through the `tools` fixture. The release CLI reuses
the environments prepared by the frozen syncs above. Offline evaluations
belong in [tests/evals](tests/evals/).

The server listens on port 8090. Sign into Threadify and open **Ask Agent**. Try
“List my rulebooks” or “Help me create a TypeScript rulebook for a refund workflow.”
The frontend requires no provider key or separate agent login.

## Build the bundled artifact and native runtime

Build on the target OS and architecture with Go and `uv` on `PATH`.
The builder runs the compiler from the same pinned wheel as the packaged runtime.
Linux builds use `strip` from binutils. macOS builds use `lipo` from the Xcode command line tools.

```bash
python3 threadify-agent/runtime/build.py --output /tmp/threadify-agent-build
```

This builds `agent-<os>-<arch>.tar.gz`, `runtime-<os>-<arch>.tar.gz`, and the matching
`manifest-<os>-<arch>.json`. The runtime contains portable Python and hash-pinned
dependencies. Each Engine binary embeds its matching agent and the runtime
manifest. The release agent includes the Go executable, its tool declarations,
Harnest bindings and the required placeholder. Go source and authored Markdown stay in the build tree.

The runtime uses the production dependency lock. It runs the headless agent through
the Engine's OpenAI-compatible gateway. The builder omits desktop tools, ADK and
LiteLLM dashboards, AWS service definitions, installers, tests and build files.
The development environment keeps the full dependencies. Direct AWS clients would
need the service definitions restored in [prune.py](runtime/prune.py).

On Linux the builder strips unused symbols from native extensions. On macOS it
keeps only the target architecture. Both builds omit standalone CPython shared
libraries when the interpreter and native modules have no references to them.
The builder then checks imports, embedded skills and native tool execution before
writing the archive. The Engine Docker image downloads this optional runtime only
when local agent execution is enabled.

For a local macOS ARM64 development build, for example:

```bash
mkdir -p threadify-go/internal/agentbundle/assets
cp /tmp/threadify-agent-build/agent-darwin-arm64.tar.gz threadify-go/internal/agentbundle/assets/
cp /tmp/threadify-agent-build/manifest-darwin-arm64.json \
  threadify-go/internal/agentbundle/assets/runtimes.json
(cd threadify-go && go build -o bin/threadify ./cmd/server)
threadify-go/bin/threadify serve --config ./engine-config.yaml --with-agent \
  --agent-runtime-archive /tmp/threadify-agent-build/runtime-darwin-arm64.tar.gz
```

That manifest enables only the local platform. Release CI builds Linux AMD64,
Linux ARM64 and Windows AMD64. It reuses the verified macOS ARM64 agent and
runtime from the last successful Engine release on `main` when the agent and
build inputs match. Otherwise it builds on a Mac. `.github/scripts/stage-engine-agent.py`
verifies and merges all four manifests before compilation. GoReleaser refuses
incomplete release inputs. Engine CI pins the compiler and build tools. Vendor
provenance is documented beside the runtime wheel. Never publish a local-only
manifest as a release.

## Sessions and cancellation

Sessions and execution state share a Harnest MemoryStore by default. Set
`HARNEST_DATABASE_URL` to use PostgresStore. Use one Harnest process or session
affinity so pending client-tool requests return to the process that started them.

Threadify hides ephemeral CLI sessions from the browser and expires them after
30 minutes of inactivity by default (`THREADIFY_CLI_SESSION_TTL_SECONDS`).
The pinned Harnest runtime cancels local work when deleting a session and
removes its checkpoints, waits, journals, streamed events and A2A tasks.
It also coordinates mixed client and server calls before the request ends.

Closing the sidebar preserves the conversation and lets the turn continue.
**Stop** aborts the browser request and prevents subsequent frontend actions; the
next message creates a new session. It does not guarantee cancellation of a model
request already running on the server. Unanswered client tools expire in Harnest.
Leaving the signed-in area clears local conversation and draft state.

## Verification

From `web`, `npm run test:agent` checks navigation
allowlists, revision conflicts, cancellation, SSE chunking, and chained client-tool
continuations. `npm run typecheck`, `npm run build`, and `npm run test:routes` cover
the application integration. Go's `TestAgent*` tests cover proxy route/header
boundaries and selected identity output.

Agent unit tests cover discovery, credential audiences, identity verification, and
read-tool inputs. Authentication smoke tests run the compiled Harnest HTTP app with
synthetic Engine identity responses and a local loopback HTTP fixture, verifying tenant
separation and revoked sessions without calling a model or a live Engine.

Live browser verification on 2026-09-22 passed with `ollama_chat/qwen3.5:cloud`:
rulebook listing/source, profile type/entity listing and profile reads,
frontend navigation, page context, and opening a rulebook draft.
The draft was left unsaved.

The client-tool-to-server-query regression was also verified live: navigate to a
thread, read page context, then fetch and summarize its authenticated thread data.
Current builds pin Harnest 0.4.0 and Threadify SDK 0.8.0. Use the development
environment and test commands above to exercise these versions together.
