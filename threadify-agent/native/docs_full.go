package main

import (
	"context"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	maxDocsFullBytes       = 2 << 20
	maxDocSectionHits      = 3
	maxDocSectionChars     = 8000
	maxDocOtherSectionHits = 5
)

type docSection struct {
	Path        string
	PageTitle   string
	Heading     string
	URL         string
	Content     string
	Order       int
	headingLow  string
	contentLow  string
	codeLow     string
}

type docSectionHit struct {
	Path      string `json:"path"`
	PageTitle string `json:"page_title"`
	Heading   string `json:"heading"`
	URL       string `json:"url"`
	Content   string `json:"content"`
}

type docSectionRef struct {
	Path    string `json:"path"`
	Heading string `json:"heading"`
	URL     string `json:"url"`
}

var docsFullCache struct {
	mu        sync.Mutex
	baseURL   string
	sections  []docSection
	expiresAt time.Time
}

func readBoundedWithStatus(ctx context.Context, httpClient *http.Client, url string, limit int64) (string, int, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", 0, "URLError"
	}
	req.Header.Set("Accept", "text/plain")
	req.Header.Set("User-Agent", "Threadify-Agent/1")
	res, err := httpClient.Do(req)
	if err != nil {
		return "", 0, "URLError"
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return "", res.StatusCode, "HTTPError"
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return "", res.StatusCode, "OSError"
	}
	if int64(len(body)) > limit {
		return "", res.StatusCode, "ValueError"
	}
	if !utf8.Valid(body) {
		return "", res.StatusCode, "UnicodeDecodeError"
	}
	return string(body), res.StatusCode, ""
}

func loadDocsFullSections(ctx context.Context, httpClient *http.Client, baseURL string) ([]docSection, string) {
	now := time.Now()
	docsFullCache.mu.Lock()
	if docsFullCache.baseURL == baseURL && len(docsFullCache.sections) > 0 && now.Before(docsFullCache.expiresAt) {
		cached := append([]docSection(nil), docsFullCache.sections...)
		docsFullCache.mu.Unlock()
		return cached, ""
	}
	docsFullCache.mu.Unlock()

	body, _, reason := readBoundedWithStatus(ctx, httpClient, baseURL+"llms-full.txt", maxDocsFullBytes)
	if reason != "" {
		return nil, reason
	}
	sections := parseLLMsFullTxt(body, baseURL)
	if len(sections) == 0 {
		return nil, "EmptyFullIndex"
	}
	docsFullCache.mu.Lock()
	docsFullCache.baseURL = baseURL
	docsFullCache.sections = append([]docSection(nil), sections...)
	docsFullCache.expiresAt = now.Add(docsIndexTTL)
	docsFullCache.mu.Unlock()
	return sections, ""
}

type llmsFullParser struct {
	baseURL   string
	pageTitle string
	pagePath  string
	pageURL   string
	heading   string
	inFence   bool
	fenceCh   byte
	curLines  []string
	sections  []docSection
}

func parseLLMsFullTxt(body, baseURL string) []docSection {
	norm := strings.ReplaceAll(body, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	p := &llmsFullParser{baseURL: baseURL}

	for i := 0; i < len(lines); i++ {
		if !p.inFence && i+1 < len(lines) && p.tryStartPage(lines[i], lines[i+1]) {
			i++
			continue
		}
		p.feedLine(lines[i])
	}
	p.flush()
	return p.sections
}

func (p *llmsFullParser) tryStartPage(titleLine, sourceLine string) bool {
	if !strings.HasPrefix(titleLine, "# ") || !strings.HasPrefix(sourceLine, "Source: ") {
		return false
	}
	p.flush()
	p.pagePath = ""
	rawURL := strings.TrimSpace(strings.TrimPrefix(sourceLine, "Source: "))
	if !strings.HasPrefix(rawURL, p.baseURL) {
		return true
	}
	clean, ok := normalizeDocPath(rawURL, p.baseURL)
	if !ok {
		return true
	}
	p.pageTitle = strings.TrimSpace(strings.TrimPrefix(titleLine, "# "))
	p.pagePath = clean
	p.pageURL = rawURL
	p.heading = p.pageTitle
	p.curLines = []string{titleLine}
	return true
}

func (p *llmsFullParser) feedLine(line string) {
	if p.pagePath == "" {
		return
	}
	if updateDocFence(line, &p.inFence, &p.fenceCh) {
		p.curLines = append(p.curLines, line)
		return
	}
	if !p.inFence {
		if title, ok := parseDocSubHeading(line); ok {
			p.flush()
			p.heading = title
			p.curLines = []string{line}
			return
		}
	}
	p.curLines = append(p.curLines, line)
}

func (p *llmsFullParser) flush() {
	if p.pagePath == "" || len(p.curLines) == 0 {
		return
	}
	content := strings.TrimSpace(strings.Join(p.curLines, "\n"))
	p.curLines = nil
	if content == "" {
		return
	}
	p.sections = append(p.sections, docSection{
		Path:       p.pagePath,
		PageTitle:  p.pageTitle,
		Heading:    p.heading,
		URL:        p.pageURL,
		Content:    content,
		Order:      len(p.sections),
		headingLow: strings.ToLower(p.pageTitle + " " + p.pagePath + " " + p.heading),
		contentLow: strings.ToLower(content),
		codeLow:    strings.ToLower(extractDocCodeText(content)),
	})
}

func updateDocFence(line string, inFence *bool, fenceCh *byte) bool {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) < 3 {
		return false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return false
	}
	if trimmed[1] != ch || trimmed[2] != ch {
		return false
	}
	if !*inFence {
		*inFence = true
		*fenceCh = ch
		return true
	}
	if ch == *fenceCh {
		*inFence = false
		*fenceCh = 0
		return true
	}
	return false
}

