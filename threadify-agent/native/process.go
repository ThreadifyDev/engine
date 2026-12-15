package main

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

const designs = "/v1/process-designs"

type processError struct {
	message string
	status  int
	unknown bool
}

func (p *processError) Error() string { return p.message }

func conflict(err error) bool {
	var p *processError
	return errors.As(err, &p) && p.status == 409
}

func (e *engine) send(method, path string, body object) (object, error) {
	var payload any
	if body != nil {
		payload = body
	}
	status, data, err := request(e.ctx, method, e.settings.Engine+path, e.settings.Authorization, payload, 30*time.Second, 66<<20)
	// Stopping a completed wave may interrupt a progress request in flight.
	if err != nil && e.ctx.Err() != nil {
		return nil, e.ctx.Err()
	}
	success := status >= 200 && status < 300

	unknown := writeUncertain(method, status, success)
	if msg := transportFailure(method, path, status, err); msg != "" {
		return nil, &processError{msg, status, unknown}
	}
	return processResponse(status, data, success, unknown)
}

func writeUncertain(method string, status int, success bool) bool {
	return method != "GET" && (success || status >= 500 || status == 0)
}

func transportFailure(method, path string, status int, err error) string {
	switch status {
	case 401, 403:
		return "The Engine rejected access to this process operation."
	case 404, 405:
		if method == "POST" && path == designs {
			return "Process saving is unavailable on this Engine. The draft was not saved."
		}
		return "The saved process or process service is unavailable on this Engine."
	}
	if errors.Is(err, errOversize) {
		return "Process response exceeded the supported size."
	}
	if err != nil {
		return "The Engine connection was interrupted. Retry to continue from saved process results."
	}

	return ""
}

func processResponse(status int, data []byte, success, unknown bool) (object, error) {
	reject := func(msg string) (object, error) { return nil, &processError{cut(msg, 500), status, unknown} }

	var m object
	valid := decode(data, &m) == nil && m != nil
	if !success {
		if valid && trim(m["message"]) != "" {
			return reject(str(m["message"]))
		}
		if status == 409 {
			return reject("The process changed or this run was cancelled. Read the current draft before continuing.")
		}
		return reject(fmt.Sprintf("The process operation failed (HTTP %d).", status))
	}
	if !valid {
		return reject("The Engine returned an unreadable process response.")
	}
	return m, nil
}

func (e *engine) design(id any) error {
	u, err := uuid.Parse(str(id))
	if err != nil {
		return errors.New("Find the saved process with list_process_designs or current page context, then use its exact ID.")
	}
	e.path = designs + "/" + u.String()
	return nil
}

func (e *engine) get(path string) (object, error) { return e.send("GET", path, nil) }

func (e *engine) task(id, task, status, claim string, extra object) error {
	if !identifier.MatchString(id) || !identifier.MatchString(task) {
		return errors.New("Invalid process task identifier.")
	}
	if extra == nil {
		extra = object{}
	}
	extra["status"] = status
	extra["claim"] = claim
	_, err := e.send("PATCH", e.path+"/runs/"+id+"/tasks/"+task+"?progress=1", extra)
	return err
}

func (e *engine) complete(id string, body object) (object, error) {
	if !identifier.MatchString(id) {
		return nil, errors.New("Invalid process task identifier.")
	}
	return e.send("POST", e.path+"/runs/"+id+"/complete", body)
}

func (e *engine) recent() ([]any, error) {
	data, err := e.get(designs)
	if err != nil {
		return nil, err
	}
	if list(data["items"]) == nil {
		return nil, errors.New("The Engine did not return a valid process list.")
	}
	return list(data["items"]), nil
}

func processTool(e *engine, name string, args object) object {
	if err := e.connect("threadify-process"); err != nil {
		return object{"status": "error", "message": err.Error()}
	}
	result, err := e.process(name, args)
	if err == nil {
		return result
	}
	out := object{"status": "error", "message": err.Error()}
	var p *processError
	if errors.As(err, &p) && p.status != 0 {
		out["http_status"] = p.status
	}
	if name == "create_process_design" {
		out["save_state"] = "not_saved"
		out["next"] = "Explain that the draft could not be saved and the reported cause. Do not ask the user to find a design ID or check the process list. Retry only after the cause is resolved."
	}
	return out
}

func (e *engine) process(name string, args object) (object, error) {
	switch name {
	case "create_process_design":
		return e.create(str(args["title"]), str(args["description"]))
	case "list_process_designs":
		return e.search(cut(strings.ToLower(trim(args["search"])), 200), max(1, min(100, number(args["limit"], 20))))
	}
	if err := e.design(args["design_id"]); err != nil {
		return nil, err
	}
	p, err := e.get(e.path)
	if err != nil {
		return nil, err
	}
	switch name {
	case "get_process_design":
		return overview(p, str(args["artifact_id"]), yes(args["include_intake"]))
	case "analyze_process":
		return e.analyze(p, yes(args["restart"]))
	case "generate_process_resources":
		return e.generate(p, yes(args["restart"]))
	case "revise_process_design":
		return e.revise(p, args)
	}
	return nil, errors.New("Unknown process operation.")
}

func (e *engine) search(query string, limit int) (object, error) {
	recent, err := e.recent()
	if err != nil {
		return nil, err
	}
	items := []any{}
	more := false
	for _, a := range recent {
		p := obj(a)
		if !strings.Contains(strings.ToLower(str(p["title"])), query) {
			continue
		}
		if len(items) == limit {
			more = true
			break
		}
		items = append(items, object{
			"design_id":         p["id"],
			"title":             p["title"],
			"revision":          p["revision"],
			"updated_at":        p["updatedAt"],
			"path":              "/u/processes/" + str(p["id"]),
			"has_understanding": yes(p["hasUnderstanding"]),
			"artifact_count":    number(p["artifactCount"], 0),
		})
	}
	return object{
		"status":       "ok",
		"items":        items,
		"more_matches": more,
		"scope":        "Up to 100 most recently updated drafts owned by this caller.",
	}, nil
}

