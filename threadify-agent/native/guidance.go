package main

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"errors"
	"sort"
)

//go:embed guidance.json.gz
var guidanceData []byte

type skillDescriptor struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Version     string `json:"version"`
}

type guidance struct {
	Instructions string
	Skills       map[string]struct {
		Descriptor skillDescriptor
		Body       string
		References map[string]string
	}
}

// Only lifecycle callbacks can read the catalog. A reference is an exact key
// within the selected skill, never a path to open on the host filesystem.
func readGuidance(in object) (any, error) {
	reader, err := gzip.NewReader(bytes.NewReader(guidanceData))
	if err != nil {
		return nil, errors.New("Invalid embedded guidance")
	}
	defer reader.Close()
	var g guidance
	if err := json.NewDecoder(reader).Decode(&g); err != nil || g.Instructions == "" || len(g.Skills) == 0 {
		return nil, errors.New("Invalid embedded guidance")
	}
	return g.lookup(in), nil
}

func (g guidance) lookup(in object) any {
	switch in["op"] {
	case "instructions":
		return g.Instructions
	case "skill_catalog":
		items := make([]skillDescriptor, 0, len(g.Skills))
		for _, skill := range g.Skills {
			items = append(items, skill.Descriptor)
		}
		sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
		return items
	}
	skill, ok := g.Skills[str(in["id"])]
	if !ok || in["version"] != skill.Descriptor.Version {
		return nil
	}
	switch in["op"] {
	case "skill_document":
		return skill.Body
	case "skill_resource":
		if text, ok := skill.References[str(in["path"])]; ok {
			return text
		}
	}
	return nil
}
