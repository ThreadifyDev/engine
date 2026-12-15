package main

import (
	"errors"
	"fmt"
	"maps"
	"strings"
)

func artifactID(id string) string { return "artifact_" + digest(id)[:24] }
func generationPlan(u object, resumeReview bool) []work {
	var plan, reviews []work
	var level []string
	for i, item := range list(u["artifacts"]) {
		a := obj(item)
		id := artifactID(str(a["id"]))
		plan = append(plan, work{id: id, role: str(a["kind"]), label: "Draft " + str(a["name"])})
		review := fmt.Sprintf("review_artifact_%d", i)
		reviews = append(reviews, work{id: review, role: "review_artifact", label: "Review " + str(a["name"]), deps: []string{id}})
		level = append(level, review)
	}
	plan, level = reduce(append(plan, reviews...), level, true)
	if len(reviews) > 1 || resumeReview {
		plan = append(plan, work{id: "review_process", role: "review_synthesis", label: "Review the complete process", deps: level})
	}
	return plan
}

func catalog(u object) []object {
	out := []object{}
	for _, a := range list(u["artifacts"]) {
		out = append(out, pick(obj(a), "id", "kind", "name", "area", "dependsOn"))
	}
	return out
}

func relevant(u object, ids set) []object {
	out := []object{}
	for _, r := range list(u["requirements"]) {
		if ids[str(obj(r)["id"])] {
			out = append(out, obj(r))
		}
	}
	return out
}

func artifactContext(u, plan object) object {
	out := pick(u, "summary", "process", "contracts", "gaps")
	ids := set{}
	ids.add(list(plan["requirementIds"]))
	out["requirements"] = relevant(u, ids)
	out["artifacts"] = catalog(u)
	return out
}

func (e *engine) review(w work, u object, done results) (object, error) {
	related := []object{}
	ids := set{}
	for _, id := range w.deps {
		related = append(related, done[id])
		ids.add(list(done[id]["requirementIds"]))
	}
	context := pick(u, "summary", "contracts", "gaps")
	context["plans"] = catalog(u)
	if len(ids) > 0 {
		context["requirements"] = relevant(u, ids)
	}
	key := "reviewReports"
	if w.role == "review_artifact" {
		key = "artifacts"
	}
	return e.specialist(assignment{role: w.id, instruction: reviewerPrompt, payload: object{"approvedUnderstanding": context, key: related}, validate: func(m object) (object, error) {
		v := validation{}
		text := v.text(m["review"], "review", 12000)
		return object{"review": text}, v.err
	}})
}

func (e *engine) author(w work, p, u, plan object, sdk, changes string) (object, error) {
	if trim(sdk) == "" {
		return nil, errors.New("The Engine did not provide the required SDK declaration.")
	}
	payload := object{"approvedUnderstanding": artifactContext(u, plan), "assignment": plan, "sdk": sdk}
	if changes != "" {
		payload["requestedChanges"] = changes
	}
	return e.specialist(assignment{role: w.id, instruction: authorPrompt, payload: payload, integrations: changes == "",
		validate: func(raw object) (object, error) {
			draft, err := artifactOutput(raw)
			if err != nil {
				return nil, err
			}
			return merge(plan, draft), nil
		},
		check: func(candidate object, attempt int) (object, error) {
			feedback, err := e.send("POST", e.path+"/validate", object{"revision": p["revision"], "artifact": candidate})
			if err != nil {
				return nil, err
			}
			if feedback["valid"] == false && attempt < maxCodeRepairs && w.claim != "" {
				err = e.task(str(obj(p["run"])["id"]), w.id, "running", w.claim, object{"repairAttempt": attempt + 1})
				if conflict(err) {
					return nil, err
				}
			}
			return feedback, nil
		}})
}

func (e *engine) generate(p object, restart bool) (object, error) {
	approval := obj(p["approval"])
	if len(approval) == 0 || len(obj(p["understanding"])) == 0 {
		return nil, errors.New("The user must confirm the saved process understanding before generation can start.")
	}
	u, err := understanding(obj(p["understanding"]), nil, false)
	if err != nil {
		return nil, err
	}
	state := obj(p["run"])

	if !restart && completedGeneration(p, state, approval) {
		return e.resources(p)
	}
	return e.runGeneration(p, u, state)
}

func completedGeneration(p, state, approval object) bool {
	return state["status"] == "completed" && state["phase"] == "generation" && state["approvalHash"] == approval["hash"] && len(list(p["artifacts"])) > 0
}

func (e *engine) runGeneration(p, u, state object) (object, error) {
	running := state["status"] == "running"
	if running && state["phase"] != "generation" {
		return nil, errors.New("Analysis is still running. Finish and confirm it before generation.")
	}
	plan := generationPlan(u, running && byID(state["tasks"], "review_process") != nil)
	p, err := e.start(p, "generation", plan)
	if err != nil {
		return nil, err
	}
	state = obj(p["run"])
	if !samePlan(state, plan) {
		return nil, errors.New("Generation assignments changed. Cancel this run and review the current understanding.")
	}

	p, err = e.generateWave(p, u, plan)
	if err != nil {
		return nil, err
	}
	return e.finishGeneration(p, u, plan)
}

func (e *engine) generateWave(p, u object, plan []work) (object, error) {
	state := obj(p["run"])
	var err error
	authors := map[string]object{}
	done := saved(state)
	var refs object
	for _, raw := range list(u["artifacts"]) {
		a := obj(raw)
		id := artifactID(str(a["id"]))
		authors[id] = a
		if refs == nil && done[id] == nil {
			refs, err = e.get(designs + "/references")
			if err != nil {
				return nil, err
			}
		}
	}
	return e.wave(p, plan, func(worker *engine, w work, done results) (object, error) {
		if strings.HasPrefix(w.role, "review_") {
			return worker.review(w, u, done)
		}
		return worker.author(w, p, u, authors[w.id], str(refs[w.role]), "")
	})
}

