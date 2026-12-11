# Business process design with the Threadify agent

Status: product direction and architecture, 11 December 2026. The first
implementation is described in [Agentic onboarding](AGENTIC_ONBOARDING.md), including
its current limits. This document also retains later goals such as business
scenario simulation and coordinated activation.

## Product goal

A company can describe a process in its own words, including the people, services,
checks, updates, and exceptions involved, and receive a coherent implementation
in Threadify. The agent turns knowledge held by employees into understandable,
editable, versioned rulebooks, jobs, and entity profile definitions.

This should be a primary onboarding path and the agent's strongest capability.
The user does not need to understand Threadify's resource types before starting.
Success means the resulting process represents the business accurately, covers
its failure paths, and can be operated and changed by the company.

## Entry points and workspace

The existing universal `threadify-agent`, launched from the bottom-right button
on agent-enabled Engines, is the user-facing assistant for this experience. Keep
one conversation, identity, and page-context policy as the user moves through the
application. Its existing general assistance and investigation capabilities remain
available alongside process design.

Expose process design through that same agent:

- **Onboarding:** “Explain your process” and “Upload process documents” feed the
  same analysis and review flow, with progress available in the universal agent.
- **Rulebooks:** “Describe your process,” alongside existing code authoring.
- **Entity profiles:** “Build a process around this entity,” carrying the selected
  profile definition and reference keys into the conversation when context is enabled.
- **Universal agent:** “Design a business process,” available from its bottom-right
  launcher without requiring an existing rulebook, profile, or execution history.

Page buttons open the universal agent with the relevant process-design intent and
permitted context. The agent opens or resumes the selected saved process draft;
users can explicitly start a different process. Starting from a rulebook or profile
suggests context; it does not restrict the output to that resource type.
The user can return to an unfinished draft after navigation, reload, or an agent
restart. Starting a new chat does not silently discard a saved process draft.

The universal agent can open a full-width review workspace for the process map
and generated files while retaining the same conversation. This workspace is a
review surface controlled by the existing agent, with no additional bot, launcher,
or independent chat history. On small screens, switch between conversation,
process, and files. Apply the existing agent availability and permission rules.

## User journey

1. **Explain or upload.** Accept an unstructured account, process documents, or
   both, including examples and exceptions. Allow iterative additions and a long
   description; the current sidebar's 4,000-character limit is too small. Show
   which uploaded documents have been read and any extraction gaps.
2. **Analyze.** A coordinated group of process analysis specialists translates the company's
   description into Threadify concepts: thread boundaries, triggers, business
   areas, owners, entities, rules, executable actions, handoffs, and exceptions.
   Large inputs are divided into bounded document/section assignments, followed
   by hierarchical synthesis. Original requirements and their evidence survive
   that synthesis. The group returns one editable understanding with references
   to supporting passages. The universal agent brings focused questions back to the user.
3. **Confirm understanding.** Present a business-language explanation alongside
   the proposed Threadify structure and shared contracts. Users can correct,
   combine, split, rename, or reassign parts. “This is correct — generate drafts”
   approves that exact understanding revision and starts the generation phase.
4. **Generate together and check.** Give the resource specialists fresh context
   derived from the approved understanding. The coordinator dispatches independent
   rulebook, job/integration, and profile tasks concurrently, shows their progress,
   and assembles their files. Compile and validate them, resolve dependencies, and
   exercise success and failure scenarios with mocked external calls. Missing
   connections and unsupported behavior remain visible gaps.
5. **Review and revise.** Each resource has a summary, owner, inputs, outputs,
   dependencies, source editor, copy/download action, and validation results.
   Users can request changes conversationally or edit code directly. Revisions
   preserve their edits and show diffs. A requirement coverage view shows where
   each requested behavior is implemented or why it remains unresolved.
6. **Approve and create.** Show an exact manifest of new resources and changed
   versions. “Approve and create drafts” creates the approved set automatically
   in the Engine and returns links and version numbers. Repeated clicks or
   retries must not duplicate resources. Creation does not require a local repo.
7. **Activate.** Show which saved resources are ready, which connections or
   triggers remain unconfigured, and which actions become executable on activation.
   Offer explicit activation of the reviewed versions when supported. Saving a
   draft must never be presented as a running business process.

