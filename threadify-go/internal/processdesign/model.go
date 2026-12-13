// Package processdesign owns the reviewable state of agent-assisted onboarding.
// Agent task results are proposals; browser approvals are separate transitions.
package processdesign

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/threadify/engine/pkg/processdocs"
)

const MaxDesignBytes = 64 << 20
const MaxRequestBytes = 16 << 20
const MaxArtifacts = 64
const MaxTasks = 512
const MaxDocumentCharacters = 10_000

type Error struct {
	Code    int
	Message string
}

func (e *Error) Error() string      { return e.Message }
func invalid(message string) error  { return &Error{400, message} }
func conflict(message string) error { return &Error{409, message} }

var ErrNotFound = &Error{404, "Process design not found"}

type ArtifactPlan struct {
	ID             string   `json:"id"`
	Kind           string   `json:"kind"`
	Name           string   `json:"name"`
	Area           string   `json:"area"`
	Purpose        string   `json:"purpose"`
	RequirementIDs []string `json:"requirementIds"`
	DependsOn      []string `json:"dependsOn"`
}
type Requirement struct {
	ID      string   `json:"id"`
	Text    string   `json:"text"`
	Sources []string `json:"sources"`
}
type Understanding struct {
	Summary      string         `json:"summary"`
	Process      string         `json:"process"`
	Contracts    string         `json:"contracts"`
	Requirements []Requirement  `json:"requirements"`
	Artifacts    []ArtifactPlan `json:"artifacts"`
	Questions    []string       `json:"questions"`
	Gaps         []string       `json:"gaps"`
}
type Artifact struct {
	ArtifactPlan
	Source  string `json:"source"`
	Summary string `json:"summary,omitempty"`
	Notes   string `json:"notes,omitempty"`
}
type Document struct {
	ID string `json:"id"`
	processdocs.Document
}
type Approval struct {
	ID         string `json:"id"`
	Hash       string `json:"hash"`
	Revision   int    `json:"revision"`
	ApprovedAt string `json:"approvedAt"`
}
type Task struct {
	RepairAttempt  int             `json:"repairAttempt,omitempty"`
	ID             string          `json:"id"`
	Role           string          `json:"role"`
	Label          string          `json:"label"`
	Status         string          `json:"status"`
	Result         json.RawMessage `json:"result,omitempty"`
	Error          string          `json:"error,omitempty"`
	Claim          string          `json:"claim,omitempty"`
	LeaseExpiresAt string          `json:"leaseExpiresAt,omitempty"`
}
type Run struct {
	ID           string `json:"id"`
	Phase        string `json:"phase"`
	Status       string `json:"status"`
	ApprovalHash string `json:"approvalHash,omitempty"`
	Tasks        []Task `json:"tasks"`
}
type Receipt struct {
	ArtifactID string `json:"artifactId"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	ID         string `json:"id"`
	Version    int    `json:"version"`
	SourceHash string `json:"sourceHash,omitempty"`
}

// IntakeQuestion is kept separately from evidence until the user answers.
type IntakeQuestion struct {
	Question string   `json:"question"`
	Options  []string `json:"options"`
	Multiple bool     `json:"multiple"`
}

type Process struct {
	IntakeQuestion *IntakeQuestion `json:"intakeQuestion,omitempty"`
	ID             string          `json:"id"`
	Title          string          `json:"title"`
	Description    string          `json:"description"`
	Revision       int             `json:"revision"`
	Documents      []Document      `json:"documents"`
	Understanding  *Understanding  `json:"understanding,omitempty"`
	Approval       *Approval       `json:"approval,omitempty"`
	Artifacts      []Artifact      `json:"artifacts"`
	Run            *Run            `json:"run,omitempty"`
	Receipts       []Receipt       `json:"receipts"`
	Review         string          `json:"review,omitempty"`
	UpdatedAt      string          `json:"updatedAt"`
	// Populated only by list projection; full designs carry the actual content.
	HasUnderstanding bool `json:"hasUnderstanding,omitempty"`
	ArtifactCount    int  `json:"artifactCount,omitempty"`
}
type Progress struct {
	ID        string `json:"id"`
	Revision  int    `json:"revision"`
	Run       *Run   `json:"run,omitempty"`
	UpdatedAt string `json:"updatedAt"`
}

func ProgressOf(p *Process) *Progress {
	result := &Progress{ID: p.ID, Revision: p.Revision, UpdatedAt: p.UpdatedAt}
	if p.Run != nil {
		run := *p.Run
		run.Tasks = append([]Task(nil), p.Run.Tasks...)
		for i := range run.Tasks {
			task := &run.Tasks[i]
			var review struct {
				Review string `json:"review"`
			}
			_ = json.Unmarshal(task.Result, &review)
			task.Result = nil
			if review.Review != "" {
				task.Result, _ = json.Marshal(review)
			}
		}
		result.Run = &run
	}
	return result
}

type Edit struct {
	IntakeQuestion *IntakeQuestion `json:"intakeQuestion,omitempty"`
	IntakeAnswer   *string         `json:"intakeAnswer,omitempty"`
	Revision       int             `json:"revision"`
	Title          *string         `json:"title,omitempty"`
	Description    *string         `json:"description,omitempty"`
	Understanding  *Understanding  `json:"understanding,omitempty"`
	Artifacts      *[]Artifact     `json:"artifacts,omitempty"`
}
type Start struct {
	Revision int    `json:"revision"`
	Phase    string `json:"phase"`
	Tasks    []Task `json:"tasks"`
}
type TaskUpdate struct {
	RepairAttempt int             `json:"repairAttempt,omitempty"`
	Claim         string          `json:"claim"`
	Status        string          `json:"status"`
	Result        json.RawMessage `json:"result,omitempty"`
	Error         string          `json:"error,omitempty"`
}
type Complete struct {
	Understanding *Understanding `json:"understanding,omitempty"`
	Artifacts     []Artifact     `json:"artifacts,omitempty"`
	Review        string         `json:"review,omitempty"`
}

func New(title, description string) (*Process, error) {
	if strings.TrimSpace(title) == "" || len(title) > 200 || len(description) > 2<<20 {
		return nil, invalid("Provide a title up to 200 characters and a description up to 2 MB")
	}
	return &Process{ID: uuid.NewString(), Title: strings.TrimSpace(title), Description: description, Revision: 1, Documents: []Document{}, Artifacts: []Artifact{}, Receipts: []Receipt{}, UpdatedAt: now()}, nil
}
func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }
func hash(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func (p *Process) CheckRevision(revision int) error {
	if p.Revision != revision {
		return conflict("This process changed. Reload it before making changes.")
	}
	return nil
}
func (p *Process) changed() { p.Revision++; p.UpdatedAt = now() }
func (p *Process) cancelRun() {
	if p.Run != nil && p.Run.Status == "running" {
		p.Run.Status = "cancelled"
		for i := range p.Run.Tasks {
			if p.Run.Tasks[i].Status != "completed" {
				p.Run.Tasks[i].Status = "cancelled"
				p.Run.Tasks[i].RepairAttempt = 0
			}
		}
	}
}
func (p *Process) resetUnderstanding() {
	p.IntakeQuestion = nil
	p.cancelRun()
	p.Approval = nil
	p.Artifacts = []Artifact{}
	p.Review = ""
}
func (p *Process) editable() error {
	if len(p.Receipts) > 0 {
		return conflict("Resources have already been created from this process. Start a new design to change them.")
	}
	return nil
}

// Answer the exact saved question under the same revision check as other edits.
// A late chat reply must never invalidate an analysis or an approval.
func (p *Process) editIntake(e Edit) error {
	if isInvalidIntakeEdit(e) {
		return invalid("Save one intake question or answer at a time")
	}
	if p.hasMovedPastIntake() {
		return conflict("This process has moved on. Open its review to continue.")
	}
	var err error
	if e.IntakeQuestion != nil {
		err = p.setIntakeQuestion(e.IntakeQuestion)
	} else {
		err = p.answerIntakeQuestion(*e.IntakeAnswer)
	}
	if err != nil {
		return err
	}
	p.changed()
	return nil
}

func isInvalidIntakeEdit(e Edit) bool {
	return e.Title != nil || e.Description != nil || e.Understanding != nil || e.Artifacts != nil || (e.IntakeQuestion != nil && e.IntakeAnswer != nil)
}

func (p *Process) hasMovedPastIntake() bool {
	return p.Understanding != nil || p.Approval != nil || len(p.Artifacts) > 0 || (p.Run != nil && p.Run.Status != "cancelled")
}

func (p *Process) setIntakeQuestion(q *IntakeQuestion) error {
	if p.IntakeQuestion != nil {
		return conflict("Answer the saved question before asking another")
	}
	if strings.TrimSpace(q.Question) == "" || utf8.RuneCountInString(q.Question) > 600 || len(q.Options) > 8 {
		return invalid("Provide a short question with up to eight options")
	}
	seen := map[string]bool{}
	for _, option := range q.Options {
		key := strings.TrimSpace(option)
		if key == "" || utf8.RuneCountInString(option) > 200 || seen[key] {
			return invalid("Provide distinct, short options")
		}
		seen[key] = true
	}
	p.IntakeQuestion = q
	return nil
}

func (p *Process) answerIntakeQuestion(rawAnswer string) error {
	if p.IntakeQuestion == nil {
		return conflict("This question is no longer pending. Reopen the draft.")
	}
	answer := strings.TrimSpace(rawAnswer)
	if answer == "" || utf8.RuneCountInString(answer) > 5000 {
		return invalid("Provide an answer up to 5,000 characters")
	}
	description := p.Description + "\n\n**Agent question**\n\n" + p.IntakeQuestion.Question + "\n\n**Your answer**\n\n" + answer
	if len(description) > 2<<20 {
		return invalid("Description exceeds 2 MB")
	}
	p.Description = description
	p.IntakeQuestion = nil
	return nil
}

func (p *Process) Edit(e Edit) error {
	if err := p.checkEditPreconditions(e); err != nil {
		return err
	}
	if e.IntakeQuestion != nil || e.IntakeAnswer != nil {
		return p.editIntake(e)
	}
	if err := p.validateEditFields(e); err != nil {
		return err
	}
	description := p.Description
	if e.Description != nil {
		description = *e.Description
	}
	if e.Understanding != nil {
		var err error
		description, e.Understanding, err = preserveUserRequirements(description, e.Understanding)
		if err != nil {
			return err
		}
	}
	p.applyEditFields(e, description)
	p.changed()
	return nil
}

func (p *Process) checkEditPreconditions(e Edit) error {
	if e.Artifacts != nil && (e.Understanding != nil || e.Description != nil) {
		return invalid("Edit understanding or resource source separately")
	}
	if err := p.CheckRevision(e.Revision); err != nil {
		return err
	}
	return p.editable()
}

func (p *Process) validateEditFields(e Edit) error {
	if e.Title != nil && (strings.TrimSpace(*e.Title) == "" || len(*e.Title) > 200) {
		return invalid("Title must contain 1–200 characters")
	}
	if e.Description != nil && len(*e.Description) > 2<<20 {
		return invalid("Description exceeds 2 MB")
	}
	if e.Understanding != nil {
		if err := validateUnderstanding(e.Understanding); err != nil {
			return err
		}
	}
	if e.Artifacts != nil {
		return p.validateArtifacts(*e.Artifacts)
	}
	return nil
}

func (p *Process) applyEditFields(e Edit, description string) {
	if e.Title != nil {
		p.Title = strings.TrimSpace(*e.Title)
	}
	if p.Description != description {
		p.Description = description
		p.Understanding = nil
		p.resetUnderstanding()
	}
	if e.Understanding != nil {
		p.Understanding = e.Understanding
		p.resetUnderstanding()
	}
	if e.Artifacts != nil {
		p.Artifacts = *e.Artifacts
		p.cancelRun()
		p.Review = ""
	}
}

// A reviewed correction becomes source evidence immediately. Document uploads
// invalidate the derived understanding, so its requirements cannot be the only
// place where user-supplied information is retained. Work on copies until the
// final description passes the size check, including when u is p.Understanding.
func preserveUserRequirements(description string, u *Understanding) (string, *Understanding, error) {
	updated := *u
	updated.Requirements = append([]Requirement(nil), u.Requirements...)
	for i, requirement := range u.Requirements {
		manual := false
		sources := make([]string, 0, len(requirement.Sources))
		seen := map[string]bool{}
		for _, source := range requirement.Sources {
			if source == "user-defined" || source == "user-correction" {
				manual = true
				source = "description"
			}
			if !seen[source] {
				sources = append(sources, source)
				seen[source] = true
			}
		}
		updated.Requirements[i].Sources = sources
		if manual {
			heading := "\n\nUser-reviewed requirement " + requirement.ID + " (supersedes conflicting earlier material):\n"
			block := heading + requirement.ID + ": " + requirement.Text + "\n\n---\n"
			// Compare the latest correction for this ID: repeating a save must
			// not duplicate evidence, while reverting a later edit is new evidence.
			latest := strings.LastIndex(description, heading)
			if latest < 0 || !strings.HasPrefix(description[latest:], block) {
				description += block
			}
		}
	}
	if len(description) > 2<<20 {
		return "", nil, invalid("Description and user corrections exceed 2 MB; split this process before saving")
	}
	return description, &updated, nil
}
func (p *Process) AddDocument(revision int, d processdocs.Document) error {
	if err := p.CheckRevision(revision); err != nil {
		return err
	}
	if err := p.editable(); err != nil {
		return err
	}
	if len(p.Documents) >= 64 {
		return invalid("A process can contain at most 64 documents")
	}
	if utf8.RuneCountInString(d.Text) > MaxDocumentCharacters {
		return invalid("Document exceeds 10,000 characters of extracted text. Split the policy into smaller documents and upload them separately.")
	}
	p.Documents = append(p.Documents, Document{uuid.NewString(), d})
	p.Understanding = nil
	p.resetUnderstanding()
	p.changed()
	return nil
}
func (p *Process) RemoveDocument(revision int, id string) error {
	if err := p.CheckRevision(revision); err != nil {
		return err
	}
	if err := p.editable(); err != nil {
		return err
	}
	for i, d := range p.Documents {
		if d.ID == id {
			p.Documents = append(p.Documents[:i], p.Documents[i+1:]...)
			p.Understanding = nil
			p.resetUnderstanding()
			p.changed()
			return nil
		}
	}
	return ErrNotFound
}
func (p *Process) Approve(revision int) error {
	if err := p.CheckRevision(revision); err != nil {
		return err
	}
	if p.Run != nil && p.Run.Status == "running" {
		return conflict("Finish or cancel the current analysis before confirming understanding")
	}
	if p.Run != nil && p.Run.Phase == "analysis" && p.Run.Status != "completed" {
		return conflict("Complete the analysis before confirming understanding")
	}
	if p.Understanding == nil {
		return invalid("Analyze and review the process before confirming understanding")
	}
	if err := validateUnderstanding(p.Understanding); err != nil {
		return err
	}
	if len(p.Understanding.Questions) > 0 {
		return conflict("Resolve the understanding's open questions before confirming it")
	}
	p.Approval = &Approval{uuid.NewString(), hash(p.Understanding), p.Revision, now()}
	p.changed()
	return nil
}
func (p *Process) Start(s Start) error {
	if err := p.validateStartPreconditions(s); err != nil {
		return err
	}
	if err := initializeRunTasks(s.Tasks); err != nil {
		return err
	}
	p.IntakeQuestion = nil
	p.Run = &Run{ID: uuid.NewString(), Phase: s.Phase, Status: "running", Tasks: s.Tasks}
	if s.Phase == "generation" {
		p.Run.ApprovalHash = p.Approval.Hash
	} else {
		p.Approval = nil
	}
	p.UpdatedAt = now()
	return nil
}

func (p *Process) validateStartPreconditions(s Start) error {
	if err := p.CheckRevision(s.Revision); err != nil {
		return err
	}
	if err := p.editable(); err != nil {
		return err
	}
	if p.Run != nil && p.Run.Status == "running" {
		return conflict("A process run is already active; resume it or cancel it first")
	}
	if s.Phase != "analysis" && s.Phase != "generation" {
		return invalid("Run phase must be analysis or generation")
	}
	if s.Phase == "generation" && !p.approved() {
		return conflict("Confirm the current understanding before generating resources")
	}
	return nil
}

func initializeRunTasks(tasks []Task) error {
	if len(tasks) == 0 || len(tasks) > MaxTasks {
		return invalid("A run must contain 1–512 tasks")
	}
	seen := map[string]bool{}
	for i := range tasks {
		t := &tasks[i]
		if !identifier.MatchString(t.ID) || seen[t.ID] || len(t.Role) > 100 || len(t.Label) > 300 || strings.TrimSpace(t.Role) == "" {
			return invalid("Task identifiers must be unique and bounded")
		}
		seen[t.ID] = true
		t.Status = "queued"
		t.RepairAttempt = 0
		t.Result = nil
		t.Error = ""
		t.Claim = ""
		t.LeaseExpiresAt = ""
	}
	return nil
}
func (p *Process) approved() bool {
	return p.Approval != nil && p.Understanding != nil && p.Approval.Hash == hash(p.Understanding)
}
func (p *Process) active(runID string) error {
	if p.Run == nil || p.Run.ID != runID || p.Run.Status != "running" {
		return conflict("This run is no longer active")
	}
	if p.Run.Phase == "generation" && (!p.approved() || p.Run.ApprovalHash != p.Approval.Hash) {
		return conflict("The approved understanding changed")
	}
	return nil
}
func (p *Process) UpdateTask(runID, taskID string, u TaskUpdate) error {
	if err := p.active(runID); err != nil {
		return err
	}
	if err := validateTaskUpdate(p.Run.Phase, u); err != nil {
		return err
	}
	t := p.findTask(taskID)
	if t == nil {
		return ErrNotFound
	}
	updated, err := applyTaskTransition(t, u)
	if err != nil {
		return err
	}
	if updated {
		p.UpdatedAt = now()
	}
	return nil
}

func validateTaskUpdate(phase string, u TaskUpdate) error {
	if len(u.Result) > 1<<20 || len(u.Error) > 2000 {
		return invalid("Task result exceeds its size limit")
	}
	if !validRepairAttempt(phase, u) {
		return invalid("Invalid draft repair attempt")
	}
	if !validTaskStatus(u.Status) {
		return invalid("Unsupported task status")
	}
	if _, err := uuid.Parse(u.Claim); err != nil {
		return invalid("Task writes require a claim UUID")
	}
	return nil
}

func validRepairAttempt(phase string, u TaskUpdate) bool {
	if u.RepairAttempt < 0 || u.RepairAttempt > 2 {
		return false
	}
	return u.RepairAttempt == 0 || (u.Status == "running" && phase == "generation")
}

func validTaskStatus(status string) bool {
	return status == "running" || status == "completed" || status == "failed"
}

func (p *Process) findTask(taskID string) *Task {
	for i := range p.Run.Tasks {
		if p.Run.Tasks[i].ID == taskID {
			return &p.Run.Tasks[i]
		}
	}
	return nil
}

func applyTaskTransition(t *Task, u TaskUpdate) (bool, error) {
	if t.Status == "completed" {
		if u.Claim == t.Claim && u.Status == t.Status && sameJSON(u.Result, t.Result) {
			return false, nil
		}
		return false, conflict("Completed task results cannot be replaced")
	}
	if u.Status == "completed" && (len(u.Result) == 0 || !json.Valid(u.Result)) {
		return false, invalid("Completed tasks require a JSON result")
	}
	lease, _ := time.Parse(time.RFC3339Nano, t.LeaseExpiresAt)
	if err := updateTaskLease(t, u, lease); err != nil {
		return false, err
	}
	t.Status = u.Status
	t.Result = u.Result
	t.Error = u.Error
	return true, nil
}

func updateTaskLease(t *Task, u TaskUpdate, lease time.Time) error {
	if u.Status != "running" {
		if !ownsActiveLease(t, u.Claim, lease) {
			return conflict("Task claim expired or belongs to another invocation")
		}
		t.RepairAttempt = 0
		return nil
	}
	if t.Status == "running" && t.Claim != u.Claim && time.Now().Before(lease) {
		return conflict("This task is running in another invocation")
	}
	// A heartbeat preserves the current repair stage. A new worker starts fresh.
	if t.Status != "running" || t.Claim != u.Claim || u.RepairAttempt != 0 {
		t.RepairAttempt = u.RepairAttempt
	}
	t.Claim = u.Claim
	t.LeaseExpiresAt = time.Now().UTC().Add(5 * time.Minute).Format(time.RFC3339Nano)
	return nil
}

func ownsActiveLease(t *Task, claim string, lease time.Time) bool {
	return t.Status == "running" && t.Claim == claim && time.Now().Before(lease)
}

func sameJSON(a, b json.RawMessage) bool {
	var left, right any
	return json.Unmarshal(a, &left) == nil && json.Unmarshal(b, &right) == nil && reflect.DeepEqual(left, right)
}
func (p *Process) Complete(runID string, c Complete) error {
	if err := p.active(runID); err != nil {
		return err
	}
	for _, t := range p.Run.Tasks {
		if t.Status != "completed" {
			return conflict("All tasks must complete before assembling the run")
		}
	}
	if p.Run.Phase == "analysis" {
		if err := validateUnderstanding(c.Understanding); err != nil {
			return err
		}
		p.Understanding = c.Understanding
		p.Approval = nil
		p.Artifacts = []Artifact{}
		p.Review = ""
	} else {
		if err := p.validateArtifacts(c.Artifacts); err != nil {
			return err
		}
		p.Artifacts = c.Artifacts
		if len(c.Review) > 100000 {
			return invalid("Review is too large")
		}
		p.Review = c.Review
	}
	p.Run.Status = "completed"
	p.changed()
	return nil
}
func (p *Process) Cancel(runID string) error {
	if p.Run == nil || p.Run.ID != runID {
		return conflict("This run is no longer current")
	}
	p.cancelRun()
	p.UpdatedAt = now()
	return nil
}

var identifier = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)
var namePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,127}$`)

