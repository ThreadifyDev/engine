package main

import (
	"strings"
	"testing"
)

func proposed() object {
	return object{
		"summary": "Overview", "process": "Process", "contracts": "Contracts", "questions": []any{}, "gaps": []any{},
		"requirements": []any{object{"id": "policy", "text": "Summary", "sources": []any{"source"}, "covers": []any{"a"}}},
		"artifacts":    []any{object{"id": "job", "kind": "job", "name": "Verify", "area": "Ops", "purpose": "Check", "requirementIds": []any{"policy"}, "dependsOn": []any{}}},
	}
}
func TestValidationBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, key string
		v         any
	}{
		{"missing requirements", "requirements", nil}, {"empty plan", "artifacts", []any{}}, {"empty contracts", "contracts", ""},
		{"oversize payload", "summary", strings.Repeat("a", 12001)}, {"bad gaps", "gaps", []any{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := proposed()
			p[tc.key] = tc.v
			if _, err := understanding(p, nil, false); err == nil {
				t.Fatal("accepted invalid understanding")
			}
		})
	}
	for key, value := range map[string]any{"dependsOn": []any{"job"}, "requirementIds": []any{"made_up"}, "kind": "unknown", "name": "../path", "id": "a/b"} {
		t.Run(key, func(t *testing.T) {
			p := proposed()
			obj(list(p["artifacts"])[0])[key] = value
			if _, err := understanding(p, nil, false); err == nil {
				t.Fatal("accepted invalid artifact")
			}
		})
	}
}
func TestGeneratedSummaryBoundOnlyAppliesToNewDrafts(t *testing.T) {
	p := proposed()
	p["summary"] = strings.Repeat("界", 601)
	if _, err := understanding(p, nil, true); err == nil {
		t.Fatal("summary too long")
	}
	if _, err := understanding(p, nil, false); err != nil {
		t.Fatal(err)
	}
	if _, err := understanding(p, set{"other": true}, false); err == nil {
		t.Fatal("unknown source")
	}
}
func TestCoverageGapsAreRecomputed(t *testing.T) {
	p := proposed()
	p["requirements"] = append(list(p["requirements"]), object{"id": "more", "text": "Important", "sources": []any{"source"}})
	for i := 0; i < 2; i++ {
		out, err := understanding(p, nil, false)
		if err != nil || len(list(out["gaps"])) != 1 {
			t.Fatalf("gaps %v: %v", out["gaps"], err)
		}
		p = out
	}
	obj(list(p["artifacts"])[0])["requirementIds"] = []any{"policy", "more"}
	out, err := understanding(p, nil, false)
	if err != nil || len(list(out["gaps"])) > 0 {
		t.Fatalf("stale gaps %v: %v", out["gaps"], err)
	}
}
func TestSourceCoverageAndExactDuplicates(t *testing.T) {
	catalog := []object{
		{"id": "a", "text": "A", "sources": []any{"source", "doc"}},
		{"id": "b", "text": "A", "sources": []any{"doc", "source"}},
		{"id": "c", "text": "B", "sources": []any{"source", "doc"}},
		{"id": "d", "text": "A", "sources": []any{"doc"}},
	}
	p := proposed()
	sources := set{"source": true, "doc": true}
	if _, err := finalize(p, sources, catalog); err == nil {
		t.Fatal("omitted policies")
	}
	obj(list(p["requirements"])[0])["covers"] = []any{"a", "b", "c", "d"}
	result, err := finalize(p, sources, catalog)
	if err != nil {
		t.Fatal(err)
	}
	if len(list(result["requirements"])) != 3 || obj(list(result["requirements"])[0])["text"] != "A" {
		t.Fatal("lost original findings")
	}
	if ids := obj(list(result["artifacts"])[0])["requirementIds"]; encoded(ids) != `["a","c","d"]` {
		t.Fatal(ids)
	}
}
func TestSynthesisRejectsMissingOrInventedEvidence(t *testing.T) {
	p := proposed()
	r := obj(list(p["requirements"])[0])
	for _, ids := range [][]any{nil, {"a"}, {"a", "b", "c"}, {"a", "b"}} {
		r["ids"] = ids
		_, err := finding(p, set{"source": true}, set{"a": true, "b": true})
		if (err == nil) != (len(ids) == 2) {
			t.Errorf("ids %v: %v", ids, err)
		}
	}
}
func TestOutputLimits(t *testing.T) {
	for name, draft := range map[string]object{
		"missing summary":  {"source": "code"},
		"summary too long": {"summary": strings.Repeat("x", 601), "source": "code"},
		"byte limit":       {"summary": "title", "source": strings.Repeat("界", 70000)},
		"notes too long":   {"source": "code", "summary": "title", "notes": strings.Repeat("x", 12001)},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := artifactOutput(draft); err == nil {
				t.Fatal("expected rejection")
			}
		})
	}
	for _, value := range []string{`[]`, `{"a":1}{}`, `hello {}`, strings.Repeat(" ", 160000) + "{}"} {
		if _, err := objectReply(value); err == nil {
			t.Fatal("expected rejection")
		}
	}
	if _, err := objectReply("```json\n{}\n```"); err != nil {
		t.Fatal(err)
	}
}

func TestPlanningBoundsAndSourceLocations(t *testing.T) {
	sections := []any{object{"label": "a", "text": "one"}, object{"label": "b", "text": "two"}}
	p := object{"documents": []any{object{"id": "doc", "name": "notes", "sections": sections}}}
	plan, err := analysisPlan(p, false)
	if err != nil || len(plan) != 5 || len(plan[0].passages) != 2 || plan[0].passages[1].Source != "doc:b" {
		t.Fatal(plan, err)
	}
	original := plan[0].id
	obj(sections[0])["text"] = "new"
	plan, _ = analysisPlan(p, false)
	if plan[0].id == original {
		t.Fatal("same-length source edit failed to invalidate prior tasks")
	}
	for _, n := range []int{0, 97, 351} {
		if _, err := analysisPlan(object{"description": strings.Repeat("x", n*11600)}, false); err == nil {
			t.Errorf("accepted %d groups", n)
		}
	}
	text := strings.Repeat("😀", 50000)
	plan, err = analysisPlan(object{"description": text}, false)
	if err != nil {
		t.Fatal(err)
	}
	bySpecialty := map[string]int{}
	for _, w := range plan {
		if len(w.deps) > 4 {
			t.Fatal("unbounded synthesis")
		}
		for _, part := range w.passages {
			if size(part.Text) > 12000 || part.Offset > bySpecialty[w.specialty] {
				t.Fatal("truncated input")
			}
			bySpecialty[w.specialty] = part.Offset + size(part.Text)
		}
	}
	if len(bySpecialty) != 4 {
		t.Fatal(bySpecialty)
	}
	for k, n := range bySpecialty {
		if n != size(text) {
			t.Fatal(k, n)
		}
	}
}
func TestSavedPlanResumption(t *testing.T) {
	p := object{"description": "A", "understanding": proposed()}
	old, _ := analysisPlan(p, true)
	tasks := []any{}
	for _, w := range old {
		tasks = append(tasks, object{"id": w.id})
	}
	run := object{"phase": "analysis", "status": "running", "tasks": tasks}
	p["run"] = run
	resumed, err := savedAnalysis(p, false)
	if err != nil || len(resumed) != len(old) {
		t.Fatal(err)
	}
	run["status"] = "completed"
	reused, err := savedAnalysis(p, false)
	if err != nil || reused != nil {
		t.Fatal(err)
	}
	fresh, err := savedAnalysis(p, true)
	if err != nil || len(fresh) != 5 {
		t.Fatal(err)
	}
}
