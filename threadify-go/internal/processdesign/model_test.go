package processdesign

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/pkg/processdocs"
)

func understanding() *Understanding {
	return &Understanding{Summary: "Verify suppliers", Process: "Operations verifies each supplier before finance creates an account.", Contracts: "supplier_id identifies the supplier", Requirements: []Requirement{{ID: "verify", Text: "Verify supplier registration", Sources: []string{"description"}}}, Artifacts: []ArtifactPlan{{ID: "verification", Kind: "job", Name: "verify_supplier", Area: "Operations", Purpose: "Verify registration", RequirementIDs: []string{"verify"}, DependsOn: []string{}}}, Questions: []string{}, Gaps: []string{}}
}
func approved(t *testing.T) *Process {
	t.Helper()
	p, err := New("Supplier onboarding", "Verify each supplier.")
	require.NoError(t, err)
	require.NoError(t, p.Edit(Edit{Revision: 1, Understanding: understanding()}))
	require.NoError(t, p.Approve(p.Revision))
	return p
}
func jobArtifact(p *Process) Artifact {
	return Artifact{ArtifactPlan: p.Understanding.Artifacts[0], Source: `import {job} from "@threadify/jobs"; export default job("verify_supplier", {run(ctx) {}});`}
}

func TestCandidateChecksDependenciesBeforeOtherAuthorsFinish(t *testing.T) {
	p := approved(t)
	u := understanding()
	plan := ArtifactPlan{ID: "policy", Kind: "rulebook", Name: "supplier_policy", Area: "Operations", Purpose: "Verify", RequirementIDs: []string{"verify"}, DependsOn: []string{"verification"}}
	u.Artifacts = append(u.Artifacts, plan)
	require.NoError(t, p.Edit(Edit{Revision: p.Revision, Understanding: u}))
	require.NoError(t, p.Approve(p.Revision))
	a := Artifact{ArtifactPlan: plan, Source: `import {rulebook,buildRule} from "@threadify/rules"; export default rulebook("supplier_policy",[buildRule("verify",{on:"started",check(ctx){ctx.triggerStep("verify_supplier")}})]);`}
	v, err := ValidateCandidate(p, a)
	require.NoError(t, err)
	require.True(t, v.Valid, v)
	require.Empty(t, p.Artifacts, "candidate checking must not save a resource")
	a.Source = strings.Replace(a.Source, `ctx.triggerStep("verify_supplier")`, `const target = "verify_supplier"; ctx.triggerStep(target)`, 1)
	v, err = ValidateCandidate(p, a)
	require.NoError(t, err)
	require.False(t, v.Valid)
	require.Contains(t, v.Artifacts[0].Errors, "Use literal job names so all job dependencies can be validated")
	p.Approval = nil
	_, err = ValidateCandidate(p, a)
	require.ErrorContains(t, err, "Confirm understanding")
}

func TestUnderstandingApprovalGatesGenerationAndChangesInvalidate(t *testing.T) {
	p, err := New("Suppliers", "A process")
	require.NoError(t, err)
	start := Start{Revision: p.Revision, Phase: "generation", Tasks: []Task{{ID: "job", Role: "jobs", Label: "Write job"}}}
	require.ErrorContains(t, p.Start(start), "Confirm")
	u := understanding()
	u.Questions = []string{"Which verification service?"}
	require.NoError(t, p.Edit(Edit{Revision: p.Revision, Understanding: u}))
	require.ErrorContains(t, p.Approve(p.Revision), "questions")
	u.Questions = []string{}
	require.NoError(t, p.Edit(Edit{Revision: p.Revision, Understanding: u}))
	require.NoError(t, p.Approve(p.Revision))
	require.NotEmpty(t, p.Approval.Hash)
	start.Revision = p.Revision
	require.NoError(t, p.Start(start))
	runID := p.Run.ID
	text := "Changed company policy"
	require.NoError(t, p.Edit(Edit{Revision: p.Revision, Description: &text}))
	require.Nil(t, p.Approval)
	require.Nil(t, p.Understanding)
	require.Equal(t, "cancelled", p.Run.Status)
	require.ErrorContains(t, p.UpdateTask(runID, "job", TaskUpdate{Claim: "a8cbadbc-96cc-4fa1-9310-35d4f885bc99", Status: "completed", Result: json.RawMessage(`{}`)}), "no longer active")
}

