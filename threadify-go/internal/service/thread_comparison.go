package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/job"
	"github.com/threadify/engine/pkg/rulebook"
)

// ComparisonJobSpec describes a hosted job's static metadata for
// expected-vs-actual comparison against a thread's execution.
type ComparisonJobSpec struct {
	Name            string
	Version         int
	Status          string // "live" | "draft" | "missing"
	Description     string
	DeclaredSteps   []string
	FusedOperations []string
}

// ComparisonRulebookInfo summarizes one rulebook member (root or imported).
type ComparisonRulebookInfo struct {
	Name        string              `json:"name"`
	Version     int                 `json:"version"`
	IsRoot      bool                `json:"isRoot"`
	MaxDuration string              `json:"maxDuration,omitempty"`
	StepScope   *rulebook.StepScope `json:"stepScope,omitempty"`
	RuleCount   int                 `json:"ruleCount"`
}

// ComparisonTimer captures the state of one `after` rule timer on a thread.
type ComparisonTimer struct {
	Rule        string `json:"rule"`
	Rulebook    string `json:"rulebook"`
	Wait        string `json:"wait"`
	TriggerStep string `json:"triggerStep,omitempty"`
	DeadlineAt  string `json:"deadlineAt,omitempty"`
	Status      string `json:"status"` // "pending" | "passed" | "violated" | "cancelled" | "unscheduled"
	Message     string `json:"message,omitempty"`
}