func validKind(kind string) bool {
	return kind == "rulebook" || kind == "job" || kind == "profile" || kind == "webhook"
}
func validateUnderstanding(u *Understanding) error {
	if err := validateUnderstandingHeader(u); err != nil {
		return err
	}
	reqs, err := validateRequirements(u.Requirements)
	if err != nil {
		return err
	}
	if err := validateArtifactPlans(u.Artifacts, reqs); err != nil {
		return err
	}
	_, err = orderPlans(u.Artifacts)
	return err
}

func validateUnderstandingHeader(u *Understanding) error {
	if !hasValidUnderstandingText(u) {
		return invalid("Understanding requires bounded summary, process description, and shared contracts")
	}
	if !boundedStrings(u.Questions, 200) || !boundedStrings(u.Gaps, 200) {
		return invalid("Understanding questions and gaps must be bounded arrays")
	}
	if !hasValidUnderstandingCounts(u) {
		return invalid("Understanding requires 1–1000 requirements and 1–64 resource plans")
	}
	b, _ := json.Marshal(u)
	if len(b) > 1<<20 {
		return invalid("Understanding exceeds 1 MB")
	}
	return nil
}

func hasValidUnderstandingText(u *Understanding) bool {
	return u != nil && boundedText(u.Summary, 12000) && boundedText(u.Process, 50000) && boundedText(u.Contracts, 50000)
}