func TestTaskResultsCanResumeButCannotOverwriteCompletedWork(t *testing.T) {
	p := approved(t)
	revision := p.Revision
	require.NoError(t, p.Start(Start{Revision: revision, Phase: "generation", Tasks: []Task{{ID: "job", Role: "jobs"}, {ID: "review", Role: "review"}}}))
	id := p.Run.ID
	require.ErrorContains(t, p.Complete(id, Complete{Artifacts: []Artifact{jobArtifact(p)}}), "All tasks")
	require.NoError(t, p.UpdateTask(id, "job", TaskUpdate{Claim: "a8cbadbc-96cc-4fa1-9310-35d4f885bc99", Status: "running"}))
	require.NoError(t, p.UpdateTask(id, "job", TaskUpdate{Claim: "a8cbadbc-96cc-4fa1-9310-35d4f885bc99", Status: "failed", Error: "Provider unavailable"}))
	require.NoError(t, p.UpdateTask(id, "job", TaskUpdate{Claim: "a8cbadbc-96cc-4fa1-9310-35d4f885bc99", Status: "running"}))
	result := TaskUpdate{Claim: "a8cbadbc-96cc-4fa1-9310-35d4f885bc99", Status: "completed", Result: json.RawMessage(`{"source":"reviewable code"}`)}
	require.NoError(t, p.UpdateTask(id, "job", result))
	require.NoError(t, p.UpdateTask(id, "job", result))
	require.ErrorContains(t, p.UpdateTask(id, "job", TaskUpdate{Claim: "a8cbadbc-96cc-4fa1-9310-35d4f885bc99", Status: "completed", Result: json.RawMessage(`{"source":"different"}`)}), "cannot be replaced")
	require.Equal(t, revision, p.Revision, "progress does not invalidate the user's source revision")
	require.NoError(t, p.UpdateTask(id, "review", TaskUpdate{Claim: "a8cbadbc-96cc-4fa1-9310-35d4f885bc99", Status: "running"}))
	require.NoError(t, p.UpdateTask(id, "review", TaskUpdate{Claim: "a8cbadbc-96cc-4fa1-9310-35d4f885bc99", Status: "completed", Result: json.RawMessage(`{}`)}))
	require.NoError(t, p.Complete(id, Complete{Artifacts: []Artifact{jobArtifact(p)}, Review: "Integration binding remains unresolved"}))
	require.Equal(t, "completed", p.Run.Status)
	require.Len(t, p.Artifacts, 1)
	require.NotNil(t, p.Approval)
}

func TestRepairProgressSurvivesHeartbeatAndClearsAtCompletion(t *testing.T) {
	p := approved(t)
	require.NoError(t, p.Start(Start{Revision: p.Revision, Phase: "generation", Tasks: []Task{{ID: "job", Role: "job"}}}))
	claim := "a8cbadbc-96cc-4fa1-9310-35d4f885bc99"
	update := func(u TaskUpdate) error {
		u.Claim = claim
		return p.UpdateTask(p.Run.ID, "job", u)
	}
	require.Error(t, update(TaskUpdate{Status: "running", RepairAttempt: 3}))
	require.NoError(t, update(TaskUpdate{Status: "running", RepairAttempt: 1}))
	require.NoError(t, update(TaskUpdate{Status: "running"}))
	require.Equal(t, 1, ProgressOf(p).Run.Tasks[0].RepairAttempt)
	require.NoError(t, update(TaskUpdate{Status: "completed", Result: json.RawMessage(`{}`)}))
	require.Zero(t, ProgressOf(p).Run.Tasks[0].RepairAttempt)
}

func TestTaskClaimsRejectDuplicateWorkersAndExpiredResults(t *testing.T) {
	p := approved(t)
	require.NoError(t, p.Start(Start{Revision: p.Revision, Phase: "generation", Tasks: []Task{{ID: "job", Role: "jobs"}}}))
	const first = "a8cbadbc-96cc-4fa1-9310-35d4f885bc99"
	const second = "b8cbadbc-96cc-4fa1-9310-35d4f885bc99"
	run := p.Run.ID
	require.ErrorContains(t, p.UpdateTask(run, "job", TaskUpdate{Status: "running"}), "claim UUID")
	require.NoError(t, p.UpdateTask(run, "job", TaskUpdate{Claim: first, Status: "running"}))
	require.NoError(t, p.UpdateTask(run, "job", TaskUpdate{Claim: first, Status: "running"}))
	require.ErrorContains(t, p.UpdateTask(run, "job", TaskUpdate{Claim: second, Status: "running"}), "another invocation")
	p.Run.Tasks[0].LeaseExpiresAt = time.Now().Add(-time.Second).Format(time.RFC3339Nano)
	require.ErrorContains(t, p.UpdateTask(run, "job", TaskUpdate{Claim: first, Status: "completed", Result: json.RawMessage(`{}`)}), "expired")
	require.NoError(t, p.UpdateTask(run, "job", TaskUpdate{Claim: second, Status: "running"}))
	require.ErrorContains(t, p.UpdateTask(run, "job", TaskUpdate{Claim: first, Status: "completed", Result: json.RawMessage(`{}`)}), "another invocation")
	require.NoError(t, p.UpdateTask(run, "job", TaskUpdate{Claim: second, Status: "completed", Result: json.RawMessage(`{}`)}))
}

