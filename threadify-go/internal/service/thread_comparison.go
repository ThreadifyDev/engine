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
	"github.com/threadify/engine/pkg/workflow"
)

// ComparisonWorkflowSpec describes a hosted workflow's static metadata for
// expected-vs-actual comparison against a thread's execution.
type ComparisonWorkflowSpec struct {
	Name            string
	Version         int
	Status          string // "live" | "draft" | "missing"
	Description     string
	DeclaredSteps   []string
	FusedOperations []string
}

// ComparisonRulebookInfo summarizes one rulebook member (root or imported)
// governing a thread.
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
	Severity    string `json:"severity"`
	Wait        string `json:"wait"`
	TriggerStep string `json:"triggerStep,omitempty"`
	DeadlineAt  string `json:"deadlineAt,omitempty"`
	Status      string `json:"status"` // "pending" | "passed" | "violated" | "cancelled" | "unscheduled"
	Message     string `json:"message,omitempty"`
}

// ComparisonSummary holds aggregate expected-vs-actual counts for the thread.
type ComparisonSummary struct {
	ExpectedSteps        int `json:"expectedSteps"`
	MatchedSteps         int `json:"matchedSteps"`
	UnreachedSteps       int `json:"unreachedSteps"`
	UnexpectedSteps      int `json:"unexpectedSteps"`
	ViolatedSteps        int `json:"violatedSteps"`
	FailedSteps          int `json:"failedSteps"`
	RulesTotal           int `json:"rulesTotal"`
	RulesPassed          int `json:"rulesPassed"`
	RulesViolated        int `json:"rulesViolated"`
	RulesDenied          int `json:"rulesDenied"`
	RulesNotTriggered    int `json:"rulesNotTriggered"`
	WorkflowsExpected    int `json:"workflowsExpected"`
	WorkflowsTriggered   int `json:"workflowsTriggered"`
	WorkflowsCompleted   int `json:"workflowsCompleted"`
	WorkflowsFailed      int `json:"workflowsFailed"`
	WorkflowsNotTriggered int `json:"workflowsNotTriggered"`
	DenialsCount         int `json:"denialsCount"`
	OmittedCount         int `json:"omittedCount"`
	PendingNextCount     int `json:"pendingNextCount"`
	PendingTimersCount   int `json:"pendingTimersCount"`
}

// ComparisonFlowNode represents one node in the expected-vs-actual overlay graph.
type ComparisonFlowNode struct {
	ID              string         `json:"id"`
	Kind            string         `json:"kind"` // "event" | "step" | "rule" | "workflow"
	Label           string         `json:"label"`
	Subtitle        string         `json:"subtitle,omitempty"`
	Status          string         `json:"status"`
	Expected        bool           `json:"expected"`
	Actual          bool           `json:"actual"`
	Rulebook        string         `json:"rulebook,omitempty"`
	RulebookVersion int            `json:"rulebookVersion,omitempty"`
	Severity        string         `json:"severity,omitempty"`
	StepName        string         `json:"stepName,omitempty"`
	IdempotencyKey  string         `json:"idempotencyKey,omitempty"`
	StepStatus      string         `json:"stepStatus,omitempty"`
	ActorService    string         `json:"actorService,omitempty"`
	RetryCount      int            `json:"retryCount,omitempty"`
	StartedAt       string         `json:"startedAt,omitempty"`
	FinishedAt      string         `json:"finishedAt,omitempty"`
	ViolationCount  int            `json:"violationCount,omitempty"`
	DenialCount     int            `json:"denialCount,omitempty"`
	RunCount        int            `json:"runCount,omitempty"`
	TimerDeadlineAt string         `json:"timerDeadlineAt,omitempty"`
	TimerWait       string         `json:"timerWait,omitempty"`
	NextMode        string         `json:"nextMode,omitempty"`
	NextReason      string         `json:"nextReason,omitempty"`
	Metadata        map[string]any `json:"metadata,omitempty"`
}

// ComparisonFlowEdge represents a directed relationship in the comparison graph.
type ComparisonFlowEdge struct {
	ID       string `json:"id"`
	From     string `json:"from"`
	To       string `json:"to"`
	Kind     string `json:"kind"` // "actual_sequence" | "evaluates_rule" | "expects_next" | "triggers_workflow" | "records_step" | "denied_attempt" | "emits_event"
	Label    string `json:"label,omitempty"`
	Status   string `json:"status"` // "actual" | "matched" | "violated" | "denied" | "pending" | "unreached" | "unexpected"
	Expected bool   `json:"expected"`
	Actual   bool   `json:"actual"`
	Animated bool   `json:"animated"`
}

// ThreadComparisonFlow is the complete expected-vs-actual model for a thread.
type ThreadComparisonFlow struct {
	ThreadID        string                         `json:"threadId"`
	ThreadStatus    string                         `json:"threadStatus"`
	ContractName    string                         `json:"contractName,omitempty"`
	ContractVersion int                            `json:"contractVersion,omitempty"`
	HasRulebook     bool                           `json:"hasRulebook"`
	Rulebooks       []ComparisonRulebookInfo       `json:"rulebooks"`
	Summary         ComparisonSummary              `json:"summary"`
	Nodes           []ComparisonFlowNode           `json:"nodes"`
	Edges           []ComparisonFlowEdge           `json:"edges"`
	Denials         []rulebook.StepDenial          `json:"denials"`
	OmittedSteps    map[string]int64               `json:"omittedSteps,omitempty"`
	NextSteps       []rulebook.NextStepExpectation `json:"nextSteps"`
	Timers          []ComparisonTimer              `json:"timers"`
	WorkflowRuns    []domain.WorkflowRun           `json:"workflowRuns"`
}

// ThreadComparisonInput bundles all inputs needed to assemble a ThreadComparisonFlow.
type ThreadComparisonInput struct {
	Thread        *domain.Thread
	Steps         []*domain.StepStateInfo
	Notifications []domain.ThreadNotification
	Denials       []rulebook.StepDenial
	OmittedSteps  map[string]int64
	NextSteps     []rulebook.NextStepExpectation
	Bundle        *rulebook.Bundle
	WorkflowRuns  []domain.WorkflowRun
	WorkflowSpecs map[string]ComparisonWorkflowSpec
	Now           time.Time
}

type unpackedRuleViolation struct {
	Rule           string
	Rulebook       string
	Severity       string
	Message        string
	StepName       string
	NotificationID string
	Timestamp      string
	Evidence       any
	Trigger        string
}

