package mcpskills

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	canonicalskills "github.com/threadify/engine/skills"
	"gopkg.in/yaml.v3"
)

func TestLoadManifestDigestsSizesAndFrontmatter(t *testing.T) {
	cat, err := Load()
	require.NoError(t, err)
	require.Equal(t, len(canonicalskills.PreferredOrder), len(cat.Skills))
	require.Equal(t, len(cat.Skills), len(cat.Entries))

	for i, skill := range cat.Skills {
		require.Equal(t, canonicalskills.PreferredOrder[i], skill.Name)
		wantURI := "skill://" + skill.Name + "/SKILL.md"
		require.Equal(t, wantURI, skill.Entry.URI)
		require.NotEmpty(t, skill.Entry.Resources)

		// Digests and sizes match the exact bytes served by resources/read.
		for _, res := range skill.Entry.Resources {
			file, ok := cat.FilesByURI[res.URI]
			require.True(t, ok, "manifest URI %s missing from FilesByURI", res.URI)
			sum := sha256.Sum256(file.Content)
			require.Equal(t, "sha256:"+hex.EncodeToString(sum[:]), res.Digest, "digest mismatch for %s", res.URI)
			require.Equal(t, len(file.Content), res.Size, "size mismatch for %s", res.URI)
			require.NotContains(t, res.URI, "openai.yaml", "client-specific openai.yaml must not be bundled")
			require.False(t, strings.HasSuffix(res.URI, ".go"), "Go source must not be bundled as a skill resource")
		}

		// Frontmatter in the entry matches SKILL.md YAML verbatim.
		skillFile := cat.FilesByURI[wantURI]
		raw := string(skillFile.Content)
		require.True(t, strings.HasPrefix(raw, "---\n"), "%s missing YAML frontmatter", wantURI)
		end := strings.Index(raw[4:], "\n---\n")
		require.Greater(t, end, 0)
		var expectedFM map[string]any
		require.NoError(t, yaml.Unmarshal([]byte(raw[4:4+end]), &expectedFM))
		require.Equal(t, expectedFM, skill.Entry.Frontmatter)
		require.Equal(t, skill.Name, skill.Entry.Frontmatter["name"])
		require.NotEmpty(t, skill.Entry.Frontmatter["description"])
	}
}

func TestSkillReferenceLinksResolve(t *testing.T) {
	cat, err := Load()
	require.NoError(t, err)

	linkRe := regexp.MustCompile(`\]\((references/[^)#\s]+)\)`)
	resolvedCount := 0
	for _, skill := range cat.Skills {
		skillURI := "skill://" + skill.Name + "/SKILL.md"
		skillText := string(cat.FilesByURI[skillURI].Content)
		for _, m := range linkRe.FindAllStringSubmatch(skillText, -1) {
			rel := m[1]
			uri := "skill://" + skill.Name + "/" + rel
			_, ok := cat.FilesByURI[uri]
			require.True(t, ok, "%s/SKILL.md link %q does not resolve (%s)", skill.Name, rel, uri)
			resolvedCount++
		}
	}
	require.Greater(t, resolvedCount, 0, "expected canonical SKILL.md files to link to reference files")

	// Verify generated SDK type stubs are served as resources AND indexed per declaration.
	for _, tc := range []struct {
		uri        string
		wantSecID  string
		wantSymbol string
	}{
		{
			uri:        "skill://sdk-guidance/references/types-typescript.d.ts",
			wantSecID:  "sdk-guidance/types-typescript/connection",
			wantSymbol: "export class Connection",
		},
		{
			uri:        "skill://sdk-guidance/references/types-python.pyi",
			wantSecID:  "sdk-guidance/types-python/stepthreadoptions",
			wantSymbol: "class StepThreadOptions",
		},
		{
			uri:        "skill://sdk-guidance/references/types-go.txt",
			wantSecID:  "sdk-guidance/types-go/connection",
			wantSymbol: "func Connect(",
		},
	} {
		file, ok := cat.FilesByURI[tc.uri]
		require.True(t, ok, "expected SDK type stub resource %s", tc.uri)
		require.NotEmpty(t, file.Content, "SDK type stub %s must not be empty", tc.uri)
		require.Equal(t, "text/plain", file.MIMEType, "SDK type stub %s MIME type", tc.uri)

		sec, ok := cat.Index.SectionsByID[tc.wantSecID]
		require.True(t, ok, "expected per-declaration section %s", tc.wantSecID)
		require.True(t, sec.IsTypeStub)
		require.Contains(t, sec.Content, tc.wantSymbol)
		require.Less(t, sec.Size, 6000, "stub section %s should be one compact declaration, not the full file", tc.wantSecID)
	}
	sdkOverview := cat.Index.Overview("sdk-guidance")
	require.Contains(t, sdkOverview, "references/types-typescript.d.ts")
	require.Contains(t, sdkOverview, "references/types-python.pyi")
	require.Contains(t, sdkOverview, "references/types-go.txt")
	require.NotContains(t, sdkOverview, "sdk-guidance/types-python/stepthreadoptions",
		"skill_overview should summarize stub files instead of listing every declaration")
}