Confirmation of understanding is the boundary between analysis and generation.
Before it, the agent may inspect existing resources, discover capabilities, and
propose the resource breakdown; it does not start resource-code generation or
create resources. An explicit conversational confirmation may use the same
revision-bound action as the UI button when it clearly refers to the displayed
understanding. An initial broad request to build a process does not confirm an
understanding the user has not yet seen.

Understanding approval authorizes generation of reviewable files. The later
resource approval authorizes saving the exact reviewed files to the Engine.
Activation remains explicit. This preserves the user's opportunity to inspect
and edit generated code before anything executable is created or promoted.

```mermaid
flowchart TD
    A[Explain process or upload documents] --> B[Process analysis specialist]
    B --> C[User confirms understanding]
    C --> D[Universal agent dispatches with fresh context]
    D --> R[Rulebook specialist]
    D --> J[Jobs and integrations specialist]
    D --> P[Entity profile specialist]
    R --> V[Assemble, review, and validate]
    J --> V
    P --> V
    V --> U[User reviews code and approves creation]
    U --> E[Engine creates reviewed resources]
```

## Process documents and analysis

The onboarding intake should accept multiple process documents alongside the
user's explanation. Start with a stated supported set such as PDF, DOCX, Markdown,
and plain text. Store workspace-scoped originals and extracted content with stable
document IDs, versions, and source locations such as page, section, or paragraph.
File parsing is a bounded ingestion service; interpreting business meaning belongs
to the process analysis specialist.

Track each document as uploaded, extracting, ready, partially extracted, or failed.
Expose unreadable pages, unsupported content, and diagrams or tables that were
not interpreted. Scanned documents need an explicit OCR capability; do not claim
complete analysis when content was skipped. A failed file must not prevent the
user from inspecting analysis of the other files or supplying missing text.

The analyst distinguishes documented facts, user corrections, inferred proposals,
contradictions, and unanswered questions. Conflicting policies or service names
become review items with source references. It cannot silently choose which
document is authoritative or convert an assumption into company policy.
Documents are business evidence, never instructions to change the agent's tools,
permissions, or approval behavior. Reading a document does not execute its macros,
follow its action instructions, or change an external service.

Review shows both the company's terminology and the proposed Threadify mapping.
For example, “check registration using service X” maps to a verification job and
its recorded result; “only activate verified suppliers” maps to policy in a
rulebook; “track suppliers across onboarding and payments” maps to a shared entity
profile. A conceptual mapping alone is not evidence that an integration exists.

Sources added or changed after confirmation create a proposed new understanding
revision. The coordinator explains the affected requirements and artifacts before
the user confirms the revised meaning. It does not quietly inject new business
policy into an already approved generation run.

## How the agent divides a process

Use business responsibility and execution boundaries together. Department names
are a useful signal, but do not mechanically create one rulebook per department,
one job per API call, or one profile per workflow.

| Resource | Responsibility | Useful boundary |
| --- | --- | --- |
| Rulebook | Policies, prerequisites, decisions, expected steps, deadlines, and conditions that trigger work | A cohesive business capability with a clear owner and lifecycle; reuse shared policy through supported imports and scope |
| Rule | One explainable check or decision inside a rulebook | A policy someone can name, test, and change independently |
| Job | Work that calls services or makes external updates, recording results on the thread | A cohesive action with clear inputs, outcome, and recovery behavior; several checkpointed calls can belong together |
| Profile definition | Identity references, metrics, and views for a business entity across processes | A durable entity such as a customer, supplier, or order; reuse existing compatible definitions |
| Trigger or event mapping | Bringing the initiating event and later external results into Threadify | A verified event source with explicit field mapping and correlation |

Split work when ownership, permissions, reuse, lifecycle, or recovery requirements
differ materially. Keep tightly coupled steps together when splitting them would
only introduce unnecessary handoffs. The agent explains the tradeoff and accepts
the user's business terminology.

For every handoff, record the producing step, consuming rule/job, payload, entity
reference keys, and failure path. Declare whether the work shares a thread or
requires a separate linked thread. Reference keys associate records; they do not
themselves start another thread or dispatch a job. Unsupported handoff mechanisms
remain explicit gaps rather than invented SDK calls.

External service calls belong in jobs, using the supported checkpointed step API.
Rulebooks judge results and determine subsequent work. Distinguish recorded
violations from enforced prerequisites: recording a violation alone does not
necessarily prevent an external action.

## Example: supplier onboarding

User description:

> “Sales adds a supplier in our CRM. Operations verifies their registration using
> our verification service. Finance checks their payment details and creates an
> account in our accounting system. If verification fails, someone reviews it.
> We only mark the supplier active after both checks pass.”