func parseDocSubHeading(line string) (string, bool) {
	if !strings.HasPrefix(line, "##") {
		return "", false
	}
	level := 0
	for level < len(line) && line[level] == '#' {
		level++
	}
	if level < 2 || level > 4 || len(line) <= level || line[level] != ' ' {
		return "", false
	}
	title := strings.TrimSpace(line[level+1:])
	if title == "" {
		return "", false
	}
	return title, true
}

func extractDocCodeText(content string) string {
	var b strings.Builder
	inFence := false
	var fenceCh byte
	for _, line := range strings.Split(content, "\n") {
		if updateDocFence(line, &inFence, &fenceCh) {
			continue
		}
		if inFence {
			b.WriteString(line)
			b.WriteByte('\n')
			continue
		}
		appendInlineBackticks(&b, line)
	}
	return b.String()
}

func appendInlineBackticks(b *strings.Builder, line string) {
	rest := line
	for {
		start := strings.IndexByte(rest, '`')
		if start < 0 {
			return
		}
		rest = rest[start+1:]
		end := strings.IndexByte(rest, '`')
		if end < 0 {
			return
		}
		b.WriteString(rest[:end])
		b.WriteByte(' ')
		rest = rest[end+1:]
	}
}

type scoredDocSection struct {
	sec            docSection
	matchedWords   int
	headingMatches int
	codeMatches    int
	freq           int
}

func searchDocSections(sections []docSection, query string, terms []string, baseURL string) map[string]any {
	rawTerms := splitRawDocTerms(query)
	var scored []scoredDocSection
	for _, sec := range sections {
		if s := scoreDocSection(sec, terms, rawTerms); s.matchedWords > 0 {
			scored = append(scored, s)
		}
	}
	if len(scored) == 0 {
		return map[string]any{
			"status":         "ok",
			"reachable":      true,
			"search_mode":    "sections",
			"source":         baseURL + "llms-full.txt",
			"query":          query,
			"matches":        []docSectionHit{},
			"total_sections": len(sections),
			"message":        "No docs.threadify.dev sections matched that query. Call search_docs with an empty query to list all pages.",
		}
	}
	sort.Slice(scored, func(i, j int) bool {
		return compareScoredDocSections(scored[i], scored[j])
	})
	hits, others := packDocSectionHits(scored)
	res := map[string]any{
		"status":         "ok",
		"reachable":      true,
		"search_mode":    "sections",
		"source":         baseURL + "llms-full.txt",
		"query":          query,
		"matches":        hits,
		"total_sections": len(sections),
	}
	if len(others) > 0 {
		res["other_matches"] = others
	}
	return res
}

func splitRawDocTerms(query string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, tok := range strings.Fields(strings.ToLower(query)) {
		clean := strings.Trim(tok, "`\"'(),;:!?")
		if len(clean) < 2 || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	return out
}

func scoreDocSection(sec docSection, terms, rawTerms []string) scoredDocSection {
	s := scoredDocSection{sec: sec}
	for _, t := range terms {
		bodyCount := strings.Count(sec.contentLow, t)
		headCount := strings.Count(sec.headingLow, t)
		if bodyCount == 0 && headCount == 0 {
			continue
		}
		s.matchedWords++
		if headCount > 0 {
			s.headingMatches++
		}
		s.codeMatches += strings.Count(sec.codeLow, t)
		s.freq += bodyCount + headCount
	}
	// Boost exact dotted/underscored API identifiers (e.g. ctx.failed, wait_for, triggerStep).
	for _, rt := range rawTerms {
		if strings.ContainsAny(rt, "._") && strings.Contains(sec.contentLow, rt) {
			s.codeMatches += 3
			s.freq += 2
		}
	}
	return s
}

func compareScoredDocSections(a, b scoredDocSection) bool {
	if a.matchedWords != b.matchedWords {
		return a.matchedWords > b.matchedWords
	}
	if a.headingMatches != b.headingMatches {
		return a.headingMatches > b.headingMatches
	}
	if a.codeMatches != b.codeMatches {
		return a.codeMatches > b.codeMatches
	}
	if a.freq != b.freq {
		return a.freq > b.freq
	}
	return a.sec.Order < b.sec.Order
}

func packDocSectionHits(scored []scoredDocSection) ([]docSectionHit, []docSectionRef) {
	var hits []docSectionHit
	totalChars := 0
	for _, s := range scored {
		if len(hits) >= maxDocSectionHits {
			break
		}
		content := s.sec.Content
		if len(hits) == 0 && len(content) > maxDocSectionChars {
			content = content[:maxDocSectionChars] + "\n... [truncated; fetch full page with search_docs(path=...)]"
		} else if len(hits) > 0 && totalChars+len(content) > maxDocSectionChars {
			break
		}
		hits = append(hits, docSectionHit{
			Path:      s.sec.Path,
			PageTitle: s.sec.PageTitle,
			Heading:   s.sec.Heading,
			URL:       s.sec.URL,
			Content:   content,
		})
		totalChars += len(content)
	}
	var others []docSectionRef
	for _, s := range scored[len(hits):] {
		if len(others) >= maxDocOtherSectionHits {
			break
		}
		others = append(others, docSectionRef{
			Path:    s.sec.Path,
			Heading: s.sec.Heading,
			URL:     s.sec.URL,
		})
	}
	return hits, others
}
