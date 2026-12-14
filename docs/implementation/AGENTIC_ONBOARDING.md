# Agentic onboarding

The universal Threadify agent can turn a saved company-process description and
uploaded documents into a reviewed understanding, then generate separate
rulebooks, jobs, entity profile definitions, and webhook handlers. Open **Ask
agent** and describe what you want to start or resume. Saved drafts belong to your
workspace account and remain available across chats and reloads. The old
`/u/processes` link opens setup in the agent. Direct review links still work.

## Skill selection

The [process-design skill](../../threadify-agent/skills/process-design/SKILL.md)
defines how the agent conducts intake, analyzes sources, revises designs and
generates resources. Ask in plain language or type `$process-design` in chat.
For plain language the agent can discover the skill through the Harnest catalog.
**Attach documents** works in ordinary chat for PDF, DOCX, Markdown and text.
The Engine extracts the text for the conversation without saving the original
file or starting a process. The user request determines which skills apply.
For explicit actions the browser sends `$process-design` followed by a JSON
object containing only `action` and `design_id`. Harnest loads the skill for
that turn. The browser handles attachments, question cards and saving replies.
The Engine checks permissions, revisions and approvals independently.

## Using the flow

1. Ask the agent to map a process and describe what happens first. Attach
   supporting documents if useful. Process intake creates a private draft
   with an editable working title. The agent
   asks for missing details one question at a time. Each answer becomes source
   evidence before the agent continues. **Resume a process** restores any
   unanswered card, even after a reload. The agent reads the saved evidence
   to continue. The chat transcript itself is not needed for recovery.
   Reviewed drafts open at their current review stage. Choose **Analyze process**
   when you're ready. Resuming alone never starts analysis.
2. During analysis, each bounded source section has separate specialists for
   policies/approvals, services/integrations, entities/data, and operations/exceptions.
   Larger inputs create multiple independent assignments within each specialty.
   Synthesis combines their findings into business areas, requirements, resource
   plans, and shared contracts. Large documents are not sent to one analyst.
3. Review the understanding, source references, unresolved questions, and gaps.
   Edit or ask the agent for changes. Confirm the exact saved understanding.
4. Generate resources. Authors work concurrently from fresh contexts containing
   the approved understanding, their assignment, and actual Engine SDK declarations.
   Each author validates its candidate against the Engine and receives exact
   errors in the same private session for up to two corrections. Other authors'
   drafts and the approved plan remain unchanged.
5. Review, edit, copy, or download each TypeScript file. Validation compiles the
   reviewed source on the Engine and checks sandbox definitions and dependencies.
6. **Approve and create drafts** saves the reviewed resources in dependency order.
   The workspace keeps exact resource/version receipts and can resume partial saves.

Understanding confirmation authorizes generation. The separate resource approval
authorizes creation. Both approvals require a verified human browser session;
agent tools cannot perform them. Creation saves drafts and does not run jobs,
activate webhook handlers, or publish rulebooks/profile definitions.
The workspace and agent conversation display process names. Stable IDs remain in
routes and tool calls so duplicate names and renaming do not change identity.
New resource drafts include a public implementation summary of up to 600 characters.
Detailed implementation notes, linked requirements, and review findings are
collapsed by default and can be expanded. These are authored explanations of the
result, not private reasoning. Requirements show their text and dependencies show
resource names; the understanding editor uses readable selections while retaining
stable identifiers in saved data. Older drafts without summaries show their saved
purpose. Manual source edits clear the generated summary to avoid stale claims.

## Runtime and persistence

`agent_process_designs` stores user/company-owned state in PostgreSQL. Every read
and write checks that scope; approval and source edits use revisions. The Engine
rejects stale run results, preserves user edits, and revokes generation approval
when the understanding changes. Every operation also requires `agent.use`;
creation requires the existing permissions for each resource kind.
Manually added or corrected requirements are preserved as source evidence when
saved, so uploading another document does not discard those corrections.

Analysis splits text into bounded source chunks with overlap. Small document
paragraphs share a chunk. Every section is read through all four specialties so
preliminary routing cannot exclude a policy exception. Task labels show the
specialty and section number. All tasks, including hierarchical synthesis and
final understanding, must fit the Engine's 512-task run limit; a larger plan is
rejected before starting, with guidance to split the process. The full allowance
of 64 documents at 10,000 characters each fits this task limit.
Parallel leaf findings retain stable IDs and
source locations. Reducers must account for every input finding ID; the final
approved requirement catalog retains the original leaf texts, not just summaries.
Identical text with identical source references is consolidated across specialties
only after all finding IDs are accounted for. Near-duplicates, distinct sources,
and conflicting policies remain intact. Operations specialists also retain
material facts outside the other specialties. Original saved analysis plans can
still resume after this upgrade; explicit reanalysis adopts the specialty plan.
Generation assignments receive relevant portions of that canonical catalog.
For a single file, its independent review serves as the final report. Multiple
files still get a combined review. Older runs keep their original task plan.
Chat shows saved task labels, completion counts and validation repair attempts.
The Engine stores validation feedback on each task. The final save sends only
the approved plan and draft fields. If all tasks finished but saving was
interrupted, **Finish saving** resumes assembly without running authors again.