// ComparisonFlowNode is one node in the expected-vs-actual overlay graph.
type ComparisonFlowNode struct {
	ID       string         `json:"id"`
	Kind     string         `json:"kind"` // "event" | "step" | "job"
	Label    string         `json:"label"`
	Subtitle string         `json:"subtitle,omitempty"`
	Status   string         `json:"status"`
	Expected bool           `json:"expected"`
	Actual   bool           `json:"actual"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

// ComparisonFlowEdge is a directed relationship in the comparison graph.
type ComparisonFlowEdge struct {
	ID       string `json:"id"`
	From     string `json:"from"`
	To       string `json:"to"`
	Kind     string `json:"kind"` // "actual_sequence" | "references_step" | "requires_step" | "expects_next" | "expected_start" | "triggers_job" | "records_step"
	Label    string `json:"label,omitempty"`
	Status   string `json:"status"`
	Animated bool   `json:"animated"`
}

// ThreadComparisonFlow is the expected-vs-actual comparison model for a thread.
type ThreadComparisonFlow struct {
	ThreadID        string                         `json:"threadId"`
	ThreadStatus    string                         `json:"threadStatus"`
	RulebookName    string                         `json:"rulebookName,omitempty"`
	RulebookVersion int                            `json:"rulebookVersion,omitempty"`
	HasRulebook     bool                           `json:"hasRulebook"`
	Rulebooks       []ComparisonRulebookInfo       `json:"rulebooks"`
	Nodes           []ComparisonFlowNode           `json:"nodes"`
	Edges           []ComparisonFlowEdge           `json:"edges"`
	Denials         []rulebook.StepDenial          `json:"denials"`
	OmittedSteps    map[string]int64               `json:"omittedSteps,omitempty"`
	NextSteps       []rulebook.NextStepExpectation `json:"nextSteps"`
	Timers          []ComparisonTimer              `json:"timers"`
	JobRuns         []domain.JobRun                `json:"jobRuns"`
}

// ThreadComparisonInput bundles all inputs for BuildThreadComparisonFlow.
type ThreadComparisonInput struct {
	Thread        *domain.Thread
	Steps         []*domain.StepStateInfo
	Notifications []domain.ThreadNotification
	Denials       []rulebook.StepDenial
	OmittedSteps  map[string]int64
	NextSteps     []rulebook.NextStepExpectation
	Bundle        *rulebook.Bundle
	JobRuns       []domain.JobRun
	JobSpecs      map[string]ComparisonJobSpec
	Now           time.Time
}

type unpackedViolation struct {
	Rule           string `json:"rule"`
	Rulebook       string `json:"rulebook,omitempty"`
	Severity       string `json:"severity,omitempty"`
	Message        string `json:"message"`
	StepName       string `json:"stepName,omitempty"`
	NotificationID string `json:"notificationId,omitempty"`
	Timestamp      string `json:"timestamp,omitempty"`
	Evidence       any    `json:"evidence,omitempty"`
}

// attachedRuleCheck represents a rulebook check displayed inline on the step or
// lifecycle event where it evaluates, rather than as a separate graph node.
type attachedRuleCheck struct {
	Name            string                `json:"name"`
	Rulebook        string                `json:"rulebook"`
	RulebookVersion int                   `json:"rulebookVersion,omitempty"`
	Severity        string                `json:"severity"`
	Description     string                `json:"description,omitempty"`
	Trigger         string                `json:"trigger"`
	Status          string                `json:"status"` // "passed" | "triggered" | "violated" | "denied" | "timer_pending" | "timer_cancelled" | "unreached"
	Message         string                `json:"message,omitempty"`
	StepReferences  []string              `json:"stepReferences,omitempty"`
	TimerDeadlineAt string                `json:"timerDeadlineAt,omitempty"`
	TimerWait       string                `json:"timerWait,omitempty"`
	ViolationCount  int                   `json:"violationCount,omitempty"`
	DenialCount     int                   `json:"denialCount,omitempty"`
	Violations      []unpackedViolation   `json:"violations,omitempty"`
	Denials         []rulebook.StepDenial `json:"denials,omitempty"`
}

func threadCompBuildWantedJobSet(names []string) map[string]bool {
	wanted := make(map[string]bool, len(names))
	for _, n := range names {
		if trimmed := strings.TrimSpace(n); trimmed != "" {
			wanted[trimmed] = true
		}
	}
	return wanted
}

func threadCompBuildJobSpec(rec domain.LiveJobRecord) ComparisonJobSpec {
	var declared []string
	_ = json.Unmarshal(rec.Version.DeclaredStepsJSON, &declared)
	fusedOps := job.GraphFusedOps(rec.Version.CompiledJS, rec.Version.SourceTS)
	return ComparisonJobSpec{
		Name:            rec.Job.Name,
		Version:         rec.Version.Version,
		Status:          rec.Version.Status,
		Description:     rec.Job.Description,
		DeclaredSteps:   declared,
		FusedOperations: fusedOps,
	}
}

func (s *JobService) populateActiveJobSpecs(ctx context.Context, companyID string, wanted map[string]bool, out map[string]ComparisonJobSpec) {
	active, err := s.store.ListActiveVersions(ctx, companyID, true)
	if err != nil {
		return
	}
	for _, rec := range active {
		if wanted[rec.Job.Name] {
			out[rec.Job.Name] = threadCompBuildJobSpec(rec)
		}
	}
}

// LookupJobSpecs returns static job metadata for requested job names.
func (s *JobService) LookupJobSpecs(ctx context.Context, companyID string, names []string) map[string]ComparisonJobSpec {
	out := make(map[string]ComparisonJobSpec, len(names))
	if s == nil || s.store == nil || len(names) == 0 {
		return out
	}
	wanted := threadCompBuildWantedJobSet(names)
	s.populateActiveJobSpecs(ctx, companyID, wanted, out)
	for name := range wanted {
		if _, ok := out[name]; !ok {
			out[name] = ComparisonJobSpec{Name: name, Status: "missing"}
		}
	}
	return out
}

type comparisonBuilder struct {
	in          ThreadComparisonInput
	now         time.Time
	hasRulebook bool
	flow        *ThreadComparisonFlow

	actualSteps        []*domain.StepStateInfo
	stepsByName        map[string][]*domain.StepStateInfo
	actualOrder        []string
	violsByRule        map[string][]unpackedViolation
	violsByStep        map[string][]unpackedViolation
	denialsByRule      map[string][]rulebook.StepDenial
	denialsByStep      map[string][]rulebook.StepDenial
	activeNextByPat    map[string]rulebook.NextStepExpectation
	runsByJob          map[string][]domain.JobRun
	completedJobs      int
	failedJobs         int
	expectedPatterns   []string
	expectedSet        map[string]bool
	referencedPatterns map[string]bool
	matchedByPattern   map[string][]string
	referencedJobs     map[string]bool
	ruleSourceNodes    map[string][]string // rulebook\x00rule -> node IDs where the rule runs
	attachedRules      map[string][]attachedRuleCheck
	nodes              map[string]ComparisonFlowNode
	edges              map[string]ComparisonFlowEdge
}

// BuildThreadComparisonFlow builds a step-first expected-vs-actual graph.
// Steps and jobs are the flow nodes; rules attach inline onto the steps/events
// they guard. Step lookups are references, while `ctx.next` and
// `ctx.triggerStep` produce expected flow edges.
func BuildThreadComparisonFlow(in ThreadComparisonInput) *ThreadComparisonFlow {
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	b := &comparisonBuilder{
		in:                 in,
		now:                now,
		hasRulebook:        in.Bundle != nil && len(in.Bundle.Members) > 0,
		stepsByName:        map[string][]*domain.StepStateInfo{},
		violsByRule:        map[string][]unpackedViolation{},
		violsByStep:        map[string][]unpackedViolation{},
		denialsByRule:      map[string][]rulebook.StepDenial{},
		denialsByStep:      map[string][]rulebook.StepDenial{},
		activeNextByPat:    map[string]rulebook.NextStepExpectation{},
		runsByJob:          map[string][]domain.JobRun{},
		expectedSet:        map[string]bool{},
		referencedPatterns: map[string]bool{},
		matchedByPattern:   map[string][]string{},
		referencedJobs:     map[string]bool{},
		ruleSourceNodes:    map[string][]string{},
		attachedRules:      map[string][]attachedRuleCheck{},
		nodes:              map[string]ComparisonFlowNode{},
		edges:              map[string]ComparisonFlowEdge{},
		flow: &ThreadComparisonFlow{
			Rulebooks:    []ComparisonRulebookInfo{},
			Nodes:        []ComparisonFlowNode{},
			Edges:        []ComparisonFlowEdge{},
			Denials:      append([]rulebook.StepDenial{}, in.Denials...),
			OmittedSteps: in.OmittedSteps,
			NextSteps:    append([]rulebook.NextStepExpectation{}, in.NextSteps...),
			Timers:       []ComparisonTimer{},
			JobRuns:      append([]domain.JobRun{}, in.JobRuns...),
		},
	}
	if in.Thread != nil {
		b.flow.ThreadID = in.Thread.ID
		b.flow.ThreadStatus = string(in.Thread.Status)
		b.flow.RulebookName = in.Thread.RulebookName
		if in.Thread.RulebookVersion != nil {
			b.flow.RulebookVersion = *in.Thread.RulebookVersion
		}
	}
	b.flow.HasRulebook = b.hasRulebook

	b.indexInputs()
	b.collectExpectedPatterns()
	b.buildStepNodesAndSpine()
	b.applyRuleExpectationsAndChecks()
	b.wireDependencies()
	b.wireActiveNextSteps()
	b.buildJobNodesAndEdges()
	b.wireExpectedEntrySteps()
	return b.finalize()
}

func (b *comparisonBuilder) indexInputs() {
	b.indexActualSteps()
	b.indexNotifications()
	b.indexDenials()
	b.indexActiveNextSteps()
	b.indexJobRuns()
}

func (b *comparisonBuilder) indexActualSteps() {
	for _, st := range b.in.Steps {
		if st != nil {
			b.actualSteps = append(b.actualSteps, st)
		}
	}
	sort.SliceStable(b.actualSteps, func(i, j int) bool {
		return stepStartTime(b.actualSteps[i]).Before(stepStartTime(b.actualSteps[j]))
	})
	for _, st := range b.actualSteps {
		if _, seen := b.stepsByName[st.StepName]; !seen {
			b.actualOrder = append(b.actualOrder, st.StepName)
		}
		b.stepsByName[st.StepName] = append(b.stepsByName[st.StepName], st)
	}
}

func (b *comparisonBuilder) indexNotifications() {
	for _, n := range b.in.Notifications {
		for _, v := range unpackNotificationViolations(n, b.flow.RulebookName) {
			if v.StepName != "" && v.StepName != "global" {
				b.violsByStep[v.StepName] = append(b.violsByStep[v.StepName], v)
			}
			if v.Rule != "" {
				if v.Rulebook != "" {
					b.violsByRule[v.Rulebook+"\x00"+v.Rule] = append(b.violsByRule[v.Rulebook+"\x00"+v.Rule], v)
				}
				b.violsByRule["\x00"+v.Rule] = append(b.violsByRule["\x00"+v.Rule], v)
			}
		}
	}
}

func (b *comparisonBuilder) indexDenials() {
	for _, d := range b.in.Denials {
		b.denialsByStep[d.Step] = append(b.denialsByStep[d.Step], d)
		b.denialsByRule[d.Rule] = append(b.denialsByRule[d.Rule], d)
	}
}

func (b *comparisonBuilder) indexActiveNextSteps() {
	for _, exp := range b.in.NextSteps {
		for _, pat := range exp.Steps {
			if _, ok := b.activeNextByPat[pat]; !ok || exp.Mode == rulebook.NextStepModeStrict {
				b.activeNextByPat[pat] = exp
			}
		}
	}
}

func (b *comparisonBuilder) indexJobRuns() {
	for _, run := range b.in.JobRuns {
		b.runsByJob[run.JobName] = append(b.runsByJob[run.JobName], run)
		if run.Status == domain.JobRunStatusCompleted {
			b.completedJobs++
		} else if run.Status == domain.JobRunStatusFailed {
			b.failedJobs++
		}
	}
}

func (b *comparisonBuilder) addExpectedPattern(pat string) {
	p := strings.TrimSpace(pat)
	if p == "" || strings.HasPrefix(p, "$") || b.expectedSet[p] {
		return
	}
	b.expectedSet[p] = true
	b.expectedPatterns = append(b.expectedPatterns, p)
}

func (b *comparisonBuilder) addExpectedPatterns(pats []string) {
	for _, p := range pats {
		b.addExpectedPattern(p)
	}
}

func (b *comparisonBuilder) addReferencedPattern(pat string) {
	p := strings.TrimSpace(pat)
	if p != "" && p != "*" && !strings.HasPrefix(p, "$") {
		b.referencedPatterns[p] = true
	}
}

func (b *comparisonBuilder) addReferencedJob(name string) {
	if trimmed := strings.TrimSpace(name); trimmed != "" {
		b.referencedJobs[trimmed] = true
	}
}

func (b *comparisonBuilder) collectRulePatterns(r rulebook.Rule) {
	for _, p := range r.StepReferences {
		b.addReferencedPattern(p)
	}
	b.addExpectedPatterns(r.On)
	b.addExpectedPatterns(r.Before)
	if r.After != nil {
		b.addExpectedPatterns(r.After.Steps)
	}
	for _, nt := range r.NextTargets {
		b.addExpectedPatterns(nt.Steps)
	}
	for _, jn := range r.Triggers {
		b.addReferencedJob(jn)
	}
}

func (b *comparisonBuilder) collectRulebookMemberPatterns(idx int, m rulebook.VersionedRulebook) {
	if m.Rulebook == nil {
		return
	}
	b.flow.Rulebooks = append(b.flow.Rulebooks, ComparisonRulebookInfo{
		Name:        m.Rulebook.Name,
		Version:     m.Version,
		IsRoot:      idx == 0,
		MaxDuration: m.Rulebook.MaxDuration,
		StepScope:   m.Rulebook.Steps,
		RuleCount:   len(m.Rulebook.Rules),
	})
	if m.Rulebook.Steps != nil && m.Rulebook.Steps.AllowMode == rulebook.StepAllowList {
		b.addExpectedPatterns(m.Rulebook.Steps.Allow)
	}
	for _, r := range m.Rulebook.Rules {
		b.collectRulePatterns(r)
	}
}

func (b *comparisonBuilder) collectJobDeclaredStepPatterns() {
	for jn := range b.referencedJobs {
		b.addExpectedPatterns(b.in.JobSpecs[jn].DeclaredSteps)
	}
	for jn := range b.runsByJob {
		b.addExpectedPatterns(b.in.JobSpecs[jn].DeclaredSteps)
	}
}

func (b *comparisonBuilder) indexMatchedPatterns() {
	patterns := make(map[string]bool, len(b.expectedPatterns)+len(b.referencedPatterns))
	for _, pat := range b.expectedPatterns {
		patterns[pat] = true
	}
	for pat := range b.referencedPatterns {
		patterns[pat] = true
	}
	for pat := range patterns {
		for _, name := range b.actualOrder {
			if rulebook.MatchStepPattern(pat, name) {
				b.matchedByPattern[pat] = append(b.matchedByPattern[pat], name)
			}
		}
	}
}

func (b *comparisonBuilder) collectExpectedPatterns() {
	for _, call := range b.actualSteps {
		for _, dep := range call.RequiredSteps {
			b.addReferencedPattern(dep.StepName)
		}
	}
	if b.hasRulebook {
		for idx, m := range b.in.Bundle.Members {
			b.collectRulebookMemberPatterns(idx, m)
		}
	}
	for _, exp := range b.in.NextSteps {
		b.addExpectedPatterns(exp.Steps)
	}
	b.collectJobDeclaredStepPatterns()
	b.indexMatchedPatterns()
}

func (b *comparisonBuilder) resolveStepIDs(pattern string) []string {
	p := strings.TrimSpace(pattern)
	if p == "" || strings.HasPrefix(p, "$") {
		return nil
	}
	if strings.ContainsAny(p, "*?") && len(b.matchedByPattern[p]) > 0 {
		ids := make([]string, len(b.matchedByPattern[p]))
		for i, m := range b.matchedByPattern[p] {
			ids[i] = "step:" + m
		}
		return ids
	}
	if p == "*" {
		return nil
	}
	return []string{"step:" + p}
}

func (b *comparisonBuilder) upsertNode(n ComparisonFlowNode) {
	if existing, ok := b.nodes[n.ID]; ok {
		existing.Expected = existing.Expected || n.Expected
		existing.Actual = existing.Actual || n.Actual
		if existing.Subtitle == "" {
			existing.Subtitle = n.Subtitle
		}
		if existing.Metadata == nil {
			existing.Metadata = n.Metadata
		}
		b.nodes[n.ID] = existing
		return
	}
	b.nodes[n.ID] = n
}

func (b *comparisonBuilder) upsertEdge(e ComparisonFlowEdge) {
	if e.From == e.To || e.From == "" || e.To == "" {
		return
	}
	key := e.From + "\x00" + e.To + "\x00" + e.Kind
	if existing, ok := b.edges[key]; ok {
		existing.Animated = existing.Animated || e.Animated
		if edgeStatusPriority(e.Status) > edgeStatusPriority(existing.Status) {
			existing.Status = e.Status
			if e.Label != "" {
				existing.Label = e.Label
			}
		} else if existing.Label == "" {
			existing.Label = e.Label
		}
		b.edges[key] = existing
		return
	}
	e.ID = fmt.Sprintf("e:%s:%s:%s", e.Kind, e.From, e.To)
	b.edges[key] = e
}

func (b *comparisonBuilder) attachRule(nodeID string, check attachedRuleCheck) {
	for _, existing := range b.attachedRules[nodeID] {
		if existing.Rulebook == check.Rulebook && existing.Name == check.Name {
			return
		}
	}
	b.attachedRules[nodeID] = append(b.attachedRules[nodeID], check)
}

func (b *comparisonBuilder) addThreadStartedNode() {
	startMeta := map[string]any{}
	if b.in.Thread != nil && !b.in.Thread.StartedAt.IsZero() {
		startMeta["startedAt"] = b.in.Thread.StartedAt.UTC().Format(time.RFC3339Nano)
	}
	b.upsertNode(ComparisonFlowNode{
		ID: "event:$thread.started", Kind: "event", Label: "Thread started",
		Subtitle: "Start", Status: "hit", Expected: true, Actual: true, Metadata: nonEmptyMap(startMeta),
	})
}

func (b *comparisonBuilder) matchesExpectedStep(name string) bool {
	for _, pat := range b.expectedPatterns {
		if rulebook.MatchStepPattern(pat, name) {
			return true
		}
	}
	// A referenced step that did run is known to the rulebook, even
	// though the lookup does not require it to run on every execution.
	for pat := range b.referencedPatterns {
		if rulebook.MatchStepPattern(pat, name) {
			return true
		}
	}
	return false
}

func threadCompActualStepStatus(hasRulebook, isExpected bool, latestStatus string, violCount int) string {
	if violCount > 0 || latestStatus == "violated" {
		return "violated"
	}
	switch latestStatus {
	case "failed", "error":
		return "failed"
	case "in_progress", "pending":
		return "in_progress"
	}
	if hasRulebook && !isExpected {
		return "unexpected"
	}
	return "passed"
}

func (b *comparisonBuilder) applyActiveNextMeta(name string, meta map[string]any) {
	for pat, exp := range b.activeNextByPat {
		if rulebook.MatchStepPattern(pat, name) {
			meta["nextMode"], meta["nextReason"] = string(exp.Mode), exp.Reason
			return
		}
	}
}

func (b *comparisonBuilder) buildActualStepNode(name string) {
	instances := b.stepsByName[name]
	first, latest := instances[0], instances[len(instances)-1]
	isExpected := !b.hasRulebook || b.matchesExpectedStep(name)
	viols, denials := b.violsByStep[name], b.denialsByStep[name]
	status := threadCompActualStepStatus(b.hasRulebook, isExpected, latest.Status, len(viols))

	meta := map[string]any{
		"stepName":       name,
		"idempotencyKey": latest.IdempotencyKey,
		"stepStatus":     latest.Status,
		"actorService":   latest.ActorService,
		"retryCount":     latest.RetryCount,
		"startedAt":      ptrOrTime(first.StartedAt, first.FirstSeenAt),
		"finishedAt":     ptrString(latest.FinishedAt),
		"instanceCount":  len(instances),
		"violationCount": len(viols),
		"denialCount":    sumDenials(denials),
	}
	if len(viols) > 0 {
		meta["violations"] = viols
	}
	if len(denials) > 0 {
		meta["denials"] = denials
	}
	b.applyActiveNextMeta(name, meta)
	b.upsertNode(ComparisonFlowNode{
		ID: "step:" + name, Kind: "step", Label: name, Subtitle: latest.ActorService,
		Status: status, Expected: isExpected, Actual: true, Metadata: meta,
	})
}

func (b *comparisonBuilder) buildActualStepNodes() {
	for _, name := range b.actualOrder {
		b.buildActualStepNode(name)
	}
}

func (b *comparisonBuilder) buildUnrunExpectedStepNode(pat string) {
	denials := b.denialsByStep[pat]
	denialTotal := sumDenials(denials)
	exp, pending := b.activeNextByPat[pat]

	status, subtitle := "unreached", "Expected · not run"
	meta := map[string]any{"stepName": pat, "denialCount": denialTotal}
	if pending {
		status = "pending_next"
		subtitle = "Suggested · guided next"
		if exp.Mode == rulebook.NextStepModeStrict {
			subtitle = "Waiting · strict next"
		}
		meta["nextMode"], meta["nextReason"] = string(exp.Mode), exp.Reason
	} else if denialTotal > 0 {
		status = "denied"
		subtitle = fmt.Sprintf("Blocked (%d×)", denialTotal)
	}
	if len(denials) > 0 {
		meta["denials"] = denials
	}
	b.upsertNode(ComparisonFlowNode{
		ID: "step:" + pat, Kind: "step", Label: pat, Subtitle: subtitle,
		Status: status, Expected: true, Actual: false, Metadata: meta,
	})
}

func (b *comparisonBuilder) buildUnrunExpectedStepNodes() {
	for _, pat := range b.expectedPatterns {
		if pat == "*" {
			continue
		}
		if strings.ContainsAny(pat, "*?") && len(b.matchedByPattern[pat]) > 0 {
			continue
		}
		if _, exists := b.nodes["step:"+pat]; exists {
			continue
		}
		b.buildUnrunExpectedStepNode(pat)
	}
}

func (b *comparisonBuilder) buildDeniedStepNodes() {
	for name, denials := range b.denialsByStep {
		if _, exists := b.nodes["step:"+name]; exists {
			continue
		}
		total := sumDenials(denials)
		b.upsertNode(ComparisonFlowNode{
			ID: "step:" + name, Kind: "step", Label: name, Subtitle: fmt.Sprintf("Denied (%d×)", total),
			Status: "denied", Expected: false, Actual: false,
			Metadata: map[string]any{"stepName": name, "denialCount": total, "denials": denials},
		})
	}
}

func (b *comparisonBuilder) buildReferencedStepNodes() {
	// A lookup may be optional, conditional, or refer to an alternative branch.
	// Show it as a reference without inventing an expected step or a failure.
	for pat := range b.referencedPatterns {
		for _, id := range b.resolveStepIDs(pat) {
			if _, exists := b.nodes[id]; exists {
				continue
			}
			name := strings.TrimPrefix(id, "step:")
			b.upsertNode(ComparisonFlowNode{
				ID: id, Kind: "step", Label: name, Subtitle: "Referenced · not run",
				Status: "unreached", Expected: false, Actual: false,
				Metadata: map[string]any{"stepName": name, "referenced": true},
			})
		}
	}
}

func threadCompSpineEdgeStatus(nodeStatus string) string {
	switch nodeStatus {
	case "violated", "failed":
		return "violated"
	case "unexpected":
		return "unexpected"
	default:
		return "actual"
	}
}

func (b *comparisonBuilder) addThreadEndedNodeAndEdge(prev string) {
	if b.in.Thread == nil || b.in.Thread.AcceptsSteps() {
		return
	}
	ev := "$thread." + string(b.in.Thread.Status)
	meta := map[string]any{}
	if b.in.Thread.CompletedAt != nil && !b.in.Thread.CompletedAt.IsZero() {
		meta["finishedAt"] = b.in.Thread.CompletedAt.UTC().Format(time.RFC3339Nano)
	}
	b.upsertNode(ComparisonFlowNode{
		ID: "event:" + ev, Kind: "event", Label: eventLabel(ev), Subtitle: "Ended",
		Status: "hit", Expected: false, Actual: true, Metadata: nonEmptyMap(meta),
	})
	b.upsertEdge(ComparisonFlowEdge{From: prev, To: "event:" + ev, Kind: "actual_sequence", Status: "actual"})
}

func (b *comparisonBuilder) buildActualExecutionSpine() {
	if len(b.actualSteps) == 0 {
		return
	}
	prev := "event:$thread.started"
	for _, st := range b.actualSteps {
		curr := "step:" + st.StepName
		if curr == prev {
			continue
		}
		b.upsertEdge(ComparisonFlowEdge{
			From: prev, To: curr, Kind: "actual_sequence", Label: "ran",
			Status:   threadCompSpineEdgeStatus(b.nodes[curr].Status),
			Animated: st.Status == "in_progress" || st.Status == "pending",
		})
		prev = curr
	}
	b.addThreadEndedNodeAndEdge(prev)
}

func (b *comparisonBuilder) buildStepNodesAndSpine() {
	b.addThreadStartedNode()
	b.buildActualStepNodes()
	b.buildUnrunExpectedStepNodes()
	b.buildDeniedStepNodes()
	b.buildReferencedStepNodes()
	b.buildActualExecutionSpine()
}

func (b *comparisonBuilder) isLifecycleEventHit(ev string, isTerminal bool, threadStatus string) bool {
	switch ev {
	case "$thread.started":
		return true
	case "$thread.*":
		return isTerminal
	case "$job.*":
		return b.completedJobs > 0 || b.failedJobs > 0
	case "$job.completed":
		return b.completedJobs > 0
	case "$job.failed":
		return b.failedJobs > 0
	default:
		return isTerminal && ev == "$thread."+threadStatus
	}
}

func (b *comparisonBuilder) violationsForRule(rbName, ruleName string) []unpackedViolation {
	rViols := b.violsByRule[rbName+"\x00"+ruleName]
	if len(rViols) > 0 {
		return rViols
	}
	for _, v := range b.violsByRule["\x00"+ruleName] {
		if v.Rulebook == "" || v.Rulebook == rbName {
			rViols = append(rViols, v)
		}
	}
	return rViols
}

func (b *comparisonBuilder) isRuleTriggered(r rulebook.Rule, denialCount int, isTerminal bool, threadStatus string) bool {
	if denialCount > 0 {
		return true
	}
	for _, on := range r.On {
		if strings.HasPrefix(on, "$") {
			if b.isLifecycleEventHit(on, isTerminal, threadStatus) {
				return true
			}
		} else if b.anyStepMatches(on) {
			return true
		}
	}
	for _, bef := range r.Before {
		if b.anyStepMatches(bef) {
			return true
		}
	}
	return false
}

func (b *comparisonBuilder) ruleTriggeredJobs(rbName string, r rulebook.Rule) bool {
	for _, jn := range r.Triggers {
		st := threadCompTriggerEdgeStatus(b.runsByJob[strings.TrimSpace(jn)], r.Name, rbName)
		if st == "matched" || st == "violated" {
			return true
		}
	}
	return false
}

func threadCompRuleCheckStatus(
	rViols []unpackedViolation,
	rDenials []rulebook.StepDenial,
	denialCount int,
	timer *ComparisonTimer,
	triggered bool,
	triggeredJob bool,
) (string, string) {
	switch {
	case len(rViols) > 0:
		return "violated", rViols[0].Message
	case denialCount > 0:
		return "denied", rDenials[0].Message
	case timer != nil && timer.Status == "pending":
		return "timer_pending", ""
	case timer != nil && timer.Status == "cancelled" && !triggered:
		return "timer_cancelled", timer.Message
	case triggered:
		if triggeredJob {
			return "triggered", ""
		}
		return "passed", ""
	default:
		return "unreached", ""
	}
}

func threadCompBuildAttachedRuleCheck(
	rbName string,
	rbVer int,
	r rulebook.Rule,
	rViols []unpackedViolation,
	rDenials []rulebook.StepDenial,
	denialCount int,
	timer *ComparisonTimer,
	triggered bool,
	triggeredJob bool,
) attachedRuleCheck {
	ruleStatus, message := threadCompRuleCheckStatus(rViols, rDenials, denialCount, timer, triggered, triggeredJob)
	check := attachedRuleCheck{
		Name:            r.Name,
		Rulebook:        rbName,
		RulebookVersion: rbVer,
		Severity:        r.Severity,
		Description:     r.Description,
		Trigger:         formatRuleTrigger(r),
		Status:          ruleStatus,
		Message:         message,
		StepReferences:  append([]string{}, r.StepReferences...),
		ViolationCount:  len(rViols),
		DenialCount:     denialCount,
		Violations:      rViols,
		Denials:         rDenials,
	}
	if r.After != nil {
		check.TimerWait = r.After.Wait
	}
	if timer != nil {
		check.TimerDeadlineAt = timer.DeadlineAt
	}
	return check
}

func (b *comparisonBuilder) attachRuleCheckToHosts(rbName string, r rulebook.Rule, check attachedRuleCheck, hostNodeIDs []string) {
	b.ruleSourceNodes[rbName+"\x00"+r.Name] = hostNodeIDs
	if _, ok := b.ruleSourceNodes["\x00"+r.Name]; !ok {
		b.ruleSourceNodes["\x00"+r.Name] = hostNodeIDs
	}
	for _, hostID := range hostNodeIDs {
		hostCheck := check
		if r.After == nil && strings.HasPrefix(hostID, "step:") {
			hostCheck = check.forStep(strings.TrimPrefix(hostID, "step:"), b.nodes[hostID].Actual)
		}
		b.attachRule(hostID, hostCheck)
	}
}

// Conditional checks can require different steps for each call. Only draw
// relationships actually recorded by the check.
func (b *comparisonBuilder) wireDependencies() {
	for _, call := range b.actualSteps {
		for _, dep := range call.RequiredSteps {
			// A false predicate can be part of a passing OR or negation.
			status, label := "matched", "check true"
			if !dep.Satisfied() {
				status, label = "reference", "check false"
			}
			b.upsertEdge(ComparisonFlowEdge{
				From: "step:" + dep.StepName, To: "step:" + call.StepName, Kind: "requires_step", Label: label, Status: status,
			})
		}
	}
}

func (b *comparisonBuilder) wireRuleStepReferences(r rulebook.Rule, hostNodeIDs []string) {
	// Static lookups identify references, not mandatory prerequisites. A
	// failed verdict belongs to the check, not to every step it can read.
	label := "references"
	if r.After != nil {
		label = "checks after " + r.After.Wait
	}
	for _, hostID := range hostNodeIDs {
		for _, ref := range r.StepReferences {
			for _, refID := range b.resolveStepIDs(ref) {
				b.upsertEdge(ComparisonFlowEdge{
					From: hostID, To: refID, Kind: "references_step", Label: label, Status: "reference",
				})
			}
		}
	}
}

func threadCompNextEdgeStatus(stNode ComparisonFlowNode) (string, bool) {
	switch {
	case stNode.Actual && (stNode.Status == "violated" || stNode.Status == "failed"):
		return "violated", false
	case stNode.Actual:
		return "matched", false
	case stNode.Status == "pending_next":
		return "pending", true
	case stNode.Status == "denied":
		return "denied", false
	default:
		return "unreached", false
	}
}

func (b *comparisonBuilder) wireSingleNextTarget(nt rulebook.NextTargetSpec, hostNodeIDs []string) {
	label := "next · guided"
	if nt.Mode == rulebook.NextStepModeStrict {
		label = "next · strict"
	}
	for _, srcID := range hostNodeIDs {
		for _, target := range nt.Steps {
			for _, stID := range b.resolveStepIDs(target) {
				eStatus, animated := threadCompNextEdgeStatus(b.nodes[stID])
				b.upsertEdge(ComparisonFlowEdge{
					From: srcID, To: stID, Kind: "expects_next", Label: label, Status: eStatus, Animated: animated,
				})
			}
		}
	}
}

func (b *comparisonBuilder) wireRuleNextTargets(r rulebook.Rule, hostNodeIDs []string) {
	for _, nt := range r.NextTargets {
		b.wireSingleNextTarget(nt, hostNodeIDs)
	}
}

func threadCompRunMatchesRule(run domain.JobRun, ruleName, rbName string) bool {
	trigRule, trigRB := extractRunTriggerRule(run)
	if trigRule == "" {
		return true
	}
	return trigRule == ruleName && (trigRB == "" || trigRB == rbName)
}

func threadCompTriggerEdgeStatus(runs []domain.JobRun, ruleName, rbName string) string {
	jStatus := "unreached"
	for _, run := range runs {
		if !threadCompRunMatchesRule(run, ruleName, rbName) {
			continue
		}
		if run.Status == domain.JobRunStatusFailed {
			jStatus = "violated"
		} else if jStatus != "violated" {
			jStatus = "matched"
		}
	}
	return jStatus
}

func (b *comparisonBuilder) wireRuleJobTriggers(rbName string, r rulebook.Rule, hostNodeIDs []string) {
	for _, jn := range r.Triggers {
		jn = strings.TrimSpace(jn)
		if jn == "" {
			continue
		}
		runs := b.runsByJob[jn]
		jStatus := threadCompTriggerEdgeStatus(runs, r.Name, rbName)
		for _, srcID := range hostNodeIDs {
			b.upsertEdge(ComparisonFlowEdge{
				From: srcID, To: "job:" + jn, Kind: "triggers_job", Label: "triggers job",
				Status: jStatus, Animated: jStatus == "matched" && hasRunningRun(runs),
			})
		}
	}
}

func (b *comparisonBuilder) applyRuleCheck(rbName string, rbVer int, r rulebook.Rule, isTerminal bool, threadStatus string) {
	rViols := b.violationsForRule(rbName, r.Name)
	rDenials := b.denialsByRule[r.Name]
	denialCount := sumDenials(rDenials)
	triggered := b.isRuleTriggered(r, denialCount, isTerminal, threadStatus)

	var timer *ComparisonTimer
	if r.After != nil {
		t := evaluateAfterTimer(b.in.Thread, rbName, r, b.actualSteps, rViols, b.now)
		timer = &t
		b.flow.Timers = append(b.flow.Timers, t)
		if t.Status == "passed" || t.Status == "violated" {
			triggered = true
		}
	}

	triggeredJob := triggered && b.ruleTriggeredJobs(rbName, r)
	check := threadCompBuildAttachedRuleCheck(rbName, rbVer, r, rViols, rDenials, denialCount, timer, triggered, triggeredJob)
	hostNodeIDs := b.resolveRuleHostNodes(r, isTerminal, threadStatus, rDenials)
	b.attachRuleCheckToHosts(rbName, r, check, hostNodeIDs)
	b.wireRuleStepReferences(r, hostNodeIDs)
	b.wireRuleNextTargets(r, hostNodeIDs)
	b.wireRuleJobTriggers(rbName, r, hostNodeIDs)
}

func (b *comparisonBuilder) applyRuleExpectationsAndChecks() {
	if !b.hasRulebook {
		return
	}
	isTerminal := b.in.Thread != nil && !b.in.Thread.AcceptsSteps()
	threadStatus := ""
	if b.in.Thread != nil {
		threadStatus = string(b.in.Thread.Status)
	}
	for _, m := range b.in.Bundle.Members {
		if m.Rulebook == nil {
			continue
		}
		for _, r := range m.Rulebook.Rules {
			b.applyRuleCheck(m.Rulebook.Name, m.Version, r, isTerminal, threadStatus)
		}
	}
}

// A wildcard or multi-step rule can pass on one host and fail on another.
// Keep each inline check's evidence scoped to the step displaying it.
func (check attachedRuleCheck) forStep(name string, actual bool) attachedRuleCheck {
	violations, denials := check.Violations, check.Denials
	check.Violations, check.Denials = nil, nil
	for _, v := range violations {
		if v.StepName == name {
			check.Violations = append(check.Violations, v)
		}
	}
	for _, d := range denials {
		if d.Step == name {
			check.Denials = append(check.Denials, d)
		}
	}
	check.ViolationCount, check.DenialCount = len(check.Violations), sumDenials(check.Denials)
	origStatus := check.Status
	check.Status, check.Message = "unreached", ""
	switch {
	case check.ViolationCount > 0:
		check.Status, check.Message = "violated", check.Violations[0].Message
	case check.DenialCount > 0:
		check.Status, check.Message = "denied", check.Denials[0].Message
	case actual && origStatus == "triggered":
		check.Status = "triggered"
	case actual:
		check.Status = "passed"
	}
	return check
}

func (b *comparisonBuilder) upsertRuleEventHostNode(on string, isTerminal bool, threadStatus string) string {
	evID := "event:" + on
	hit := b.isLifecycleEventHit(on, isTerminal, threadStatus)
	evStatus := "unreached"
	if hit {
		evStatus = "hit"
	} else if !isTerminal && strings.HasPrefix(on, "$thread.") {
		evStatus = "pending"
	}
	b.upsertNode(ComparisonFlowNode{
		ID: evID, Kind: "event", Label: eventLabel(on), Subtitle: eventSubtitle(on),
		Status: evStatus, Expected: true, Actual: hit,
	})
	return evID
}

func (b *comparisonBuilder) collectOnHostNodes(onPatterns []string, isTerminal bool, threadStatus string, add func(string)) {
	for _, on := range onPatterns {
		if strings.HasPrefix(on, "$") {
			add(b.upsertRuleEventHostNode(on, isTerminal, threadStatus))
			continue
		}
		for _, stID := range b.resolveStepIDs(on) {
			add(stID)
		}
	}
}

func (b *comparisonBuilder) collectBeforeHostNodes(beforePatterns []string, denials []rulebook.StepDenial, add func(string)) {
	for _, bef := range beforePatterns {
		for _, stID := range b.resolveStepIDs(bef) {
			add(stID)
		}
		// A denied attempt need not have a recorded step yet.
		for _, d := range denials {
			if rulebook.MatchStepPattern(bef, d.Step) {
				add("step:" + d.Step)
			}
		}
	}
}

func (b *comparisonBuilder) collectAfterHostNodes(r rulebook.Rule, add func(string)) {
	if r.After == nil {
		return
	}
	if len(r.After.Steps) == 0 {
		add("event:$thread.started")
		return
	}
	for _, ast := range r.After.Steps {
		for _, stID := range b.resolveStepIDs(ast) {
			add(stID)
		}
	}
}

func (b *comparisonBuilder) resolveRuleHostNodes(
	r rulebook.Rule,
	isTerminal bool,
	threadStatus string,
	denials []rulebook.StepDenial,
) []string {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	b.collectOnHostNodes(r.On, isTerminal, threadStatus, add)
	b.collectBeforeHostNodes(r.Before, denials, add)
	b.collectAfterHostNodes(r, add)
	return out
}

func (b *comparisonBuilder) wireActiveNextSteps() {
	for _, exp := range b.in.NextSteps {
		sources := []string{"event:$thread.started"}
		if exp.Rule != "" {
			if ids := b.ruleSourceNodes[exp.Rulebook+"\x00"+exp.Rule]; len(ids) > 0 {
				sources = ids
			} else if ids := b.ruleSourceNodes["\x00"+exp.Rule]; len(ids) > 0 {
				sources = ids
			}
		}
		label := "next · guided"
		if exp.Mode == rulebook.NextStepModeStrict {
			label = "next · strict"
		}
		for _, srcID := range sources {
			for _, pat := range exp.Steps {
				for _, stID := range b.resolveStepIDs(pat) {
					b.upsertEdge(ComparisonFlowEdge{
						From: srcID, To: stID, Kind: "expects_next", Label: label, Status: "pending", Animated: true,
					})
				}
			}
		}
	}
}

func (b *comparisonBuilder) sortedJobNames() []string {
	namesSet := map[string]bool{}
	for name := range b.referencedJobs {
		namesSet[name] = true
	}
	for name := range b.runsByJob {
		namesSet[name] = true
	}
	names := make([]string, 0, len(namesSet))
	for name := range namesSet {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func threadCompJobNodeStatus(spec ComparisonJobSpec, runs []domain.JobRun) (string, string) {
	switch {
	case len(runs) > 0:
		status := aggregateJobRunStatus(runs)
		return status, fmt.Sprintf("%d %s · %s", len(runs), pluralize(len(runs), "run", "runs"), status)
	case spec.Status == "missing":
		return "missing", "Job missing"
	case spec.Status == domain.JobVersionStatusDraft:
		return "unpublished", "Draft only (not live)"
	default:
		return "unreached", "Not triggered"
	}
}

func (b *comparisonBuilder) lookupRuleSourceNodes(trigRB, trigRule string) []string {
	if sources := b.ruleSourceNodes[trigRB+"\x00"+trigRule]; len(sources) > 0 {
		return sources
	}
	return b.ruleSourceNodes["\x00"+trigRule]
}

func (b *comparisonBuilder) wireJobTriggerRunEdges(jID string, runs []domain.JobRun) {
	for _, run := range runs {
		trigRule, trigRB := extractRunTriggerRule(run)
		if trigRule == "" {
			continue
		}
		eStatus := "matched"
		if run.Status == domain.JobRunStatusFailed {
			eStatus = "violated"
		}
		animated := run.Status == domain.JobRunStatusRunning || run.Status == domain.JobRunStatusQueued
		for _, srcID := range b.lookupRuleSourceNodes(trigRB, trigRule) {
			b.upsertEdge(ComparisonFlowEdge{
				From: srcID, To: jID, Kind: "triggers_job", Label: "triggers job", Status: eStatus, Animated: animated,
			})
		}
	}
}

func threadCompCollectRecordedJobSteps(runs []domain.JobRun) map[string]string {
	recorded := map[string]string{}
	for _, run := range runs {
		for _, js := range run.Steps {
			recorded[js.StepName] = js.Status
		}
	}
	return recorded
}

func (b *comparisonBuilder) wireDeclaredJobStepEdges(jID string, declaredSteps []string, recorded map[string]string) {
	for _, ds := range declaredSteps {
		stID := "step:" + ds
		jsStatus, ran := recorded[ds]
		eStatus := "unreached"
		if ran || b.nodes[stID].Actual {
			eStatus = "matched"
			if jsStatus == domain.JobStepStatusFailed {
				eStatus = "violated"
			}
		}
		b.upsertEdge(ComparisonFlowEdge{From: jID, To: stID, Kind: "records_step", Label: "records", Status: eStatus})
	}
}

func (b *comparisonBuilder) wireRecordedJobStepEdges(jName, jID string, recorded map[string]string) {
	for jsName, jsStatus := range recorded {
		stID := "step:" + jsName
		if _, exists := b.nodes[stID]; !exists {
			stNodeStatus := "passed"
			if jsStatus == domain.JobStepStatusFailed {
				stNodeStatus = "failed"
			}
			b.upsertNode(ComparisonFlowNode{
				ID: stID, Kind: "step", Label: jsName, Subtitle: "job/" + jName,
				Status: stNodeStatus, Expected: false, Actual: true,
				Metadata: map[string]any{"stepName": jsName, "stepStatus": jsStatus, "actorService": "job/" + jName},
			})
		}
		eStatus := "matched"
		if jsStatus == domain.JobStepStatusFailed {
			eStatus = "violated"
		}
		b.upsertEdge(ComparisonFlowEdge{From: jID, To: stID, Kind: "records_step", Label: "records", Status: eStatus})
	}
}

func (b *comparisonBuilder) buildJobNodesAndEdges() {
	for _, jName := range b.sortedJobNames() {
		jID := "job:" + jName
		runs := b.runsByJob[jName]
		spec := b.in.JobSpecs[jName]
		status, subtitle := threadCompJobNodeStatus(spec, runs)

		b.upsertNode(ComparisonFlowNode{
			ID: jID, Kind: "job", Label: jName, Subtitle: subtitle,
			Status: status, Expected: b.referencedJobs[jName], Actual: len(runs) > 0,
			Metadata: map[string]any{
				"version":         spec.Version,
				"jobStatus":       spec.Status,
				"description":     spec.Description,
				"runCount":        len(runs),
				"declaredSteps":   spec.DeclaredSteps,
				"fusedOperations": spec.FusedOperations,
			},
		})

		b.wireJobTriggerRunEdges(jID, runs)
		recorded := threadCompCollectRecordedJobSteps(runs)
		b.wireDeclaredJobStepEdges(jID, spec.DeclaredSteps, recorded)
		b.wireRecordedJobStepEdges(jName, jID, recorded)
	}
}

func (b *comparisonBuilder) collectExpectedIncomingTargets() map[string]bool {
	hasExpectedIncoming := map[string]bool{}
	for _, e := range b.edges {
		if e.Kind == "requires_step" || e.Kind == "expects_next" || e.Kind == "records_step" {
			hasExpectedIncoming[e.To] = true
		}
	}
	return hasExpectedIncoming
}

func threadCompEntryEdgeStatus(n ComparisonFlowNode) (string, string) {
	if n.Status == "missing" {
		return "violated", "expected first"
	}
	if n.Actual {
		return "matched", "expected"
	}
	return "unreached", "expected"
}

// wireExpectedEntrySteps connects `Thread started` to expected step(s) that have
// no incoming expected next/job edge so the expected flow is never
// left floating disconnected from the start of the thread.
func (b *comparisonBuilder) wireExpectedEntrySteps() {
	if !b.hasRulebook {
		return
	}
	hasExpectedIncoming := b.collectExpectedIncomingTargets()
	for id, n := range b.nodes {
		if n.Kind != "step" || !n.Expected || hasExpectedIncoming[id] {
			continue
		}
		// Skip if actual_sequence already directly connects Thread started -> this step.
		if _, exists := b.edges["event:$thread.started\x00"+id+"\x00actual_sequence"]; exists {
			continue
		}
		eStatus, label := threadCompEntryEdgeStatus(n)
		b.upsertEdge(ComparisonFlowEdge{
			From: "event:$thread.started", To: id, Kind: "expected_start", Label: label, Status: eStatus,
		})
	}
}

func (b *comparisonBuilder) anyStepMatches(pattern string) bool {
	for _, st := range b.actualSteps {
		if rulebook.MatchStepPattern(pattern, st.StepName) {
			return true
		}
	}
	return false
}

func (b *comparisonBuilder) finalize() *ThreadComparisonFlow {
	// Attach collected inline rule checks to their host nodes' metadata.
	for nodeID, rules := range b.attachedRules {
		n, ok := b.nodes[nodeID]
		if !ok {
			continue
		}
		if n.Metadata == nil {
			n.Metadata = map[string]any{}
		}
		n.Metadata["rules"] = rules
		b.nodes[nodeID] = n
	}

	b.flow.Nodes = make([]ComparisonFlowNode, 0, len(b.nodes))
	for _, n := range b.nodes {
		b.flow.Nodes = append(b.flow.Nodes, n)
	}
	sort.Slice(b.flow.Nodes, func(i, j int) bool { return b.flow.Nodes[i].ID < b.flow.Nodes[j].ID })

	b.flow.Edges = make([]ComparisonFlowEdge, 0, len(b.edges))
	for _, e := range b.edges {
		b.flow.Edges = append(b.flow.Edges, e)
	}
	sort.Slice(b.flow.Edges, func(i, j int) bool { return b.flow.Edges[i].ID < b.flow.Edges[j].ID })
	sort.Slice(b.flow.Timers, func(i, j int) bool {
		if b.flow.Timers[i].Rulebook != b.flow.Timers[j].Rulebook {
			return b.flow.Timers[i].Rulebook < b.flow.Timers[j].Rulebook
		}
		return b.flow.Timers[i].Rule < b.flow.Timers[j].Rule
	})
	return b.flow
}

func threadCompAfterTimerAnchor(thread *domain.Thread, r rulebook.Rule, actualSteps []*domain.StepStateInfo) (time.Time, string) {
	if len(r.After.Steps) == 0 {
		if thread != nil && !thread.StartedAt.IsZero() {
			return thread.StartedAt.UTC(), "$thread.started"
		}
		return time.Time{}, "$thread.started"
	}
	var anchor time.Time
	triggerStep := strings.Join(r.After.Steps, " | ")
	for _, st := range actualSteps {
		if r.After.MatchesStep(st.StepName, st.Status) {
			if ts := stepEndTime(st); ts.After(anchor) {
				anchor = ts
				triggerStep = st.StepName
			}
		}
	}
	return anchor, triggerStep
}

func threadCompAfterTimerDeadline(anchor time.Time, waitDur time.Duration) (time.Time, string) {
	if anchor.IsZero() || waitDur <= 0 {
		return time.Time{}, ""
	}
	deadline := anchor.Add(waitDur).UTC()
	return deadline, deadline.Format(time.RFC3339Nano)
}

func threadCompTerminalAfterTimerStatus(thread *domain.Thread, wait string, deadline, now time.Time) (string, string) {
	endedAt := now
	if thread.CompletedAt != nil && !thread.CompletedAt.IsZero() {
		endedAt = thread.CompletedAt.UTC()
	}
	if endedAt.Before(deadline) {
		return "cancelled", fmt.Sprintf("Thread %s before %s deadline", thread.Status, wait)
	}
	return "passed", "Timer fired with no violation"
}

func evaluateAfterTimer(
	thread *domain.Thread,
	rbName string,
	r rulebook.Rule,
	actualSteps []*domain.StepStateInfo,
	viols []unpackedViolation,
	now time.Time,
) ComparisonTimer {
	t := ComparisonTimer{Rule: r.Name, Rulebook: rbName, Wait: r.After.Wait, Status: "unscheduled"}
	anchor, triggerStep := threadCompAfterTimerAnchor(thread, r, actualSteps)
	t.TriggerStep = triggerStep
	deadline, deadlineStr := threadCompAfterTimerDeadline(anchor, r.After.WaitDuration())
	t.DeadlineAt = deadlineStr
	if len(viols) > 0 {
		t.Status, t.Message = "violated", viols[0].Message
		return t
	}
	if anchor.IsZero() || deadline.IsZero() {
		return t
	}
	if thread != nil && !thread.AcceptsSteps() {
		t.Status, t.Message = threadCompTerminalAfterTimerStatus(thread, r.After.Wait, deadline, now)
		return t
	}
	if now.Before(deadline) {
		t.Status = "pending"
		return t
	}
	t.Status, t.Message = "passed", "Timer elapsed with no violation"
	return t
}

func threadCompIsViolationNotification(n domain.ThreadNotification) bool {
	return strings.HasPrefix(n.NotificationType, "rule.violated") ||
		n.ValidationStatus == "violated" ||
		n.ViolationType == ViolationRuleViolated ||
		n.ViolationType == ViolationRuleError
}

func threadCompPickViolationRulebook(det map[string]any, defaultRulebook string) string {
	if v := comparisonStr(det, "sourceRulebook"); v != "" {
		return v
	}
	if v := comparisonStr(det, "rulebook"); v != "" {
		return v
	}
	return defaultRulebook
}

func threadCompUnpackViolationItem(item any, n domain.ThreadNotification, ts, defaultRulebook string) (unpackedViolation, bool) {
	m, ok := item.(map[string]any)
	if !ok {
		return unpackedViolation{}, false
	}
	det, _ := m["details"].(map[string]any)
	rule := comparisonStr(det, "rule")
	if rule == "" {
		rule = comparisonStr(m, "type")
	}
	sev, msg := comparisonStr(m, "severity"), comparisonStr(m, "message")
	if sev == "" {
		sev = n.Severity
	}
	if msg == "" {
		msg = n.Message
	}
	return unpackedViolation{
		Rule: rule, Rulebook: threadCompPickViolationRulebook(det, defaultRulebook), Severity: sev, Message: msg,
		StepName: n.StepName, NotificationID: n.NotificationID, Timestamp: ts, Evidence: det["evidence"],
	}, true
}

func threadCompUnpackViolationList(rawList []any, n domain.ThreadNotification, ts, defaultRulebook string) []unpackedViolation {
	out := make([]unpackedViolation, 0, len(rawList))
	for _, item := range rawList {
		if v, ok := threadCompUnpackViolationItem(item, n, ts, defaultRulebook); ok {
			out = append(out, v)
		}
	}
	return out
}

func unpackNotificationViolations(n domain.ThreadNotification, defaultRulebook string) []unpackedViolation {
	if !threadCompIsViolationNotification(n) {
		return nil
	}
	ts := ""
	if !n.Timestamp.IsZero() {
		ts = n.Timestamp.UTC().Format(time.RFC3339Nano)
	}
	if rawList, ok := n.Details["violations"].([]any); ok && len(rawList) > 0 {
		if out := threadCompUnpackViolationList(rawList, n, ts, defaultRulebook); len(out) > 0 {
			return out
		}
	}
	rule := comparisonStr(n.Details, "rule")
	if rule == "" {
		rule = n.ViolationType
	}
	return []unpackedViolation{{
		Rule: rule, Rulebook: threadCompPickViolationRulebook(n.Details, defaultRulebook), Severity: n.Severity, Message: n.Message,
		StepName: n.StepName, NotificationID: n.NotificationID, Timestamp: ts, Evidence: n.Details["evidence"],
	}}
}

func comparisonStr(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

func extractRunTriggerRule(run domain.JobRun) (string, string) {
	if len(run.TriggerContextJSON) == 0 {
		return "", ""
	}
	var tc struct {
		Rule     string `json:"rule"`
		Rulebook string `json:"rulebook"`
	}
	if json.Unmarshal(run.TriggerContextJSON, &tc) == nil {
		return strings.TrimSpace(tc.Rule), strings.TrimSpace(tc.Rulebook)
	}
	return "", ""
}

func aggregateJobRunStatus(runs []domain.JobRun) string {
	hasRunning, hasCompleted, hasSkipped := false, false, false
	for _, r := range runs {
		switch r.Status {
		case domain.JobRunStatusFailed:
			return "failed"
		case domain.JobRunStatusRunning, domain.JobRunStatusQueued:
			hasRunning = true
		case domain.JobRunStatusCompleted:
			hasCompleted = true
		case domain.JobRunStatusSkipped:
			hasSkipped = true
		}
	}
	switch {
	case hasRunning:
		return "running"
	case hasCompleted:
		return "completed"
	case hasSkipped:
		return "skipped"
	default:
		return "unreached"
	}
}

func hasRunningRun(runs []domain.JobRun) bool {
	for _, r := range runs {
		if r.Status == domain.JobRunStatusRunning || r.Status == domain.JobRunStatusQueued {
			return true
		}
	}
	return false
}

func stepStartTime(st *domain.StepStateInfo) time.Time {
	if st == nil {
		return time.Time{}
	}
	if st.StartedAt != nil && *st.StartedAt != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, *st.StartedAt); err == nil {
			return parsed
		}
	}
	return st.FirstSeenAt
}

func stepEndTime(st *domain.StepStateInfo) time.Time {
	if st == nil {
		return time.Time{}
	}
	if st.FinishedAt != nil && *st.FinishedAt != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, *st.FinishedAt); err == nil {
			return parsed
		}
	}
	if !st.LastUpdatedAt.IsZero() {
		return st.LastUpdatedAt
	}
	return st.FirstSeenAt
}

func ptrOrTime(ptr *string, fallback time.Time) string {
	if ptr != nil && *ptr != "" {
		return *ptr
	}
	if !fallback.IsZero() {
		return fallback.UTC().Format(time.RFC3339Nano)
	}
	return ""
}

func ptrString(ptr *string) string {
	if ptr == nil {
		return ""
	}
	return *ptr
}

func sumDenials(denials []rulebook.StepDenial) int {
	total := 0
	for _, d := range denials {
		if d.Count > 0 {
			total += d.Count
		} else {
			total++
		}
	}
	return total
}

func edgeStatusPriority(status string) int {
	switch status {
	case "violated":
		return 6
	case "denied":
		return 5
	case "pending":
		return 4
	case "unexpected":
		return 3
	case "matched", "actual":
		return 2
	default:
		return 1
	}
}

func formatRuleTrigger(r rulebook.Rule) string {
	var parts []string
	if len(r.On) > 0 {
		parts = append(parts, "on")
	}
	if len(r.Before) > 0 {
		parts = append(parts, "before")
	}
	if r.After != nil {
		parts = append(parts, "after "+r.After.Wait)
	}
	return strings.Join(parts, "/")
}

func eventLabel(ev string) string {
	switch ev {
	case "$thread.started":
		return "Thread started"
	case "$thread.completed":
		return "Thread completed"
	case "$thread.cancelled":
		return "Thread cancelled"
	case "$thread.closed":
		return "Thread closed"
	case "$thread.*":
		return "Thread ended"
	case "$job.completed":
		return "Job completed"
	case "$job.failed":
		return "Job failed"
	case "$job.*":
		return "Job finished"
	default:
		return ev
	}
}

func eventSubtitle(ev string) string {
	switch ev {
	case "$thread.started":
		return "Start"
	case "$thread.completed", "$thread.cancelled", "$thread.closed", "$thread.*":
		return "Lifecycle"
	case "$job.completed", "$job.failed", "$job.*":
		return "Job event"
	default:
		return "Event"
	}
}

func pluralize(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}

func nonEmptyMap(m map[string]any) map[string]any {
	if len(m) == 0 {
		return nil
	}
	return m
}