func TestArtifactIdentityCannotDriftFromApprovedPlan(t *testing.T) {
	p := approved(t)
	a := jobArtifact(p)
	a.Name = "unapproved_name"
	require.ErrorContains(t, p.Edit(Edit{Revision: p.Revision, Artifacts: &[]Artifact{a}}), "differ")
	a = jobArtifact(p)
	require.NoError(t, p.Edit(Edit{Revision: p.Revision, Artifacts: &[]Artifact{a}}))
	require.NotNil(t, p.Approval)
	require.ErrorContains(t, p.Edit(Edit{Revision: p.Revision - 1, Artifacts: &[]Artifact{a}}), "changed")
	p.Receipts = []Receipt{{ArtifactID: a.ID, ID: "created", Version: 1}}
	require.ErrorContains(t, p.Edit(Edit{Revision: p.Revision, Artifacts: &[]Artifact{a}}), "already been created")
}

func TestArtifactSummaryPersistsWithoutChangingApproval(t *testing.T) {
	p := approved(t)
	approval := *p.Approval
	a := jobArtifact(p)
	a.Summary = "Verifies supplier registration before activation. Provider setup remains required."
	a.Notes = "Detailed SDK references remain separate from the public summary."
	require.NoError(t, p.Edit(Edit{Revision: p.Revision, Artifacts: &[]Artifact{a}}))
	data, err := encode(p)
	require.NoError(t, err)
	var saved Process
	require.NoError(t, json.Unmarshal(data, &saved))
	require.Equal(t, a, saved.Artifacts[0])
	require.Equal(t, approval, *saved.Approval)
	a.Summary = strings.Repeat("界", 600)
	_, err = ValidateCandidate(p, a)
	require.NoError(t, err)
	a.Summary += "界"
	_, err = ValidateCandidate(p, a)
	require.ErrorContains(t, err, "600 characters")
	require.ErrorContains(t, p.Edit(Edit{Revision: p.Revision, Artifacts: &[]Artifact{a}}), "600 characters")
	require.Equal(t, saved.Artifacts, p.Artifacts)
	require.Equal(t, saved.Revision, p.Revision)
}

func TestDependencyCyclesAndUnknownRequirementsAreRejected(t *testing.T) {
	u := understanding()
	u.Artifacts[0].DependsOn = []string{"verification"}
	require.ErrorContains(t, validateUnderstanding(u), "cycle")
	u = understanding()
	u.Artifacts[0].DependsOn = []string{"missing"}
	require.ErrorContains(t, validateUnderstanding(u), "Unknown")
	u = understanding()
	u.Artifacts[0].RequirementIDs = []string{"invented"}
	require.ErrorContains(t, validateUnderstanding(u), "unknown requirement")
}

func TestValidateCompilesReviewedSourceWithoutRunningJobs(t *testing.T) {
	p := approved(t)
	a := jobArtifact(p)
	a.Source = `import {job} from "@threadify/jobs"; interface Input { value: string }; export default job("verify_supplier", {async run(ctx) { throw new Error("must not run during validation"); }});`
	p.Artifacts = []Artifact{a}
	v, compiled := Validate(p)
	require.True(t, v.Valid, v)
	require.Len(t, compiled, 1)
	require.NotContains(t, compiled[0].JavaScript, "interface Input")
	p.Artifacts[0].Source = `import {job} from "@threadify/jobs"; export default job("unexpected", {run(ctx) {}});`
	v, _ = Validate(p)
	require.False(t, v.Valid)
	require.Contains(t, v.Artifacts[0].Errors[0], "reviewed resource")
	p.Artifacts[0].Source = `import {job} from "@threadify/jobs"; export default job("verify_supplier", {run(ctx) {`
	v, _ = Validate(p)
	require.False(t, v.Valid)
	require.Contains(t, v.Artifacts[0].Errors[0], "TypeScript")
}