Specialists use Harnest `SubAgent` with the configured model gateway, inherited
caller identity, and private task histories. `THREADIFY_PROCESS_CONCURRENCY`
controls concurrent tasks (default 3, range 1–8). Analysis and generation run in
bounded waves. The universal agent continues the same run while work remains;
after a request interruption, use **Continue** to resume saved results. Task
claims last five minutes and prevent duplicate work from competing invocations.
Active claims are renewed every minute. Each specialist model call has a
three-minute deadline, including a separately bounded structured-output repair.
Candidate validation uses the same compiler and dependency checks as final
validation, against the complete approved catalog without requiring other authors
to finish. Candidates are not saved or executed by this read-only check. Revision
and approval checks prevent corrections against stale or unapproved plans.
Completed older drafts can be returned through `revise_process_design` to their
original author identity with saved source and assignment. Since that earlier
private session has ended, this restores its context in a new session; corrections
within the new session reuse the same child. After bounded repairs, remaining
errors and changes requiring a business decision are presented for review.
The embedded and CLI HTTP servers allow 30 minutes for the coordinator request;
this is separate from a deployment's resource timeout.

Saved results survive agent restarts. A dropped completion response does not
regenerate a completed phase or overwrite reviewed code. Intentional regeneration
requires `restart: true`. Cancellation stops child calls and rejects late writes.
The lightweight progress endpoint omits document bodies and large task results.

The current limits are 10 MiB per upload, 10,000 Unicode code points of extracted
text per document, 64 documents, 1000 final requirements, 64 resource definitions,
and 64 MiB total
stored design state. Oversized work fails explicitly with guidance to split the
business process; source content is not silently truncated. Individual model
contexts and output sizes have additional bounds.
The per-document limit applies to new uploads. Previously saved source documents
remain intact. A rejected upload does not change the revision or clear approval.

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

The specialty-analysis change passed 91 agent tests, including full source coverage
within each specialty, real concurrent dispatch, exact duplicate consolidation,
preservation of conflicts, and resumption of pre-upgrade analysis plans. A separate
live-model check used two synthetic documents (7,493 and 7,316 characters) with the
configured GLM model and no reasoning override. Eight source specialists, two
synthesis tasks, and final understanding completed in 246 seconds. All 87 original
finding texts and source references survived in the saved understanding, with nine
proposed resources. This check used the real Harnest runtime and an in-memory Engine
double; it covered analysis only, with no approval or resource creation. The output
still contained overlapping findings and open business/setup questions; completion
is not a semantic correctness or integration-test sign-off.

The initial live GLM run stopped after seven of eight author drafts (11/19 tasks):
the activation author exceeded its 180-second deadline. Replaying that exact
assignment identified a single model request returning HTTP 200 after 193 seconds,
with about 50,000 completion tokens and valid structured output. No tool execution
or compiler failure preceded the timeout. A diagnostic comparison using
`reasoning_effort: none` completed the same assignment in 21 seconds with about
3,800 completion tokens. That setting is test-only; repository model defaults
remain unchanged, and limiting upload size alone does not resolve model latency.

With the diagnostic setting, the restored run completed all 19 author/reviewer
tasks. Three malformed-JSON task failures cleared on bounded coordinator retries.
Final validation found a webhook resource-name mismatch and nonliteral job
references in the Operations rulebook. After adding author feedback/repair, the
in-app coordinator automatically returned those two drafts to their authors.
All eight then passed Engine code/dependency validation at revision 11. The
approved understanding and approval were identical, six other sources were
unchanged, and no resources were created, published, or executed. Semantic
concerns remain separate: the generated process has not passed business scenario
tests or a live provider integration. The four-resource creation check above
still uses controlled sources.

In-app upload checks accepted exactly 10,000 characters and rejected a larger
document with split-policy guidance and no revision change. Agent context showed
the saved process name. The production-pinned agent suite also checks that
validation feedback reuses the same private child session, repairs stop after
two attempts, and unresolved drafts remain available for review.