func hasValidUnderstandingCounts(u *Understanding) bool {
	return len(u.Requirements) > 0 && len(u.Requirements) <= 1000 && len(u.Artifacts) > 0 && len(u.Artifacts) <= MaxArtifacts
}

func validateRequirements(requirements []Requirement) (map[string]bool, error) {
	reqs := map[string]bool{}
	for _, r := range requirements {
		if !identifier.MatchString(r.ID) || reqs[r.ID] || !boundedText(r.Text, 8000) || !boundedStrings(r.Sources, 1000) || len(r.Sources) == 0 {
			return nil, invalid("Requirements need unique IDs and text")
		}
		reqs[r.ID] = true
	}
	return reqs, nil
}

func validateArtifactPlans(plans []ArtifactPlan, reqs map[string]bool) error {
	ids := map[string]bool{}
	names := map[string]bool{}
	for _, a := range plans {
		if err := validateArtifactPlan(a, ids, names, reqs); err != nil {
			return err
		}
		ids[a.ID] = true
		names[a.Kind+":"+a.Name] = true
	}
	return nil
}

func validateArtifactPlan(a ArtifactPlan, ids, names, reqs map[string]bool) error {
	if !validArtifactPlanIdentity(a, ids, names) {
		return invalid("Resource plans need unique IDs, names, and supported types")
	}
	if !validArtifactPlanContent(a) {
		return invalid("Resource plans require a business area, purpose, requirement IDs, and dependency array")
	}
	for _, r := range a.RequirementIDs {
		if !reqs[r] {
			return invalid("Resource plan references an unknown requirement")
		}
	}
	return nil
}