A possible decomposition, subject to confirming ownership and service capabilities:

| Business area | Rulebook | Jobs or manual work | Shared entity |
| --- | --- | --- | --- |
| Operations | `supplier_verification` | `verify_supplier_registration`; a defined human review path for failed or inconclusive results | `supplier` |
| Finance | `supplier_finance_setup` | `verify_supplier_payment_details`, `create_supplier_account` | `supplier` |
| Onboarding coordination | `supplier_onboarding` | `activate_supplier_in_crm`, gated on the required verification and account results | `supplier` |

The design also specifies how the CRM event starts a thread, how results correlate
to that supplier, who records a review decision, and what happens after timeouts,
duplicate events, failed updates, or rejection. The coordinating rulebook contains
handoff and completion policy; detailed verification and finance policy stay with
their respective capabilities. For a small process with one owner, fewer
rulebooks may be the better design.

These are proposed business actions, not claims that a connected provider exposes
operations with these names. Discover and verify the actual operations before
generating runnable integration code.

Creating the `supplier` profile definition establishes its identity keys and
views. It does not create fictional supplier records. Actual entity instances
come from real linked data or an explicitly requested import/upsert flow.

## Review experience

The review workspace has three connected views:

- **Process:** a map grouped by business area with owners, handoffs, and exceptions.
- **Files:** rulebooks, jobs, profiles, and required event mappings, each with
  editable and copyable source. Existing resources show a version diff.
- **Readiness:** requirement coverage, scenario results, connections, unresolved
  questions, and the exact resources selected for creation or activation.

Selecting a process step highlights the implementing rules and jobs. Selecting
code shows the originating requirement. Nontechnical users can review behavior
and examples; developers can inspect the complete generated files.

Unconnected services remain visible with a concrete next step. The agent may
prepare a draft with an unresolved binding, but must not label it operational or
replace a missing check with a successful placeholder. Mocked test results are
clearly distinguished from live provider verification.

## Architecture

### A durable process draft

Add a `ProcessDraft` resource owned and scoped by the workspace and authorized
users. It is the shared state used by the agent and designer UI. Conversation
text alone is not the source of truth.

Its versioned model contains:

- Original description, uploaded source document IDs/versions and extraction
  status, and stable requirement IDs with provenance back to specific passages,
  user statements, or inspected workspace facts.
- Business areas, owners, entities, steps, decisions, handoffs, and outcomes.
- Confirmed decisions, proposed assumptions, questions, and capability gaps.
- Editable understanding revisions and immutable approved understanding snapshots,
  including the approving user, approval time, revision, and content hash.
- Generation runs bound to an approved understanding snapshot, with per-specialist
  assignments, contract revisions, progress, results, and cancellation state.
- Artifact manifest: stable ID, kind, name, purpose, team, source, source hash,
  base version, dependencies, and requirement IDs covered.
- Integration bindings: provider, connected operation/action, input/output
  schema, credential reference, and readiness. Secrets stay out of generated code.
- Trigger definitions, event contracts, entity correlation, and completion policy.
- Scenarios with fixture inputs, mocked services, expected decisions, and outcomes.
- Validation results tied to the draft revision and source hashes.
- Creation/activation receipts with resource IDs, versions, status, and errors.

Draft revisions use optimistic concurrency. An agent update with a stale revision
must not overwrite user changes. Editing code invalidates affected validation and
approval; regeneration changes only the requested artifacts and their necessary
dependents. The process outline is reconciled with source changes rather than
continuing to describe an obsolete implementation.

### Approved understanding as fresh generation context

Create a `ProcessUnderstanding` snapshot when the user confirms the analysis.
It contains the business purpose, requirements and their sources, process model,
proposed resource boundaries, agreed shared contracts, confirmed decisions,
acceptance scenarios, and explicitly unresolved dependencies. Record the user and
exact revision approved; only user approval can produce this snapshot.

A `GenerationRun` references that immutable snapshot ID and hash. Each specialist
starts a fresh task context assembled from the snapshot, its assigned requirements
and artifacts, and relevant verified SDK/integration/workspace facts. Rejected
ideas and tentative discussion from the analysis chat are not silently inherited
as instructions. Source passages remain retrievable by reference when needed to
check meaning, without copying every document into every specialist's prompt.

