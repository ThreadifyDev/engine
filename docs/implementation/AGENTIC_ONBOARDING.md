# Agentic onboarding

The universal Threadify agent can turn a saved company-process description and
uploaded documents into a reviewed understanding, then generate separate
rulebooks, jobs, entity profile definitions, and webhook handlers. The process
workspace is `/u/processes`; it uses the existing bottom-right agent conversation.

## Using the flow

1. Choose **Describe your process** during onboarding, from the agent, or from
   Rulebooks/Entity Profiles. Save an explanation and optionally upload documents.
   A process explained in the universal agent's chat can be saved directly with
   `create_process_design`, without retyping it in the designer.
2. Start analysis. Source specialists work concurrently on bounded sections.
   Synthesis combines their findings into business areas, requirements, resource
   plans, and shared contracts. Large documents are not sent to one analyst.
3. Review the understanding, source references, unresolved questions, and gaps.
   Edit or ask the agent for changes. Confirm the exact saved understanding.
4. Generate resources. Authors work concurrently from fresh contexts containing
   the approved understanding, their assignment, and actual Engine SDK declarations.
5. Review, edit, copy, or download each TypeScript file. Validation compiles the
   reviewed source on the Engine and checks sandbox definitions and dependencies.
6. **Approve and create drafts** saves the reviewed resources in dependency order.
   The workspace keeps exact resource/version receipts and can resume partial saves.

Understanding confirmation authorizes generation. The separate resource approval
authorizes creation. Both approvals require a verified human browser session;
agent tools cannot perform them. Creation saves drafts and does not run jobs,
activate webhook handlers, or publish rulebooks/profile definitions.

## Runtime and persistence

`agent_process_designs` stores user/company-owned state in PostgreSQL. Every read
and write checks that scope; approval and source edits use revisions. The Engine
rejects stale run results, preserves user edits, and revokes generation approval
when the understanding changes. Every operation also requires `agent.use`;
creation requires the existing permissions for each resource kind.
Manually added or corrected requirements are preserved as source evidence when
saved, so uploading another document does not discard those corrections.

Analysis splits text into at most 350 bounded source chunks with overlap. Small
document paragraphs share a chunk. Parallel leaf findings retain stable IDs and
source locations. Reducers must account for every input finding ID; the final
approved requirement catalog retains the original leaf texts, not just summaries.
Generation assignments receive relevant portions of that canonical catalog.

Specialists use Harnest `SubAgent` with the configured model gateway, inherited
caller identity, and private task histories. `THREADIFY_PROCESS_CONCURRENCY`
controls concurrent tasks (default 3, range 1–8). Analysis and generation run in
bounded waves. The universal agent continues the same run while work remains;
after a request interruption, use **Continue** to resume saved results. Task
claims last five minutes and prevent duplicate work from competing invocations.
Active claims are renewed every minute. Each specialist model call has a
three-minute deadline, including a separately bounded structured-output repair.
The embedded and CLI HTTP servers allow 30 minutes for the coordinator request;
this is separate from a deployment's resource timeout.

Saved results survive agent restarts. A dropped completion response does not
regenerate a completed phase or overwrite reviewed code. Intentional regeneration
requires `restart: true`. Cancellation stops child calls and rejects late writes.
The lightweight progress endpoint omits document bodies and large task results.

The current limits are 10 MiB per upload, 2 MiB extracted text per document, 64
documents, 1000 final requirements, 64 resource definitions, and 64 MiB total
stored design state. Oversized work fails explicitly with guidance to split the
business process; source content is not silently truncated. Individual model
contexts and output sizes have additional bounds.

## Document and integration support

Uploads support UTF-8 TXT/Markdown, DOCX, and text-bearing PDF. Extracted text and
source sections are retained; original binary uploads are not retained. OCR,
image/diagram interpretation, and faithful PDF table reconstruction are not
implemented. Partial extraction is visible before the understanding is approved.
See [document extraction limits](../../threadify-go/pkg/processdocs/README.md).

Resource authors can inspect permission-checked Fused operation declarations.
Unknown provider bindings must remain explicit requirements, with generated
drafts failing closed instead of pretending verification succeeded. Other
provider contracts must be supplied or established through existing workspace
tools; generated source is not evidence of a working integration.

This release creates new resource names. Existing names cause a conflict rather
than silently updating a resource. Source review and copy/export work without a
local repository. Publishing/activation and updates to existing resources remain
their existing workflows. A profile definition does not create fictional entity
instances; live profiles derive from real linked data after publication.

Validation checks TypeScript syntax, sandbox definitions, declared identities,
and resource dependencies. It does not execute external calls or prove runtime
business behavior. Semantic review is separate and visible. Automated end-to-end
business scenario simulation and atomic multi-resource activation remain follow-ups
from the broader [design proposal](PROCESS_DESIGN_AGENT.md).

## Verification

Agent tests cover bounded source coverage, parallel dispatch, immutable context,
requirement preservation, claim races, cancellation, interrupted completion,
revision protection and correction provenance. A real Harnest/ADK runtime test
also exercises child sessions, inherited caller credentials, concurrent model
calls, tool dispatch, JSON repair and cleanup with controlled model responses.
Engine tests cover authorization,
approval gates, persistence, dependencies, draft-only creation and receipt recovery.
Frontend tests cover process API requests, stale drafts, progress updates and routes.
In-app browser checks with controlled source fixtures also cover invalid-source
rejection, rapid file switching, unsaved edits during polling, copy/download,
approval of all four resource kinds, partial-save recovery and persisted receipts.
The edited job's exact source and one draft version per resource were checked in
PostgreSQL after retrying creation.

Run the existing Harnest test command from the repository root, the frontend's
`test:processes`, `test:agent`, `test:routes`, typecheck/build, and Go tests for
`internal/processdesign`, `pkg/processdocs`, affected services and app routes.
The HTTP/PostgreSQL integration test in `internal/app/process_design_http_test.go`
uses production browser sessions, CSRF, RBAC, persistence, compilation and resource
writers with a fixture Registry authority. Set `THREADIFY_TEST_DATABASE_URL` to
run it. Its optional private `THREADIFY_PROCESS_HTTP_HANDOFF` file holds the test
server for browser testing; writing `<handoff>.stop` ends the hold. The loopback
bootstrap route is available only in that test executable. The fixture verifies
all four resource kinds remain drafts and repeated approval creates no duplicate
versions. `THREADIFY_PROCESS_HTTP_AGENT_URL` optionally connects a real agent.

The automated suites use controlled model outputs. A manual in-app-browser run
also exercised a real local Ollama gateway (`glm-5.3-flash:cloud`) with synthetic
multi-document supplier onboarding. Focused real-model checks confirmed that
sample-only text introduces no policy requirements and a question answered in a
different report is removed while retaining both reports' finding IDs. These
checks do not establish general model quality or external provider behavior.

The live GLM multi-resource run did not pass end to end: seven of eight authors
saved drafts (11 of 19 author/reviewer tasks completed), but the activation
rulebook author exceeded the 180-second deadline twice. The coordinator reported
the repeated failure and preserved completed results. Final live-model validation
and creation were therefore not reached; the successful four-resource browser
approval check above used explicit controlled sources. Model latency and reliable
completion of this larger live scenario remain open evaluation work.