func receipt(p object, status, next string) object {
	return object{
		"status":    status,
		"design_id": p["id"],
		"revision":  p["revision"],
		"title":     p["title"],
		"path":      "/u/processes/" + str(p["id"]),
		"next":      next,
	}
}

func (e *engine) create(title, description string) (object, error) {
	if trim(title) == "" || size(title) > 200 {
		return nil, errors.New("Specialist returned invalid process name.")
	}
	if trim(description) == "" {
		return nil, errors.New("Specialist returned invalid process explanation.")
	}
	if len(description) > 2<<20 {
		return nil, errors.New("The explanation exceeds 2 MiB. Upload separate process documents in the designer.")
	}

	return e.save(title, description)
}

func (e *engine) save(title, description string) (object, error) {
	p, err := e.send("POST", designs, object{"title": title, "description": description})
	if err == nil {
		if e.design(p["id"]) == nil && number(p["revision"], -1) >= 0 && trim(p["title"]) != "" {
			return receipt(p, "created", "Continue intake using this design_id. Ask one essential question at a time if needed. Analyze when requested."), nil
		}
		err = &processError{message: "The Engine did not return a valid save receipt.", unknown: true}
	}
	var pe *processError
	if !errors.As(err, &pe) || !pe.unknown {
		return nil, err
	}
	if match := e.recoverSave(title, description); match != nil {
		return receipt(match, "recovered", "The exact draft was verified in saved processes. Continue using this design_id; do not create another."), nil
	}
	return object{
		"status":     "error",
		"message":    err.Error(),
		"save_state": "unknown",
		"next":       "Use list_process_designs and get_process_design to check saved drafts before any retry. Do not repeat creation while its outcome is unknown. Explain the service problem briefly; do not ask the user to inspect IDs or diagnose saving.",
	}, nil
}

// Never retry a POST after a lost receipt. Recover only one exact, verified draft.
func (e *engine) recoverSave(title, description string) object {
	items, err := e.recent()
	if err != nil {
		return nil
	}
	var match object
	for _, raw := range items {
		item := obj(raw)
		if item["title"] != title {
			continue
		}
		if e.design(item["id"]) != nil {
			return nil
		}
		saved, err := e.get(e.path)
		if err != nil {
			return nil
		}
		if saved["description"] == description && saved["title"] == title && saved["id"] == item["id"] {
			if match != nil {
				return nil
			}
			match = saved
		}
	}
	return match
}

func preview(items []any) object {
	values := []any{}
	for _, v := range items[:min(len(items), 10)] {
		values = append(values, cut(str(v), 1000))
	}
	return object{"count": len(items), "preview": values, "completeInDesigner": true}
}

func overview(p object, id string, intake bool) (object, error) {
	result := pick(p, "id", "revision")
	if id != "" {
		a := byID(p["artifacts"], id)
		if a == nil {
			return nil, errors.New("Artifact not found in this process draft.")
		}
		result["artifact"] = a
		return result, nil
	}
	result = pick(p, "id", "title", "revision", "approval", "receipts")
	if result["receipts"] == nil {
		result["receipts"] = []any{}
	}
	description := []rune(str(p["description"]))
	result["descriptionCharacters"] = len(description)
	result["understanding"] = nil
	if u := obj(p["understanding"]); len(u) > 0 {
		result["understanding"] = object{
			"summary":          u["summary"],
			"requirementCount": len(list(u["requirements"])),
			"questions":        preview(list(u["questions"])),
			"gaps":             preview(list(u["gaps"])),
		}
	} else if intake {
		excerpt := string(description)
		if len(description) > 12000 {
			excerpt = string(description[:6000]) + "\n…\n" + string(description[len(description)-6000:])
		}
		result["intake"] = object{"excerpt": excerpt, "truncated": len(description) > 12000, "pendingQuestion": p["intakeQuestion"]}
	}

	addProcessSummaries(result, p)
	return result, nil
}

func addProcessSummaries(result, p object) {
	artifacts, docs := []any{}, []any{}
	for _, raw := range list(p["artifacts"]) {
		a := obj(raw)
		entry := pick(a, "id", "kind", "name", "area")
		entry["summary"] = str(a["summary"])
		entry["requirementCount"] = len(list(a["requirementIds"]))
		entry["dependencyCount"] = len(list(a["dependsOn"]))
		artifacts = append(artifacts, entry)
	}
	for _, raw := range list(p["documents"]) {
		d := obj(raw)
		entry := pick(d, "id", "name", "size", "status")
		entry["warnings"] = preview(list(d["warnings"]))
		docs = append(docs, entry)
	}
	result["artifacts"] = artifacts
	result["documents"] = docs
	result["run"] = nil
	if run := obj(p["run"]); len(run) > 0 {
		entry := pick(run, "id", "phase", "status")
		tasks := list(run["tasks"])
		failed := []any{}
		done := 0
		for _, raw := range tasks {
			task := obj(raw)
			switch task["status"] {
			case "completed":
				done++
			case "failed":
				failed = append(failed, str(task["id"])+": "+str(task["error"]))
			}
		}
		entry["total"] = len(tasks)
		entry["completed"] = done
		entry["failed"] = preview(failed)
		result["run"] = entry
	}
}

func byID(items any, id string) object {
	for _, v := range list(items) {
		if obj(v)["id"] == id {
			return obj(v)
		}
	}
	return nil
}