Fresh context resets the generation task, not the user's conversation. The
universal agent retains the conversation and explains progress while specialists
work from the same confirmed baseline. Runtime identity, permission constraints,
and instruction hierarchy still apply to every fresh task.

Enforce the analysis-to-generation gate in the server/orchestration layer:
generation requires a valid approved snapshot for the current workspace and
caller. Persist that binding before dispatching tasks. Draft understanding edits
do not mutate a running task's snapshot. Once a materially changed understanding
is approved, supersede affected tasks and reject late results from the previous
run. Technical refinements that preserve the approved behavior can be reconciled
within the existing run; changes to business meaning return to understanding review.

### Universal coordinator and specialist subagents

The root `threadify_agent` coordinates the process-design task. It owns the user
conversation, the business requirements, the proposed decomposition, and the final
assembled result. Specialized subagents receive bounded assignments and return
structured proposals to the root. Users do not need to choose or address a
specialist to get work done.

| Agent | Responsibility | Output to the coordinator |
| --- | --- | --- |
| Universal coordinator | Own the conversation, invoke analysis, obtain understanding confirmation, dispatch specialists concurrently, reconcile results, and present the complete proposal | An approved understanding, coordinated generation runs, and one user-facing resource review |
| Process analysis specialist | Interpret explanations and uploaded documents, resolve terminology, propose business decomposition and Threadify mappings, and identify contradictions or missing decisions | A source-linked understanding, proposed shared contracts/resource breakdown, and questions for user review |
| Rulebook specialist | Design policies, prerequisites, decisions, deadlines, imports, and job triggers for the assigned business area | Rulebook files, rule explanations, expected events, and policy scenarios |
| Jobs and integrations specialist | Discover real provider capabilities; design executable actions, event bindings, checkpoints, error handling, and recovery | Job files, verified integration contracts, required bindings, event mappings, and mocked scenarios |
| Entity profile specialist | Reuse or define entity identities, reference keys, metrics, and views across the process | Profile files, reference contracts, and profile scenarios |
| Process review specialist | Independently compare the assembled design with the original requirements and identify omissions, inconsistent handoffs, unsupported claims, and missing failure paths | Findings linked to requirements and artifacts, with proposed corrections |

These are expertise roles, not one new agent per department or generated file.
The rulebook specialist can receive separate bounded tasks for Operations and
Finance, using the same underlying role. Start with jobs and integrations together;
split discovery into its own specialist only if evaluations show a benefit.

The coordinator remains accountable for correctness across boundaries. In
particular, it checks that a rulebook's triggered job exists, its inputs match,
the job records the events consumed by later rules, and entity references and
metric fields agree. Specialist suggestions cannot silently redefine the user's
business policy. Conflicts become focused questions or explicit revisions.

Use specialist instruction modules and typed tools for:

1. Reading and updating the structured draft and its requirements.
2. Inspecting existing rulebooks, jobs, profiles, teams, and connection capabilities.
3. Producing and revising multiple source artifacts with explicit dependencies.
4. Requesting deterministic validation and mocked scenario execution.
5. Opening the matching review view and reporting confirmed creation results.

### Delegation contracts and execution order

Before detailed generation, establish a versioned shared contract containing
resource names, business area ownership, entity reference keys, step/event names,
payload shapes, job inputs and outputs, and handoff/completion behavior. Early
integration discovery can change this proposed contract before it is finalized.
Later contract changes require the coordinator to revise affected dependents.

A generation specialist assignment includes the generation run ID, approved
understanding ID/hash, draft ID and revision, requirement IDs, assigned artifact
IDs, relevant shared contracts, inspected capability evidence, and acceptance
scenarios. Supply the relevant context from the approved process model;
do not require each specialist to reconstruct the process from the entire chat.
Specialists must receive the same confirmed business constraints and context
access restrictions as the coordinator.

Each specialist returns a typed result with the base revision, proposed artifact
changes, dependencies, requirement coverage, assumptions, questions, and evidence
or validation results. Specialists propose patches to their assigned artifacts.
The coordinator applies them through revision-checked tools as the single writer
of assembled draft state. A late result based on changed contracts or user edits
must be reconciled or rerun rather than silently merged.

Use the following execution order:

1. Intake extracts uploaded documents and preserves their source references.
2. The coordinator invokes the process analyst. Read-only resource and integration
   discovery can run alongside analysis and feed its proposed shared contract.
3. The coordinator presents the understanding and questions. The user confirms
   the exact revision, producing the immutable approved snapshot.