func validArtifactPlanIdentity(a ArtifactPlan, ids, names map[string]bool) bool {
	return identifier.MatchString(a.ID) && !ids[a.ID] && validKind(a.Kind) && namePattern.MatchString(a.Name) && !names[a.Kind+":"+a.Name]
}

func validArtifactPlanContent(a ArtifactPlan) bool {
	return boundedText(a.Area, 500) && boundedText(a.Purpose, 4000) && boundedStrings(a.RequirementIDs, 1000) && len(a.RequirementIDs) > 0 && boundedStrings(a.DependsOn, 64)
}

func boundedText(s string, limit int) bool {
	return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= limit
}
func boundedStrings(items []string, limit int) bool {
	if items == nil || len(items) > limit {
		return false
	}
	for _, s := range items {
		if utf8.RuneCountInString(s) > 8000 {
			return false
		}
	}
	return true
}
func (p *Process) validateArtifacts(artifacts []Artifact) error {
	if !p.approved() {
		return conflict("Confirm understanding before editing or generating resource files")
	}
	if len(artifacts) != len(p.Understanding.Artifacts) {
		return invalid("Generated files must cover the complete approved resource plan")
	}
	plans := map[string]ArtifactPlan{}
	for _, a := range p.Understanding.Artifacts {
		plans[a.ID] = a
	}
	seen := map[string]bool{}
	for _, a := range artifacts {
		if err := validateArtifactAgainstPlan(a, plans, seen); err != nil {
			return err
		}
		seen[a.ID] = true
	}
	return nil
}

