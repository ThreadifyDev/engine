package main

import (
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
)

var identifier = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)
var resourceName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,127}$`)

type set map[string]bool

func (s set) keys() []string {
	keys := make([]string, 0, len(s))
	for k := range s {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func (s set) contains(ids []any) bool {
	for _, id := range ids {
		if !s[str(id)] {
			return false
		}
	}
	return true
}

func (s set) add(ids []any) {
	for _, id := range ids {
		s[str(id)] = true
	}
}

// Strip unrecognized fields from model output before passing it to the Engine.
type validation struct{ err error }

func (v *validation) require(ok bool, message string) {
	if !ok && v.err == nil {
		v.err = errors.New(message)
	}
}

func (v *validation) text(raw any, field string, limit int) string {
	v.require(trim(raw) != "" && size(str(raw)) <= limit, "Specialist returned invalid "+field+".")
	return str(raw)
}

func (v *validation) strings(raw any, field string, limit int) []any {
	items := list(raw)
	ok := items != nil && len(items) <= limit
	for _, x := range items {
		if s, isString := x.(string); !isString || size(s) > 8000 {
			ok = false
			break
		}
	}
	v.require(ok, "Specialist returned invalid "+field+".")
	return items
}

func (v *validation) id(m object) string {
	id := str(m["id"])
	v.require(identifier.MatchString(id), "Invalid process task identifier.")
	return id
}

func artifactOutput(raw object) (object, error) {
	v := validation{}
	source := v.text(raw["source"], "source", 120000)
	v.require(len(source) <= 200000, "Artifact source exceeds 200000 UTF-8 bytes. Split it into smaller resources.")
	summary := v.text(raw["summary"], "implementation summary", 600)
	if note, ok := raw["notes"]; ok {
		n, isString := note.(string)
		v.require(isString && size(n) <= 12000, "Specialist returned invalid notes.")
	}
	return object{"source": source, "summary": summary, "notes": str(raw["notes"])}, v.err
}

func finding(raw object, sources, evidence set) (object, error) {
	v := validation{}
	items := list(raw["requirements"])
	if items == nil || len(items) > 40 {
		return nil, errors.New("Analysis may include up to 40 requirements per task.")
	}
	reqs := []any{}
	seen := set{}
	for _, item := range items {
		r := obj(item)
		v.require(r != nil, "Invalid analysis requirement.")
		refs := v.strings(r["sources"], "source references", 1000)
		v.require(len(refs) > 0 && sources.contains(refs), "Analysis cited an unknown or missing source.")
		req := object{"text": v.text(r["text"], "requirement", 1000), "sources": refs}
		if evidence != nil {
			ids := v.strings(r["ids"], "original requirement IDs", 1000)
			v.require(len(ids) > 0 && evidence.contains(ids), "Synthesis must cite original requirement IDs exactly.")
			seen.add(ids)
			req["ids"] = ids
		}
		reqs = append(reqs, req)
	}
	v.require(len(evidence) == len(seen), "Synthesis omitted original requirement IDs. Preserve every input policy, grouping related requirements if needed.")
	result := object{
		"summary":      v.text(raw["summary"], "summary", 6000),
		"requirements": reqs,
		"questions":    v.strings(raw["questions"], "questions", 50),
		"gaps":         v.strings(raw["gaps"], "gaps", 50),
	}
	v.require(size(encoded(result)) <= 30000, "Analysis report must fit 30000 characters. Summarize related requirements without losing exceptions or source references.")
	return result, v.err
}

func understanding(raw object, sources set, generated bool) (object, error) {
	reqs, plans := list(raw["requirements"]), list(raw["artifacts"])
	if len(reqs) < 1 || len(reqs) > 1000 || len(plans) < 1 || len(plans) > 64 {
		return nil, errors.New("Understanding requires 1–1000 requirements and 1–64 artifact plans.")
	}
	v := validation{}
	requirements, ids := v.requirements(reqs, sources)
	artifacts, covered := v.plans(plans, ids)
	const prefix = "Requirements not yet assigned to an artifact: "
	gaps := []any{}
	for _, g := range v.strings(raw["gaps"], "gaps", 200) {
		if !strings.HasPrefix(str(g), prefix) {
			gaps = append(gaps, g)
		}
	}
	for id := range covered {
		delete(ids, id)
	}
	if len(ids) > 0 {
		gaps = append(gaps, prefix+strings.Join(ids.keys(), ", "))
	}
	result := object{
		"summary":      v.text(raw["summary"], "summary", 12000),
		"process":      v.text(raw["process"], "process", 50000),
		"contracts":    v.text(raw["contracts"], "shared contracts", 50000),
		"requirements": requirements,
		"artifacts":    artifacts,
		"questions":    v.strings(raw["questions"], "questions", 200),
		"gaps":         gaps,
	}
	v.require(len(encoded(result)) <= 1<<20, "Understanding exceeds 1 MiB. Split the process into smaller business areas; no requirement was removed.")
	if generated {
		v.require(size(str(result["summary"])) <= 600, "Overview summary must fit 600 characters. Rewrite it as 3–4 short Markdown bullets; move details into process, contracts, requirements, artifacts, questions, or gaps without losing them.")
	}
	return result, v.err
}

func (v *validation) plans(plans []any, ids set) ([]any, set) {
	artifacts := []any{}
	seen, names, covered := set{}, set{}, set{}
	allowed := set{"job": true, "webhook": true, "profile": true, "rulebook": true}
	for _, item := range plans {
		a := obj(item)
		v.require(a != nil, "Invalid artifact plan.")
		id := v.id(a)
		kind, name := str(a["kind"]), str(a["name"])
		v.require(!seen[id] && allowed[kind], "Invalid or duplicate artifact identity.")
		seen[id] = true
		v.require(resourceName.MatchString(name), "Invalid resource name.")
		key := kind + "/" + name
		v.require(!names[key], "Resource names must be unique within each kind.")
		names[key] = true
		refs := v.strings(a["requirementIds"], "requirement IDs", 1000)
		v.require(len(refs) > 0 && ids.contains(refs), "Artifact requirements must reference the approved requirement catalog.")
		covered.add(refs)
		artifacts = append(artifacts, object{
			"id":             id,
			"kind":           kind,
			"name":           name,
			"area":           v.text(a["area"], "business area", 500),
			"purpose":        v.text(a["purpose"], "purpose", 4000),
			"requirementIds": refs,
			"dependsOn":      v.strings(a["dependsOn"], "dependencies", 64),
		})
	}
	done := set{}
	for len(done) < len(artifacts) {
		before := len(done)
		for _, item := range artifacts {
			a := obj(item)
			if done.contains(list(a["dependsOn"])) {
				done[str(a["id"])] = true
			}
		}
		if before == len(done) {
			v.require(false, "Artifact dependencies contain a cycle or an unknown ID.")
			break
		}
	}
	return artifacts, covered
}

// Check every original finding before merging exact duplicates. Preserve order,
// disagreements and the original text instead of the synthesizer's paraphrase.
func finalize(raw object, sources set, catalog []object) (object, error) {
	result, err := understanding(raw, sources, true)
	if err != nil {
		return nil, err
	}
	aliases, canonical := map[string]string{}, map[string]string{}
	requirements := []any{}
	for _, r := range catalog {
		refs := set{}
		refs.add(list(r["sources"]))
		key := encoded([]any{r["text"], refs.keys()})
		id := str(r["id"])
		if canonical[key] == "" {
			canonical[key] = id
			requirements = append(requirements, r)
		}
		aliases[id] = canonical[key]
	}
	coverage, err := originalCoverage(raw, aliases)
	if err != nil {
		return nil, err
	}
	result["requirements"] = requirements
	for _, item := range list(result["artifacts"]) {
		a := obj(item)
		refs := []any{}
		assigned := set{}
		for _, r := range list(a["requirementIds"]) {
			for _, id := range coverage[str(r)] {
				key := aliases[str(id)]
				if !assigned[key] {
					refs = append(refs, key)
					assigned[key] = true
				}
			}
		}
		a["requirementIds"] = refs
	}
	return understanding(result, sources, false)
}

func merge(m, fields object) object {
	out := maps.Clone(m)
	maps.Copy(out, fields)
	return out
}
func objectReply(raw string) (object, error) {
	if size(raw) > 160000 {
		return nil, errors.New("Specialist output exceeded the supported size.")
	}
	cleaned := strings.TrimSpace(raw)
	if strings.HasPrefix(cleaned, "```json\n") && strings.HasSuffix(cleaned, "```") {
		cleaned = cleaned[8 : len(cleaned)-3]
	}
	var result any
	if err := decode([]byte(cleaned), &result); err != nil {
		return nil, errors.New("Specialist did not return valid JSON.")
	}
	if obj(result) == nil {
		return nil, errors.New("Specialist did not return a JSON object.")
	}
	return obj(result), nil
}

func (v *validation) requirements(reqs []any, sources set) ([]any, set) {
	ids := set{}
	requirements := []any{}
	for _, item := range reqs {
		r := obj(item)
		v.require(r != nil, "Invalid requirement.")
		id := v.id(r)
		v.require(!ids[id], "Duplicate requirement ID.")
		ids[id] = true
		refs := v.strings(r["sources"], "sources", 1000)
		grounded := len(refs) > 0 && (sources == nil || sources.contains(refs))
		for _, ref := range refs {
			if trim(ref) == "" {
				grounded = false
			}
		}
		v.require(grounded, "Understanding contains an ungrounded source reference.")
		requirements = append(requirements, object{"id": id, "sources": refs, "text": v.text(r["text"], "requirement", 8000)})
	}
	return requirements, ids
}

func originalCoverage(raw object, aliases map[string]string) (map[string][]any, error) {
	coverage := map[string][]any{}
	seen := set{}
	for _, item := range list(raw["requirements"]) {
		r := obj(item)
		ids := list(r["covers"])
		if len(ids) < 1 || len(ids) > 1000 {
			return nil, errors.New("Understanding must identify which original requirements each proposed policy covers.")
		}
		for _, ref := range ids {
			if aliases[str(ref)] == "" {
				return nil, errors.New("Understanding must identify which original requirements each proposed policy covers.")
			}
		}
		coverage[str(r["id"])] = ids
		seen.add(ids)
	}
	if len(seen) != len(aliases) {
		return nil, errors.New("Understanding omitted original policies. Account for every supplied finding ID before completing analysis.")
	}
	return coverage, nil
}