func TestValidateRejectsUnresolvedAndDynamicJobReferences(t *testing.T) {
	for _, call := range []string{
		`ctx.triggerStep("missing")`, `ctx.triggerStep(ctx.thread.refs.job)`,
		`const {triggerStep} = ctx; triggerStep("missing")`,
		`const {triggerStep} = ctx; triggerStep(ctx.thread.refs.job)`,
		`ctx["triggerStep"]("missing")`, `ctx["triggerStep"](ctx.thread.refs.job)`,
		`ctx.triggerStep("prefix_" + ctx.thread.refs.job)`,
		`const {triggerStep:send}=ctx; send("missing")`,
		`const send=ctx.triggerStep; send(ctx.thread.refs.job)`,
		`ctx.triggerStep(...["missing"])`,
	} {
		p := approved(t)
		p.Understanding.Artifacts[0].Kind = "rulebook"
		p.Understanding.Artifacts[0].Name = "onboard"
		require.NoError(t, p.Approve(p.Revision))
		p.Artifacts = []Artifact{{ArtifactPlan: p.Understanding.Artifacts[0], Source: `import {rulebook,buildRule} from "@threadify/rules"; export default rulebook("onboard",[buildRule("verify",{on:"started",check(ctx){` + call + `;}})]);`}}
		v, _ := Validate(p)
		require.False(t, v.Valid, "unresolved job call: %s", call)
		require.NotEmpty(t, v.Artifacts[0].Errors)
	}
}

func TestValidateAcceptsDeclaredJobDependencies(t *testing.T) {
	for _, call := range []string{`ctx.triggerStep("verify_supplier")`, `const {triggerStep} = ctx; triggerStep("verify_supplier")`, `ctx["triggerStep"]("verify_supplier")`,
		`const {triggerStep:send}=ctx;send("verify_supplier")`,
		`const log='triggerStep("fake")'; const other={triggerStep(){}}; other.triggerStep("unrelated")`,
	} {
		p := approved(t)
		plan := ArtifactPlan{ID: "policy", Kind: "rulebook", Name: "onboard", Area: "Operations", Purpose: "Request supplier verification", RequirementIDs: []string{"verify"}, DependsOn: []string{"verification"}}
		p.Understanding.Artifacts = append(p.Understanding.Artifacts, plan)
		require.NoError(t, p.Approve(p.Revision))
		p.Artifacts = []Artifact{jobArtifact(p), {ArtifactPlan: plan, Source: `import {rulebook,buildRule} from "@threadify/rules"; export default rulebook("onboard",[buildRule("verify",{on:"started",check(ctx){` + call + `;}})]);`}}
		v, _ := Validate(p)
		require.True(t, v.Valid, "%s: %+v", call, v.Artifacts)
	}
}

func TestUserRequirementsSurviveDocumentUploadsWithoutDuplicateEvidence(t *testing.T) {
	p := approved(t)
	u := understanding()
	u.Requirements[0].Text = "Use the new verification service.\nRequire finance approval for £500 or more."
	u.Requirements[0].Sources = []string{"document-1:section-2", "user-correction", "description", "document-1:section-2"}
	u.Requirements = append(u.Requirements, Requirement{ID: "manual", Text: "Keep the supplier's original receipt.", Sources: []string{"user-defined"}})
	require.NoError(t, p.Edit(Edit{Revision: p.Revision, Understanding: u}))
	require.Contains(t, p.Description, "verify: "+u.Requirements[0].Text)
	require.Contains(t, p.Description, "manual: "+u.Requirements[1].Text)
	require.Contains(t, p.Description, "supersedes conflicting earlier material")
	require.Equal(t, []string{"document-1:section-2", "description"}, p.Understanding.Requirements[0].Sources)
	require.Equal(t, []string{"description"}, p.Understanding.Requirements[1].Sources)
	require.Contains(t, u.Requirements[0].Sources, "user-correction", "normalization must not mutate the caller's object")
	savedDescription := p.Description
	// Retry the original marked payload, then save the normalized payload.
	require.NoError(t, p.Edit(Edit{Revision: p.Revision, Understanding: u}))
	require.NoError(t, p.Edit(Edit{Revision: p.Revision, Understanding: p.Understanding}))
	require.Equal(t, savedDescription, p.Description)
	require.NoError(t, p.AddDocument(p.Revision, processdocs.Document{Name: "older-policy.txt", Text: "Use the old verification service.", Status: "ready"}))
	require.Nil(t, p.Understanding)
	require.Nil(t, p.Approval)
	require.Equal(t, savedDescription, p.Description, "document reanalysis must retain corrections as source evidence")
}