func (e *engine) finishGeneration(p, u object, plan []work) (object, error) {
	state := obj(p["run"])
	done := saved(state)
	if len(done) != len(plan) {
		return progress(p, "generate_process_resources", plan), nil
	}
	// Keep validation diagnostics in task results, outside the strict save schema.
	artifacts := []object{}
	for _, raw := range list(u["artifacts"]) {
		a := obj(raw)
		draft, err := artifactOutput(done[artifactID(str(a["id"]))])
		if err != nil {
			return nil, err
		}
		artifacts = append(artifacts, merge(a, draft))
	}
	p, err := e.complete(str(state["id"]), object{"artifacts": artifacts, "review": done[plan[len(plan)-1].id]["review"]})
	if err != nil {
		return nil, err
	}
	return e.resources(p)
}

func (e *engine) resources(p object) (object, error) {
	feedback, err := e.send("POST", e.path+"/validate", object{"revision": p["revision"]})
	if err != nil {
		return nil, err
	}
	done := saved(obj(p["run"]))
	corrections, resources := []object{}, []object{}
	for _, raw := range list(feedback["artifacts"]) {
		a := obj(raw)
		id := str(a["id"])
		if yes(a["valid"]) || id == "process" {
			continue
		}
		author := done[artifactID(id)]
		if len(obj(author["validation"])) == 0 || str(author["source"]) != str(byID(p["artifacts"], id)["source"]) {
			corrections = append(corrections, object{"artifact_id": id, "errors": a["errors"]})
		}
	}
	for _, a := range list(p["artifacts"]) {
		entry := pick(obj(a), "name", "kind")
		entry["summary"] = str(obj(a)["summary"])
		resources = append(resources, entry)
	}
	next := "Open the process designer for code review. Report any remaining validation errors and blockers after the bounded repairs. Resources have not been created or published. Only the user's approval in the designer saves them."
	if len(corrections) > 0 {
		next = "Automatically call revise_process_design once for each correction's artifact_id, passing its exact errors. Read the latest revision before each call. That tool returns the draft to its author and bounds repair attempts; do not ask the user to fix mechanical errors or loop on unresolved errors. " + next
	}
	return object{
		"status":      "resources_ready_for_review",
		"design_id":   p["id"],
		"revision":    p["revision"],
		"validation":  feedback,
		"review":      str(p["review"]),
		"resources":   resources,
		"corrections": corrections,
		"next":        next,
	}, nil
}

func (e *engine) revise(p, args object) (object, error) {
	if number(p["revision"], -1) != number(args["expected_revision"], -2) {
		return nil, errors.New("The process changed. Read the current draft before revising it.")
	}
	changes := str(args["instructions"])
	if trim(changes) == "" || size(changes) > 12000 {
		return nil, errors.New("Specialist returned invalid revision instructions.")
	}
	if obj(p["run"])["status"] == "running" {
		return nil, errors.New("Cancel or finish the active process run before revising its understanding or code.")
	}
	u := obj(p["understanding"])
	if len(u) == 0 {
		return nil, errors.New("Analyze the saved process first.")
	}
	id := str(args["artifact_id"])
	edit := pick(p, "revision")

	result, err := e.revisionDraft(p, u, edit, id, changes)
	if err != nil {
		return nil, err
	}
	updated, err := e.send("PUT", e.path, edit)
	if err != nil {
		return nil, err
	}
	var validation object
	if id != "" {
		validation, err = e.send("POST", e.path+"/validate", pick(updated, "revision"))
		if err != nil {
			return nil, err
		}
	}
	return object{
		"status":         "revised",
		"design_id":      args["design_id"],
		"revision":       updated["revision"],
		"validation":     validation,
		"summary":        result["summary"],
		"repairAttempts": number(result["repairAttempts"], 0),
		"next":           "Review the changed understanding/code in the process designer. Any remaining validation errors need review after bounded author repairs; do not repeat repairs indefinitely. No resources were saved or activated.",
	}, nil
}

func (e *engine) revisionDraft(p, u, edit object, id, changes string) (object, error) {
	var result object
	var err error
	if id != "" {
		a := byID(p["artifacts"], id)
		if a == nil {
			return nil, errors.New("Artifact not found in this process draft.")
		}
		refs, err := e.get(designs + "/references")
		if err != nil {
			return nil, err
		}
		result, err = e.author(work{id: artifactID(id)}, p, u, a, str(refs[str(a["kind"])]), changes)
		if err != nil {
			return nil, err
		}
		maps.Copy(a, pick(result, "source", "summary", "notes"))
		edit["artifacts"] = p["artifacts"]
	} else {
		result, err = e.specialist(assignment{
			role:        "understanding_revision",
			instruction: understandingPrompt,
			payload: object{
				"existingUnderstanding": u,
				"userCorrections":       changes,
				"instruction":           "Preserve existing requirements except those explicitly corrected. User corrections may cite source 'user-correction'.",
			},
			validate: func(m object) (object, error) { return understanding(m, nil, true) },
		})
		if err != nil {
			return nil, err
		}
		edit["description"] = str(p["description"]) + "\n\nUser clarification (supersedes conflicting earlier material):\n" + changes
		for _, raw := range list(result["requirements"]) {
			refs := list(obj(raw)["sources"])
			for i, ref := range refs {
				if ref == "user-correction" {
					refs[i] = "description"
				}
			}
		}
		edit["understanding"] = result
	}

	return result, nil
}