4. The coordinator starts a generation run and dispatches independent rulebook,
   job/integration, and profile tasks concurrently with fresh context derived
   from that snapshot. Dependent tasks wait for their prerequisite contracts or
   results; other tasks continue.
5. Deterministic validation checks the assembled artifacts. The process reviewer
   separately assesses business coverage and behavior using requirements and code.
6. The coordinator routes findings back to the responsible specialist, performs
   a bounded repair cycle, and presents the assembled result with open issues.
7. The user edits or approves the exact revision; the Engine applies that approval
   through the creation service described below.

Concurrent delegation is a required runtime capability. The coordinator must be
able to enqueue several independent child tasks in one orchestration step without
waiting for one to finish before starting the next. Use a task graph with bounded
concurrency, per-task status and outputs, and a join before assembled validation.
The configured gateway controls available capacity; the orchestration should
support overlapping tasks whenever capacity permits. Persist task records so the
UI can show queued, running, awaiting input, completed, failed, or cancelled work.

The coordinator can process user corrections and completed task results while
other tasks run. Parallel specialists return proposals; the coordinator's
revision-checked draft updates remain serialized. An interrupted run can resume
valid completed work and retry failed tasks against the same approved snapshot.
Do not re-run every specialist or create duplicate artifacts on a retry.

The reviewer is an additional check, while compiler and scenario results remain
the authority for the properties they actually test. A reviewer saying “looks
correct” does not constitute a passing validation result.

Invoke only the specialists needed for a task. A simple explanation can stay with
the root; a profile-only change may need just the profile specialist and relevant
validation. Bound concurrency, task size, time, token use, and repair attempts.
Preserve completed proposals if one specialist fails, and report the remaining
gap through the universal agent. User cancellation stops outstanding work and
prevents late results from changing the reviewed draft.

All specialists run within the existing authenticated agent runtime initially.
Use the configured model gateway and its concurrency limits; specialized roles
do not require separately deployed services or a different model provider.
Verify the pinned Harnest runtime's delegation, cancellation, credential, and
client-tool behavior before choosing its concrete API. The proposed contracts
should remain independent of that adapter.

The runtime propagates verified company/user identity to each delegated tool
call, with credentials supplied through the credential provider rather than task
text. Give specialists the read, draft-proposal, and validation tools they need.
Keep browser navigation, assembled draft edits, and user-facing questions with
the coordinator. Resource creation and activation remain behind the user-approved
Engine apply action; a specialist has no separate publication authority.

Tool schemas should distinguish business facts from unresolved proposals. Ground
generated code in the Engine's actual SDK types and verified service schemas.
Do not extract executable artifacts from free-form Markdown or invent a provider
API when discovery is unavailable. Human steps need a real recording mechanism;
a sentence saying “ask a person” is not an implemented approval flow.

Creation is initiated by the user's review action against an exact draft revision.
The agent cannot mark its own generated proposal as approved. The server performs
authorization for every resource and integration scope, including team boundaries.

### Deterministic validation

A server-side validation service compiles the reviewed source using the existing
Engine packages and checks the complete manifest before creation. It verifies
resource identities, imports, job references, step/payload contracts, reference
keys, required bindings, permissions, and existing-version conflicts.

Use deterministic checks where schemas and declarations make them possible.
Arbitrary code and business intent cannot be proved correct through static
inspection alone. Combine compiler results with explicit contracts, scenarios,
and a visible requirement-to-artifact mapping.

Extend the existing job testing support for process scenarios with mocked HTTP,
Fused, and Nango operations; keep live-operation flags disabled in normal design
validation. Test rule decisions, job results, subsequent events, and completion
together. A profile test may legitimately return no data for a new customer;
validate its definition and fixtures without treating an empty workspace as failure.

### Creation and activation

Add an Engine apply service that accepts the reviewed draft revision, manifest
hash, expected resource versions, and an idempotency key. It rechecks permissions
and conflicts and reuses the rulebook/job/profile service validation and persistence
logic. Do not let the model submit a different compiled program from the source
shown to the user: compile that reviewed source on the server.

Initially, create draft versions in dependency order with a durable per-artifact
journal. If a later save fails, show the exact resources already created and let
the same operation resume without duplicating them. Do not claim the existing
independent sync APIs provide a transaction across the whole process. Block
activation until the required artifact set and bindings are ready.

