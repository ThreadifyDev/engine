package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func authoredSkillCount(t *testing.T, skillsRoot string) int {
	t.Helper()
	entries, err := os.ReadDir(skillsRoot)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, entry := range entries {
		if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") && !strings.HasPrefix(entry.Name(), "_") {
			count++
		}
	}
	return count
}

func TestEmbeddedGuidance(t *testing.T) {
	guidanceRoot := filepath.Join("..", "guidance")
	skillsRoot := filepath.Join("..", "..", "threadify-go", "skills")
	read := func(base string, path ...string) string {
		t.Helper()
		body, err := os.ReadFile(filepath.Join(base, filepath.Join(path...)))
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(body), "\r\n", "\n")
	}
	instructions, err := hook(object{"op": "instructions"})
	if err != nil || instructions != strings.TrimSpace(read(guidanceRoot, "instructions.md")) {
		t.Fatal("root instructions differ from authored text", err)
	}
	catalog, err := hook(object{"op": "skill_catalog"})
	if err != nil {
		t.Fatal(err)
	}
	items := catalog.([]skillDescriptor)
	expectedSkills := authoredSkillCount(t, skillsRoot)
	if expectedSkills == 0 || len(items) != expectedSkills {
		t.Fatalf("expected %d skills, got %d", expectedSkills, len(items))
	}
	for _, item := range items {
		t.Run(item.ID, func(t *testing.T) {
			if item.ID != item.Name || !strings.HasPrefix(item.Version, "sha256:") {
				t.Fatal("invalid skill metadata")
			}
			body, err := hook(object{"op": "skill_document", "id": item.ID, "version": item.Version})
			if err != nil || body != read(skillsRoot, item.ID, "SKILL.md") {
				t.Fatal("skill differs from authored text", err)
			}
			if bytes.Contains(guidanceData, []byte(body.(string))) {
				t.Fatal("uncompressed skill in bundle")
			}
			stale, err := hook(object{"op": "skill_document", "id": item.ID, "version": "stale"})
			if err != nil || stale != nil {
				t.Fatal("served stale version")
			}
		})
	}
}

func TestEmbeddedReferenceIsolation(t *testing.T) {
	catalog, err := hook(object{"op": "skill_catalog"})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range catalog.([]skillDescriptor) {
		if item.ID != "sdk-guidance" {
			continue
		}
		args := object{"op": "skill_resource", "id": item.ID, "version": item.Version, "path": "references/record-steps.md"}
		ref, err := hook(args)
		if err != nil || trim(ref) == "" {
			t.Fatal("missing SDK reference", err)
		}
		for _, path := range []string{"", "../instructions.md", "references/../../rulebook-design/SKILL.md", "references/wait-for.md", "/etc/passwd", "references\\record-steps.md"} {
			args["path"] = path
			if body, err := hook(args); err != nil || body != nil {
				t.Fatal("exposed resource", path)
			}
		}
		return
	}
	t.Fatal("missing SDK skill")
}