func TestUserRequirementLimitsAndRevisionsAreAtomic(t *testing.T) {
	p := approved(t)
	p.Description = strings.Repeat("x", 2<<20)
	p.Understanding.Requirements[0].Sources = []string{"user-correction"}
	before, err := json.Marshal(p)
	require.NoError(t, err)
	newTitle := "Must not replace the saved title on failure"
	require.ErrorContains(t, p.Edit(Edit{Revision: p.Revision, Title: &newTitle, Understanding: p.Understanding}), "2 MB")
	after, err := json.Marshal(p)
	require.NoError(t, err)
	require.JSONEq(t, string(before), string(after))
	require.ErrorContains(t, p.Edit(Edit{Revision: p.Revision - 1, Understanding: p.Understanding}), "changed")
	after, err = json.Marshal(p)
	require.NoError(t, err)
	require.JSONEq(t, string(before), string(after))
	// A simultaneous source edit is the base for the correction and is checked
	// before mutating the old process, allowing the user to shorten a full source.
	shorter := "A revised business description."
	require.NoError(t, p.Edit(Edit{Revision: p.Revision, Description: &shorter, Understanding: p.Understanding}))
	require.True(t, strings.HasPrefix(p.Description, shorter))
	require.Contains(t, p.Description, "verify: "+p.Understanding.Requirements[0].Text)
}

func TestRevertingUserCorrectionRecordsTheLatestIntent(t *testing.T) {
	p := approved(t)
	u := understanding()
	u.Requirements[0].Sources = []string{"user-correction"}
	for _, text := range []string{"Use service A.", "Use service B.", "Use service A."} {
		u.Requirements[0].Text = text
		require.NoError(t, p.Edit(Edit{Revision: p.Revision, Understanding: u}))
	}
	require.Equal(t, 2, strings.Count(p.Description, "verify: Use service A."))
	require.Greater(t, strings.LastIndex(p.Description, "verify: Use service A."), strings.LastIndex(p.Description, "verify: Use service B."))
}

func TestIntakeResumesAfterReloadAndRecordsAnswerOnce(t *testing.T) {
	p, err := New("Returns", "A customer asks to return an item.")
	require.NoError(t, err)
	q := &IntakeQuestion{Question: "Who approves returns?", Options: []string{"Support", "Manager"}, Multiple: true}
	require.NoError(t, p.Edit(Edit{Revision: 1, IntakeQuestion: q}))
	require.NotContains(t, p.Description, "approves")
	raw, err := json.Marshal(p)
	require.NoError(t, err)
	var saved Process
	require.NoError(t, json.Unmarshal(raw, &saved))
	require.Equal(t, q, saved.IntakeQuestion)
	answer := "Support\nManager"
	require.Error(t, saved.Edit(Edit{Revision: 1, IntakeAnswer: &answer}))
	require.Error(t, saved.Edit(Edit{Revision: 2, IntakeQuestion: q}))
	require.NoError(t, saved.Edit(Edit{Revision: 2, IntakeAnswer: &answer}))
	require.Nil(t, saved.IntakeQuestion)
	require.Contains(t, saved.Description, p.Description)
	require.Contains(t, saved.Description, q.Question)
	require.Contains(t, saved.Description, answer)
	require.Error(t, saved.Edit(Edit{Revision: 3, IntakeAnswer: &answer}))
	require.Equal(t, 3, saved.Revision)
	require.Equal(t, 1, strings.Count(saved.Description, answer))
}

func TestIntakeRejectsInvalidCardsAndProtectsReview(t *testing.T) {
	p, _ := New("Returns", "Customer asks for refund")
	q := &IntakeQuestion{Question: "Who approves?"}
	require.Error(t, p.Edit(Edit{Revision: 1, IntakeQuestion: &IntakeQuestion{Question: q.Question, Options: []string{"Team", " Team "}}}))
	require.Error(t, p.Edit(Edit{Revision: 1, IntakeQuestion: q, Understanding: understanding()}))
	require.NoError(t, p.Edit(Edit{Revision: 1, IntakeQuestion: q}))
	require.NoError(t, p.Start(Start{Revision: 2, Phase: "analysis", Tasks: []Task{{ID: "verify", Role: "analyst", Label: "Verify returns"}}}))
	require.Nil(t, p.IntakeQuestion)
	require.Error(t, p.Edit(Edit{Revision: p.Revision, IntakeQuestion: q}))
	reviewed := approved(t)
	require.Error(t, reviewed.Edit(Edit{Revision: reviewed.Revision, IntakeQuestion: q}))
	require.NotNil(t, reviewed.Approval)
}