func TestSkillSectionsUniqueAndTopicsHaveSummaries(t *testing.T) {
	cat, err := Load()
	require.NoError(t, err)

	gotTopics := make([]string, 0, len(cat.Index.Topics))
	for _, topic := range cat.Index.Topics {
		gotTopics = append(gotTopics, topic.Name)
		require.NotEmpty(t, topic.Summary, "skill %q must have a first-sentence summary under its title", topic.Name)
		require.NotEmpty(t, topic.Sections, "skill %q must have sections", topic.Name)
	}
	require.Equal(t, canonicalskills.PreferredOrder, gotTopics)

	seen := make(map[string]bool, len(cat.Index.Sections))
	for _, sec := range cat.Index.Sections {
		require.False(t, seen[sec.ID], "duplicate section ID %q", sec.ID)
		seen[sec.ID] = true
	}

	// Overview includes all skills and supports single-skill filtering.
	allOverview := cat.Index.Overview("")
	for _, topic := range canonicalskills.PreferredOrder {
		require.Contains(t, allOverview, "## "+topic)
	}
	oneOverview := cat.Index.Overview("job-design")
	require.Contains(t, oneOverview, "## job-design")
	require.NotContains(t, oneOverview, "## rulebook-design")
}

func TestSearchSkillExpectedRankings(t *testing.T) {
	cat, err := Load()
	require.NoError(t, err)

	cases := []struct {
		query     string
		wantFirst string
	}{
		{
			query:     "trigger-only step python",
			wantFirst: "sdk-guidance/triggered-steps/python",
		},
		{
			query:     "python WaitOptions can",
			wantFirst: "sdk-guidance/gates-and-waits/python",
		},
		{
			query:     "javascript addRefs complete thread",
			wantFirst: "sdk-guidance/threads-and-refs/javascript-typescript",
		},
		{
			query:     "python conn.step thread_id",
			wantFirst: "sdk-guidance/record-steps/python",
		},
		{
			query:     "StepThreadOptions python",
			wantFirst: "sdk-guidance/types-python/stepthreadoptions",
		},
		{
			query:     "RunStepAs go",
			wantFirst: "sdk-guidance/types-go/runstepas",
		},
		{
			query:     "BrowserAutoCapture typescript",
			wantFirst: "sdk-guidance/types-typescript/browserautocapture",
		},
		{
			query:     "job retries idempotency",
			wantFirst: "job-design/make-it-safe-to-repeat",
		},
		{
			query:     "webhook payload test",
			wantFirst: "connector-guidance/inbound-connector-webhooks-threadify-webhooks-test-sync-and-pause-webhook-handlers",
		},
		{
			query:     "fused outbound ctx.fused",
			wantFirst: "connector-guidance/outbound-calls-via-fused-ctx-fused",
		},
		{
			query:     "nango outbound ctx.nango",
			wantFirst: "connector-guidance/outbound-calls-via-nango-ctx-nango",
		},
		{
			query:     "nango forward hmac webhook",
			wantFirst: "connector-guidance/inbound-connector-webhooks-threadify-webhooks-fused-and-nango-inbound-delivery",
		},
		{
			query:     "deny before a step runs",
			wantFirst: "rulebook-design/authoring-code-rulebooks-threadify-rules-triggers-and-step-scope",
		},
		{
			query:     "share rulebook with another team",
			wantFirst: "rulebook-design/authoring-code-rulebooks-threadify-rules-team-sharing-composition-and-sandbox-constraints",
		},
		{
			query:     "audit disagree design code threads",
			wantFirst: "process-audit/compare",
		},
	}

	for _, tc := range cases {
		t.Run(tc.query, func(t *testing.T) {
			out, err := cat.Index.Search(SearchArgs{Query: tc.query})
			require.NoError(t, err)
			firstLine := strings.SplitN(out, "\n", 2)[0]
			require.True(t, strings.HasPrefix(firstLine, "["+tc.wantFirst+"]"),
				"query %q: got first result %q, want prefix [%s]", tc.query, firstLine, tc.wantFirst)
		})
	}

	// Unknown topic / no match returns the list of all skills rather than an empty result.
	out, err := cat.Index.Search(SearchArgs{Query: "kubernetes"})
	require.NoError(t, err)
	require.Contains(t, out, "No sections matched")
	for _, topic := range canonicalskills.PreferredOrder {
		require.Contains(t, out, "- "+topic+":")
	}
}

