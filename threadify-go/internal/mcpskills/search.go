package mcpskills

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

const (
	maxSearchSections = 3
	maxSearchChars    = 8000
)

// SearchArgs describes the inputs to the search_skill tool.
type SearchArgs struct {
	Query   string `json:"query,omitempty" jsonschema_description:"Words to search across Threadify skills (matches any word; ranked by coverage, heading matches, and frequency)."`
	Topic   string `json:"topic,omitempty" jsonschema_description:"Optional skill/topic filter (cli-guidance, sdk-guidance, otel-guidance, rulebook-design, profile-design, job-design, connector-guidance, process-design, process-audit, thread-analysis)."`
	Regex   string `json:"regex,omitempty" jsonschema_description:"Optional regular expression for exact pattern search (for example 'ctx\\\\.step')."`
	Section string `json:"section,omitempty" jsonschema_description:"Read a single section directly by its ID from skill_overview (for example 'sdk-guidance/triggered-steps/python' or 'sdk-guidance/types-python/connection')."`
}

// OverviewArgs describes the inputs to the skill_overview tool.
type OverviewArgs struct {
	Topic string `json:"topic,omitempty" jsonschema_description:"Optional skill/topic name to inspect (cli-guidance, sdk-guidance, otel-guidance, rulebook-design, profile-design, job-design, connector-guidance, process-design, process-audit, thread-analysis). Omit for all skills."`
}

var searchStopWords = map[string]bool{
	"a": true, "an": true, "and": true, "another": true, "are": true,
	"as": true, "at": true, "be": true, "by": true, "for": true,
	"from": true, "how": true, "i": true, "in": true, "into": true,
	"is": true, "it": true, "of": true, "on": true, "or": true,
	"that": true, "the": true, "this": true, "to": true, "with": true,
}

// Overview formats the skill table of contents for all topics or one topic.
func (idx *Index) Overview(topic string) string {
	target := strings.TrimSpace(strings.ToLower(topic))
	if target != "" {
		t, ok := idx.resolveTopic(target)
		if !ok {
			return fmt.Sprintf("Unknown topic %q.\n\n%s", target, idx.formatTopicList())
		}
		return formatTopicOverview(t)
	}
	var b strings.Builder
	for i, t := range idx.Topics {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(formatTopicOverview(t))
	}
	return b.String()
}

func formatTopicOverview(t *Topic) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## %s\n", t.Name)
	if t.Summary != "" {
		fmt.Fprintf(&b, "%s\n", t.Summary)
	}
	stubCounts := make(map[string]int)
	stubVersions := make(map[string]string)
	var stubFiles []string
	for _, sec := range t.Sections {
		if sec.IsTypeStub {
			if stubCounts[sec.FilePath] == 0 {
				stubFiles = append(stubFiles, sec.FilePath)
				stubVersions[sec.FilePath] = sec.StubVersion
			}
			stubCounts[sec.FilePath]++
			continue
		}
		fmt.Fprintf(&b, "- %s (%d chars)\n", sec.ID, sec.Size)
	}
	for _, fp := range stubFiles {
		if ver := stubVersions[fp]; ver != "" {
			fmt.Fprintf(&b, "- %s (%s, %d declarations; search with search_skill)\n", fp, ver, stubCounts[fp])
			continue
		}
		fmt.Fprintf(&b, "- %s (%d declarations; search with search_skill)\n", fp, stubCounts[fp])
	}
	return b.String()
}

func (idx *Index) formatTopicList() string {
	var b strings.Builder
	b.WriteString("Available topics (call skill_overview for section IDs):\n")
	for _, t := range idx.Topics {
		if t.Summary != "" {
			fmt.Fprintf(&b, "- %s: %s\n", t.Name, t.Summary)
		} else {
			fmt.Fprintf(&b, "- %s\n", t.Name)
		}
	}
	return b.String()
}

// Search retrieves a single section by ID or searches sections by regex or query words.
func (idx *Index) Search(args SearchArgs) (string, error) {
	secID := strings.TrimSpace(args.Section)
	query := strings.TrimSpace(args.Query)
	pattern := strings.TrimSpace(args.Regex)
	topic := strings.TrimSpace(args.Topic)

	if secID != "" {
		if t, ok := idx.resolveTopic(secID); ok {
			if query != "" || pattern != "" {
				topic = t.Name
				secID = ""
			} else {
				return formatTopicOverview(t), nil
			}
		}
	}
	if secID != "" {
		return idx.lookupSection(secID, topic), nil
	}
	candidates, errMsg := idx.candidatesForTopic(topic)
	if errMsg != "" {
		return errMsg, nil
	}
	if pattern != "" {
		return idx.searchRegex(pattern, candidates)
	}
	if query != "" {
		return idx.searchQuery(query, candidates), nil
	}
	return "Provide one of query, regex, or section.\n\n" + idx.formatTopicList(), nil
}

