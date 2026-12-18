package mcpskills

import (
	"path"
	"strings"
	"unicode"
)

// Topic groups the sections extracted from a single canonical Agent Skill
// (its SKILL.md plus any references/*.md files).
type Topic struct {
	Name     string
	URI      string
	Summary  string
	Sections []*Section
}

// Section represents one heading-bounded chunk of a skill markdown file.
type Section struct {
	ID          string
	Topic       string
	FilePath    string
	Heading     string
	HeadingPath string
	Level       int
	Content     string
	Size        int
	Order       int
	IsTypeStub  bool
	StubVersion string
	headingLow  string
	contentLow  string
	codeAPIRaw  string
	codeAPILow  string
}

// Index provides fast skill overview and section search across the catalog.
type Index struct {
	Topics       []*Topic
	TopicsByName map[string]*Topic
	Sections     []*Section
	SectionsByID map[string]*Section
}

func buildIndex(skills []*LoadedSkill) *Index {
	idx := &Index{
		TopicsByName: make(map[string]*Topic, len(skills)),
		SectionsByID: make(map[string]*Section),
	}
	order := 0
	for _, skill := range skills {
		topic := indexSkill(skill, idx, &order)
		idx.Topics = append(idx.Topics, topic)
		idx.TopicsByName[topic.Name] = topic
	}
	return idx
}

func indexSkill(skill *LoadedSkill, idx *Index, order *int) *Topic {
	topic := &Topic{
		Name: skill.Name,
		URI:  skill.Entry.URI,
	}
	for _, f := range skill.Files {
		var secs []*Section
		switch {
		case strings.HasSuffix(strings.ToLower(f.RelPath), ".md"):
			body := stripFrontmatterBody(f.Content)
			if f.RelPath == "SKILL.md" {
				topic.Summary = extractTopicSummary(body)
			}
			prefix := sectionPrefixForFile(skill.Name, f.RelPath)
			secs = splitMarkdownSections(skill.Name, prefix, f.RelPath, body)
		case isTypeStubFile(f.RelPath):
			secs = splitTypeStubSections(skill.Name, f.RelPath, f.Content)
		default:
			continue
		}
		for _, sec := range secs {
			sec.ID = uniqueSectionID(sec.ID, idx.SectionsByID)
			sec.Order = *order
			*order++
			topic.Sections = append(topic.Sections, sec)
			idx.Sections = append(idx.Sections, sec)
			idx.SectionsByID[sec.ID] = sec
		}
	}
	return topic
}

func sectionPrefixForFile(skillName, relPath string) string {
	if relPath == "SKILL.md" {
		return skillName
	}
	base := path.Base(relPath)
	stem := strings.TrimSuffix(base, path.Ext(base))
	return skillName + "/" + slugify(stem)
}

func stripFrontmatterBody(content []byte) string {
	_, body, err := parseFrontmatter(content)
	if err == nil {
		return body
	}
	return strings.ReplaceAll(string(content), "\r\n", "\n")
}

type headingParser struct {
	topic    string
	prefix   string
	filePath string
	sections []*Section
	inFence  bool
	fenceCh  byte
	fenceLen int
	h2Title  string
	h2Slug   string
	cur      *Section
	curLines []string
}

func splitMarkdownSections(topic, prefix, filePath, body string) []*Section {
	p := &headingParser{topic: topic, prefix: prefix, filePath: filePath}
	for _, line := range strings.Split(body, "\n") {
		p.feedLine(line)
	}
	p.flush()
	return p.sections
}

func (p *headingParser) feedLine(line string) {
	if p.updateFence(line) {
		p.appendLine(line)
		return
	}
	if !p.inFence {
		if level, title, ok := parseATXHeading(line); ok {
			p.startSection(level, title, line)
			return
		}
	}
	p.appendLine(line)
}

func (p *headingParser) updateFence(line string) bool {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) < 3 {
		return false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return false
	}
	run := countLeadingByte(trimmed, ch)
	if run < 3 {
		return false
	}
	if !p.inFence {
		p.inFence = true
		p.fenceCh = ch
		p.fenceLen = run
		return true
	}
	if ch == p.fenceCh && run >= p.fenceLen && strings.TrimSpace(trimmed[run:]) == "" {
		p.inFence = false
		p.fenceCh = 0
		p.fenceLen = 0
		return true
	}
	return false
}

