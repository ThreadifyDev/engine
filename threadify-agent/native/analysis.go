package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

type specialty struct{ name, label, instruction string }
type passage struct {
	Source   string `json:"source"`
	Document string `json:"document"`
	Offset   int    `json:"offset"`
	Text     string `json:"text"`
}

func digest(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

// Split by Unicode code point and preserve source locations for every section.
func chunks(p object) [][]passage {
	var groups [][]passage
	var current []passage
	length := 0
	add := func(source, name, body string) {
		text := []rune(body)
		for offset := 0; offset < len(text); offset += 11600 {
			part := text[offset:min(len(text), offset+12000)]
			if trim(string(part)) == "" {
				continue
			}
			if length+len(part) > 12000 {
				groups = append(groups, current)
				current = nil
				length = 0
			}
			current = append(current, passage{source, name, offset, string(part)})
			length += len(part)
			if offset+len(part) == len(text) {
				break
			}
		}
	}
	add("description", "Your explanation", str(p["description"]))
	for _, raw := range list(p["documents"]) {
		d := obj(raw)
		sections := list(d["sections"])
		if len(sections) == 0 {
			sections = []any{object{"label": "text", "text": d["text"]}}
		}
		for _, v := range sections {
			s := obj(v)
			add(str(d["id"])+":"+str(s["label"]), str(d["name"]), str(s["text"]))
		}
	}
	if length > 0 {
		groups = append(groups, current)
	}
	return groups
}

func reduce(plan []work, level []string, review bool) ([]work, []string) {
	role, prefix, label := "synthesis", "synthesis", "Combine analysis group"
	if review {
		role, prefix, label = "review_synthesis", "review_group", "Review handoffs in group"
	}
	for depth := 1; len(level) > 4; depth++ {
		var next []string
		for i := 0; i < len(level); i += 4 {
			id := fmt.Sprintf("%s_%d_%d", prefix, depth, i/4)
			plan = append(plan, work{
				id:    id,
				role:  role,
				label: fmt.Sprintf("%s %d.%d", label, depth, i/4+1),
				deps:  level[i:min(len(level), i+4)],
			})
			next = append(next, id)
		}
		level = next
	}
	return plan, level
}

func analysisPlan(p object, single bool) ([]work, error) {
	groups := chunks(p)
	if len(groups) == 0 {
		return nil, errors.New("Describe the process or upload a readable document first.")
	}
	if len(groups) > 350 {
		return nil, errors.New("This process exceeds 350 analysis sections. Split it into separate business processes; no content has been omitted.")
	}
	lenses := specialties
	if single {
		lenses = []specialty{{"", "Analyze source", analystPrompt}}
	}
	var plan []work
	var level []string
	for i, group := range groups {
		hash := digest(encoded(group))[:12]
		for _, lens := range lenses {
			prefix := "analysis_"
			label := ""
			if lens.name != "" {
				prefix += lens.name + "_"
				label = lens.label
			}
			id := fmt.Sprintf("%s%04d_%s", prefix, i, hash)
			plan = append(plan, work{
				id:          id,
				role:        "analysis",
				label:       fmt.Sprintf("%s · section %d", lens.label, i+1),
				passages:    group,
				specialty:   label,
				instruction: lens.instruction,
			})
			level = append(level, id)
		}
	}
	plan, level = reduce(plan, level, false)
	plan = append(plan, work{
		id:    "understanding",
		role:  "understanding",
		label: "Translate into a shared Threadify understanding",
		deps:  level,
	})
	if len(plan) > 512 {
		return nil, errors.New("This process needs more than 512 specialist tasks. Split it into separate business processes; no content has been omitted.")
	}
	return plan, nil
}

func (e *engine) persistCorrections(p object) (object, error) {
	u := obj(p["understanding"])
	var notes []string
	for _, raw := range list(u["requirements"]) {
		r := obj(raw)
		refs := []any{}
		manual := false
		seen := set{}
		for _, v := range list(r["sources"]) {
			source := str(v)
			if source == "user-defined" || source == "user-correction" {
				manual = true
				source = "description"
			}
			if !seen[source] {
				refs = append(refs, source)
				seen[source] = true
			}
		}
		if manual {
			notes = append(notes, str(r["id"])+": "+str(r["text"]))
			r["sources"] = refs
		}
	}
	if len(notes) == 0 {
		return p, nil
	}
	if obj(p["run"])["status"] == "running" {
		return nil, errors.New("Finish or cancel the active run before analyzing changed requirements.")
	}
	description := str(p["description"]) + "\n\nUser-reviewed requirements (supersede conflicting earlier material):\n" + strings.Join(notes, "\n")
	if len(description) > 2<<20 {
		return nil, errors.New("The explanation and user corrections exceed 2 MiB. Split this process before reanalysis; your edits remain saved.")
	}
	return e.send("PUT", e.path, object{"revision": p["revision"], "description": description, "understanding": u})
}

func understood(p object) object {
	u := obj(p["understanding"])
	return object{
		"status":            "understanding_ready",
		"design_id":         p["id"],
		"revision":          p["revision"],
		"summary":           u["summary"],
		"requirementCount":  len(list(u["requirements"])),
		"artifactCount":     len(list(u["artifacts"])),
		"openQuestionCount": len(list(u["questions"])),
		"gapCount":          len(list(u["gaps"])),
		"next":              "Open the saved process review. The complete understanding and source-linked requirements are in the designer. Ask the user to review and confirm before generation.",
	}
}

var singleAnalysis = regexp.MustCompile(`^analysis_\d{4}_[a-f0-9]{12}$`)

func (e *engine) analyze(p object, restart bool) (object, error) {
	p, err := e.persistCorrections(p)
	if err != nil {
		return nil, err
	}

	plan, err := savedAnalysis(p, restart)
	if err != nil {
		return nil, err
	}
	if plan == nil {
		return understood(p), nil
	}
	p, err = e.start(p, "analysis", plan)
	if err != nil {
		return nil, err
	}
	if !samePlan(obj(p["run"]), plan) {
		return nil, errors.New("The saved analysis plan differs from its sources. Cancel this run and start analysis again.")
	}
	p, err = e.wave(p, plan, analysisTasks(p, plan))
	if err != nil {
		return nil, err
	}
	state := obj(p["run"])
	done := saved(state)
	if len(done) != len(plan) {
		return progress(p, "analyze_process", plan), nil
	}
	p, err = e.complete(str(state["id"]), object{"understanding": done["understanding"]})
	if err != nil {
		return nil, err
	}
	return understood(p), nil
}

func inventory(p object, sources set) object {
	docs, warnings := []any{}, []any{}
	if sources["description"] {
		docs = append(docs, object{"id": "description", "name": "User explanation"})
	}
	for _, raw := range list(p["documents"]) {
		d := obj(raw)
		if len(list(d["warnings"])) > 0 {
			warnings = append(warnings, pick(d, "name", "warnings"))
		}
		for key := range sources {
			if strings.HasPrefix(key, str(d["id"])+":") {
				docs = append(docs, pick(d, "id", "name"))
				break
			}
		}
	}
	return object{"sourceInventory": docs, "sourceWarnings": warnings, "previousUserCorrections": p["understanding"]}
}

func analysisTasks(p object, plan []work) execute {
	sources := set{}
	for _, w := range plan {
		for _, part := range w.passages {
			sources[part.Source] = true
		}
	}
	return func(e *engine, w work, done results) (object, error) {
		if w.role == "analysis" {
			return e.analyzeSource(w)
		}
		reports := []object{}
		ids := set{}
		for _, id := range w.deps {
			report := done[id]
			reports = append(reports, report)
			for _, r := range list(report["requirements"]) {
				ids.add(list(obj(r)["ids"]))
			}
		}
		if w.role == "synthesis" {
			return e.specialist(assignment{
				role:        w.id,
				instruction: synthesizerPrompt,
				payload:     object{"reports": reports},
				validate:    func(m object) (object, error) { return finding(m, sources, ids) },
			})
		}

		return e.consolidate(w, p, reports, sources, plan, done)
	}
}

func (e *engine) analyzeSource(w work) (object, error) {
	local := set{}
	for _, part := range w.passages {
		local[part.Source] = true
	}
	out, err := e.specialist(assignment{
		role:        w.id,
		instruction: w.instruction,
		payload:     object{"passages": w.passages},
		validate:    func(m object) (object, error) { return finding(m, local, nil) },
	})
	if err != nil {
		return nil, err
	}
	for i, r := range list(out["requirements"]) {
		obj(r)["ids"] = []any{fmt.Sprintf("req_%s_%d", w.id, i)}
	}
	if w.specialty != "" {
		out["specialty"] = w.specialty
	}
	return out, nil
}

func (e *engine) consolidate(w work, p object, reports []object, sources set, plan []work, done results) (object, error) {
	catalog := []object{}
	for _, leaf := range plan {
		if leaf.role != "analysis" {
			continue
		}
		for _, item := range list(done[leaf.id]["requirements"]) {
			r := obj(item)
			refs := list(r["ids"])
			if len(refs) != 1 {
				return nil, errors.New("Missing original requirement ID.")
			}
			entry := pick(r, "text", "sources")
			entry["id"] = refs[0]
			catalog = append(catalog, entry)
		}
	}
	if len(catalog) > 1000 {
		return nil, errors.New("The sources contain more than 1000 distinct findings. Split the process into smaller business areas; all completed analysis is saved.")
	}
	payload := inventory(p, sources)
	payload["reports"] = reports
	return e.specialist(assignment{
		role:        w.id,
		instruction: understandingPrompt,
		payload:     payload,
		validate:    func(m object) (object, error) { return finalize(m, sources, catalog) },
	})
}

func savedAnalysis(p object, restart bool) ([]work, error) {
	state := obj(p["run"])
	running := state["status"] == "running"
	reuse := reuseAnalysis(state, restart)
	if running && state["phase"] != "analysis" {
		return nil, errors.New("Generation is already running. Cancel it before changing the process understanding.")
	}

	single := (running || reuse) && hasSingleAnalysis(state)
	plan, err := analysisPlan(p, single)
	if err != nil {
		return nil, err
	}
	if reuse && unchangedAnalysis(p, plan) {
		return nil, nil
	}

	if single && !running {
		return analysisPlan(p, false)
	}
	return plan, nil
}

func hasSingleAnalysis(state object) bool {
	for _, item := range list(state["tasks"]) {
		if singleAnalysis.MatchString(str(obj(item)["id"])) {
			return true
		}
	}

	return false
}

func reuseAnalysis(state object, restart bool) bool {
	return !restart && state["status"] == "completed" && state["phase"] == "analysis"
}

func unchangedAnalysis(p object, plan []work) bool {
	return samePlan(obj(p["run"]), plan) && len(obj(p["understanding"])) > 0
}