// LookupWorkflowSpecs returns static workflow metadata (live, draft, or missing)
// for the requested workflow names in one company-scoped read.
func (s *WorkflowService) LookupWorkflowSpecs(ctx context.Context, companyID string, names []string) map[string]ComparisonWorkflowSpec {
	out := make(map[string]ComparisonWorkflowSpec, len(names))
	if s == nil || s.store == nil || len(names) == 0 {
		return out
	}
	wanted := make(map[string]bool, len(names))
	for _, n := range names {
		trimmed := strings.TrimSpace(n)
		if trimmed != "" {
			wanted[trimmed] = true
		}
	}
	if len(wanted) == 0 {
		return out
	}

	active, err := s.store.ListActiveVersions(ctx, companyID, true)
	if err == nil {
		for _, rec := range active {
			if !wanted[rec.Workflow.Name] {
				continue
			}
			var declaredSteps []string
			_ = json.Unmarshal(rec.Version.DeclaredStepsJSON, &declaredSteps)
			fusedOps := workflow.ExtractDeclaredFusedOps(rec.Version.CompiledJS)
			if len(fusedOps) == 0 && rec.Version.SourceTS != "" {
				fusedOps = workflow.ExtractDeclaredFusedOps(rec.Version.SourceTS)
			}
			out[rec.Workflow.Name] = ComparisonWorkflowSpec{
				Name:            rec.Workflow.Name,
				Version:         rec.Version.Version,
				Status:          rec.Version.Status,
				Description:     rec.Workflow.Description,
				DeclaredSteps:   declaredSteps,
				FusedOperations: fusedOps,
			}
		}
	}
	for name := range wanted {
		if _, ok := out[name]; !ok {
			out[name] = ComparisonWorkflowSpec{
				Name:   name,
				Status: "missing",
			}
		}
	}
	return out
}