func (idx *Index) lookupSection(secID, topic string) string {
	low := strings.ToLower(strings.TrimSpace(secID))
	if sec, ok := idx.SectionsByID[low]; ok {
		return formatSectionBlock(sec)
	}
	if sec := idx.lookupSectionWithTopicOrSuffix(low, topic); sec != nil {
		return formatSectionBlock(sec)
	}
	return fmt.Sprintf("Section %q not found.\n\n%s", secID, idx.formatTopicList())
}

func (idx *Index) lookupSectionWithTopicOrSuffix(low, topic string) *Section {
	pool := idx.Sections
	if t, ok := idx.resolveTopic(topic); ok {
		if sec, found := idx.SectionsByID[t.Name+"/"+low]; found {
			return sec
		}
		pool = t.Sections
	}
	suffix := "/" + low
	var match *Section
	for _, sec := range pool {
		if strings.HasSuffix(strings.ToLower(sec.ID), suffix) {
			if match != nil {
				return nil
			}
			match = sec
		}
	}
	return match
}

func (idx *Index) resolveTopic(raw string) (*Topic, bool) {
	target := strings.TrimSpace(strings.ToLower(raw))
	if target == "" {
		return nil, false
	}
	if t, ok := idx.TopicsByName[target]; ok {
		return t, true
	}
	stem := strings.TrimSuffix(target, "s")
	var match *Topic
	for _, t := range idx.Topics {
		if strings.HasPrefix(t.Name, target+"-") || (stem != "" && strings.HasPrefix(t.Name, stem+"-")) {
			if match != nil {
				return nil, false
			}
			match = t
		}
	}
	return match, match != nil
}

func (idx *Index) candidatesForTopic(topic string) ([]*Section, string) {
	target := strings.TrimSpace(strings.ToLower(topic))
	if target == "" {
		return idx.Sections, ""
	}
	t, ok := idx.resolveTopic(target)
	if !ok {
		return nil, fmt.Sprintf("Unknown topic %q.\n\n%s", target, idx.formatTopicList())
	}
	return t.Sections, ""
}

type scoredSection struct {
	sec            *Section
	matchedWords   int
	headingMatches int
	freq           int
	codeOrAPI      int
}

func (idx *Index) searchRegex(pattern string, candidates []*Section) (string, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", fmt.Errorf("invalid regex pattern %q: %w", pattern, err)
	}
	var hits []scoredSection
	for _, sec := range candidates {
		freq := len(re.FindAllStringIndex(sec.Content, -1))
		hHit := 0
		if re.MatchString(sec.HeadingPath) || re.MatchString(sec.ID) {
			hHit = 1
		}
		if freq == 0 && hHit == 0 {
			continue
		}
		codeHits := len(re.FindAllStringIndex(sec.codeAPIRaw, -1))
		hits = append(hits, scoredSection{
			sec:            sec,
			matchedWords:   1,
			headingMatches: hHit,
			freq:           freq,
			codeOrAPI:      codeHits,
		})
	}
	if len(hits) == 0 {
		return fmt.Sprintf("No sections matched pattern %q.\n\n%s", pattern, idx.formatTopicList()), nil
	}
	sortScoredSections(hits)
	return formatSearchHits(hits), nil
}

func (idx *Index) searchQuery(query string, candidates []*Section) string {
	terms := tokenizeQuery(query)
	if len(terms) == 0 {
		return "No searchable terms in query.\n\n" + idx.formatTopicList()
	}
	var hits []scoredSection
	for _, sec := range candidates {
		score := scoreSectionForTerms(sec, terms)
		if score.matchedWords > 0 {
			hits = append(hits, score)
		}
	}
	if len(hits) == 0 {
		return fmt.Sprintf("No sections matched %q.\n\n%s", query, idx.formatTopicList())
	}
	sortScoredSections(hits)
	return formatSearchHits(hits)
}