func TestSearchSkillLimitsSectionAndRegex(t *testing.T) {
	cat, err := Load()
	require.NoError(t, err)

	// Broad query matches many sections; output must cap at <= 3 full sections and <= 8000 chars of bodies.
	out, err := cat.Index.Search(SearchArgs{Query: "threadify step"})
	require.NoError(t, err)
	require.Contains(t, out, "Other matching sections")
	parts := strings.SplitN(out, "\n\nOther matching sections", 2)
	bodySectionHeaders := regexp.MustCompile(`(?m)^\[[a-z0-9-]+(?:/[a-z0-9-]+)+\] \((?:v[^,]+, )?\d+ chars\)$`).FindAllString(parts[0], -1)
	require.LessOrEqual(t, len(bodySectionHeaders), maxSearchSections)
	require.GreaterOrEqual(t, len(bodySectionHeaders), 1)
	require.LessOrEqual(t, len(parts[0]), maxSearchChars)

	// Direct section lookup returns the complete section.
	secOut, err := cat.Index.Search(SearchArgs{Section: "sdk-guidance/triggered-steps/python"})
	require.NoError(t, err)
	require.Contains(t, secOut, `send_receipt = triggered_step("send_receipt", handle_send_receipt)`)

	// Direct stub declaration lookup returns a compact single declaration with SDK version.
	stubOut, err := cat.Index.Search(SearchArgs{Section: "sdk-guidance/types-python/threadinstance"})
	require.NoError(t, err)
	require.Contains(t, stubOut, "async def can(")
	require.Regexp(t, `^\[sdk-guidance/types-python/threadinstance\] \(v\d+\.\d+\.\d+, \d+ chars\)`, stubOut)

	// Overview surfaces stub versions alongside declaration counts.
	overview := cat.Index.Overview("sdk-guidance")
	require.Regexp(t, `references/types-python\.pyi \(v\d+\.\d+\.\d+, \d+ declarations; search with search_skill\)`, overview)

	// Regex search finds ctx.step literally.
	reOut, err := cat.Index.Search(SearchArgs{Regex: `ctx\.step`})
	require.NoError(t, err)
	require.Contains(t, reOut, "ctx.step")

	// Invalid regex returns a clear error message.
	_, err = cat.Index.Search(SearchArgs{Regex: `[unclosed`})
	require.Error(t, err)
	require.Contains(t, err.Error(), "invalid regex pattern")

	// Topic filter restricts results to that skill (including unambiguous shorthand aliases).
	topicOut, err := cat.Index.Search(SearchArgs{Query: "sync", Topic: "profile-design"})
	require.NoError(t, err)
	require.Contains(t, topicOut, "[profile-design/")
	require.NotContains(t, topicOut, "[rulebook-design/")

	aliasOverview := cat.Index.Overview("sdk")
	require.Contains(t, aliasOverview, "## sdk-guidance")
	jobsAlias := cat.Index.Overview("jobs")
	require.Contains(t, jobsAlias, "## job-design")

	// Section lookup combines topic + prefix-less slug and resolves unique suffixes.
	scopedSec, err := cat.Index.Search(SearchArgs{
		Topic:   "connector-guidance",
		Section: "inbound-connector-webhooks-threadify-webhooks-authoring-and-thread-resolution",
	})
	require.NoError(t, err)
	require.Contains(t, scopedSec, "[connector-guidance/inbound-connector-webhooks-threadify-webhooks-authoring-and-thread-resolution]")

	suffixSec, err := cat.Index.Search(SearchArgs{
		Section: "commands/inbound-webhooks-threadify-webhooks",
	})
	require.NoError(t, err)
	require.Contains(t, suffixSec, "[cli-guidance/commands/inbound-webhooks-threadify-webhooks]")

	// Passing a topic name in section alongside query filters by that topic rather than erroring.
	topicInSec, err := cat.Index.Search(SearchArgs{Query: "WaitOptions", Section: "sdk-guidance"})
	require.NoError(t, err)
	require.Contains(t, topicInSec, "[sdk-guidance/")
}