// BuildThreadComparisonFlow constructs a deterministic expected-vs-actual graph
// comparing a thread's pinned rulebook bundle + referenced workflows against the
// steps, verdicts, denials, timers, next-step expectations, and workflow runs
// that actually occurred.
func BuildThreadComparisonFlow(in ThreadComparisonInput) *ThreadComparisonFlow {
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	thread := in.Thread
	flow := &ThreadComparisonFlow{
		Rulebooks:    []ComparisonRulebookInfo{},
		Nodes:        []ComparisonFlowNode{},
		Edges:        []ComparisonFlowEdge{},
		Denials:      append([]rulebook.StepDenial{}, in.Denials...),
		OmittedSteps: in.OmittedSteps,
		NextSteps:    append([]rulebook.NextStepExpectation{}, in.NextSteps...),
		Timers:       []ComparisonTimer{},
		WorkflowRuns: append([]domain.WorkflowRun{}, in.WorkflowRuns...),
	}
	if thread != nil {
		flow.ThreadID = thread.ID
		flow.ThreadStatus = string(thread.Status)
		flow.ContractName = thread.ContractName
		if thread.ContractVersion != nil {
			flow.ContractVersion = *thread.ContractVersion
		}
	}
	hasRulebook := in.Bundle != nil && len(in.Bundle.Members) > 0
	flow.HasRulebook = hasRulebook

	// 1. Sort actual steps chronologically.
	actualSteps := make([]*domain.StepStateInfo, 0, len(in.Steps))
	for _, st := range in.Steps {
		if st != nil {
			actualSteps = append(actualSteps, st)
		}
	}
	sort.SliceStable(actualSteps, func(i, j int) bool {
		return stepStartTime(actualSteps[i]).Before(stepStartTime(actualSteps[j]))
	})

	// Group actual steps by stepName (preserving chronological order of first appearance).
	stepsByName := map[string][]*domain.StepStateInfo{}
	var actualStepOrder []string
	for _, st := range actualSteps {
		if _, seen := stepsByName[st.StepName]; !seen {
			actualStepOrder = append(actualStepOrder, st.StepName)
		}
		stepsByName[st.StepName] = append(stepsByName[st.StepName], st)
	}

	// 2. Unpack rule violations from notifications (single and multi-violation payloads).
	violationsByRule := map[string][]unpackedRuleViolation{} // key: rulebook\x00rule OR \x00rule
	violationsByStep := map[string][]unpackedRuleViolation{}
	for _, n := range in.Notifications {
		unpacked := unpackNotificationViolations(n, flow.ContractName)
		for _, v := range unpacked {
			if v.StepName != "" && v.StepName != "global" {
				violationsByStep[v.StepName] = append(violationsByStep[v.StepName], v)
			}
			if v.Rule != "" {
				if v.Rulebook != "" {
					violationsByRule[v.Rulebook+"\x00"+v.Rule] = append(violationsByRule[v.Rulebook+"\x00"+v.Rule], v)
				}
				violationsByRule["\x00"+v.Rule] = append(violationsByRule["\x00"+v.Rule], v)
			}
		}
	}

	// 3. Index denials by rule and by step.
	denialsByRule := map[string][]rulebook.StepDenial{}
	denialsByStep := map[string][]rulebook.StepDenial{}
	for _, d := range in.Denials {
		cnt := d.Count
		if cnt <= 0 {
			cnt = 1
		}
		flow.Summary.DenialsCount += cnt
		denialsByStep[d.Step] = append(denialsByStep[d.Step], d)
		denialsByRule[d.Rule] = append(denialsByRule[d.Rule], d)
	}

	// Count omitted steps.
	for _, count := range in.OmittedSteps {
		flow.Summary.OmittedCount += int(count)
	}

	// 4. Index active next-step expectations by pattern & rule.
	activeNextByPattern := map[string]rulebook.NextStepExpectation{}
	for _, exp := range in.NextSteps {
		flow.Summary.PendingNextCount += len(exp.Steps)
		for _, pat := range exp.Steps {
			if _, exists := activeNextByPattern[pat]; !exists || exp.Mode == rulebook.NextStepModeStrict {
				activeNextByPattern[pat] = exp
			}
		}
	}

	// 5. Index workflow runs by workflow name and by triggering rule.
	runsByWorkflow := map[string][]domain.WorkflowRun{}
	completedWorkflows := 0
	failedWorkflows := 0
	for _, run := range in.WorkflowRuns {
		runsByWorkflow[run.WorkflowName] = append(runsByWorkflow[run.WorkflowName], run)
		if run.Status == domain.WorkflowRunStatusCompleted {
			completedWorkflows++
		} else if run.Status == domain.WorkflowRunStatusFailed {
			failedWorkflows++
		}
	}

	// Graph builders with deterministic deduplication.
	nodeMap := map[string]ComparisonFlowNode{}
	edgeMap := map[string]ComparisonFlowEdge{}
	upsertNode := func(n ComparisonFlowNode) {
		if existing, ok := nodeMap[n.ID]; ok {
			existing.Expected = existing.Expected || n.Expected
			existing.Actual = existing.Actual || n.Actual
			if existing.Subtitle == "" && n.Subtitle != "" {
				existing.Subtitle = n.Subtitle
			}
			if existing.Rulebook == "" && n.Rulebook != "" {
				existing.Rulebook = n.Rulebook
			}
			if existing.RulebookVersion == 0 && n.RulebookVersion != 0 {
				existing.RulebookVersion = n.RulebookVersion
			}
			if existing.NextMode == "" && n.NextMode != "" {
				existing.NextMode = n.NextMode
				existing.NextReason = n.NextReason
			}
			if existing.Metadata == nil && n.Metadata != nil {
				existing.Metadata = n.Metadata
			}
			nodeMap[n.ID] = existing
			return
		}
		nodeMap[n.ID] = n
	}
	upsertEdge := func(e ComparisonFlowEdge) {
		key := e.From + "\x00" + e.To + "\x00" + e.Kind + "\x00" + e.Label
		if existing, ok := edgeMap[key]; ok {
			existing.Expected = existing.Expected || e.Expected
			existing.Actual = existing.Actual || e.Actual
			existing.Animated = existing.Animated || e.Animated
			if edgeStatusPriority(e.Status) > edgeStatusPriority(existing.Status) {
				existing.Status = e.Status
			}
			edgeMap[key] = existing
			return
		}
		e.ID = fmt.Sprintf("e:%s:%s:%s:%s", e.Kind, e.From, e.To, e.Label)
		edgeMap[key] = e
	}

	// Collect all expected step patterns from rules, explicit allowlists, active nextSteps, and referenced workflows.
	expectedPatterns := map[string]bool{}
	var expectedPatternList []string
	addExpectedPattern := func(pat string) {
		p := strings.TrimSpace(pat)
		if p == "" || p == "*" || strings.HasPrefix(p, "$") {
			return
		}
		if !expectedPatterns[p] {
			expectedPatterns[p] = true
			expectedPatternList = append(expectedPatternList, p)
		}
	}

	referencedWorkflows := map[string]bool{}
	if hasRulebook {
		for idx, m := range in.Bundle.Members {
			if m.Rulebook == nil {
				continue
			}
			flow.Rulebooks = append(flow.Rulebooks, ComparisonRulebookInfo{
				Name:        m.Rulebook.Name,
				Version:     m.Version,
				IsRoot:      idx == 0,
				MaxDuration: m.Rulebook.MaxDuration,
				StepScope:   m.Rulebook.Steps,
				RuleCount:   len(m.Rulebook.Rules),
			})
			if m.Rulebook.Steps != nil && m.Rulebook.Steps.AllowMode == rulebook.StepAllowList {
				for _, pat := range m.Rulebook.Steps.Allow {
					addExpectedPattern(pat)
				}
			}
			for _, r := range m.Rulebook.Rules {
				for _, on := range r.On {
					addExpectedPattern(on)
				}
				for _, bef := range r.Before {
					addExpectedPattern(bef)
				}
				if r.After != nil {
					for _, st := range r.After.Steps {
						addExpectedPattern(st)
					}
				}
				for _, nt := range r.NextTargets {
					for _, st := range nt.Steps {
						addExpectedPattern(st)
					}
				}
				for _, wfName := range r.Triggers {
					if trimmed := strings.TrimSpace(wfName); trimmed != "" {
						referencedWorkflows[trimmed] = true
					}
				}
			}
		}
	}
	for _, exp := range in.NextSteps {
		for _, pat := range exp.Steps {
			addExpectedPattern(pat)
		}
	}
	for wfName := range referencedWorkflows {
		if spec, ok := in.WorkflowSpecs[wfName]; ok {
			for _, ds := range spec.DeclaredSteps {
				addExpectedPattern(ds)
			}
		}
	}
	for wfName := range runsByWorkflow {
		if spec, ok := in.WorkflowSpecs[wfName]; ok {
			for _, ds := range spec.DeclaredSteps {
				addExpectedPattern(ds)
			}
		}
	}

	// Helper: check whether a concrete actual step matches any expected pattern.
	matchesAnyExpected := func(stepName string) bool {
		for _, pat := range expectedPatternList {
			if rulebook.MatchStepPattern(pat, stepName) {
				return true
			}
		}
		return false
	}

	// Track which wildcard patterns matched at least one concrete actual step, so we
	// avoid creating redundant placeholder wildcard nodes alongside matched steps.
	matchedConcreteByPattern := map[string][]string{}
	for _, pat := range expectedPatternList {
		for _, actualName := range actualStepOrder {
			if rulebook.MatchStepPattern(pat, actualName) {
				matchedConcreteByPattern[pat] = append(matchedConcreteByPattern[pat], actualName)
			}
		}
	}

	// Helper to resolve a step pattern to node IDs (concrete matched steps if any, else pattern node).
	resolveStepNodeIDs := func(pattern string) []string {
		p := strings.TrimSpace(pattern)
		if p == "" || p == "*" || strings.HasPrefix(p, "$") {
			return nil
		}
		if strings.ContainsAny(p, "*?") {
			if matched := matchedConcreteByPattern[p]; len(matched) > 0 {
				ids := make([]string, 0, len(matched))
				for _, m := range matched {
					ids = append(ids, "step:"+m)
				}
				return ids
			}
		}
		return []string{"step:" + p}
	}

	// 6. Add thread start event node.
	startEventID := "event:$thread.started"
	startTimeStr := ""
	if thread != nil && !thread.StartedAt.IsZero() {
		startTimeStr = thread.StartedAt.UTC().Format(time.RFC3339Nano)
	}
	upsertNode(ComparisonFlowNode{
		ID:        startEventID,
		Kind:      "event",
		Label:     "$thread.started",
		Subtitle:  "Thread started",
		Status:    "hit",
		Expected:  true,
		Actual:    true,
		StartedAt: startTimeStr,
	})

	// 7. Create nodes for all actual steps.
	for _, stepName := range actualStepOrder {
		instances := stepsByName[stepName]
		latest := instances[len(instances)-1]
		first := instances[0]
		isExpected := !hasRulebook || matchesAnyExpected(stepName)
		stepViols := violationsByStep[stepName]
		stepDenials := denialsByStep[stepName]
		denialTotal := sumDenials(stepDenials)

		status := "passed"
		switch {
		case len(stepViols) > 0 || latest.Status == "violated":
			status = "violated"
		case latest.Status == "failed" || latest.Status == "error":
			status = "failed"
		case latest.Status == "in_progress" || latest.Status == "pending":
			status = "in_progress"
		case hasRulebook && !isExpected:
			status = "unexpected"
		default:
			status = "passed"
		}

		// Check if any active next-step expectation still targets this step (e.g. failed step awaiting retry).
		nextMode := ""
		nextReason := ""
		for pat, exp := range activeNextByPattern {
			if rulebook.MatchStepPattern(pat, stepName) {
				nextMode = string(exp.Mode)
				nextReason = exp.Reason
				break
			}
		}

		meta := map[string]any{
			"instanceCount": len(instances),
		}
		if len(stepViols) > 0 {
			meta["violations"] = stepViols
		}
		if len(stepDenials) > 0 {
			meta["denials"] = stepDenials
		}
		if len(instances) > 1 {
			instList := make([]map[string]any, 0, len(instances))
			for _, inst := range instances {
				instList = append(instList, map[string]any{
					"idempotencyKey": inst.IdempotencyKey,
					"status":         inst.Status,
					"retryCount":     inst.RetryCount,
					"actorService":   inst.ActorService,
					"startedAt":      ptrOrTime(inst.StartedAt, inst.FirstSeenAt),
					"finishedAt":     ptrString(inst.FinishedAt),
				})
			}
			meta["instances"] = instList
		}

		upsertNode(ComparisonFlowNode{
			ID:             "step:" + stepName,
			Kind:           "step",
			Label:          stepName,
			Subtitle:       latest.ActorService,
			Status:         status,
			Expected:       isExpected,
			Actual:         true,
			StepName:       stepName,
			IdempotencyKey: latest.IdempotencyKey,
			StepStatus:     latest.Status,
			ActorService:   latest.ActorService,
			RetryCount:     latest.RetryCount,
			StartedAt:      ptrOrTime(first.StartedAt, first.FirstSeenAt),
			FinishedAt:     ptrString(latest.FinishedAt),
			ViolationCount: len(stepViols),
			DenialCount:    denialTotal,
			NextMode:       nextMode,
			NextReason:     nextReason,
			Metadata:       meta,
		})
	}

	// 8. Create nodes for expected steps that did NOT run (unreached, pending_next, or denied).
	for _, pat := range expectedPatternList {
		// If this is a glob pattern that already matched concrete actual steps, skip the placeholder node.
		if strings.ContainsAny(pat, "*?") && len(matchedConcreteByPattern[pat]) > 0 {
			continue
		}
		nodeID := "step:" + pat
		if _, exists := nodeMap[nodeID]; exists {
			continue
		}
		stepDenials := denialsByStep[pat]
		denialTotal := sumDenials(stepDenials)
		exp, isPendingNext := activeNextByPattern[pat]

		status := "unreached"
		subtitle := "Expected · not run"
		nextMode := ""
		nextReason := ""
		if isPendingNext {
			status = "pending_next"
			nextMode = string(exp.Mode)
			nextReason = exp.Reason
			if exp.Mode == rulebook.NextStepModeStrict {
				subtitle = "Waiting · strict next"
			} else {
				subtitle = "Suggested · guided next"
			}
		} else if denialTotal > 0 {
			status = "denied"
			subtitle = fmt.Sprintf("Blocked (%d %s)", denialTotal, pluralize(denialTotal, "attempt", "attempts"))
		}

		meta := map[string]any{}
		if len(stepDenials) > 0 {
			meta["denials"] = stepDenials
		}
		if isPendingNext {
			meta["nextExpectation"] = exp
		}
		upsertNode(ComparisonFlowNode{
			ID:          nodeID,
			Kind:        "step",
			Label:       pat,
			Subtitle:    subtitle,
			Status:      status,
			Expected:    true,
			Actual:      false,
			StepName:    pat,
			DenialCount: denialTotal,
			NextMode:    nextMode,
			NextReason:  nextReason,
			Metadata:    nonEmptyMap(meta),
		})
	}

	// 9. Create nodes for denied steps that weren't in expectedPatternList and never landed.
	for stepName, stepDenials := range denialsByStep {
		nodeID := "step:" + stepName
		if _, exists := nodeMap[nodeID]; exists {
			continue
		}
		denialTotal := sumDenials(stepDenials)
		upsertNode(ComparisonFlowNode{
			ID:          nodeID,
			Kind:        "step",
			Label:       stepName,
			Subtitle:    fmt.Sprintf("Denied (%d %s)", denialTotal, pluralize(denialTotal, "attempt", "attempts")),
			Status:      "denied",
			Expected:    false,
			Actual:      false,
			StepName:    stepName,
			DenialCount: denialTotal,
			Metadata: map[string]any{
				"denials": stepDenials,
			},
		})
	}

	// 10. Build actual chronological sequence spine edges.
	if len(actualSteps) > 0 {
		prevNodeID := startEventID
		for _, st := range actualSteps {
			currNodeID := "step:" + st.StepName
			if currNodeID == prevNodeID {
				continue
			}
			edgeStatus := "actual"
			if currNode, ok := nodeMap[currNodeID]; ok {
				switch currNode.Status {
				case "violated", "failed":
					edgeStatus = "violated"
				case "unexpected":
					edgeStatus = "unexpected"
				}
			}
			upsertEdge(ComparisonFlowEdge{
				From:     prevNodeID,
				To:       currNodeID,
				Kind:     "actual_sequence",
				Status:   edgeStatus,
				Expected: false,
				Actual:   true,
				Animated: st.Status == "in_progress" || st.Status == "pending",
			})
			prevNodeID = currNodeID
		}

		// Connect final actual step to terminal event if the thread ended.
		if thread != nil && !thread.AcceptsSteps() {
			termEventName := "$thread." + string(thread.Status)
			termEventID := "event:" + termEventName
			completedAtStr := ""
			if thread.CompletedAt != nil && !thread.CompletedAt.IsZero() {
				completedAtStr = thread.CompletedAt.UTC().Format(time.RFC3339Nano)
			}
			upsertNode(ComparisonFlowNode{
				ID:         termEventID,
				Kind:       "event",
				Label:      termEventName,
				Subtitle:   "Thread " + string(thread.Status),
				Status:     "hit",
				Expected:   false,
				Actual:     true,
				FinishedAt: completedAtStr,
			})
			upsertEdge(ComparisonFlowEdge{
				From:     prevNodeID,
				To:       termEventID,
				Kind:     "actual_sequence",
				Status:   "actual",
				Expected: false,
				Actual:   true,
			})
		}
	}

	// 11. Build Rule nodes and edges from the pinned rulebook bundle (root + imports).
	ruleNodeIDByName := map[string]string{} // rulebook\x00rule -> nodeID, and fallback \x00rule -> nodeID
	if hasRulebook {
		isTerminal := thread != nil && !thread.AcceptsSteps()
		threadStatus := ""
		if thread != nil {
			threadStatus = string(thread.Status)
		}

		for _, m := range in.Bundle.Members {
			if m.Rulebook == nil {
				continue
			}
			rbName := m.Rulebook.Name
			rbVer := m.Version

			for _, r := range m.Rulebook.Rules {
				ruleID := fmt.Sprintf("rule:%s:%s", rbName, r.Name)
				ruleNodeIDByName[rbName+"\x00"+r.Name] = ruleID
				if _, exists := ruleNodeIDByName["\x00"+r.Name]; !exists {
					ruleNodeIDByName["\x00"+r.Name] = ruleID
				}

				// Lookup violations & denials for this rule.
				rViols := violationsByRule[rbName+"\x00"+r.Name]
				if len(rViols) == 0 {
					// Fallback when legacy/single notifications didn't set sourceRulebook explicitly.
					for _, candidate := range violationsByRule["\x00"+r.Name] {
						if candidate.Rulebook == "" || candidate.Rulebook == rbName {
							rViols = append(rViols, candidate)
						}
					}
				}
				rDenials := denialsByRule[r.Name]
				denialCount := sumDenials(rDenials)

				// Determine whether this rule triggered.
				triggered := false
				for _, on := range r.On {
					switch {
					case on == "$thread.started":
						triggered = true
					case on == "$thread.*":
						if isTerminal {
							triggered = true
						}
					case strings.HasPrefix(on, "$thread."):
						if isTerminal && on == "$thread."+threadStatus {
							triggered = true
						}
					case on == "$workflow.*":
						if completedWorkflows > 0 || failedWorkflows > 0 {
							triggered = true
						}
					case on == "$workflow.completed":
						if completedWorkflows > 0 {
							triggered = true
						}
					case on == "$workflow.failed":
						if failedWorkflows > 0 {
							triggered = true
						}
					default:
						for _, st := range actualSteps {
							if rulebook.MatchStepPattern(on, st.StepName) {
								triggered = true
								break
							}
						}
					}
				}
				for _, bef := range r.Before {
					if denialCount > 0 {
						triggered = true
					}
					for _, st := range actualSteps {
						if rulebook.MatchStepPattern(bef, st.StepName) {
							triggered = true
							break
						}
					}
				}

				// Evaluate `after` timer state if present.
				var timer *ComparisonTimer
				if r.After != nil {
					t := evaluateAfterTimer(thread, rbName, r, actualSteps, rViols, now)
					timer = &t
					flow.Timers = append(flow.Timers, t)
					if t.Status == "pending" {
						flow.Summary.PendingTimersCount++
					}
					if t.Status == "passed" || t.Status == "violated" {
						triggered = true
					}
				}

				// Final rule overlay status.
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
				default:
					ruleStatus = "unreached"
				}

				meta := map[string]any{
					"description": r.Description,
					"on":          r.On,
					"before":      r.Before,
					"triggers":    r.Triggers,
					"nextTargets": r.NextTargets,
				}
				if r.After != nil {
					meta["after"] = r.After
				}
				if timer != nil {
					meta["timer"] = timer
				}
				if len(rViols) > 0 {
					meta["violations"] = rViols
				}
				if len(rDenials) > 0 {
					meta["denials"] = rDenials
				}

				timerDeadline := ""
				timerWait := ""
				if r.After != nil {
					timerWait = r.After.Wait
				}
				if timer != nil {
					timerDeadline = timer.DeadlineAt
				}

				upsertNode(ComparisonFlowNode{
					ID:              ruleID,
					Kind:            "rule",
					Label:           r.Name,
					Subtitle:        formatRuleSubtitle(rbName, r),
					Status:          ruleStatus,
					Expected:        true,
					Actual:          triggered || len(rViols) > 0 || denialCount > 0,
					Rulebook:        rbName,
					RulebookVersion: rbVer,
					Severity:        r.Severity,
					ViolationCount:  len(rViols),
					DenialCount:     denialCount,
					TimerDeadlineAt: timerDeadline,
					TimerWait:       timerWait,
					Metadata:        meta,
				})

				// Wire incoming trigger edges into this rule.
				for _, on := range r.On {
					if strings.HasPrefix(on, "$") {
						evID := "event:" + on
						evHit := false
						switch on {
						case "$thread.started":
							evHit = true
						case "$thread.*":
							evHit = isTerminal
						case "$workflow.*":
							evHit = completedWorkflows > 0 || failedWorkflows > 0
						case "$workflow.completed":
							evHit = completedWorkflows > 0
						case "$workflow.failed":
							evHit = failedWorkflows > 0
						default:
							evHit = isTerminal && on == "$thread."+threadStatus
						}
						evStatus := "unreached"
						if evHit {
							evStatus = "hit"
						} else if !isTerminal && strings.HasPrefix(on, "$thread.") {
							evStatus = "pending"
						}
						upsertNode(ComparisonFlowNode{
							ID:       evID,
							Kind:     "event",
							Label:    on,
							Subtitle: eventSubtitle(on),
							Status:   evStatus,
							Expected: true,
							Actual:   evHit,
						})
						upsertEdge(ComparisonFlowEdge{
							From:     evID,
							To:       ruleID,
							Kind:     "evaluates_rule",
							Label:    "on",
							Status:   edgeStatusForRuleEval(evHit, ruleStatus),
							Expected: true,
							Actual:   evHit,
						})
					} else if on == "*" {
						// Avoid connecting catch-all "*" to every single step to keep graph legible;
						// attach to violated steps or $thread.started as a global guard.
						for _, v := range rViols {
							if v.StepName != "" && v.StepName != "global" {
								upsertEdge(ComparisonFlowEdge{
									From:     "step:" + v.StepName,
									To:       ruleID,
									Kind:     "evaluates_rule",
									Label:    "on (*)",
									Status:   "violated",
									Expected: true,
									Actual:   true,
								})
							}
						}
					} else {
						for _, stNodeID := range resolveStepNodeIDs(on) {
							stActual := nodeMap[stNodeID].Actual
							upsertEdge(ComparisonFlowEdge{
								From:     stNodeID,
								To:       ruleID,
								Kind:     "evaluates_rule",
								Label:    "on",
								Status:   edgeStatusForRuleEval(stActual, ruleStatus),
								Expected: true,
								Actual:   stActual,
							})
						}
					}
				}

				for _, bef := range r.Before {
					if bef == "*" {
						for _, d := range rDenials {
							upsertEdge(ComparisonFlowEdge{
								From:     ruleID,
								To:       "step:" + d.Step,
								Kind:     "denied_attempt",
								Label:    "before · denied",
								Status:   "denied",
								Expected: true,
								Actual:   true,
							})
						}
						continue
					}
					for _, stNodeID := range resolveStepNodeIDs(bef) {
						stNode := nodeMap[stNodeID]
						hasDeny := false
						for _, d := range rDenials {
							if "step:"+d.Step == stNodeID {
								hasDeny = true
								break
							}
						}
						edgeKind := "evaluates_rule"
						edgeLabel := "before"
						edgeStatus := "unreached"
						if hasDeny {
							edgeKind = "denied_attempt"
							edgeLabel = "before · denied"
							edgeStatus = "denied"
						} else if stNode.Actual {
							edgeStatus = edgeStatusForRuleEval(true, ruleStatus)
						}
						upsertEdge(ComparisonFlowEdge{
							From:     stNodeID,
							To:       ruleID,
							Kind:     edgeKind,
							Label:    edgeLabel,
							Status:   edgeStatus,
							Expected: true,
							Actual:   stNode.Actual || hasDeny,
						})
					}
				}

				if r.After != nil {
					afterLabel := "after " + r.After.Wait
					edgeStatus := "unreached"
					animated := false
					if timer != nil {
						switch timer.Status {
						case "violated":
							edgeStatus = "violated"
						case "passed":
							edgeStatus = "matched"
						case "pending":
							edgeStatus = "pending"
							animated = true
						case "cancelled":
							edgeStatus = "unreached"
						}
					}
					if len(r.After.Steps) == 0 {
						upsertEdge(ComparisonFlowEdge{
							From:     startEventID,
							To:       ruleID,
							Kind:     "evaluates_rule",
							Label:    afterLabel,
							Status:   edgeStatus,
							Expected: true,
							Actual:   timer != nil && timer.Status != "unscheduled",
							Animated: animated,
						})
					} else {
						for _, ast := range r.After.Steps {
							for _, stNodeID := range resolveStepNodeIDs(ast) {
								stActual := nodeMap[stNodeID].Actual
								upsertEdge(ComparisonFlowEdge{
									From:     stNodeID,
									To:       ruleID,
									Kind:     "evaluates_rule",
									Label:    afterLabel,
									Status:   edgeStatus,
									Expected: true,
									Actual:   stActual,
									Animated: animated && stActual,
								})
							}
						}
					}
				}

				// Wire static `ctx.next(...)` targets from this rule to expected next steps.
				for _, nt := range r.NextTargets {
					modeLabel := "next"
					if nt.Mode == rulebook.NextStepModeStrict {
						modeLabel = "next (strict)"
					} else if nt.Mode == rulebook.NextStepModeGuided {
						modeLabel = "next (guided)"
					}
					for _, targetStep := range nt.Steps {
						for _, stNodeID := range resolveStepNodeIDs(targetStep) {
							stNode := nodeMap[stNodeID]
							eStatus := "unreached"
							eActual := false
							animated := false
							if stNode.Actual {
								eStatus = "matched"
								eActual = true
								if stNode.Status == "violated" || stNode.Status == "failed" {
									eStatus = "violated"
								}
							} else if stNode.Status == "pending_next" {
								eStatus = "pending"
								animated = true
							} else if stNode.Status == "denied" {
								eStatus = "denied"
							}
							upsertEdge(ComparisonFlowEdge{
								From:     ruleID,
								To:       stNodeID,
								Kind:     "expects_next",
								Label:    modeLabel,
								Status:   eStatus,
								Expected: true,
								Actual:   eActual,
								Animated: animated,
							})
						}
					}
				}

				// Wire `ctx.triggerWorkflow(...)` edges to workflows.
				for _, wfName := range r.Triggers {
					wfName = strings.TrimSpace(wfName)
					if wfName == "" {
						continue
					}
					wfID := "workflow:" + wfName
					runs := runsByWorkflow[wfName]
					ruleTriggeredWf := false
					wfStatus := "unreached"
					for _, run := range runs {
						trigRule, trigRB := extractRunTriggerRule(run)
						if trigRule == "" || (trigRule == r.Name && (trigRB == "" || trigRB == rbName)) {
							ruleTriggeredWf = true
							if run.Status == domain.WorkflowRunStatusFailed {
								wfStatus = "violated"
							} else if wfStatus != "violated" {
								wfStatus = "matched"
							}
						}
					}
					upsertEdge(ComparisonFlowEdge{
						From:     ruleID,
						To:       wfID,
						Kind:     "triggers_workflow",
						Label:    "triggers",
						Status:   wfStatus,
						Expected: true,
						Actual:   ruleTriggeredWf,
						Animated: wfStatus == "matched" && hasRunningRun(runs),
					})
				}
			}
		}
	}

	// 12. Wire currently active runtime `ctx.next(...)` expectations (in case a dynamic step name wasn't statically extracted).
	for _, exp := range in.NextSteps {
		fromID := startEventID
		if exp.Rule != "" {
			if id, ok := ruleNodeIDByName[exp.Rulebook+"\x00"+exp.Rule]; ok {
				fromID = id
			} else if id, ok := ruleNodeIDByName["\x00"+exp.Rule]; ok {
				fromID = id
			}
		}
		modeLabel := "next (guided)"
		if exp.Mode == rulebook.NextStepModeStrict {
			modeLabel = "next (strict)"
		}
		for _, pat := range exp.Steps {
			for _, stNodeID := range resolveStepNodeIDs(pat) {
				upsertEdge(ComparisonFlowEdge{
					From:     fromID,
					To:       stNodeID,
					Kind:     "expects_next",
					Label:    modeLabel,
					Status:   "pending",
					Expected: true,
					Actual:   false,
					Animated: true,
				})
			}
		}
	}

	// 13. Build Workflow nodes (referenced by rules and/or actually run on this thread).
	allWorkflowNames := map[string]bool{}
	for wfName := range referencedWorkflows {
		allWorkflowNames[wfName] = true
	}
	for wfName := range runsByWorkflow {
		allWorkflowNames[wfName] = true
	}
	sortedWfNames := make([]string, 0, len(allWorkflowNames))
	for wfName := range allWorkflowNames {
		sortedWfNames = append(sortedWfNames, wfName)
	}
	sort.Strings(sortedWfNames)

	for _, wfName := range sortedWfNames {
		wfID := "workflow:" + wfName
		runs := runsByWorkflow[wfName]
		spec := in.WorkflowSpecs[wfName]
		expected := referencedWorkflows[wfName]
		actual := len(runs) > 0

		wfStatus := "unreached"
		switch {
		case actual:
			wfStatus = aggregateWorkflowRunStatus(runs)
		case spec.Status == "missing":
			wfStatus = "missing"
		case spec.Status == domain.WorkflowVersionStatusDraft:
			wfStatus = "unpublished"
		default:
			wfStatus = "unreached"
		}

		subtitle := "Not triggered"
		if actual {
			subtitle = fmt.Sprintf("%d %s · %s", len(runs), pluralize(len(runs), "run", "runs"), wfStatus)
		} else if spec.Status == "missing" {
			subtitle = "Workflow missing"
		} else if spec.Status == domain.WorkflowVersionStatusDraft {
			subtitle = "Draft only (not live)"
		}

		meta := map[string]any{
			"description":     spec.Description,
			"workflowStatus":  spec.Status,
			"declaredSteps":   spec.DeclaredSteps,
			"fusedOperations": spec.FusedOperations,
		}
		if len(runs) > 0 {
			meta["runs"] = summarizeRunsForMeta(runs)
		}

		upsertNode(ComparisonFlowNode{
			ID:              wfID,
			Kind:            "workflow",
			Label:           wfName,
			Subtitle:        subtitle,
			Status:          wfStatus,
			Expected:        expected,
			Actual:          actual,
			RulebookVersion: spec.Version,
			RunCount:        len(runs),
			Metadata:        meta,
		})

		// Wire actual rule -> workflow triggers that may not have been statically extracted.
		for _, run := range runs {
			trigRule, trigRB := extractRunTriggerRule(run)
			if trigRule != "" {
				if ruleID, ok := ruleNodeIDByName[trigRB+"\x00"+trigRule]; ok {
					eStatus := "matched"
					if run.Status == domain.WorkflowRunStatusFailed {
						eStatus = "violated"
					}
					upsertEdge(ComparisonFlowEdge{
						From:     ruleID,
						To:       wfID,
						Kind:     "triggers_workflow",
						Label:    "triggers",
						Status:   eStatus,
						Expected: expected,
						Actual:   true,
						Animated: run.Status == domain.WorkflowRunStatusRunning || run.Status == domain.WorkflowRunStatusQueued,
					})
				}
			}
		}

		// Wire workflow -> declared steps and actually recorded workflow steps.
		recordedWfSteps := map[string]string{} // stepName -> latest status
		for _, run := range runs {
			for _, ws := range run.Steps {
				recordedWfSteps[ws.StepName] = ws.Status
			}
		}
		for _, ds := range spec.DeclaredSteps {
			stID := "step:" + ds
			stActual := nodeMap[stID].Actual
			wsStatus, ranInWf := recordedWfSteps[ds]
			eStatus := "unreached"
			if ranInWf || stActual {
				eStatus = "matched"
				if wsStatus == domain.WorkflowStepStatusFailed {
					eStatus = "violated"
				}
			}
			upsertEdge(ComparisonFlowEdge{
				From:     wfID,
				To:       stID,
				Kind:     "records_step",
				Label:    "records",
				Status:   eStatus,
				Expected: true,
				Actual:   ranInWf || stActual,
			})
		}
		for wsName, wsStatus := range recordedWfSteps {
			stID := "step:" + wsName
			if _, exists := nodeMap[stID]; !exists {
				stNodeStatus := "passed"
				if wsStatus == domain.WorkflowStepStatusFailed {
					stNodeStatus = "failed"
				}
				upsertNode(ComparisonFlowNode{
					ID:           stID,
					Kind:         "step",
					Label:        wsName,
					Subtitle:     "workflow/" + wfName,
					Status:       stNodeStatus,
					Expected:     false,
					Actual:       true,
					StepName:     wsName,
					StepStatus:   wsStatus,
					ActorService: "workflow/" + wfName,
				})
			}
			eStatus := "matched"
			if wsStatus == domain.WorkflowStepStatusFailed {
				eStatus = "violated"
			}
			upsertEdge(ComparisonFlowEdge{
				From:     wfID,
				To:       stID,
				Kind:     "records_step",
				Label:    "records",
				Status:   eStatus,
				Expected: false,
				Actual:   true,
			})
		}

		// Wire workflow -> $workflow.* events if any rule listens to them.
		for _, evName := range []string{"$workflow.completed", "$workflow.failed", "$workflow.*"} {
			evID := "event:" + evName
			if _, exists := nodeMap[evID]; !exists {
				continue
			}
			hit := false
			for _, run := range runs {
				if (evName == "$workflow.completed" && run.Status == domain.WorkflowRunStatusCompleted) ||
					(evName == "$workflow.failed" && run.Status == domain.WorkflowRunStatusFailed) ||
					(evName == "$workflow.*" && (run.Status == domain.WorkflowRunStatusCompleted || run.Status == domain.WorkflowRunStatusFailed)) {
					hit = true
					break
				}
			}
			eStatus := "unreached"
			if hit {
				eStatus = "matched"
				if evName == "$workflow.failed" {
					eStatus = "violated"
				}
			}
			upsertEdge(ComparisonFlowEdge{
				From:     wfID,
				To:       evID,
				Kind:     "emits_event",
				Label:    "emits",
				Status:   eStatus,
				Expected: true,
				Actual:   hit,
			})
		}
	}

	// 14. Compute summary counts from final nodes.
	for _, n := range nodeMap {
		switch n.Kind {
		case "step":
			if n.Expected {
				flow.Summary.ExpectedSteps++
				if n.Actual {
					flow.Summary.MatchedSteps++
				} else {
					flow.Summary.UnreachedSteps++
				}
			} else if n.Actual && hasRulebook {
				flow.Summary.UnexpectedSteps++
			}
			if n.Status == "violated" {
				flow.Summary.ViolatedSteps++
			} else if n.Status == "failed" {
				flow.Summary.FailedSteps++
			}
		case "rule":
			flow.Summary.RulesTotal++
			switch n.Status {
			case "passed":
				flow.Summary.RulesPassed++
			case "violated":
				flow.Summary.RulesViolated++
			case "denied":
				flow.Summary.RulesDenied++
			default:
				flow.Summary.RulesNotTriggered++
			}
		case "workflow":
			if n.Expected {
				flow.Summary.WorkflowsExpected++
			}
			if n.Actual {
				flow.Summary.WorkflowsTriggered++
				switch n.Status {
				case "completed":
					flow.Summary.WorkflowsCompleted++
				case "failed":
					flow.Summary.WorkflowsFailed++
				}
			} else if n.Expected {
				flow.Summary.WorkflowsNotTriggered++
			}
		}
	}

	// 15. Deterministically sort nodes, edges, and timers.
	nodes := make([]ComparisonFlowNode, 0, len(nodeMap))
	for _, n := range nodeMap {
		nodes = append(nodes, n)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })

	edges := make([]ComparisonFlowEdge, 0, len(edgeMap))
	for _, e := range edgeMap {
		edges = append(edges, e)
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].From != edges[j].From {
			return edges[i].From < edges[j].From
		}
		if edges[i].To != edges[j].To {
			return edges[i].To < edges[j].To
		}
		if edges[i].Kind != edges[j].Kind {
			return edges[i].Kind < edges[j].Kind
		}
		return edges[i].Label < edges[j].Label
	})

	sort.Slice(flow.Timers, func(i, j int) bool {
		if flow.Timers[i].Rulebook != flow.Timers[j].Rulebook {
			return flow.Timers[i].Rulebook < flow.Timers[j].Rulebook
		}
		return flow.Timers[i].Rule < flow.Timers[j].Rule
	})

	flow.Nodes = nodes
	flow.Edges = edges
	return flow
}

