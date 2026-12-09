package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/rulebook"
	"github.com/threadify/engine/pkg/job"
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
	Kind     string         `json:"kind"` // "event" | "step" | "rule" | "job"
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
	Kind     string `json:"kind"` // "actual_sequence" | "evaluates_rule" | "expects_next" | "triggers_job" | "records_step" | "denied_attempt" | "emits_event"
	Label    string `json:"label,omitempty"`
	Status   string `json:"status"`
	Animated bool   `json:"animated"`
}

// ThreadComparisonFlow is the expected-vs-actual comparison model for a thread.
type ThreadComparisonFlow struct {
	ThreadID        string                         `json:"threadId"`
	ThreadStatus    string                         `json:"threadStatus"`
	ContractName    string                         `json:"contractName,omitempty"`
	ContractVersion int                            `json:"contractVersion,omitempty"`
	HasRulebook     bool                           `json:"hasRulebook"`
	Rulebooks       []ComparisonRulebookInfo       `json:"rulebooks"`
	Nodes           []ComparisonFlowNode           `json:"nodes"`
	Edges           []ComparisonFlowEdge           `json:"edges"`
	Denials         []rulebook.StepDenial          `json:"denials"`
	OmittedSteps    map[string]int64               `json:"omittedSteps,omitempty"`
	NextSteps       []rulebook.NextStepExpectation `json:"nextSteps"`
	Timers          []ComparisonTimer              `json:"timers"`
	JobRuns    []domain.JobRun           `json:"jobRuns"`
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
	JobRuns  []domain.JobRun
	JobSpecs map[string]ComparisonJobSpec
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

// LookupJobSpecs returns static job metadata for requested job names.
func (s *JobService) LookupJobSpecs(ctx context.Context, companyID string, names []string) map[string]ComparisonJobSpec {
	out := make(map[string]ComparisonJobSpec, len(names))
	if s == nil || s.store == nil || len(names) == 0 {
		return out
	}
	wanted := make(map[string]bool, len(names))
	for _, n := range names {
		if trimmed := strings.TrimSpace(n); trimmed != "" {
			wanted[trimmed] = true
		}
	}
	if active, err := s.store.ListActiveVersions(ctx, companyID, true); err == nil {
		for _, rec := range active {
			if !wanted[rec.Job.Name] {
				continue
			}
			var declared []string
			_ = json.Unmarshal(rec.Version.DeclaredStepsJSON, &declared)
			fusedOps := job.ExtractDeclaredFusedOps(rec.Version.CompiledJS)
			if len(fusedOps) == 0 && rec.Version.SourceTS != "" {
				fusedOps = job.ExtractDeclaredFusedOps(rec.Version.SourceTS)
			}
			out[rec.Job.Name] = ComparisonJobSpec{
				Name:            rec.Job.Name,
				Version:         rec.Version.Version,
				Status:          rec.Version.Status,
				Description:     rec.Job.Description,
				DeclaredSteps:   declared,
				FusedOperations: fusedOps,
			}
		}
	}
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

	actualSteps          []*domain.StepStateInfo
	stepsByName          map[string][]*domain.StepStateInfo
	actualOrder          []string
	violsByRule          map[string][]unpackedViolation
	violsByStep          map[string][]unpackedViolation
	denialsByRule        map[string][]rulebook.StepDenial
	denialsByStep        map[string][]rulebook.StepDenial
	activeNextByPat      map[string]rulebook.NextStepExpectation
	runsByJob       map[string][]domain.JobRun
	completedJobs   int
	failedJobs      int
	expectedPatterns     []string
	expectedSet          map[string]bool
	matchedByPattern     map[string][]string
	referencedJobs  map[string]bool
	ruleNodeIDByKey      map[string]string
	nodes                map[string]ComparisonFlowNode
	edges                map[string]ComparisonFlowEdge
}

// BuildThreadComparisonFlow constructs a deterministic expected-vs-actual graph
// comparing a thread's pinned rulebook bundle + referenced jobs against the
// steps, verdicts, denials, timers, next-step expectations, and job runs
// that actually occurred.
func BuildThreadComparisonFlow(in ThreadComparisonInput) *ThreadComparisonFlow {
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	b := &comparisonBuilder{
		in:                  in,
		now:                 now,
		hasRulebook:         in.Bundle != nil && len(in.Bundle.Members) > 0,
		stepsByName:         map[string][]*domain.StepStateInfo{},
		violsByRule:         map[string][]unpackedViolation{},
		violsByStep:         map[string][]unpackedViolation{},
		denialsByRule:       map[string][]rulebook.StepDenial{},
		denialsByStep:       map[string][]rulebook.StepDenial{},
		activeNextByPat:     map[string]rulebook.NextStepExpectation{},
		runsByJob:      map[string][]domain.JobRun{},
		expectedSet:         map[string]bool{},
		matchedByPattern:    map[string][]string{},
		referencedJobs: map[string]bool{},
		ruleNodeIDByKey:     map[string]string{},
		nodes:               map[string]ComparisonFlowNode{},
		edges:               map[string]ComparisonFlowEdge{},
		flow: &ThreadComparisonFlow{
			Rulebooks:    []ComparisonRulebookInfo{},
			Nodes:        []ComparisonFlowNode{},
			Edges:        []ComparisonFlowEdge{},
			Denials:      append([]rulebook.StepDenial{}, in.Denials...),
			OmittedSteps: in.OmittedSteps,
			NextSteps:    append([]rulebook.NextStepExpectation{}, in.NextSteps...),
			Timers:       []ComparisonTimer{},
			JobRuns: append([]domain.JobRun{}, in.JobRuns...),
		},
	}
	if in.Thread != nil {
		b.flow.ThreadID = in.Thread.ID
		b.flow.ThreadStatus = string(in.Thread.Status)
		b.flow.ContractName = in.Thread.ContractName
		if in.Thread.ContractVersion != nil {
			b.flow.ContractVersion = *in.Thread.ContractVersion
		}
	}
	b.flow.HasRulebook = b.hasRulebook

	b.indexInputs()
	b.collectExpectedPatterns()
	b.buildStepNodesAndSpine()
	b.buildRuleNodesAndEdges()
	b.wireActiveNextSteps()
	b.buildJobNodesAndEdges()
	return b.finalize()
}

func (b *comparisonBuilder) indexInputs() {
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
	for _, n := range b.in.Notifications {
		for _, v := range unpackNotificationViolations(n, b.flow.ContractName) {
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
	for _, d := range b.in.Denials {
		b.denialsByStep[d.Step] = append(b.denialsByStep[d.Step], d)
		b.denialsByRule[d.Rule] = append(b.denialsByRule[d.Rule], d)
	}
	for _, exp := range b.in.NextSteps {
		for _, pat := range exp.Steps {
			if _, ok := b.activeNextByPat[pat]; !ok || exp.Mode == rulebook.NextStepModeStrict {
				b.activeNextByPat[pat] = exp
			}
		}
	}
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
	if p == "" || p == "*" || strings.HasPrefix(p, "$") || b.expectedSet[p] {
		return
	}
	b.expectedSet[p] = true
	b.expectedPatterns = append(b.expectedPatterns, p)
}

func (b *comparisonBuilder) collectExpectedPatterns() {
	if b.hasRulebook {
		for idx, m := range b.in.Bundle.Members {
			if m.Rulebook == nil {
				continue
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
				for _, p := range m.Rulebook.Steps.Allow {
					b.addExpectedPattern(p)
				}
			}
			for _, r := range m.Rulebook.Rules {
				for _, p := range r.On {
					b.addExpectedPattern(p)
				}
				for _, p := range r.Before {
					b.addExpectedPattern(p)
				}
				if r.After != nil {
					for _, p := range r.After.Steps {
						b.addExpectedPattern(p)
					}
				}
				for _, nt := range r.NextTargets {
					for _, p := range nt.Steps {
						b.addExpectedPattern(p)
					}
				}
				for _, wf := range r.Triggers {
					if trimmed := strings.TrimSpace(wf); trimmed != "" {
						b.referencedJobs[trimmed] = true
					}
				}
			}
		}
	}
	for _, exp := range b.in.NextSteps {
		for _, p := range exp.Steps {
			b.addExpectedPattern(p)
		}
	}
	for wfName := range b.referencedJobs {
		for _, ds := range b.in.JobSpecs[wfName].DeclaredSteps {
			b.addExpectedPattern(ds)
		}
	}
	for wfName := range b.runsByJob {
		for _, ds := range b.in.JobSpecs[wfName].DeclaredSteps {
			b.addExpectedPattern(ds)
		}
	}
	for _, pat := range b.expectedPatterns {
		for _, name := range b.actualOrder {
			if rulebook.MatchStepPattern(pat, name) {
				b.matchedByPattern[pat] = append(b.matchedByPattern[pat], name)
			}
		}
	}
}

func (b *comparisonBuilder) resolveStepIDs(pattern string) []string {
	p := strings.TrimSpace(pattern)
	if p == "" || p == "*" || strings.HasPrefix(p, "$") {
		return nil
	}
	if strings.ContainsAny(p, "*?") && len(b.matchedByPattern[p]) > 0 {
		ids := make([]string, len(b.matchedByPattern[p]))
		for i, m := range b.matchedByPattern[p] {
			ids[i] = "step:" + m
		}
		return ids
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
	key := e.From + "\x00" + e.To + "\x00" + e.Kind + "\x00" + e.Label
	if existing, ok := b.edges[key]; ok {
		existing.Animated = existing.Animated || e.Animated
		if edgeStatusPriority(e.Status) > edgeStatusPriority(existing.Status) {
			existing.Status = e.Status
		}
		b.edges[key] = existing
		return
	}
	e.ID = fmt.Sprintf("e:%s:%s:%s:%s", e.Kind, e.From, e.To, e.Label)
	b.edges[key] = e
}

func (b *comparisonBuilder) buildStepNodesAndSpine() {
	startMeta := map[string]any{}
	if b.in.Thread != nil && !b.in.Thread.StartedAt.IsZero() {
		startMeta["startedAt"] = b.in.Thread.StartedAt.UTC().Format(time.RFC3339Nano)
	}
	b.upsertNode(ComparisonFlowNode{
		ID: "event:$thread.started", Kind: "event", Label: "$thread.started",
		Subtitle: "Thread started", Status: "hit", Expected: true, Actual: true, Metadata: nonEmptyMap(startMeta),
	})

	matchesExpected := func(name string) bool {
		for _, pat := range b.expectedPatterns {
			if rulebook.MatchStepPattern(pat, name) {
				return true
			}
		}
		return false
	}

	// Actual steps.
	for _, name := range b.actualOrder {
		instances := b.stepsByName[name]
		first, latest := instances[0], instances[len(instances)-1]
		isExpected := !b.hasRulebook || matchesExpected(name)
		viols, denials := b.violsByStep[name], b.denialsByStep[name]
		denialTotal := sumDenials(denials)

		status := "passed"
		switch {
		case len(viols) > 0 || latest.Status == "violated":
			status = "violated"
		case latest.Status == "failed" || latest.Status == "error":
			status = "failed"
		case latest.Status == "in_progress" || latest.Status == "pending":
			status = "in_progress"
		case b.hasRulebook && !isExpected:
			status = "unexpected"
		}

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
			"denialCount":    denialTotal,
		}
		if len(viols) > 0 {
			meta["violations"] = viols
		}
		if len(denials) > 0 {
			meta["denials"] = denials
		}
		for pat, exp := range b.activeNextByPat {
			if rulebook.MatchStepPattern(pat, name) {
				meta["nextMode"], meta["nextReason"] = string(exp.Mode), exp.Reason
				break
			}
		}
		b.upsertNode(ComparisonFlowNode{
			ID: "step:" + name, Kind: "step", Label: name, Subtitle: latest.ActorService,
			Status: status, Expected: isExpected, Actual: true, Metadata: meta,
		})
	}

	// Unreached / pending_next / denied expected steps.
	for _, pat := range b.expectedPatterns {
		if strings.ContainsAny(pat, "*?") && len(b.matchedByPattern[pat]) > 0 {
			continue
		}
		if _, exists := b.nodes["step:"+pat]; exists {
			continue
		}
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

	// Denied steps never declared or recorded.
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

	// Actual chronological execution spine.
	if len(b.actualSteps) == 0 {
		return
	}
	prev := "event:$thread.started"
	for _, st := range b.actualSteps {
		curr := "step:" + st.StepName
		if curr == prev {
			continue
		}
		eStatus := "actual"
		if n := b.nodes[curr]; n.Status == "violated" || n.Status == "failed" {
			eStatus = "violated"
		} else if n.Status == "unexpected" {
			eStatus = "unexpected"
		}
		b.upsertEdge(ComparisonFlowEdge{
			From: prev, To: curr, Kind: "actual_sequence", Status: eStatus,
			Animated: st.Status == "in_progress" || st.Status == "pending",
		})
		prev = curr
	}
	if b.in.Thread != nil && !b.in.Thread.AcceptsSteps() {
		ev := "$thread." + string(b.in.Thread.Status)
		meta := map[string]any{}
		if b.in.Thread.CompletedAt != nil && !b.in.Thread.CompletedAt.IsZero() {
			meta["finishedAt"] = b.in.Thread.CompletedAt.UTC().Format(time.RFC3339Nano)
		}
		b.upsertNode(ComparisonFlowNode{
			ID: "event:" + ev, Kind: "event", Label: ev, Subtitle: "Thread " + string(b.in.Thread.Status),
			Status: "hit", Expected: false, Actual: true, Metadata: nonEmptyMap(meta),
		})
		b.upsertEdge(ComparisonFlowEdge{From: prev, To: "event:" + ev, Kind: "actual_sequence", Status: "actual"})
	}
}

func (b *comparisonBuilder) buildRuleNodesAndEdges() {
	if !b.hasRulebook {
		return
	}
	isTerminal := b.in.Thread != nil && !b.in.Thread.AcceptsSteps()
	threadStatus := ""
	if b.in.Thread != nil {
		threadStatus = string(b.in.Thread.Status)
	}

	eventHit := func(ev string) bool {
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

	for _, m := range b.in.Bundle.Members {
		if m.Rulebook == nil {
			continue
		}
		rbName, rbVer := m.Rulebook.Name, m.Version
		for _, r := range m.Rulebook.Rules {
			ruleID := fmt.Sprintf("rule:%s:%s", rbName, r.Name)
			b.ruleNodeIDByKey[rbName+"\x00"+r.Name] = ruleID
			if _, ok := b.ruleNodeIDByKey["\x00"+r.Name]; !ok {
				b.ruleNodeIDByKey["\x00"+r.Name] = ruleID
			}

			rViols := b.violsByRule[rbName+"\x00"+r.Name]
			if len(rViols) == 0 {
				for _, v := range b.violsByRule["\x00"+r.Name] {
					if v.Rulebook == "" || v.Rulebook == rbName {
						rViols = append(rViols, v)
					}
				}
			}
			rDenials := b.denialsByRule[r.Name]
			denialCount := sumDenials(rDenials)

			triggered := denialCount > 0
			for _, on := range r.On {
				if strings.HasPrefix(on, "$") {
					triggered = triggered || eventHit(on)
				} else if b.anyStepMatches(on) {
					triggered = true
				}
			}
			for _, bef := range r.Before {
				if b.anyStepMatches(bef) {
					triggered = true
				}
			}

			var timer *ComparisonTimer
			if r.After != nil {
				t := evaluateAfterTimer(b.in.Thread, rbName, r, b.actualSteps, rViols, b.now)
				timer = &t
				b.flow.Timers = append(b.flow.Timers, t)
				if t.Status == "passed" || t.Status == "violated" {
					triggered = true
				}
			}

			ruleStatus := "unreached"
			switch {
			case len(rViols) > 0:
				ruleStatus = "violated"
			case denialCount > 0:
				ruleStatus = "denied"
			case timer != nil && timer.Status == "pending":
				ruleStatus = "timer_pending"
			case timer != nil && timer.Status == "cancelled" && !triggered:
				ruleStatus = "timer_cancelled"
			case triggered:
				ruleStatus = "passed"
			}

			meta := map[string]any{
				"rulebook":        rbName,
				"rulebookVersion": rbVer,
				"severity":        r.Severity,
				"description":     r.Description,
				"on":              r.On,
				"before":          r.Before,
				"triggers":        r.Triggers,
				"nextTargets":     r.NextTargets,
				"violationCount":  len(rViols),
				"denialCount":     denialCount,
			}
			if r.After != nil {
				meta["timerWait"] = r.After.Wait
			}
			if timer != nil {
				meta["timer"] = timer
				meta["timerDeadlineAt"] = timer.DeadlineAt
			}
			if len(rViols) > 0 {
				meta["violations"] = rViols
			}
			if len(rDenials) > 0 {
				meta["denials"] = rDenials
			}

			b.upsertNode(ComparisonFlowNode{
				ID: ruleID, Kind: "rule", Label: r.Name, Subtitle: formatRuleSubtitle(rbName, r),
				Status: ruleStatus, Expected: true, Actual: triggered || len(rViols) > 0, Metadata: meta,
			})

			// Wire `on` edges.
			for _, on := range r.On {
				if strings.HasPrefix(on, "$") {
					hit := eventHit(on)
					evStatus := "unreached"
					if hit {
						evStatus = "hit"
					} else if !isTerminal && strings.HasPrefix(on, "$thread.") {
						evStatus = "pending"
					}
					b.upsertNode(ComparisonFlowNode{
						ID: "event:" + on, Kind: "event", Label: on, Subtitle: eventSubtitle(on),
						Status: evStatus, Expected: true, Actual: hit,
					})
					b.upsertEdge(ComparisonFlowEdge{
						From: "event:" + on, To: ruleID, Kind: "evaluates_rule", Label: "on",
						Status: edgeStatusForRuleEval(hit, ruleStatus),
					})
				} else if on == "*" {
					for _, v := range rViols {
						if v.StepName != "" && v.StepName != "global" {
							b.upsertEdge(ComparisonFlowEdge{
								From: "step:" + v.StepName, To: ruleID, Kind: "evaluates_rule", Label: "on (*)", Status: "violated",
							})
						}
					}
				} else {
					for _, stID := range b.resolveStepIDs(on) {
						b.upsertEdge(ComparisonFlowEdge{
							From: stID, To: ruleID, Kind: "evaluates_rule", Label: "on",
							Status: edgeStatusForRuleEval(b.nodes[stID].Actual, ruleStatus),
						})
					}
				}
			}

			// Wire `before` edges.
			for _, bef := range r.Before {
				if bef == "*" {
					for _, d := range rDenials {
						b.upsertEdge(ComparisonFlowEdge{
							From: ruleID, To: "step:" + d.Step, Kind: "denied_attempt", Label: "before · denied", Status: "denied",
						})
					}
					continue
				}
				for _, stID := range b.resolveStepIDs(bef) {
					hasDeny := hasDenialForNode(rDenials, stID)
					kind, label, status := "evaluates_rule", "before", "unreached"
					if hasDeny {
						kind, label, status = "denied_attempt", "before · denied", "denied"
					} else if b.nodes[stID].Actual {
						status = edgeStatusForRuleEval(true, ruleStatus)
					}
					b.upsertEdge(ComparisonFlowEdge{From: stID, To: ruleID, Kind: kind, Label: label, Status: status})
				}
			}

			// Wire `after` edges.
			if r.After != nil {
				eStatus, animated := "unreached", false
				if timer != nil {
					switch timer.Status {
					case "violated":
						eStatus = "violated"
					case "passed":
						eStatus = "matched"
					case "pending":
						eStatus, animated = "pending", true
					}
				}
				sources := []string{"event:$thread.started"}
				if len(r.After.Steps) > 0 {
					sources = nil
					for _, ast := range r.After.Steps {
						sources = append(sources, b.resolveStepIDs(ast)...)
					}
				}
				for _, src := range sources {
					b.upsertEdge(ComparisonFlowEdge{
						From: src, To: ruleID, Kind: "evaluates_rule", Label: "after " + r.After.Wait,
						Status: eStatus, Animated: animated && b.nodes[src].Actual,
					})
				}
			}

			// Wire static `ctx.next(...)` edges.
			for _, nt := range r.NextTargets {
				label := "next (guided)"
				if nt.Mode == rulebook.NextStepModeStrict {
					label = "next (strict)"
				}
				for _, target := range nt.Steps {
					for _, stID := range b.resolveStepIDs(target) {
						stNode := b.nodes[stID]
						eStatus, animated := "unreached", false
						switch {
						case stNode.Actual && (stNode.Status == "violated" || stNode.Status == "failed"):
							eStatus = "violated"
						case stNode.Actual:
							eStatus = "matched"
						case stNode.Status == "pending_next":
							eStatus, animated = "pending", true
						case stNode.Status == "denied":
							eStatus = "denied"
						}
						b.upsertEdge(ComparisonFlowEdge{
							From: ruleID, To: stID, Kind: "expects_next", Label: label, Status: eStatus, Animated: animated,
						})
					}
				}
			}

			// Wire `ctx.triggerJob(...)` edges.
			for _, wfName := range r.Triggers {
				wfName = strings.TrimSpace(wfName)
				if wfName == "" {
					continue
				}
				runs := b.runsByJob[wfName]
				wfStatus := "unreached"
				for _, run := range runs {
					trigRule, trigRB := extractRunTriggerRule(run)
					if trigRule == "" || (trigRule == r.Name && (trigRB == "" || trigRB == rbName)) {
						if run.Status == domain.JobRunStatusFailed {
							wfStatus = "violated"
						} else if wfStatus != "violated" {
							wfStatus = "matched"
						}
					}
				}
				b.upsertEdge(ComparisonFlowEdge{
					From: ruleID, To: "job:" + wfName, Kind: "triggers_job", Label: "triggers",
					Status: wfStatus, Animated: wfStatus == "matched" && hasRunningRun(runs),
				})
			}
		}
	}
}

func (b *comparisonBuilder) wireActiveNextSteps() {
	for _, exp := range b.in.NextSteps {
		fromID := "event:$thread.started"
		if exp.Rule != "" {
			if id, ok := b.ruleNodeIDByKey[exp.Rulebook+"\x00"+exp.Rule]; ok {
				fromID = id
			} else if id, ok := b.ruleNodeIDByKey["\x00"+exp.Rule]; ok {
				fromID = id
			}
		}
		label := "next (guided)"
		if exp.Mode == rulebook.NextStepModeStrict {
			label = "next (strict)"
		}
		for _, pat := range exp.Steps {
			for _, stID := range b.resolveStepIDs(pat) {
				b.upsertEdge(ComparisonFlowEdge{
					From: fromID, To: stID, Kind: "expects_next", Label: label, Status: "pending", Animated: true,
				})
			}
		}
	}
}

func (b *comparisonBuilder) buildJobNodesAndEdges() {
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

	for _, wfName := range names {
		wfID := "job:" + wfName
		runs := b.runsByJob[wfName]
		spec := b.in.JobSpecs[wfName]
		expected, actual := b.referencedJobs[wfName], len(runs) > 0

		status, subtitle := "unreached", "Not triggered"
		switch {
		case actual:
			status = aggregateJobRunStatus(runs)
			subtitle = fmt.Sprintf("%d %s · %s", len(runs), pluralize(len(runs), "run", "runs"), status)
		case spec.Status == "missing":
			status, subtitle = "missing", "Job missing"
		case spec.Status == domain.JobVersionStatusDraft:
			status, subtitle = "unpublished", "Draft only (not live)"
		}

		b.upsertNode(ComparisonFlowNode{
			ID: wfID, Kind: "job", Label: wfName, Subtitle: subtitle,
			Status: status, Expected: expected, Actual: actual,
			Metadata: map[string]any{
				"version":         spec.Version,
				"jobStatus":  spec.Status,
				"description":     spec.Description,
				"runCount":        len(runs),
				"declaredSteps":   spec.DeclaredSteps,
				"fusedOperations": spec.FusedOperations,
			},
		})

		for _, run := range runs {
			if trigRule, trigRB := extractRunTriggerRule(run); trigRule != "" {
				if ruleID, ok := b.ruleNodeIDByKey[trigRB+"\x00"+trigRule]; ok {
					eStatus := "matched"
					if run.Status == domain.JobRunStatusFailed {
						eStatus = "violated"
					}
					b.upsertEdge(ComparisonFlowEdge{
						From: ruleID, To: wfID, Kind: "triggers_job", Label: "triggers", Status: eStatus,
						Animated: run.Status == domain.JobRunStatusRunning || run.Status == domain.JobRunStatusQueued,
					})
				}
			}
		}

		recorded := map[string]string{}
		for _, run := range runs {
			for _, ws := range run.Steps {
				recorded[ws.StepName] = ws.Status
			}
		}
		for _, ds := range spec.DeclaredSteps {
			stID := "step:" + ds
			wsStatus, ran := recorded[ds]
			eStatus := "unreached"
			if ran || b.nodes[stID].Actual {
				eStatus = "matched"
				if wsStatus == domain.JobStepStatusFailed {
					eStatus = "violated"
				}
			}
			b.upsertEdge(ComparisonFlowEdge{From: wfID, To: stID, Kind: "records_step", Label: "records", Status: eStatus})
		}
		for wsName, wsStatus := range recorded {
			stID := "step:" + wsName
			if _, exists := b.nodes[stID]; !exists {
				stNodeStatus := "passed"
				if wsStatus == domain.JobStepStatusFailed {
					stNodeStatus = "failed"
				}
				b.upsertNode(ComparisonFlowNode{
					ID: stID, Kind: "step", Label: wsName, Subtitle: "job/" + wfName,
					Status: stNodeStatus, Expected: false, Actual: true,
					Metadata: map[string]any{"stepName": wsName, "stepStatus": wsStatus, "actorService": "job/" + wfName},
				})
			}
			eStatus := "matched"
			if wsStatus == domain.JobStepStatusFailed {
				eStatus = "violated"
			}
			b.upsertEdge(ComparisonFlowEdge{From: wfID, To: stID, Kind: "records_step", Label: "records", Status: eStatus})
		}

		for _, ev := range []string{"$job.completed", "$job.failed", "$job.*"} {
			if _, exists := b.nodes["event:"+ev]; !exists {
				continue
			}
			hit := false
			for _, run := range runs {
				if (ev == "$job.completed" && run.Status == domain.JobRunStatusCompleted) ||
					(ev == "$job.failed" && run.Status == domain.JobRunStatusFailed) ||
					(ev == "$job.*" && (run.Status == domain.JobRunStatusCompleted || run.Status == domain.JobRunStatusFailed)) {
					hit = true
					break
				}
			}
			eStatus := "unreached"
			if hit {
				eStatus = "matched"
				if ev == "$job.failed" {
					eStatus = "violated"
				}
			}
			b.upsertEdge(ComparisonFlowEdge{From: wfID, To: "event:" + ev, Kind: "emits_event", Label: "emits", Status: eStatus})
		}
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

func evaluateAfterTimer(
	thread *domain.Thread,
	rbName string,
	r rulebook.Rule,
	actualSteps []*domain.StepStateInfo,
	viols []unpackedViolation,
	now time.Time,
) ComparisonTimer {
	t := ComparisonTimer{Rule: r.Name, Rulebook: rbName, Wait: r.After.Wait, Status: "unscheduled"}
	var anchor time.Time
	if len(r.After.Steps) == 0 {
		t.TriggerStep = "$thread.started"
		if thread != nil && !thread.StartedAt.IsZero() {
			anchor = thread.StartedAt.UTC()
		}
	} else {
		t.TriggerStep = strings.Join(r.After.Steps, " | ")
		for _, st := range actualSteps {
			if r.After.MatchesStep(st.StepName, st.Status) {
				if ts := stepEndTime(st); ts.After(anchor) {
					anchor = ts
					t.TriggerStep = st.StepName
				}
			}
		}
	}
	var deadline time.Time
	if !anchor.IsZero() && r.After.WaitDuration() > 0 {
		deadline = anchor.Add(r.After.WaitDuration()).UTC()
		t.DeadlineAt = deadline.Format(time.RFC3339Nano)
	}
	if len(viols) > 0 {
		t.Status, t.Message = "violated", viols[0].Message
		return t
	}
	if anchor.IsZero() || deadline.IsZero() {
		return t
	}
	if thread != nil && !thread.AcceptsSteps() {
		endedAt := now
		if thread.CompletedAt != nil && !thread.CompletedAt.IsZero() {
			endedAt = thread.CompletedAt.UTC()
		}
		if endedAt.Before(deadline) {
			t.Status = "cancelled"
			t.Message = fmt.Sprintf("Thread %s before %s deadline", thread.Status, r.After.Wait)
			return t
		}
		t.Status, t.Message = "passed", "Timer fired with no violation"
		return t
	}
	if now.Before(deadline) {
		t.Status = "pending"
		return t
	}
	t.Status, t.Message = "passed", "Timer elapsed with no violation"
	return t
}

func unpackNotificationViolations(n domain.ThreadNotification, defaultRulebook string) []unpackedViolation {
	isViol := strings.HasPrefix(n.NotificationType, "rule.violated") ||
		n.ValidationStatus == "violated" ||
		n.ViolationType == ViolationRuleViolated ||
		n.ViolationType == ViolationRuleError
	if !isViol {
		return nil
	}
	ts := ""
	if !n.Timestamp.IsZero() {
		ts = n.Timestamp.UTC().Format(time.RFC3339Nano)
	}
	pickRB := func(det map[string]any) string {
		if v := comparisonStr(det, "sourceRulebook"); v != "" {
			return v
		}
		if v := comparisonStr(det, "rulebook"); v != "" {
			return v
		}
		return defaultRulebook
	}
	if rawList, ok := n.Details["violations"].([]any); ok && len(rawList) > 0 {
		out := make([]unpackedViolation, 0, len(rawList))
		for _, item := range rawList {
			m, ok := item.(map[string]any)
			if !ok {
				continue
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
			out = append(out, unpackedViolation{
				Rule: rule, Rulebook: pickRB(det), Severity: sev, Message: msg,
				StepName: n.StepName, NotificationID: n.NotificationID, Timestamp: ts, Evidence: det["evidence"],
			})
		}
		if len(out) > 0 {
			return out
		}
	}
	rule := comparisonStr(n.Details, "rule")
	if rule == "" {
		rule = n.ViolationType
	}
	return []unpackedViolation{{
		Rule: rule, Rulebook: pickRB(n.Details), Severity: n.Severity, Message: n.Message,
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

func hasDenialForNode(denials []rulebook.StepDenial, stepNodeID string) bool {
	for _, d := range denials {
		if "step:"+d.Step == stepNodeID {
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

func edgeStatusForRuleEval(hit bool, ruleStatus string) string {
	if !hit {
		return "unreached"
	}
	switch ruleStatus {
	case "violated":
		return "violated"
	case "denied":
		return "denied"
	case "timer_pending":
		return "pending"
	default:
		return "matched"
	}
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

func formatRuleSubtitle(rbName string, r rulebook.Rule) string {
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
	if len(parts) == 0 {
		return rbName
	}
	return rbName + " · " + strings.Join(parts, "/")
}

func eventSubtitle(ev string) string {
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