func scoreSectionForTerms(sec *Section, terms []string) scoredSection {
	score := scoredSection{sec: sec}
	for _, term := range terms {
		forms := termForms(term)
		bodyFreq := countAnyForm(sec.contentLow, forms)
		headFreq := countAnyForm(sec.headingLow, forms)
		if bodyFreq == 0 && headFreq == 0 {
			continue
		}
		score.matchedWords++
		if headFreq > 0 {
			score.headingMatches++
		}
		score.freq += bodyFreq
		score.codeOrAPI += countAnyForm(sec.codeAPILow, forms)
	}
	return score
}

func sortScoredSections(hits []scoredSection) {
	sort.Slice(hits, func(i, j int) bool {
		return compareScored(hits[i], hits[j])
	})
}

func compareScored(a, b scoredSection) bool {
	if a.matchedWords != b.matchedWords {
		return a.matchedWords > b.matchedWords
	}
	if a.headingMatches != b.headingMatches {
		return a.headingMatches > b.headingMatches
	}
	if a.sec.IsTypeStub != b.sec.IsTypeStub {
		return !a.sec.IsTypeStub
	}
	if a.freq != b.freq {
		return a.freq > b.freq
	}
	if a.codeOrAPI != b.codeOrAPI {
		return a.codeOrAPI > b.codeOrAPI
	}
	return a.sec.Order < b.sec.Order
}

func formatSearchHits(hits []scoredSection) string {
	var b strings.Builder
	included := 0
	for _, h := range hits {
		block := formatSectionBlock(h.sec)
		if included >= maxSearchSections {
			break
		}
		if included > 0 && b.Len()+len(block)+2 > maxSearchChars {
			break
		}
		if included > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(block)
		included++
	}
	if included < len(hits) {
		b.WriteString("\n\nOther matching sections (call search_skill with section):\n")
		for _, h := range hits[included:] {
			fmt.Fprintf(&b, "- %s (%d chars)\n", h.sec.ID, h.sec.Size)
		}
	}
	return b.String()
}

func formatSectionBlock(sec *Section) string {
	if sec.StubVersion != "" {
		return fmt.Sprintf("[%s] (%s, %d chars)\n%s", sec.ID, sec.StubVersion, sec.Size, sec.Content)
	}
	return fmt.Sprintf("[%s] (%d chars)\n%s", sec.ID, sec.Size, sec.Content)
}

func tokenizeQuery(query string) []string {
	raw := splitWords(strings.ToLower(query))
	seen := make(map[string]bool, len(raw))
	var kept, fallback []string
	for _, w := range raw {
		if seen[w] {
			continue
		}
		seen[w] = true
		fallback = append(fallback, w)
		if !searchStopWords[w] {
			kept = append(kept, w)
		}
	}
	if len(kept) > 0 {
		return kept
	}
	return fallback
}

func splitWords(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// termForms returns normalized word stems so singular/plural and simple verb
// variants (step/steps, runs/run, share/sharing, retries/retry) match reliably.
func termForms(term string) []string {
	forms := []string{term}
	if stem := lightStem(term); stem != "" && stem != term {
		forms = append(forms, stem)
	}
	return forms
}

type stemRule struct {
	suffix  string
	replace string
	minLen  int
	exclude string
}

var stemRules = []stemRule{
	{suffix: "ies", replace: "y", minLen: 5},
	{suffix: "ing", replace: "", minLen: 6},
	{suffix: "es", replace: "", minLen: 5},
	{suffix: "s", replace: "", minLen: 4, exclude: "ss"},
	{suffix: "e", replace: "", minLen: 5},
}

func lightStem(w string) string {
	for _, r := range stemRules {
		if len(w) < r.minLen || !strings.HasSuffix(w, r.suffix) {
			continue
		}
		if r.exclude != "" && strings.HasSuffix(w, r.exclude) {
			continue
		}
		return w[:len(w)-len(r.suffix)] + r.replace
	}
	return w
}

func countAnyForm(haystack string, forms []string) int {
	best := 0
	for _, f := range forms {
		if n := countTermOccurrences(haystack, f); n > best {
			best = n
		}
	}
	return best
}

func countTermOccurrences(haystack, term string) int {
	if term == "" {
		return 0
	}
	count := 0
	offset := 0
	for {
		idx := strings.Index(haystack[offset:], term)
		if idx < 0 {
			return count
		}
		pos := offset + idx
		if isWordStart(haystack, pos) {
			count++
		}
		offset = pos + len(term)
	}
}

func isWordStart(s string, pos int) bool {
	if pos == 0 {
		return true
	}
	prev := rune(s[pos-1])
	return !unicode.IsLetter(prev) && !unicode.IsDigit(prev)
}