func TestCanonicalSkillsMatchCLIRepo(t *testing.T) {
	cliSkillsDir := locateSiblingCLISkillsDir()
	if cliSkillsDir == "" {
		t.Skip("threadify-cli repo not checked out beside Engine")
	}

	cat, err := Load()
	require.NoError(t, err)

	cliFiles := make(map[string][]byte)
	err = filepath.WalkDir(cliSkillsDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !isBundledSkillResource(d.Name()) {
			return nil
		}
		rel, err := filepath.Rel(cliSkillsDir, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		cliFiles[filepath.ToSlash(rel)] = data
		return nil
	})
	require.NoError(t, err)

	engineFiles := make(map[string][]byte, len(cat.Files))
	for _, f := range cat.Files {
		engineFiles[f.SkillName+"/"+f.RelPath] = f.Content
	}
	require.Equal(t, len(engineFiles), len(cliFiles), "threadify-cli/skills differs from canonical threadify-go/skills; run `make sync-cli-skills`")
	for rel, wantBytes := range engineFiles {
		gotBytes, ok := cliFiles[rel]
		require.True(t, ok, "threadify-cli/skills missing %s; run `make sync-cli-skills`", rel)
		require.Equal(t, string(wantBytes), string(gotBytes), "threadify-cli/skills/%s out of sync; run `make sync-cli-skills`", rel)
	}
}

func isBundledSkillResource(name string) bool {
	low := strings.ToLower(name)
	for _, suffix := range []string{".md", ".d.ts", ".pyi", ".txt"} {
		if strings.HasSuffix(low, suffix) {
			return true
		}
	}
	return false
}

func locateSiblingCLISkillsDir() string {
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	candidates := []string{
		filepath.Clean(filepath.Join(wd, "..", "..", "..", "threadify-cli", "skills")),
		filepath.Clean(filepath.Join(wd, "..", "..", "..", "..", "threadify-cli", "skills")),
	}
	for _, dir := range candidates {
		if info, err := os.Stat(filepath.Join(dir, "bundle.go")); err == nil && !info.IsDir() {
			return dir
		}
	}
	return ""
}