func validateArtifactAgainstPlan(a Artifact, plans map[string]ArtifactPlan, seen map[string]bool) error {
	expected, ok := plans[a.ID]
	if !ok || seen[a.ID] || hash(expected) != hash(a.ArtifactPlan) {
		return invalid("Resource identity or dependencies differ from the approved understanding")
	}
	if utf8.RuneCountInString(a.Summary) > 600 {
		return invalid("Implementation summaries must be at most 600 characters")
	}
	if strings.TrimSpace(a.Source) == "" || len(a.Source) > 200000 {
		return invalid("Each resource needs source code up to 200 KB")
	}
	return nil
}
func orderPlans(plans []ArtifactPlan) ([]string, error) {
	byID := map[string]ArtifactPlan{}
	for _, p := range plans {
		byID[p.ID] = p
	}
	state := map[string]int{}
	out := []string{}
	var visit func(string) error
	visit = func(id string) error {
		if state[id] == 1 {
			return invalid("Resource dependencies contain a cycle")
		}
		if state[id] == 2 {
			return nil
		}
		p, ok := byID[id]
		if !ok {
			return invalid(fmt.Sprintf("Unknown resource dependency %q", id))
		}
		state[id] = 1
		for _, d := range p.DependsOn {
			if err := visit(d); err != nil {
				return err
			}
		}
		state[id] = 2
		out = append(out, id)
		return nil
	}
	for _, p := range plans {
		if err := visit(p.ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}
func statusCode(err error) int {
	if e, ok := err.(*Error); ok {
		return e.Code
	}
	return http.StatusInternalServerError
}
