package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/rulebook"
	"github.com/threadify/engine/pkg/workflow"
)

type FlowGraphNode struct {
	ID       string         `json:"id"`
	Kind     string         `json:"kind"` // "input" | "step" | "event" | "rule" | "workflow"
	Label    string         `json:"label"`
	Contract string         `json:"contract,omitempty"`
	Status   string         `json:"status,omitempty"`
	Version  int            `json:"version,omitempty"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

type FlowGraphEdge struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Kind     string `json:"kind"` // "maps_to_step" | "evaluates_rule" | "triggers_workflow" | "records_step"
	Label    string `json:"label,omitempty"`
	Contract string `json:"contract,omitempty"`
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
	Workflows int `json:"workflows"`
	Inputs    int `json:"inputs"`
	Steps     int `json:"steps"`
}

type FlowGraphResponse struct {
	ContractFilter string             `json:"contract,omitempty"`
	IncludeDrafts  bool               `json:"includeDrafts"`
	Nodes          []FlowGraphNode    `json:"nodes"`
	Edges          []FlowGraphEdge    `json:"edges"`
	Warnings       []FlowGraphWarning `json:"warnings"`
	Summary        FlowGraphSummary   `json:"summary"`
}

// FlowGraph dynamically stitches together input mappings, code rulebooks/rules,
// explicit rule -> workflow triggers (`ctx.triggerWorkflow`), and workflow-produced
// ledger steps (`ctx.step`) into a directed topology graph with diagnostics.
func (s *WorkflowService) FlowGraph(ctx context.Context, companyID, contractFilter string, includeDrafts bool) (int, any) {
	contractFilter = strings.TrimSpace(contractFilter)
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

	stepNodeID := func(contract, step string) string {
		if contract != "" {
			return "step:" + contract + ":" + step
		}
		return "step:*:" + step
	}
	eventNodeID := func(contract, ev string) string {
		if contract != "" {
			return "event:" + contract + ":" + ev
		}
		return "event:*:" + ev
	}

	// 1. Load Rulebooks (Contracts)
	type loadedRulebook struct {
		Name    string
		Version int
		Status  string
		Rules   []rulebook.Rule
	}
	var rulebooks []loadedRulebook
	ruleCount := 0
	referencedWorkflows := map[string][]string{}     // workflowName -> []ruleNodeID
	triggeredByContracts := map[string]map[string]bool{} // workflowName -> set[contract]

	if s.contracts != nil {
		listRes, err := s.contracts.GetAllByCompany(ctx, companyID, domain.ContractListOptions{Limit: 200})
		if err == nil {
			for _, c := range listRes.Contracts {
				if c == nil || c.IsDeleted || !scope.AllowsTeam(c.TeamID) {
					continue
				}
				if contractFilter != "" && c.Name != contractFilter {
					continue
				}
				verNum := 0
				if includeDrafts {
					verNum = c.LatestVersion
				} else if c.LiveVersion != nil && *c.LiveVersion > 0 {
					verNum = *c.LiveVersion
				}
				if verNum <= 0 {
					continue
				}
				ver, err := s.contracts.GetVersion(ctx, c.ID, verNum)
				if err != nil || ver == nil {
					continue
				}
				var parsed codeRulebookGraph
				if len(ver.Graph) == 0 || json.Unmarshal(ver.Graph, &parsed) != nil || parsed.Format != codeRulebookFormat {
					continue
				}

				rules := parsed.Rules
				if len(rules) > 0 && strings.Contains(ver.Content, "triggerWorkflow") {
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
						Contract: c.Name,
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
							addNode(FlowGraphNode{ID: evID, Kind: "event", Label: on, Contract: c.Name})
							addEdge(FlowGraphEdge{From: evID, To: rNodeID, Kind: "evaluates_rule", Label: "on", Contract: c.Name})
						} else {
							stID := stepNodeID(c.Name, on)
							addNode(FlowGraphNode{ID: stID, Kind: "step", Label: on, Contract: c.Name})
							addEdge(FlowGraphEdge{From: stID, To: rNodeID, Kind: "evaluates_rule", Label: "on", Contract: c.Name})
						}
					}
					for _, bef := range r.Before {
						stID := stepNodeID(c.Name, bef)
						addNode(FlowGraphNode{ID: stID, Kind: "step", Label: bef, Contract: c.Name})
						addEdge(FlowGraphEdge{From: stID, To: rNodeID, Kind: "evaluates_rule", Label: "before", Contract: c.Name})
					}
					if r.After != nil {
						if len(r.After.Steps) == 0 {
							evID := eventNodeID(c.Name, "$thread.started")
							addNode(FlowGraphNode{ID: evID, Kind: "event", Label: "$thread.started", Contract: c.Name})
							addEdge(FlowGraphEdge{From: evID, To: rNodeID, Kind: "evaluates_rule", Label: "after(" + r.After.Wait + ")", Contract: c.Name})
						} else {
							for _, st := range r.After.Steps {
								stID := stepNodeID(c.Name, st)
								addNode(FlowGraphNode{ID: stID, Kind: "step", Label: st, Contract: c.Name})
								addEdge(FlowGraphEdge{From: stID, To: rNodeID, Kind: "evaluates_rule", Label: "after(" + r.After.Wait + ")", Contract: c.Name})
							}
						}
					}
					for _, wfName := range r.Triggers {
						wfName = strings.TrimSpace(wfName)
						if wfName == "" {
							continue
						}
						wfNodeID := "workflow:" + wfName
						addEdge(FlowGraphEdge{
							From:     rNodeID,
							To:       wfNodeID,
							Kind:     "triggers_workflow",
							Label:    "triggerWorkflow",
							Contract: c.Name,
						})
						referencedWorkflows[wfName] = append(referencedWorkflows[wfName], rNodeID)
						if triggeredByContracts[wfName] == nil {
							triggeredByContracts[wfName] = map[string]bool{}
						}
						triggeredByContracts[wfName][c.Name] = true
					}
				}
			}
		}
	}

	// 2. Load Input Mappings (Browser / OTel Action Mappings + Fused Event Mappings)
	if s.actionMappings != nil {
		if settings, err := s.actionMappings.Load(ctx, companyID); err == nil {
			for _, m := range settings.Rules {
				if contractFilter != "" && m.Contract != contractFilter {
					continue
				}
				inID := "input:" + m.Contract + ":" + m.Action
				stID := stepNodeID(m.Contract, m.Step)
				addNode(FlowGraphNode{
					ID:       inID,
					Kind:     "input",
					Label:    m.Action,
					Contract: m.Contract,
					Version:  m.Version,
				})
				addNode(FlowGraphNode{ID: stID, Kind: "step", Label: m.Step, Contract: m.Contract})
				addEdge(FlowGraphEdge{From: inID, To: stID, Kind: "maps_to_step", Label: "maps_to", Contract: m.Contract})
			}
		}
	}
	if s.fusedSvc != nil && s.fusedSvc.store != nil {
		if fusedMappings, err := s.fusedSvc.store.ListAllEventMappingsByCompany(ctx, companyID); err == nil {
			for _, m := range fusedMappings {
				if !m.Enabled || !scope.AllowsTeam(m.TeamID) {
					continue
				}
				if contractFilter != "" && m.ContractName != contractFilter {
					continue
				}
				label := "fused:" + m.ServiceSlug + "." + m.EventName
				inID := "input:fused:" + m.TeamID + ":" + m.Name
				addNode(FlowGraphNode{
					ID:       inID,
					Kind:     "input",
					Label:    label,
					Contract: m.ContractName,
					Metadata: map[string]any{
						"source":  "fused",
						"mapping": m.Name,
						"service": m.ServiceSlug,
						"event":   m.EventName,
					},
				})
				if m.StepName != "" {
					stID := stepNodeID(m.ContractName, m.StepName)
					addNode(FlowGraphNode{ID: stID, Kind: "step", Label: m.StepName, Contract: m.ContractName})
					addEdge(FlowGraphEdge{From: inID, To: stID, Kind: "maps_to_step", Label: "fused_webhook", Contract: m.ContractName})
				}
			}
		}
		if s.fusedSvc.webhookSvc != nil && contractFilter == "" {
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

	// 3. Load Workflows
	var warnings []FlowGraphWarning
	wfRecords, err := s.store.ListActiveVersions(ctx, companyID, includeDrafts)
	if err != nil {
		return 500, map[string]string{"message": "Failed to load workflows for flow graph"}
	}
	activeByName := map[string]domain.LiveWorkflowRecord{}
	for _, rec := range wfRecords {
		activeByName[rec.Workflow.Name] = rec
	}

	var allWorkflowsByName map[string]*domain.Workflow
	if !includeDrafts {
		if allList, listErr := s.store.ListByCompany(ctx, companyID); listErr == nil {
			allWorkflowsByName = make(map[string]*domain.Workflow, len(allList))
			for _, w := range allList {
				if w != nil && !w.IsDeleted {
					allWorkflowsByName[w.Name] = w
				}
			}
		}
	}

	wfCount := 0
	for _, rec := range wfRecords {
		isReferenced := len(referencedWorkflows[rec.Workflow.Name]) > 0
		if contractFilter != "" && !isReferenced {
			continue
		}
		wfCount++

		var declaredSteps []string
		_ = json.Unmarshal(rec.Version.DeclaredStepsJSON, &declaredSteps)
		fusedOps := workflow.ExtractDeclaredFusedOps(rec.Version.CompiledJS)
		if len(fusedOps) == 0 && rec.Version.SourceTS != "" {
			fusedOps = workflow.ExtractDeclaredFusedOps(rec.Version.SourceTS)
		}

		wfMeta := map[string]any{
			"description":   rec.Workflow.Description,
			"declaredSteps": declaredSteps,
		}
		if len(fusedOps) > 0 {
			wfMeta["fusedOperations"] = fusedOps
		}

		wfNodeID := "workflow:" + rec.Workflow.Name
		addNode(FlowGraphNode{
			ID:       wfNodeID,
			Kind:     "workflow",
			Label:    rec.Workflow.Name,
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

		// Workflow -> Declared Steps written back onto the thread ledger.
		for _, ds := range declaredSteps {
			matchedContracts := map[string]bool{}
			for cName := range triggeredByContracts[rec.Workflow.Name] {
				matchedContracts[cName] = true
			}
			for _, rb := range rulebooks {
				for _, r := range rb.Rules {
					if ruleReferencesStep(r, ds) {
						matchedContracts[rb.Name] = true
					}
				}
			}
			if len(matchedContracts) == 0 && contractFilter != "" {
				matchedContracts[contractFilter] = true
			}
			if len(matchedContracts) == 0 {
				stID := stepNodeID("", ds)
				addNode(FlowGraphNode{ID: stID, Kind: "step", Label: ds})
				addEdge(FlowGraphEdge{From: wfNodeID, To: stID, Kind: "records_step", Label: "workflow/" + rec.Workflow.Name})
			} else {
				var cNames []string
				for cName := range matchedContracts {
					cNames = append(cNames, cName)
				}
				sort.Strings(cNames)
				for _, cName := range cNames {
					stID := stepNodeID(cName, ds)
					addNode(FlowGraphNode{ID: stID, Kind: "step", Label: ds, Contract: cName})
					addEdge(FlowGraphEdge{From: wfNodeID, To: stID, Kind: "records_step", Label: "workflow/" + rec.Workflow.Name, Contract: cName})
				}
			}
		}

		if contractFilter == "" && !isReferenced {
			warnings = append(warnings, FlowGraphWarning{
				Code:     "unused_workflow",
				Severity: "info",
				Message:  fmt.Sprintf("Workflow %q is not referenced by any rule's ctx.triggerWorkflow(...) call", rec.Workflow.Name),
				Nodes:    []string{wfNodeID},
			})
		}
	}

	// Ensure referenced workflows missing/unpublished also have deterministic diagnostics & nodes.
	var refNames []string
	for wfName := range referencedWorkflows {
		refNames = append(refNames, wfName)
	}
	sort.Strings(refNames)
	for _, wfName := range refNames {
		if _, ok := activeByName[wfName]; ok {
			continue
		}
		wfNodeID := "workflow:" + wfName
		if !includeDrafts && allWorkflowsByName != nil {
			if draftWf, exists := allWorkflowsByName[wfName]; exists {
				addNode(FlowGraphNode{
					ID:      wfNodeID,
					Kind:    "workflow",
					Label:   wfName,
					Status:  domain.WorkflowVersionStatusDraft,
					Version: draftWf.LatestVersion,
				})
				warnings = append(warnings, FlowGraphWarning{
					Code:     "unpublished_workflow",
					Severity: "warning",
					Message:  fmt.Sprintf("Workflow %q is triggered by rules (%s) but has only a draft v%d (no live version published)", wfName, strings.Join(referencedWorkflows[wfName], ", "), draftWf.LatestVersion),
					Nodes:    append([]string{wfNodeID}, referencedWorkflows[wfName]...),
				})
				continue
			}
		}
		addNode(FlowGraphNode{
			ID:     wfNodeID,
			Kind:   "workflow",
			Label:  wfName,
			Status: "missing",
		})
		warnings = append(warnings, FlowGraphWarning{
			Code:     "missing_workflow",
			Severity: "warning",
			Message:  fmt.Sprintf("Workflow %q is triggered by rules (%s) but does not exist yet", wfName, strings.Join(referencedWorkflows[wfName], ", ")),
			Nodes:    append([]string{wfNodeID}, referencedWorkflows[wfName]...),
		})
	}

	// 4. Detect potential cycles (e.g. rule -> workflow -> step -> rule -> workflow)
	warnings = append(warnings, detectFlowCycles(nodeMap, edges)...)

	// Sort deterministically
	nodes := make([]FlowGraphNode, 0, len(nodeMap))
	var summary FlowGraphSummary
	summary.Rulebooks = len(rulebooks)
	summary.Rules = ruleCount
	summary.Workflows = wfCount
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
		ContractFilter: contractFilter,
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
		if nodes[k].Kind == "workflow" {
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
							Message:  fmt.Sprintf("Potential feedback cycle detected: %s (guarded at runtime by MaxWorkflowCausationDepth=5)", key),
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
