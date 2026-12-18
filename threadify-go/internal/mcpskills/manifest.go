package mcpskills

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	canonicalskills "github.com/threadify/engine/skills"
	"gopkg.in/yaml.v3"
)

// SkillResource describes one file in a skill manifest per SEP-2640.
type SkillResource struct {
	URI    string `json:"uri"`
	Digest string `json:"digest"`
	Size   int    `json:"size"`
}

// SkillEntry is the manifest returned by skills/list and skills/get.
type SkillEntry struct {
	URI         string          `json:"uri"`
	Frontmatter map[string]any  `json:"frontmatter"`
	Resources   []SkillResource `json:"resources"`
}

// ListSkillsParams is the JSON-RPC params payload for skills/list.
type ListSkillsParams struct {
	mcp.ParamsBase
	Cursor string `json:"cursor,omitempty"`
}

// ListSkillsResult is the JSON-RPC result payload for skills/list.
type ListSkillsResult struct {
	mcp.ResultBase
	mcp.Cacheable
	ResultType string       `json:"resultType"`
	Skills     []SkillEntry `json:"skills"`
	NextCursor string       `json:"nextCursor,omitempty"`
}

// GetSkillParams is the JSON-RPC params payload for skills/get.
type GetSkillParams struct {
	mcp.ParamsBase
	URI string `json:"uri"`
}

// GetSkillResult is the JSON-RPC result payload for skills/get.
type GetSkillResult struct {
	mcp.ResultBase
	mcp.Cacheable
	ResultType string     `json:"resultType"`
	Skill      SkillEntry `json:"skill"`
}

// SkillFile holds the exact bytes served by resources/read and its metadata.
type SkillFile struct {
	SkillName string
	RelPath   string
	URI       string
	MIMEType  string
	Content   []byte
	Digest    string
	Size      int
}

// LoadedSkill holds one validated skill entry and its files.
type LoadedSkill struct {
	Name  string
	Entry SkillEntry
	Files []SkillFile
}

// Catalog holds all precomputed skill manifests, raw files, and the search index.
type Catalog struct {
	Skills       []*LoadedSkill
	Entries      []SkillEntry
	EntriesByURI map[string]SkillEntry
	Files        []SkillFile
	FilesByURI   map[string]SkillFile
	Index        *Index
}

// Load reads and indexes the canonical Threadify Agent Skills catalog once at startup.
func Load() (*Catalog, error) {
	return LoadFromFS(canonicalskills.FS, ".", canonicalskills.PreferredOrder)
}

// LoadFromFS discovers, validates, hashes, and indexes every skill directory under root in fsys.
func LoadFromFS(fsys fs.FS, root string, preferredOrder []string) (*Catalog, error) {
	names, err := discoverSkillDirs(fsys, root, preferredOrder)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("mcpskills: no skill directories found under %s", root)
	}
	cat := &Catalog{
		EntriesByURI: make(map[string]SkillEntry, len(names)),
		FilesByURI:   make(map[string]SkillFile),
	}
	for _, name := range names {
		loaded, err := loadOneSkill(fsys, joinFSPath(root, name), name)
		if err != nil {
			return nil, err
		}
		cat.Skills = append(cat.Skills, loaded)
		cat.Entries = append(cat.Entries, loaded.Entry)
		cat.EntriesByURI[loaded.Entry.URI] = loaded.Entry
		for _, f := range loaded.Files {
			cat.Files = append(cat.Files, f)
			cat.FilesByURI[f.URI] = f
		}
	}
	cat.Index = buildIndex(cat.Skills)
	return cat, nil
}

func discoverSkillDirs(fsys fs.FS, root string, preferredOrder []string) ([]string, error) {
	entries, err := fs.ReadDir(fsys, root)
	if err != nil {
		return nil, fmt.Errorf("mcpskills: read dir %s: %w", root, err)
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") && !strings.HasPrefix(entry.Name(), "_") {
			names = append(names, entry.Name())
		}
	}
	orderMap := make(map[string]int, len(preferredOrder))
	for i, name := range preferredOrder {
		orderMap[name] = i
	}
	sort.Slice(names, func(i, j int) bool {
		return skillOrderLess(names[i], names[j], orderMap)
	})
	return names, nil
}

func skillOrderLess(a, b string, orderMap map[string]int) bool {
	pa, oka := orderMap[a]
	pb, okb := orderMap[b]
	if oka && okb {
		return pa < pb
	}
	if oka != okb {
		return oka
	}
	return a < b
}

