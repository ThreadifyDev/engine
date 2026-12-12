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

// FlowGraph dynamically stitches together input mappings, code rulebooks/rules,
// explicit rule -> job triggers (`ctx.triggerJob`), and job-produced
// ledger steps (`ctx.step`) into a directed topology graph with diagnostics.
func (s *JobService) FlowGraph(ctx context.Context, companyID, rulebookFilter string, includeDrafts bool) (int, any) {
	rulebookFilter = strings.TrimSpace(rulebookFilter)
	scope := postgres.TeamScopeFromContext(ctx)

	nodeMap := map[string]FlowGraphNode{}
	edgeSet := map[string]bool{}
	var edges []FlowGraphEdge

	addNode := func(n FlowGraphNode) {
		if existing, ok := nodeMap[n.ID]; ok {
			if existing.Status == "" && n.Status != "" {
				existing.Status = n.Status
			}
			if existing.Version == 0 && n.Version != 0 {
				existing.Version = n.Version
			}
			if len(existing.Metadata) == 0 && len(n.Metadata) > 0 {
				existing.Metadata = n.Metadata
			}
			nodeMap[n.ID] = existing
			return
		}
		nodeMap[n.ID] = n
	}
	addEdge := func(e FlowGraphEdge) {
		key := e.From + "\x00" + e.To + "\x00" + e.Kind + "\x00" + e.Label
		if edgeSet[key] {
			return
		}
		edgeSet[key] = true
		edges = append(edges, e)
	}

	stepNodeID := func(rulebookRec, step string) string {
		if rulebookRec != "" {
			return "step:" + rulebookRec + ":" + step
		}
		return "step:*:" + step
	}
	eventNodeID := func(rulebookRec, ev string) string {
		if rulebookRec != "" {
			return "event:" + rulebookRec + ":" + ev
		}
		return "event:*:" + ev
	}

	// 1. Load Rulebooks
	type loadedRulebook struct {
		Name    string
		Version int
		Status  string
		Rules   []rulebook.Rule
	}
	var rulebooks []loadedRulebook
	ruleCount := 0
	referencedJobs := map[string][]string{}              // jobName -> []ruleNodeID
	triggeredByRulebooks := map[string]map[string]bool{} // jobName -> set[rulebook]

	if s.rulebooks != nil {
		items, _ := s.rulebooks.ListForFlowGraph(ctx, companyID, rulebookFilter, includeDrafts, 200)
		for i := range items {
			c, ver := &items[i].Rulebook, &items[i].Version
			if c.IsDeleted || !scope.AllowsRulebookRead(c) {
				continue
			}
			var parsed codeRulebookGraph
			if len(ver.Graph) == 0 || json.Unmarshal(ver.Graph, &parsed) != nil || parsed.Format != codeRulebookFormat {
				continue
			}

			rules := parsed.Rules
			if len(rules) > 0 && strings.Contains(ver.Content, "triggerJob") {
				needsExtract := true
				for _, r := range rules {
					if len(r.Triggers) > 0 {
						needsExtract = false
						break
					}
				}
				if needsExtract {
					if compiledRB, cErr := rulebook.Compile(ver.Content, rulebook.DefaultLimits); cErr == nil {
						rules = compiledRB.Rules
					}
				}
			}

			rulebooks = append(rulebooks, loadedRulebook{
				Name:    c.Name,
				Version: ver.Version,
				Status:  ver.Status,
				Rules:   rules,
			})

			for _, r := range rules {
				ruleCount++
				rNodeID := "rule:" + c.Name + ":" + r.Name
				addNode(FlowGraphNode{
					ID:       rNodeID,
					Kind:     "rule",
					Label:    c.Name + "." + r.Name,
					Rulebook: c.Name,
					Status:   ver.Status,
					Version:  ver.Version,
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
						evID := eventNodeID(c.Name, on)
						addNode(FlowGraphNode{ID: evID, Kind: "event", Label: on, Rulebook: c.Name})
						addEdge(FlowGraphEdge{From: evID, To: rNodeID, Kind: "evaluates_rule", Label: "on", Rulebook: c.Name})
					} else {
						stID := stepNodeID(c.Name, on)
						addNode(FlowGraphNode{ID: stID, Kind: "step", Label: on, Rulebook: c.Name})
						addEdge(FlowGraphEdge{From: stID, To: rNodeID, Kind: "evaluates_rule", Label: "on", Rulebook: c.Name})
					}
				}
				for _, bef := range r.Before {
					stID := stepNodeID(c.Name, bef)
					addNode(FlowGraphNode{ID: stID, Kind: "step", Label: bef, Rulebook: c.Name})
					addEdge(FlowGraphEdge{From: stID, To: rNodeID, Kind: "evaluates_rule", Label: "before", Rulebook: c.Name})
				}
				if r.After != nil {
					if len(r.After.Steps) == 0 {
						evID := eventNodeID(c.Name, "$thread.started")
						addNode(FlowGraphNode{ID: evID, Kind: "event", Label: "$thread.started", Rulebook: c.Name})
						addEdge(FlowGraphEdge{From: evID, To: rNodeID, Kind: "evaluates_rule", Label: "after(" + r.After.Wait + ")", Rulebook: c.Name})
					} else {
						for _, st := range r.After.Steps {
							stID := stepNodeID(c.Name, st)
							addNode(FlowGraphNode{ID: stID, Kind: "step", Label: st, Rulebook: c.Name})
							addEdge(FlowGraphEdge{From: stID, To: rNodeID, Kind: "evaluates_rule", Label: "after(" + r.After.Wait + ")", Rulebook: c.Name})
						}
					}
				}
				for _, wfName := range r.Triggers {
					wfName = strings.TrimSpace(wfName)
					if wfName == "" {
						continue
					}
					wfNodeID := "job:" + wfName
					addEdge(FlowGraphEdge{
						From:     rNodeID,
						To:       wfNodeID,
						Kind:     "triggers_job",
						Label:    "triggerJob",
						Rulebook: c.Name,
					})
					referencedJobs[wfName] = append(referencedJobs[wfName], rNodeID)
					if triggeredByRulebooks[wfName] == nil {
						triggeredByRulebooks[wfName] = map[string]bool{}
					}
					triggeredByRulebooks[wfName][c.Name] = true
				}
			}
		}
	}

	// 2. Load Input Mappings (Fused Event Mappings)
	if s.fusedSvc != nil && s.fusedSvc.store != nil {
		if fusedMappings, err := s.fusedSvc.store.ListAllEventMappingsByCompany(ctx, companyID); err == nil {
			for _, m := range fusedMappings {
				if !m.Enabled || !scope.AllowsTeam(m.TeamID) {
					continue
				}
				if rulebookFilter != "" && m.RulebookName != rulebookFilter {
					continue
				}
				label := "fused:" + m.ServiceSlug + "." + m.EventName
				inID := "input:fused:" + m.TeamID + ":" + m.Name
				addNode(FlowGraphNode{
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
					stID := stepNodeID(m.RulebookName, m.StepName)
					addNode(FlowGraphNode{ID: stID, Kind: "step", Label: m.StepName, Rulebook: m.RulebookName})
					addEdge(FlowGraphEdge{From: inID, To: stID, Kind: "maps_to_step", Label: "fused_webhook", Rulebook: m.RulebookName})
				}
			}
		}
		if s.fusedSvc.webhookSvc != nil && rulebookFilter == "" {
			if whList, err := s.fusedSvc.webhookSvc.ListAllByCompany(ctx, companyID); err == nil {
				for _, wh := range whList {
					if !wh.Enabled || !scope.AllowsTeam(wh.TeamID) {
						continue
					}
					if !includeDrafts && (wh.LiveVersion == nil || *wh.LiveVersion <= 0) {
						continue
					}
					inID := "input:webhook:" + wh.Name
					addNode(FlowGraphNode{
						ID:    inID,
						Kind:  "input",
						Label: "webhook:" + wh.Name,
						Metadata: map[string]any{
							"source": "threadify_webhooks",
							"events": wh.Events,
						},
					})
					for _, st := range wh.DeclaredSteps {
						stID := stepNodeID("", st)
						addNode(FlowGraphNode{ID: stID, Kind: "step", Label: st})
						addEdge(FlowGraphEdge{From: inID, To: stID, Kind: "maps_to_step", Label: "webhook"})
					}
				}
			}
		}
	}

	// 3. Load Jobs
	var warnings []FlowGraphWarning
	wfRecords, err := s.store.ListActiveVersions(ctx, companyID, includeDrafts)
	if err != nil {
		return 500, map[string]string{"message": "Failed to load jobs for flow graph"}
	}
	activeByName := map[string]domain.LiveJobRecord{}
	for _, rec := range wfRecords {
		activeByName[rec.Job.Name] = rec
	}

	appJobDTOs := s.listAppJobDTOs(ctx, companyID, "")
	appByName := make(map[string]JobDTO, len(appJobDTOs))
	for _, aj := range appJobDTOs {
		appByName[aj.Name] = aj
	}

	var missingDraftByName map[string]*domain.Job
	if !includeDrafts {
		var missingNames []string
		for wfName := range referencedJobs {
			if _, ok := activeByName[wfName]; !ok {
				if _, isApp := appByName[wfName]; !isApp {
					missingNames = append(missingNames, wfName)
				}
			}
		}
		if len(missingNames) > 0 {
			missingDraftByName, _ = s.store.GetByNamesAndCompany(ctx, companyID, missingNames)
		}
	}

	wfCount := 0
	for _, rec := range wfRecords {
		isReferenced := len(referencedJobs[rec.Job.Name]) > 0
		if rulebookFilter != "" && !isReferenced {
			continue
		}
		wfCount++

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
		addNode(FlowGraphNode{
			ID:       wfNodeID,
			Kind:     "job",
			Label:    rec.Job.Name,
			Status:   rec.Version.Status,
			Version:  rec.Version.Version,
			Metadata: wfMeta,
		})

		for _, opName := range fusedOps {
			opNodeID := "fused:" + opName
			addNode(FlowGraphNode{
				ID:    opNodeID,
				Kind:  "fused_operation",
				Label: "fused:" + opName,
				Metadata: map[string]any{
					"operation": opName,
				},
			})
			addEdge(FlowGraphEdge{
				From:  wfNodeID,
				To:    opNodeID,
				Kind:  "calls_fused",
				Label: "ctx.fused",
			})
		}

		// Job -> Declared Steps written back onto the thread ledger.
		for _, ds := range declaredSteps {
			matchedRulebooks := map[string]bool{}
			for cName := range triggeredByRulebooks[rec.Job.Name] {
				matchedRulebooks[cName] = true
			}
			for _, rb := range rulebooks {
				for _, r := range rb.Rules {
					if ruleReferencesStep(r, ds) {
						matchedRulebooks[rb.Name] = true
					}
				}
			}
			if len(matchedRulebooks) == 0 && rulebookFilter != "" {
				matchedRulebooks[rulebookFilter] = true
			}
			if len(matchedRulebooks) == 0 {
				stID := stepNodeID("", ds)
				addNode(FlowGraphNode{ID: stID, Kind: "step", Label: ds})
				addEdge(FlowGraphEdge{From: wfNodeID, To: stID, Kind: "records_step", Label: "job/" + rec.Job.Name})
			} else {
				var cNames []string
				for cName := range matchedRulebooks {
					cNames = append(cNames, cName)
				}
				sort.Strings(cNames)
				for _, cName := range cNames {
					stID := stepNodeID(cName, ds)
					addNode(FlowGraphNode{ID: stID, Kind: "step", Label: ds, Rulebook: cName})
					addEdge(FlowGraphEdge{From: wfNodeID, To: stID, Kind: "records_step", Label: "job/" + rec.Job.Name, Rulebook: cName})
				}
			}
		}

		if rulebookFilter == "" && !isReferenced {
			warnings = append(warnings, FlowGraphWarning{
				Code:     "unused_job",
				Severity: "info",
				Message:  fmt.Sprintf("Job %q is not referenced by any rule's ctx.triggerJob(...) call", rec.Job.Name),
				Nodes:    []string{wfNodeID},
			})
		}
	}

	// Add registered app jobs as job nodes in the flow graph.
	for _, aj := range appJobDTOs {
		isReferenced := len(referencedJobs[aj.Name]) > 0
		if rulebookFilter != "" && !isReferenced {
			continue
		}
		wfCount++
		wfNodeID := "job:" + aj.Name
		addNode(FlowGraphNode{
			ID:     wfNodeID,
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

	// Ensure referenced jobs missing/unpublished also have deterministic diagnostics & nodes.
	var refNames []string
	for wfName := range referencedJobs {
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
		wfNodeID := "job:" + wfName
		if !includeDrafts && missingDraftByName != nil {
			if draftWf, exists := missingDraftByName[wfName]; exists {
				addNode(FlowGraphNode{
					ID:      wfNodeID,
					Kind:    "job",
					Label:   wfName,
					Status:  domain.JobVersionStatusDraft,
					Version: draftWf.LatestVersion,
				})
				warnings = append(warnings, FlowGraphWarning{
					Code:     "unpublished_job",
					Severity: "warning",
					Message:  fmt.Sprintf("Job %q is triggered by rules (%s) but has only a draft v%d (no live version published)", wfName, strings.Join(referencedJobs[wfName], ", "), draftWf.LatestVersion),
					Nodes:    append([]string{wfNodeID}, referencedJobs[wfName]...),
				})
				continue
			}
		}
		addNode(FlowGraphNode{
			ID:     wfNodeID,
			Kind:   "job",
			Label:  wfName,
			Status: "missing",
		})
		warnings = append(warnings, FlowGraphWarning{
			Code:     "missing_job",
			Severity: "warning",
			Message:  fmt.Sprintf("Job %q is triggered by rules (%s) but does not exist yet", wfName, strings.Join(referencedJobs[wfName], ", ")),
			Nodes:    append([]string{wfNodeID}, referencedJobs[wfName]...),
		})
	}

	// 4. Detect potential cycles (e.g. rule -> job -> step -> rule -> job)
	warnings = append(warnings, detectFlowCycles(nodeMap, edges)...)

	// Sort deterministically
	nodes := make([]FlowGraphNode, 0, len(nodeMap))
	var summary FlowGraphSummary
	summary.Rulebooks = len(rulebooks)
	summary.Rules = ruleCount
	summary.Jobs = wfCount
	for _, n := range nodeMap {
		nodes = append(nodes, n)
		switch n.Kind {
		case "input":
			summary.Inputs++
		case "step":
			summary.Steps++
		}
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].From != edges[j].From {
			return edges[i].From < edges[j].From
		}
		if edges[i].To != edges[j].To {
			return edges[i].To < edges[j].To
		}
		return edges[i].Kind < edges[j].Kind
	})
	if edges == nil {
		edges = []FlowGraphEdge{}
	}
	if warnings == nil {
		warnings = []FlowGraphWarning{}
	}

	return 200, FlowGraphResponse{
		RulebookFilter: rulebookFilter,
		IncludeDrafts:  includeDrafts,
		Nodes:          nodes,
		Edges:          edges,
		Warnings:       warnings,
		Summary:        summary,
	}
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

	state := map[string]int{} // 0=unvisited, 1=visiting, 2=done
	seenCycle := map[string]bool{}
	var warnings []FlowGraphWarning

	var stack []string
	var dfs func(u string)
	dfs = func(u string) {
		state[u] = 1
		stack = append(stack, u)
		for _, v := range adj[u] {
			if state[v] == 1 {
				start := -1
				for i, s := range stack {
					if s == v {
						start = i
						break
					}
				}
				if start >= 0 {
					cycle := append([]string{}, stack[start:]...)
					cycle = append(cycle, v)
					key := strings.Join(cycle, " -> ")
					if !seenCycle[key] {
						seenCycle[key] = true
						warnings = append(warnings, FlowGraphWarning{
							Code:     "potential_cycle",
							Severity: "warning",
							Message:  fmt.Sprintf("Potential feedback cycle detected: %s (guarded at runtime by MaxJobCausationDepth=5)", key),
							Nodes:    cycle,
						})
					}
				}
			} else if state[v] == 0 {
				dfs(v)
			}
		}
		stack = stack[:len(stack)-1]
		state[u] = 2
	}

	for _, k := range keys {
		if state[k] == 0 {
			dfs(k)
		}
	}
	return warnings
}
