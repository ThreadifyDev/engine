# Process design implementation contract

All paths below are under `/v1/process-designs`. Responses return the process
object directly, except list `{ items: Process[] }`, references, and validation.
All reads/writes are authenticated, require `agent.use`, and are scoped to both
the current company and user. No caller-supplied owner IDs. Errors use
`{ message: string }` and appropriate HTTP codes (409 for stale revisions/runs).
Stored process state is bounded to 64 MiB, individual JSON requests to 16 MiB,
task results to 1 MiB, and artifact sources to 200,000 bytes. A run has at most
512 tasks; understanding has at most 1,000 requirements and 64 artifact plans.

```ts
type ArtifactKind = 'rulebook' | 'job' | 'profile' | 'webhook';
type ArtifactPlan = {
  id: string; kind: ArtifactKind; name: string; area: string; purpose: string;
  requirementIds: string[]; dependsOn: string[];
};
type Understanding = {
  summary: string; process: string; contracts: string;
  requirements: { id: string; text: string; sources: string[] }[];
  artifacts: ArtifactPlan[]; questions: string[]; gaps: string[];
};
type Artifact = ArtifactPlan & { source: string; notes?: string };
type Document = {
  id: string; name: string; mediaType: string; size: number;
  text: string; sections: { label: string; text: string }[];
  warnings: string[]; status: 'ready' | 'partial';
};
type Task = {
  id: string; role: string; label: string;
  status: 'queued' | 'running' | 'completed' | 'failed' | 'cancelled';
  result?: unknown; error?: string;
  claim?: string; leaseExpiresAt?: string;
};
type Run = {
  id: string; phase: 'analysis' | 'generation';
  status: 'running' | 'completed' | 'failed' | 'cancelled';
  approvalHash?: string; tasks: Task[];
};
type Receipt = { artifactId: string; kind: ArtifactKind; name: string; id: string; version: number };
type Process = {
  id: string; title: string; description: string; revision: number;
  documents: Document[]; understanding?: Understanding;
  intakeQuestion?: { question: string; options: string[]; multiple: boolean };
  approval?: { id: string; hash: string; revision: number; approvedAt: string };
  artifacts: Artifact[]; run?: Run; receipts: Receipt[];
  review?: string; updatedAt: string;
};
```

- `GET /`: list current user's saved processes (document content can be omitted).
- `POST /`: create `{ title, description }`.
- `GET /:designID`: complete process.
- `GET /:designID?progress=1`: lightweight `{ id, revision, run?, updatedAt }`.
  Task result content is omitted except `result.review`. Poll this for task
  progress and load the full design only when the source revision changes.
- `PUT /:designID`: `{ revision, title?, description?, understanding?, artifacts? }`.
  Source/understanding edits invalidate approval and active runs. Artifact edits
  invalidate resource validation and active generation, but preserve understanding
  approval when meaning is unchanged. All manual updates require exact revision.
- During onboarding, send a separate `PUT` with `{ revision, intakeQuestion }`
  to save one pending card. Send `{ revision, intakeAnswer: string }` to append
  that question and answer to the explanation and clear the card atomically.
  A new source edit or analysis invalidates the card. Stale replies return 409.
  The draft list omits pending questions. A full read restores the card.
- `POST /:designID/documents`: multipart `file` and `revision`; extracts and appends
  a document. `DELETE /:designID/documents/:documentID` with `{ revision }` removes it.
- `POST /:designID/approve`: `{ revision }`; browser-session-only understanding
  approval, blocked while questions remain or analysis is unfinished. Snapshot
  hash covers the exact understanding. Returns updated process.
- `POST /:designID/runs`: `{ revision, phase, tasks: { id, role, label }[] }`.
  Returns updated process with server run ID. Generation requires approved
  understanding. A repeated call for an already-running phase returns 409.
- `PATCH /:designID/runs/:runID/tasks/:taskID`: `{ claim, status, result?, error? }`.
  Claim is a caller-generated UUID per task attempt. Running acquires a five-minute
  lease; the same claim can renew it. Another active claim returns 409. Completion
  or failure must use the active claim. An expired claim can be reclaimed by a new
  attempt, and late results from the former owner are rejected. Completed results
  are immutable (same-claim, identical-result retries are idempotent).
  Reject stale/cancelled run IDs; bound output sizes. Task status changes do not
  change the source revision. Results are durable and retrievable for resume.
- `POST /:designID/runs/:runID/complete`: analysis `{ understanding }`; generation
  `{ artifacts, review }`. All tasks must be completed. Analysis saves a new
  unapproved understanding; generation verifies the approval hash still matches.
- `POST /:designID/runs/:runID/cancel`: cancel work; reject subsequent writes.
- `POST /:designID/validate`: `{ revision }` ->
  `{ valid: boolean, artifacts: { id: string, valid: boolean, errors: string[] }[] }`.
  Compile reviewed TypeScript server-side, sandbox-validate definitions and
  dependency identities. Never run external effects during validation.
- `POST /:designID/apply`: `{ revision }`; browser-session-only resource approval.
  Validate exact reviewed sources, check current resource permissions, save draft
  versions in dependency order, record per-artifact receipts, and resume safely
  after partial failure. Never publish/activate. Only new resource names in this
  first implementation; existing resources must produce a conflict, not overwrite.
  Deterministic resource IDs permit recovery of the exact original draft if its
  resource commit succeeds but the receipt commit is interrupted. Recovery checks
  company, creator, current team scope, name, source, compiled code, and draft v1;
  other resources are never adopted or changed.
- `GET /references`: authenticated SDK declarations keyed by artifact kind.
  Integration discovery continues through permission-checked existing tools.

The Python agent exposes fixed-purpose read, analyze, generate and revise tools;
it exposes no understanding approval or resource apply tool. The universal agent
opens setup in its sidebar or a saved review at `/u/processes/:designID`. UI buttons save/approve through
the Engine and ask the universal agent to call the matching orchestration tool.

Large-input analysis uses bounded parallel chunks, hierarchical synthesis, and a
final structured understanding. Generation starts fresh per artifact from only
the approved understanding, assigned plan and verified references. All specialist
results pass strict JSON/schema validation before persistence. Progress is polled
from the Engine; agent sessions may be ephemeral while process state is durable.