func evaluateAfterTimer(
	thread *domain.Thread,
	rbName string,
	r rulebook.Rule,
	actualSteps []*domain.StepStateInfo,
	viols []unpackedRuleViolation,
	now time.Time,
) ComparisonTimer {
	t := ComparisonTimer{
		Rule:     r.Name,
		Rulebook: rbName,
		Severity: r.Severity,
		Wait:     r.After.Wait,
		Status:   "unscheduled",
	}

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
				ts := stepEndTime(st)
				if ts.After(anchor) {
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
		t.Status = "violated"
		t.Message = viols[0].Message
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
		t.Status = "passed"
		t.Message = "Timer fired with no violation"
		return t
	}

	if now.Before(deadline) {
		t.Status = "pending"
		return t
	}
	t.Status = "passed"
	t.Message = "Timer elapsed with no violation"
	return t
}

func unpackNotificationViolations(n domain.ThreadNotification, defaultRulebook string) []unpackedRuleViolation {
	isViolation := strings.HasPrefix(n.NotificationType, "rule.violated") ||
		n.ValidationStatus == "violated" ||
		n.ViolationType == ViolationRuleViolated ||
		n.ViolationType == ViolationRuleError
	if !isViolation {
		return nil
	}
	ts := ""
	if !n.Timestamp.IsZero() {
		ts = n.Timestamp.UTC().Format(time.RFC3339Nano)
	}

	// Multi-violation bundle stored under details["violations"].
	if rawList, ok := n.Details["violations"].([]any); ok && len(rawList) > 0 {
		out := make([]unpackedRuleViolation, 0, len(rawList))
		for _, item := range rawList {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			det, _ := m["details"].(map[string]any)
			ruleName := comparisonStringField(det, "rule")
			if ruleName == "" {
				ruleName = comparisonStringField(m, "type")
			}
			rbName := comparisonStringField(det, "sourceRulebook")
			if rbName == "" {
				rbName = comparisonStringField(det, "rulebook")
			}
			if rbName == "" {
				rbName = defaultRulebook
			}
			sev := comparisonStringField(m, "severity")
			if sev == "" {
				sev = n.Severity
			}
			msg := comparisonStringField(m, "message")
			if msg == "" {
				msg = n.Message
			}
			out = append(out, unpackedRuleViolation{
				Rule:           ruleName,
				Rulebook:       rbName,
				Severity:       sev,
				Message:        msg,
				StepName:       n.StepName,
				NotificationID: n.NotificationID,
				Timestamp:      ts,
				Evidence:       det["evidence"],
				Trigger:        comparisonStringField(det, "trigger"),
			})
		}
		if len(out) > 0 {
			return out
		}
	}

	ruleName := comparisonStringField(n.Details, "rule")
	if ruleName == "" {
		ruleName = n.ViolationType
	}
	rbName := comparisonStringField(n.Details, "sourceRulebook")
	if rbName == "" {
		rbName = comparisonStringField(n.Details, "rulebook")
	}
	if rbName == "" {
		rbName = defaultRulebook
	}
	return []unpackedRuleViolation{{
		Rule:           ruleName,
		Rulebook:       rbName,
		Severity:       n.Severity,
		Message:        n.Message,
		StepName:       n.StepName,
		NotificationID: n.NotificationID,
		Timestamp:      ts,
		Evidence:       n.Details["evidence"],
		Trigger:        comparisonStringField(n.Details, "trigger"),
	}}
}

func comparisonStringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

func extractRunTriggerRule(run domain.WorkflowRun) (ruleName, rulebookName string) {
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

func summarizeRunsForMeta(runs []domain.WorkflowRun) []map[string]any {
	out := make([]map[string]any, 0, len(runs))
	for _, run := range runs {
		m := map[string]any{
			"id":           run.ID,
			"status":       run.Status,
			"version":      run.WorkflowVersion,
			"attemptCount": run.AttemptCount,
			"triggerType":  run.TriggerType,
			"createdAt":    run.CreatedAt.UTC().Format(time.RFC3339Nano),
		}
		if run.Error != "" {
			m["error"] = run.Error
		}
		if run.StartedAt != nil {
			m["startedAt"] = run.StartedAt.UTC().Format(time.RFC3339Nano)
		}
		if run.CompletedAt != nil {
			m["completedAt"] = run.CompletedAt.UTC().Format(time.RFC3339Nano)
		}
		if len(run.Steps) > 0 {
			steps := make([]map[string]any, 0, len(run.Steps))
			for _, st := range run.Steps {
				sm := map[string]any{
					"stepName": st.StepName,
					"status":   st.Status,
					"seq":      st.Seq,
				}
				if st.Error != "" {
					sm["error"] = st.Error
				}
				steps = append(steps, sm)
			}
			m["steps"] = steps
		}
		out = append(out, m)
	}
	return out
}

func aggregateWorkflowRunStatus(runs []domain.WorkflowRun) string {
	hasRunning := false
	hasCompleted := false
	hasSkipped := false
	for _, run := range runs {
		switch run.Status {
		case domain.WorkflowRunStatusFailed:
			return "failed"
		case domain.WorkflowRunStatusRunning, domain.WorkflowRunStatusQueued:
			hasRunning = true
		case domain.WorkflowRunStatusCompleted:
			hasCompleted = true
		case domain.WorkflowRunStatusSkipped:
			hasSkipped = true
		}
	}
	if hasRunning {
		return "running"
	}
	if hasCompleted {
		return "completed"
	}
	if hasSkipped {
		return "skipped"
	}
	return "unreached"
}

func hasRunningRun(runs []domain.WorkflowRun) bool {
	for _, r := range runs {
		if r.Status == domain.WorkflowRunStatusRunning || r.Status == domain.WorkflowRunStatusQueued {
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

func edgeStatusForRuleEval(triggerHit bool, ruleStatus string) string {
	if !triggerHit {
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
	case "$workflow.completed":
		return "Workflow completed"
	case "$workflow.failed":
		return "Workflow failed"
	case "$workflow.*":
		return "Workflow finished"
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