func loadOneSkill(fsys fs.FS, dir, skillName string) (*LoadedSkill, error) {
	relPaths, err := collectSkillPaths(fsys, dir)
	if err != nil {
		return nil, err
	}
	files, resources, err := readSkillFiles(fsys, dir, skillName, relPaths)
	if err != nil {
		return nil, err
	}
	skillURI := fmt.Sprintf("skill://%s/SKILL.md", skillName)
	skillFile, ok := findSkillFile(files, skillURI)
	if !ok {
		return nil, fmt.Errorf("mcpskills: missing SKILL.md under %s", dir)
	}
	frontmatter, _, err := parseFrontmatter(skillFile.Content)
	if err != nil {
		return nil, fmt.Errorf("mcpskills: parse %s/SKILL.md frontmatter: %w", skillName, err)
	}
	if err := validateFrontmatter(frontmatter, skillName); err != nil {
		return nil, err
	}
	return &LoadedSkill{
		Name: skillName,
		Entry: SkillEntry{
			URI:         skillURI,
			Frontmatter: frontmatter,
			Resources:   resources,
		},
		Files: files,
	}, nil
}

func findSkillFile(files []SkillFile, uri string) (SkillFile, bool) {
	for _, f := range files {
		if f.URI == uri {
			return f, true
		}
	}
	return SkillFile{}, false
}

func joinFSPath(root, name string) string {
	if root == "" || root == "." {
		return name
	}
	return path.Join(root, name)
}

func collectSkillPaths(fsys fs.FS, root string) ([]string, error) {
	var rels []string
	err := fs.WalkDir(fsys, root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel := strings.TrimPrefix(p, root+"/")
		rels = append(rels, rel)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("mcpskills: walk %s: %w", root, err)
	}
	sort.Slice(rels, func(i, j int) bool {
		if rels[i] == "SKILL.md" {
			return true
		}
		if rels[j] == "SKILL.md" {
			return false
		}
		return rels[i] < rels[j]
	})
	return rels, nil
}

func readSkillFiles(fsys fs.FS, root, skillName string, relPaths []string) ([]SkillFile, []SkillResource, error) {
	files := make([]SkillFile, 0, len(relPaths))
	resources := make([]SkillResource, 0, len(relPaths))
	for _, rel := range relPaths {
		data, err := fs.ReadFile(fsys, path.Join(root, rel))
		if err != nil {
			return nil, nil, fmt.Errorf("mcpskills: read %s/%s: %w", skillName, rel, err)
		}
		uri := fmt.Sprintf("skill://%s/%s", skillName, rel)
		digest := sha256Digest(data)
		files = append(files, SkillFile{
			SkillName: skillName,
			RelPath:   rel,
			URI:       uri,
			MIMEType:  mimeTypeForPath(rel),
			Content:   data,
			Digest:    digest,
			Size:      len(data),
		})
		resources = append(resources, SkillResource{
			URI:    uri,
			Digest: digest,
			Size:   len(data),
		})
	}
	return files, resources, nil
}

func sha256Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func mimeTypeForPath(rel string) string {
	switch strings.ToLower(path.Ext(rel)) {
	case ".md", ".markdown":
		return "text/markdown"
	case ".json":
		return "application/json"
	case ".yaml", ".yml":
		return "application/yaml"
	default:
		return "text/plain"
	}
}

func parseFrontmatter(content []byte) (map[string]any, string, error) {
	norm := bytes.ReplaceAll(content, []byte("\r\n"), []byte("\n"))
	if !bytes.HasPrefix(norm, []byte("---\n")) {
		return nil, "", fmt.Errorf("SKILL.md must begin with YAML frontmatter")
	}
	rest := norm[len("---\n"):]
	endIdx := bytes.Index(rest, []byte("\n---\n"))
	if endIdx < 0 {
		return nil, "", fmt.Errorf("unterminated YAML frontmatter")
	}
	rawFM := rest[:endIdx]
	body := string(rest[endIdx+len("\n---\n"):])

	var fm map[string]any
	if err := yaml.Unmarshal(rawFM, &fm); err != nil {
		return nil, "", err
	}
	if fm == nil {
		return nil, "", fmt.Errorf("empty YAML frontmatter")
	}
	return fm, body, nil
}

func validateFrontmatter(fm map[string]any, skillName string) error {
	name, _ := fm["name"].(string)
	if name != skillName {
		return fmt.Errorf("mcpskills: frontmatter name %q does not match directory %q", name, skillName)
	}
	desc, _ := fm["description"].(string)
	if strings.TrimSpace(desc) == "" {
		return fmt.Errorf("mcpskills: frontmatter description is required")
	}
	return nil
}
