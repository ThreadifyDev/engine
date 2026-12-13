package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/job"
	"github.com/threadify/engine/pkg/rulebook"
)

type FlowGraphNode struct {
	ID       string         `json:"id"`
	Kind     string         `json:"kind"` // "input" | "step" | "event" | "rule" | "job"
	Label    string         `json:"label"`
	Rulebook string         `json:"rulebook,omitempty"`
	Status   string         `json:"status,omitempty"`
	Version  int            `json:"version,omitempty"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

type FlowGraphEdge struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Kind     string `json:"kind"` // "maps_to_step" | "evaluates_rule" | "triggers_job" | "records_step"
	Label    string `json:"label,omitempty"`
	Rulebook string `json:"rulebook,omitempty"`
}

type FlowGraphWarning struct {
	Code     string   `json:"code"`
	Severity string   `json:"severity"` // "warning" | "info"
	Message  string   `json:"message"`
	Nodes    []string `json:"nodes,omitempty"`
}

type FlowGraphSummary struct {
	Rulebooks int `json:"rulebooks"`
	Rules     int `json:"rules"`
	Jobs      int `json:"jobs"`
	Inputs    int `json:"inputs"`
	Steps     int `json:"steps"`
}

type FlowGraphResponse struct {
	RulebookFilter string             `json:"rulebook,omitempty"`
	IncludeDrafts  bool               `json:"includeDrafts"`
	Nodes          []FlowGraphNode    `json:"nodes"`
	Edges          []FlowGraphEdge    `json:"edges"`
	Warnings       []FlowGraphWarning `json:"warnings"`
	Summary        FlowGraphSummary   `json:"summary"`
}

type jobGraphLoadedRulebook struct {
	Name    string
	Version int
	Status  string
	Rules   []rulebook.Rule
}

type jobFlowGraphBuilder struct {
	svc                  *JobService
	companyID            string
	rulebookFilter       string
	includeDrafts        bool
	nodeMap              map[string]FlowGraphNode
	edgeSet              map[string]bool
	edges                []FlowGraphEdge
	warnings             []FlowGraphWarning
	rulebooks            []jobGraphLoadedRulebook
	ruleCount            int
	wfCount              int
	referencedJobs       map[string][]string        // jobName -> []ruleNodeID
	triggeredByRulebooks map[string]map[string]bool // jobName -> set[rulebook]
}

func newJobFlowGraphBuilder(svc *JobService, companyID, rulebookFilter string, includeDrafts bool) *jobFlowGraphBuilder {
	return &jobFlowGraphBuilder{
		svc:                  svc,
		companyID:            companyID,
		rulebookFilter:       strings.TrimSpace(rulebookFilter),
		includeDrafts:        includeDrafts,
		nodeMap:              map[string]FlowGraphNode{},
		edgeSet:              map[string]bool{},
		referencedJobs:       map[string][]string{},
		triggeredByRulebooks: map[string]map[string]bool{},
	}
}

func (b *jobFlowGraphBuilder) addNode(n FlowGraphNode) {
	if existing, ok := b.nodeMap[n.ID]; ok {
		if existing.Status == "" && n.Status != "" {
			existing.Status = n.Status
		}
		if existing.Version == 0 && n.Version != 0 {
			existing.Version = n.Version
		}
		if len(existing.Metadata) == 0 && len(n.Metadata) > 0 {
			existing.Metadata = n.Metadata
		}
		b.nodeMap[n.ID] = existing
		return
	}
	b.nodeMap[n.ID] = n
}

func (b *jobFlowGraphBuilder) addEdge(e FlowGraphEdge) {
	key := e.From + "\x00" + e.To + "\x00" + e.Kind + "\x00" + e.Label
	if b.edgeSet[key] {
		return
	}
	b.edgeSet[key] = true
	b.edges = append(b.edges, e)
}

func jobGraphStepNodeID(rulebookRec, step string) string {
	if rulebookRec != "" {
		return "step:" + rulebookRec + ":" + step
	}
	return "step:*:" + step
}

func jobGraphEventNodeID(rulebookRec, ev string) string {
	if rulebookRec != "" {
		return "event:" + rulebookRec + ":" + ev
	}
	return "event:*:" + ev
}

func jobGraphExtractRulebookRules(ver *domain.StoredRulebookVersion, rules []rulebook.Rule) []rulebook.Rule {
	if len(rules) == 0 || !strings.Contains(ver.Content, "triggerJob") {
		return rules
	}
	for _, r := range rules {
		if len(r.Triggers) > 0 {
			return rules
		}
	}
	if compiledRB, cErr := rulebook.Compile(ver.Content, rulebook.DefaultLimits); cErr == nil {
		return compiledRB.Rules
	}
	return rules
}

func (b *jobFlowGraphBuilder) addRuleAfterEdges(cName, rNodeID string, after *rulebook.AfterSpec) {
	if after == nil {
		return
	}
	if len(after.Steps) == 0 {
		evID := jobGraphEventNodeID(cName, "$thread.started")
		b.addNode(FlowGraphNode{ID: evID, Kind: "event", Label: "$thread.started", Rulebook: cName})
		b.addEdge(FlowGraphEdge{From: evID, To: rNodeID, Kind: "evaluates_rule", Label: "after(" + after.Wait + ")", Rulebook: cName})
		return
	}
	for _, st := range after.Steps {
		stID := jobGraphStepNodeID(cName, st)
		b.addNode(FlowGraphNode{ID: stID, Kind: "step", Label: st, Rulebook: cName})
		b.addEdge(FlowGraphEdge{From: stID, To: rNodeID, Kind: "evaluates_rule", Label: "after(" + after.Wait + ")", Rulebook: cName})
	}
}

func (b *jobFlowGraphBuilder) addRuleTriggers(cName, rNodeID string, triggers []string) {
	for _, wfName := range triggers {
		wfName = strings.TrimSpace(wfName)
		if wfName == "" {
			continue
		}
		wfNodeID := "job:" + wfName
		b.addEdge(FlowGraphEdge{
			From:     rNodeID,
			To:       wfNodeID,
			Kind:     "triggers_job",
			Label:    "triggerJob",
			Rulebook: cName,
		})
		b.referencedJobs[wfName] = append(b.referencedJobs[wfName], rNodeID)
		if b.triggeredByRulebooks[wfName] == nil {
			b.triggeredByRulebooks[wfName] = map[string]bool{}
		}
		b.triggeredByRulebooks[wfName][cName] = true
	}
}

func (b *jobFlowGraphBuilder) addRule(cName, status string, version int, r rulebook.Rule) {
	b.ruleCount++
	rNodeID := "rule:" + cName + ":" + r.Name
	b.addNode(FlowGraphNode{
		ID:       rNodeID,
		Kind:     "rule",
		Label:    cName + "." + r.Name,
		Rulebook: cName,
		Status:   status,
		Version:  version,
		Metadata: map[string]any{
			"rule":     r.Name,
			"severity": r.Severity,
			"on":       r.On,
			"before":   r.Before,
			"triggers": r.Triggers,
		},
	})
	for _, on := range r.On {
		if strings.HasPrefix(on, "$") {
			evID := jobGraphEventNodeID(cName, on)
			b.addNode(FlowGraphNode{ID: evID, Kind: "event", Label: on, Rulebook: cName})
			b.addEdge(FlowGraphEdge{From: evID, To: rNodeID, Kind: "evaluates_rule", Label: "on", Rulebook: cName})
		} else {
			stID := jobGraphStepNodeID(cName, on)
			b.addNode(FlowGraphNode{ID: stID, Kind: "step", Label: on, Rulebook: cName})
			b.addEdge(FlowGraphEdge{From: stID, To: rNodeID, Kind: "evaluates_rule", Label: "on", Rulebook: cName})
		}
	}
	for _, bef := range r.Before {
		stID := jobGraphStepNodeID(cName, bef)
		b.addNode(FlowGraphNode{ID: stID, Kind: "step", Label: bef, Rulebook: cName})
		b.addEdge(FlowGraphEdge{From: stID, To: rNodeID, Kind: "evaluates_rule", Label: "before", Rulebook: cName})
	}
	b.addRuleAfterEdges(cName, rNodeID, r.After)
	b.addRuleTriggers(cName, rNodeID, r.Triggers)
}

func (b *jobFlowGraphBuilder) loadRulebooks(ctx context.Context) {
	if b.svc.rulebooks == nil {
		return
	}
	scope := postgres.TeamScopeFromContext(ctx)
	items, _ := b.svc.rulebooks.ListForFlowGraph(ctx, b.companyID, b.rulebookFilter, b.includeDrafts, 200)
	for i := range items {
		c, ver := &items[i].Rulebook, &items[i].Version
		if c.IsDeleted || !scope.AllowsRulebookRead(c) {
			continue
		}
		var parsed codeRulebookGraph
		if len(ver.Graph) == 0 || json.Unmarshal(ver.Graph, &parsed) != nil || parsed.Format != codeRulebookFormat {
			continue
		}
		rules := jobGraphExtractRulebookRules(ver, parsed.Rules)
		b.rulebooks = append(b.rulebooks, jobGraphLoadedRulebook{
			Name:    c.Name,
			Version: ver.Version,
			Status:  ver.Status,
			Rules:   rules,
		})
		for _, r := range rules {
			b.addRule(c.Name, ver.Status, ver.Version, r)
		}
	}
}

func (b *jobFlowGraphBuilder) loadFusedEventMappings(ctx context.Context) {
	scope := postgres.TeamScopeFromContext(ctx)
	fusedMappings, err := b.svc.fusedSvc.store.ListAllEventMappingsByCompany(ctx, b.companyID)
	if err != nil {
		return
	}
	for _, m := range fusedMappings {
		if !m.Enabled || !scope.AllowsTeam(m.TeamID) {
			continue
		}
		if b.rulebookFilter != "" && m.RulebookName != b.rulebookFilter {
			continue
		}
		label := "fused:" + m.ServiceSlug + "." + m.EventName
		inID := "input:fused:" + m.TeamID + ":" + m.Name
		b.addNode(FlowGraphNode{
			ID:       inID,
			Kind:     "input",
			Label:    label,
			Rulebook: m.RulebookName,
			Metadata: map[string]any{
				"source":  "fused",
				"mapping": m.Name,
				"service": m.ServiceSlug,
				"event":   m.EventName,
			},
		})
		if m.StepName != "" {
			stID := jobGraphStepNodeID(m.RulebookName, m.StepName)
			b.addNode(FlowGraphNode{ID: stID, Kind: "step", Label: m.StepName, Rulebook: m.RulebookName})
			b.addEdge(FlowGraphEdge{From: inID, To: stID, Kind: "maps_to_step", Label: "fused_webhook", Rulebook: m.RulebookName})
		}
	}
}

func jobGraphWebhookLive(liveVersion *int) bool {
	return liveVersion != nil && *liveVersion > 0
}

func (b *jobFlowGraphBuilder) addWebhookInputNode(wh domain.WebhookHandler) {
	inID := "input:webhook:" + wh.Name
	b.addNode(FlowGraphNode{
		ID:    inID,
		Kind:  "input",
		Label: "webhook:" + wh.Name,
		Metadata: map[string]any{
			"source": "threadify_webhooks",
			"events": wh.Events,
		},
	})
	for _, st := range wh.DeclaredSteps {
		stID := jobGraphStepNodeID("", st)
		b.addNode(FlowGraphNode{ID: stID, Kind: "step", Label: st})
		b.addEdge(FlowGraphEdge{From: inID, To: stID, Kind: "maps_to_step", Label: "webhook"})
	}
}

func (b *jobFlowGraphBuilder) loadWebhookInputs(ctx context.Context) {
	if b.svc.fusedSvc.webhookSvc == nil || b.rulebookFilter != "" {
		return
	}
	scope := postgres.TeamScopeFromContext(ctx)
	whList, err := b.svc.fusedSvc.webhookSvc.ListAllByCompany(ctx, b.companyID)
	if err != nil {
		return
	}
	for _, wh := range whList {
		if !wh.Enabled || !scope.AllowsTeam(wh.TeamID) {
			continue
		}
		if !b.includeDrafts && !jobGraphWebhookLive(wh.LiveVersion) {
			continue
		}
		b.addWebhookInputNode(wh)
	}
}

func (b *jobFlowGraphBuilder) loadInputMappings(ctx context.Context) {
	if b.svc.fusedSvc == nil || b.svc.fusedSvc.store == nil {
		return
	}
	b.loadFusedEventMappings(ctx)
	b.loadWebhookInputs(ctx)
}

func (b *jobFlowGraphBuilder) loadMissingDraftJobs(
	ctx context.Context,
	activeByName map[string]domain.LiveJobRecord,
	appByName map[string]JobDTO,
) map[string]*domain.Job {
	if b.includeDrafts {
		return nil
	}
	var missingNames []string
	for wfName := range b.referencedJobs {
		if _, ok := activeByName[wfName]; ok {
			continue
		}
		if _, isApp := appByName[wfName]; isApp {
			continue
		}
		missingNames = append(missingNames, wfName)
	}
	if len(missingNames) == 0 {
		return nil
	}
	missingDraftByName, _ := b.svc.store.GetByNamesAndCompany(ctx, b.companyID, missingNames)
	return missingDraftByName
}

func (b *jobFlowGraphBuilder) matchedRulebooksForStep(jobName, ds string) []string {
	matched := map[string]bool{}
	for cName := range b.triggeredByRulebooks[jobName] {
		matched[cName] = true
	}
	for _, rb := range b.rulebooks {
		for _, r := range rb.Rules {
			if ruleReferencesStep(r, ds) {
				matched[rb.Name] = true
			}
		}
	}
	if len(matched) == 0 && b.rulebookFilter != "" {
		matched[b.rulebookFilter] = true
	}
	if len(matched) == 0 {
		return nil
	}
	cNames := make([]string, 0, len(matched))
	for cName := range matched {
		cNames = append(cNames, cName)
	}
	sort.Strings(cNames)
	return cNames
}

func (b *jobFlowGraphBuilder) addJobDeclaredStepEdges(jobName, wfNodeID string, declaredSteps []string) {
	for _, ds := range declaredSteps {
		cNames := b.matchedRulebooksForStep(jobName, ds)
		if len(cNames) == 0 {
			stID := jobGraphStepNodeID("", ds)
			b.addNode(FlowGraphNode{ID: stID, Kind: "step", Label: ds})
			b.addEdge(FlowGraphEdge{From: wfNodeID, To: stID, Kind: "records_step", Label: "job/" + jobName})
			continue
		}
		for _, cName := range cNames {
			stID := jobGraphStepNodeID(cName, ds)
			b.addNode(FlowGraphNode{ID: stID, Kind: "step", Label: ds, Rulebook: cName})
			b.addEdge(FlowGraphEdge{From: wfNodeID, To: stID, Kind: "records_step", Label: "job/" + jobName, Rulebook: cName})
		}
	}
}

func (b *jobFlowGraphBuilder) addHostedJobNode(rec domain.LiveJobRecord) {
	isReferenced := len(b.referencedJobs[rec.Job.Name]) > 0
	if b.rulebookFilter != "" && !isReferenced {
		return
	}
	b.wfCount++

	var declaredSteps []string
	_ = json.Unmarshal(rec.Version.DeclaredStepsJSON, &declaredSteps)
	fusedOps := job.ExtractDeclaredFusedOps(rec.Version.CompiledJS)
	if len(fusedOps) == 0 && rec.Version.SourceTS != "" {
		fusedOps = job.ExtractDeclaredFusedOps(rec.Version.SourceTS)
	}

	wfMeta := map[string]any{
		"description":   rec.Job.Description,
		"declaredSteps": declaredSteps,
	}
	if len(fusedOps) > 0 {
		wfMeta["fusedOperations"] = fusedOps
	}

	wfNodeID := "job:" + rec.Job.Name
	b.addNode(FlowGraphNode{
		ID:       wfNodeID,
		Kind:     "job",
		Label:    rec.Job.Name,
		Status:   rec.Version.Status,
		Version:  rec.Version.Version,
		Metadata: wfMeta,
	})

	for _, opName := range fusedOps {
		opNodeID := "fused:" + opName
		b.addNode(FlowGraphNode{
			ID:    opNodeID,
			Kind:  "fused_operation",
			Label: "fused:" + opName,
			Metadata: map[string]any{
				"operation": opName,
			},
		})
		b.addEdge(FlowGraphEdge{
			From:  wfNodeID,
			To:    opNodeID,
			Kind:  "calls_fused",
			Label: "ctx.fused",
		})
	}

	b.addJobDeclaredStepEdges(rec.Job.Name, wfNodeID, declaredSteps)

	if b.rulebookFilter == "" && !isReferenced {
		b.warnings = append(b.warnings, FlowGraphWarning{
			Code:     "unused_job",
			Severity: "info",
			Message:  fmt.Sprintf("Job %q is not referenced by any rule's ctx.triggerJob(...) call", rec.Job.Name),
			Nodes:    []string{wfNodeID},
		})
	}
}

func (b *jobFlowGraphBuilder) addAppJobNodes(appJobDTOs []JobDTO) {
	for _, aj := range appJobDTOs {
		isReferenced := len(b.referencedJobs[aj.Name]) > 0
		if b.rulebookFilter != "" && !isReferenced {
			continue
		}
		b.wfCount++
		b.addNode(FlowGraphNode{
			ID:     "job:" + aj.Name,
			Kind:   "job",
			Label:  aj.Name,
			Status: "registered",
			Metadata: map[string]any{
				"jobKind":       domain.JobKindApp,
				"description":   aj.Description,
				"services":      aj.Services,
				"onlineWorkers": aj.OnlineWorkers,
				"workerVersion": aj.WorkerVersion,
			},
		})
	}
}

func (b *jobFlowGraphBuilder) addMissingJobDiagnostics(
	activeByName map[string]domain.LiveJobRecord,
	appByName map[string]JobDTO,
	missingDraftByName map[string]*domain.Job,
) {
	refNames := make([]string, 0, len(b.referencedJobs))
	for wfName := range b.referencedJobs {
		refNames = append(refNames, wfName)
	}
	sort.Strings(refNames)
	for _, wfName := range refNames {
		if _, ok := activeByName[wfName]; ok {
			continue
		}
		if _, ok := appByName[wfName]; ok {
			continue
		}
		b.addSingleMissingJobDiagnostic(wfName, missingDraftByName)
	}
}

func (b *jobFlowGraphBuilder) addSingleMissingJobDiagnostic(wfName string, missingDraftByName map[string]*domain.Job) {
	wfNodeID := "job:" + wfName
	if !b.includeDrafts && missingDraftByName != nil {
		if draftWf, exists := missingDraftByName[wfName]; exists {
			b.addNode(FlowGraphNode{
				ID:      wfNodeID,
				Kind:    "job",
				Label:   wfName,
				Status:  domain.JobVersionStatusDraft,
				Version: draftWf.LatestVersion,
			})
			b.warnings = append(b.warnings, FlowGraphWarning{
				Code:     "unpublished_job",
				Severity: "warning",
				Message:  fmt.Sprintf("Job %q is triggered by rules (%s) but has only a draft v%d (no live version published)", wfName, strings.Join(b.referencedJobs[wfName], ", "), draftWf.LatestVersion),
				Nodes:    append([]string{wfNodeID}, b.referencedJobs[wfName]...),
			})
			return
		}
	}
	b.addNode(FlowGraphNode{
		ID:     wfNodeID,
		Kind:   "job",
		Label:  wfName,
		Status: "missing",
	})
	b.warnings = append(b.warnings, FlowGraphWarning{
		Code:     "missing_job",
		Severity: "warning",
		Message:  fmt.Sprintf("Job %q is triggered by rules (%s) but does not exist yet", wfName, strings.Join(b.referencedJobs[wfName], ", ")),
		Nodes:    append([]string{wfNodeID}, b.referencedJobs[wfName]...),
	})
}

func (b *jobFlowGraphBuilder) loadJobs(ctx context.Context) error {
	wfRecords, err := b.svc.store.ListActiveVersions(ctx, b.companyID, b.includeDrafts)
	if err != nil {
		return err
	}
	activeByName := make(map[string]domain.LiveJobRecord, len(wfRecords))
	for _, rec := range wfRecords {
		activeByName[rec.Job.Name] = rec
	}
	appJobDTOs := b.svc.listAppJobDTOs(ctx, b.companyID, "")
	appByName := make(map[string]JobDTO, len(appJobDTOs))
	for _, aj := range appJobDTOs {
		appByName[aj.Name] = aj
	}
	missingDraftByName := b.loadMissingDraftJobs(ctx, activeByName, appByName)

	for _, rec := range wfRecords {
		b.addHostedJobNode(rec)
	}
	b.addAppJobNodes(appJobDTOs)
	b.addMissingJobDiagnostics(activeByName, appByName, missingDraftByName)
	return nil
}

func (b *jobFlowGraphBuilder) buildResponse() FlowGraphResponse {
	nodes := make([]FlowGraphNode, 0, len(b.nodeMap))
	summary := FlowGraphSummary{
		Rulebooks: len(b.rulebooks),
		Rules:     b.ruleCount,
		Jobs:      b.wfCount,
	}
	for _, n := range b.nodeMap {
		nodes = append(nodes, n)
		switch n.Kind {
		case "input":
			summary.Inputs++
		case "step":
			summary.Steps++
		}
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	sort.Slice(b.edges, func(i, j int) bool {
		if b.edges[i].From != b.edges[j].From {
			return b.edges[i].From < b.edges[j].From
		}
		if b.edges[i].To != b.edges[j].To {
			return b.edges[i].To < b.edges[j].To
		}
		return b.edges[i].Kind < b.edges[j].Kind
	})
	edges := b.edges
	if edges == nil {
		edges = []FlowGraphEdge{}
	}
	warnings := b.warnings
	if warnings == nil {
		warnings = []FlowGraphWarning{}
	}
	return FlowGraphResponse{
		RulebookFilter: b.rulebookFilter,
		IncludeDrafts:  b.includeDrafts,
		Nodes:          nodes,
		Edges:          edges,
		Warnings:       warnings,
		Summary:        summary,
	}
}

// FlowGraph dynamically stitches together input mappings, code rulebooks/rules,
// explicit rule -> job triggers (`ctx.triggerJob`), and job-produced
// ledger steps (`ctx.step`) into a directed topology graph with diagnostics.
func (s *JobService) FlowGraph(ctx context.Context, companyID, rulebookFilter string, includeDrafts bool) (int, any) {
	b := newJobFlowGraphBuilder(s, companyID, rulebookFilter, includeDrafts)
	b.loadRulebooks(ctx)
	b.loadInputMappings(ctx)
	if err := b.loadJobs(ctx); err != nil {
		return 500, map[string]string{"message": "Failed to load jobs for flow graph"}
	}
	b.warnings = append(b.warnings, detectFlowCycles(b.nodeMap, b.edges)...)
	return 200, b.buildResponse()
}

func ruleReferencesStep(r rulebook.Rule, stepName string) bool {
	for _, on := range r.On {
		if on == stepName {
			return true
		}
	}
	for _, bef := range r.Before {
		if bef == stepName {
			return true
		}
	}
	if r.After != nil {
		for _, st := range r.After.Steps {
			if st == stepName {
				return true
			}
		}
	}
	return false
}

type jobGraphCycleDetector struct {
	adj       map[string][]string
	state     map[string]int // 0=unvisited, 1=visiting, 2=done
	seenCycle map[string]bool
	stack     []string
	warnings  []FlowGraphWarning
}

func (d *jobGraphCycleDetector) recordCycle(v string) {
	start := -1
	for i, s := range d.stack {
		if s == v {
			start = i
			break
		}
	}
	if start < 0 {
		return
	}
	cycle := append([]string{}, d.stack[start:]...)
	cycle = append(cycle, v)
	key := strings.Join(cycle, " -> ")
	if d.seenCycle[key] {
		return
	}
	d.seenCycle[key] = true
	d.warnings = append(d.warnings, FlowGraphWarning{
		Code:     "potential_cycle",
		Severity: "warning",
		Message:  fmt.Sprintf("Potential feedback cycle detected: %s (guarded at runtime by MaxJobCausationDepth=5)", key),
		Nodes:    cycle,
	})
}

func (d *jobGraphCycleDetector) dfs(u string) {
	d.state[u] = 1
	d.stack = append(d.stack, u)
	for _, v := range d.adj[u] {
		if d.state[v] == 1 {
			d.recordCycle(v)
		} else if d.state[v] == 0 {
			d.dfs(v)
		}
	}
	d.stack = d.stack[:len(d.stack)-1]
	d.state[u] = 2
}

func detectFlowCycles(nodes map[string]FlowGraphNode, edges []FlowGraphEdge) []FlowGraphWarning {
	adj := map[string][]string{}
	for _, e := range edges {
		adj[e.From] = append(adj[e.From], e.To)
	}
	for k := range adj {
		sort.Strings(adj[k])
	}

	var keys []string
	for k := range nodes {
		if nodes[k].Kind == "job" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	detector := &jobGraphCycleDetector{
		adj:       adj,
		state:     map[string]int{},
		seenCycle: map[string]bool{},
	}
	for _, k := range keys {
		if detector.state[k] == 0 {
			detector.dfs(k)
		}
	}
	return detector.warnings
}