func (p *headingParser) startSection(level int, title, rawLine string) {
	p.flush()
	slug := slugify(title)
	headingPath := title
	secID := p.prefix + "/" + slug
	if level == 1 {
		p.h2Title = ""
		p.h2Slug = ""
	} else if level == 2 {
		p.h2Title = title
		p.h2Slug = slug
	} else if p.h2Slug != "" {
		secID = p.prefix + "/" + p.h2Slug + "-" + slug
		headingPath = p.h2Title + " > " + title
	}
	p.cur = &Section{
		ID:          secID,
		Topic:       p.topic,
		FilePath:    p.filePath,
		Heading:     title,
		HeadingPath: headingPath,
		Level:       level,
	}
	p.curLines = []string{rawLine}
}

func (p *headingParser) appendLine(line string) {
	if p.cur != nil {
		p.curLines = append(p.curLines, line)
	}
}

func (p *headingParser) flush() {
	if p.cur == nil {
		return
	}
	content := strings.TrimSpace(strings.Join(p.curLines, "\n"))
	p.cur.Content = content
	p.cur.Size = len(content)
	p.cur.headingLow = strings.ToLower(p.cur.Topic + " " + p.cur.ID + " " + p.cur.HeadingPath)
	p.cur.contentLow = strings.ToLower(content)
	p.cur.codeAPIRaw = extractCodeAndAPI(content)
	p.cur.codeAPILow = strings.ToLower(p.cur.codeAPIRaw)
	p.sections = append(p.sections, p.cur)
	p.cur = nil
	p.curLines = nil
}

func parseATXHeading(line string) (int, string, bool) {
	if !strings.HasPrefix(line, "#") {
		return 0, "", false
	}
	level := countLeadingByte(line, '#')
	if level == 0 || level > 6 || len(line) <= level || line[level] != ' ' {
		return 0, "", false
	}
	title := strings.TrimSpace(line[level+1:])
	title = strings.TrimRight(title, " #")
	if title == "" {
		return 0, "", false
	}
	return level, title, true
}

func countLeadingByte(s string, b byte) int {
	n := 0
	for n < len(s) && s[n] == b {
		n++
	}
	return n
}

func slugify(s string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.TrimRight(b.String(), "-")
}

func uniqueSectionID(base string, existing map[string]*Section) string {
	if _, used := existing[base]; !used {
		return base
	}
	for i := 2; ; i++ {
		cand := base + "-" + itoa(i)
		if _, used := existing[cand]; !used {
			return cand
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	pos := len(buf)
	for n > 0 {
		pos--
		buf[pos] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[pos:])
}

// extractCodeAndAPI collects text from fenced code blocks and API definition
// list items (bullets starting with a backtick-quoted symbol such as "- `triggerStep(...)`").
func extractCodeAndAPI(content string) string {
	var parts []string
	var p headingParser
	for _, line := range strings.Split(content, "\n") {
		if p.updateFence(line) {
			continue
		}
		if p.inFence {
			parts = append(parts, line)
			continue
		}
		if apiLine, ok := extractAPIListSymbol(line); ok {
			parts = append(parts, apiLine)
		}
	}
	return strings.Join(parts, "\n")
}

func extractAPIListSymbol(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "- `") && !strings.HasPrefix(trimmed, "* `") {
		return "", false
	}
	rest := trimmed[3:]
	end := strings.IndexByte(rest, '`')
	if end <= 0 {
		return "", false
	}
	return rest[:end], true
}

// extractTopicSummary returns the first sentence immediately beneath the file's
// level-1 title heading.
func extractTopicSummary(body string) string {
	para := firstIntroParagraph(body)
	if para == "" {
		return ""
	}
	return firstSentence(para)
}

func firstIntroParagraph(body string) string {
	lines := strings.Split(body, "\n")
	start := findTitleLine(lines)
	if start < 0 {
		return ""
	}
	var para []string
	for _, line := range lines[start+1:] {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if len(para) > 0 {
				break
			}
			continue
		}
		if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "```") {
			break
		}
		para = append(para, trimmed)
	}
	return strings.Join(para, " ")
}

func findTitleLine(lines []string) int {
	for i, line := range lines {
		if level, _, ok := parseATXHeading(line); ok && level == 1 {
			return i
		}
	}
	return -1
}

func firstSentence(para string) string {
	for i := 0; i < len(para); i++ {
		if isSentenceEnd(para, i) {
			return strings.TrimSpace(para[:i+1])
		}
	}
	return strings.TrimSpace(para)
}

func isSentenceEnd(s string, i int) bool {
	ch := s[i]
	if ch != '.' && ch != '!' && ch != '?' {
		return false
	}
	if i+1 == len(s) {
		return true
	}
	return s[i+1] == ' '
}