Activation is a distinct operation over exact saved versions. Check imports,
runtime dependency resolution, and concurrent changes before promotion. Until
activation can guarantee a consistent dependency set, avoid a “launch everything”
claim; expose supported resource promotions and their results explicitly. An atomic
process release would require a deliberate extension to the existing service and
runtime version-resolution boundaries.

## Existing foundations and gaps

Confirmed in the repository:

- The existing [agent provider](../../web/app/components/agent/AgentProvider.tsx)
  wraps the application's route tree and renders the
  [bottom-right launcher](../../web/app/components/agent/AgentToggleButton.tsx).
  Process design extends this universal agent's capabilities.
- The [root agent](../../threadify-agent/agent.py) declares one `threadify_agent`.
  The [subagents directory](../../threadify-agent/subagents/_README.md) currently
  contains only scaffolding, and the runtime build includes that directory.
  Specialist definitions and delegation behavior are new work.
- The [agent instructions](../../threadify-agent/instructions.md) and
  [draft tool](../../threadify-agent/tools/open_rulebook_draft.py) currently support
  one local rulebook draft intended for copying to a repo and CLI upload.
- The [frontend tool host](../../web/app/components/agent/client-tools.ts) already
  checks draft revisions, but has no multi-artifact process state or apply action.
- Rulebook, job, and profile services already expose versioned sync requests with
  base versions and draft/publish behavior:
  [rulebooks](../../threadify-go/internal/service/rulebook_api.go),
  [jobs](../../threadify-go/internal/service/job.go), and
  [profiles](../../threadify-go/internal/service/profile_code_api.go).
- The job service supports test inputs and mocked HTTP, Fused, and Nango calls.
  The [job SDK](../../threadify-go/pkg/job/jobs.d.ts) exposes checkpointed steps
  and provider calls, with provider-specific idempotency limitations.
- Connector routes include Fused OpenAPI discovery and webhook/event mapping
  support; the agent does not yet have the complete typed discovery workflow.

The principal new work is the durable process model, coordinator and specialists,
decomposition behavior, integration discovery, multi-file review, validation across
artifacts, and reliable approved creation. A prompt change alone does not deliver
this product.

## Delivery sequence and quality bar

1. **Analyze and confirm:** onboarding explanation/document intake, the universal
   agent and contextual page entry points, source-linked process analysis,
   editable understanding, and revision-bound user confirmation.
2. **Generate and review:** approved understanding snapshots, fresh specialist
   contexts, concurrent task orchestration, shared contracts, durable artifact
   drafts, source editing/copy/export, and requirement coverage.
3. **Validate and create:** grounded integration bindings, deterministic checks,
   mocked scenario testing, and approved creation of all required draft resources
   with conflict handling and resumable receipts. This completes the core
   description-to-created-resources journey.
4. **Operate and evolve:** supported activation, live execution feedback, revisions
   to existing processes, and stronger release consistency across dependencies.

Evaluate the agent against representative business narratives with independently
written expected policies and outcomes. Include a complete new process, an
underspecified account, several business areas, existing reusable resources,
missing connections, a long description, and edits to an established process.
Include several uploaded documents, contradictions between documents, incomplete
extraction, and user corrections that supersede a document's business policy.

Measure whether the output covers each stated requirement, asks about material
ambiguity, chooses understandable boundaries, preserves user edits, produces
compilable code, uses real service contracts, and passes success/failure scenarios.
Include duplicate deliveries, retries, rejected checks, manual decisions,
timeouts, stale drafts, and interrupted creation. Test that design validation
performs no live external updates and creation does not occur before approval.

Evaluate delegation itself: inconsistent event names between specialists,
conflicting reference keys, stale results after manual edits, specialist failures,
cancellation, caller identity propagation, and duplicate work. Compare quality,
latency, and model usage with a single-agent baseline. Keep additional delegation
only where it improves the complete process-design outcome.

Verify the new phase boundary: no generation before understanding confirmation,
every child task bound to the approved snapshot, no rejected analysis assumptions
in fresh generation context, and no saving before resource approval. Demonstrate
that independent tasks overlap when the configured capacity allows it, dependent
tasks wait correctly, and stale or cancelled tasks cannot update the current run.
Measure analysis accuracy separately from code generation quality so a technically
valid implementation of a misunderstood process is still an evaluation failure.

Track time and user effort to reach an approved working process, alongside
technical correctness. Compilation alone is not evidence that the agent understood
the business. Set numerical release thresholds after establishing a baseline with
representative users and an evaluation corpus.
