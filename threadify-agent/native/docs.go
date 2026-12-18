package main

import (
	"context"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

type docsInput struct {
	Query string `json:"query,omitempty" desc:"Optional keywords or API identifiers (e.g. 'wait_for', 'ctx.failed', 'triggerStep') to search across full docs.threadify.dev page bodies (returns top 3 matching sections with source URLs). Omit both query and path to list all docs pages."`
	Path  string `json:"path,omitempty" desc:"Optional docs.threadify.dev page path to fetch in full (for example 'core-concepts/threads', 'core-concepts/ending-threads.md', or 'connectors')."`
}

type docPage struct {
	Path        string `json:"path"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	URL         string `json:"url"`
}

const (
	docsIndexTTL     = 10 * time.Minute
	maxDocSearchHits = 8
)

var (
	llmsEntryRe   = regexp.MustCompile(`^\s*-\s+\[([^\]]+)\]\((https://[^)\s]+)\)(?::\s*(.*))?$`)
	safeDocPathRe = regexp.MustCompile(`^[a-zA-Z0-9._/-]+$`)

	docsIndexCache struct {
		mu        sync.Mutex
		baseURL   string
		pages     []docPage
		expiresAt time.Time
	}
)

func fetchDocs(ctx context.Context, httpClient *http.Client, baseURL string, in docsInput) map[string]any {
	if strings.TrimSpace(in.Path) != "" {
		return fetchDocPage(ctx, httpClient, baseURL, in.Path)
	}
	return searchDocIndex(ctx, httpClient, baseURL, in.Query)
}

func fetchDocPage(ctx context.Context, httpClient *http.Client, baseURL, rawPath string) map[string]any {
	clean, ok := normalizeDocPath(rawPath, baseURL)
	if !ok {
		return map[string]any{
			"status":  "invalid_path",
			"message": "Invalid docs path. Pass a relative path from search_docs (for example 'core-concepts/threads.md').",
		}
	}
	target := baseURL + clean
	body, statusCode, reason := readGuideWithStatus(ctx, httpClient, target)
	if statusCode == http.StatusNotFound {
		return map[string]any{
			"status":    "not_found",
			"reachable": true,
			"path":      clean,
			"message":   "Documentation page not found on docs.threadify.dev. Call search_docs with a query to find valid paths.",
		}
	}
	if reason != "" {
		return docsUnavailable(target, reason)
	}
	return map[string]any{
		"status":     "ok",
		"reachable":  true,
		"path":       clean,
		"source":     target,
		"content":    body,
		"fetched_at": time.Now().UTC().Format(time.RFC3339Nano),
	}
}

func searchDocIndex(ctx context.Context, httpClient *http.Client, baseURL, query string) map[string]any {
	terms := splitDocTerms(query)
	if len(terms) > 0 {
		if sections, reason := loadDocsFullSections(ctx, httpClient, baseURL); reason == "" {
			return searchDocSections(sections, query, terms, baseURL)
		}
	}
	pages, reason := loadDocsIndex(ctx, httpClient, baseURL)
	if reason != "" {
		return docsUnavailable(baseURL+"llms.txt", reason)
	}
	if len(terms) == 0 {
		return map[string]any{
			"status":    "ok",
			"reachable": true,
			"source":    baseURL + "llms.txt",
			"count":     len(pages),
			"pages":     pages,
		}
	}
	matches := rankDocPages(pages, terms)
	if len(matches) == 0 {
		return map[string]any{
			"status":      "ok",
			"reachable":   true,
			"source":      baseURL + "llms.txt",
			"query":       query,
			"matches":     []docPage{},
			"total_pages": len(pages),
			"message":     "No docs.threadify.dev pages matched that query. Call search_docs with an empty query to list all pages.",
		}
	}
	return map[string]any{
		"status":      "ok",
		"reachable":   true,
		"source":      baseURL + "llms.txt",
		"query":       query,
		"matches":     matches,
		"total_pages": len(pages),
	}
}

func docsUnavailable(source, reason string) map[string]any {
	return map[string]any{
		"status":    "unavailable",
		"reachable": false,
		"source":    source,
		"reason":    reason,
		"message":   "Threadify documentation (docs.threadify.dev) is currently unreachable, so live docs data is not available. Rely on the loaded embedded skills and tell the user if an exact detail cannot be verified.",
	}
}

func loadDocsIndex(ctx context.Context, httpClient *http.Client, baseURL string) ([]docPage, string) {
	now := time.Now()
	docsIndexCache.mu.Lock()
	if docsIndexCache.baseURL == baseURL && len(docsIndexCache.pages) > 0 && now.Before(docsIndexCache.expiresAt) {
		cached := append([]docPage(nil), docsIndexCache.pages...)
		docsIndexCache.mu.Unlock()
		return cached, ""
	}
	docsIndexCache.mu.Unlock()

	body, _, reason := readGuideWithStatus(ctx, httpClient, baseURL+"llms.txt")
	if reason != "" {
		return nil, reason
	}
	pages := parseLLMsTxt(body, baseURL)
	if len(pages) == 0 {
		return nil, "EmptyIndex"
	}
	docsIndexCache.mu.Lock()
	docsIndexCache.baseURL = baseURL
	docsIndexCache.pages = append([]docPage(nil), pages...)
	docsIndexCache.expiresAt = now.Add(docsIndexTTL)
	docsIndexCache.mu.Unlock()
	return pages, ""
}

func parseLLMsTxt(body, baseURL string) []docPage {
	var pages []docPage
	seen := make(map[string]bool)
	for _, line := range strings.Split(body, "\n") {
		m := llmsEntryRe.FindStringSubmatch(line)
		if len(m) < 3 || !strings.HasPrefix(m[2], baseURL) {
			continue
		}
		clean, ok := normalizeDocPath(m[2], baseURL)
		if !ok || seen[clean] {
			continue
		}
		seen[clean] = true
		desc := ""
		if len(m) >= 4 {
			desc = strings.TrimSpace(m[3])
		}
		pages = append(pages, docPage{
			Path:        clean,
			Title:       strings.TrimSpace(m[1]),
			Description: desc,
			URL:         baseURL + clean,
		})
	}
	return pages
}

func normalizeDocPath(raw, baseURL string) (string, bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, baseURL)
	s = strings.TrimPrefix(s, "/")
	if !isSafeDocPath(s) {
		return "", false
	}
	if !strings.HasSuffix(s, ".md") {
		s += ".md"
	}
	if s == ".md" || strings.HasSuffix(s, "/.md") {
		return "", false
	}
	return s, true
}

func isSafeDocPath(s string) bool {
	if s == "" || strings.Contains(s, "..") || strings.Contains(s, "//") {
		return false
	}
	return safeDocPathRe.MatchString(s)
}

func splitDocTerms(query string) []string {
	parts := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	seen := make(map[string]bool, len(parts))
	var out []string
	for _, w := range parts {
		if len(w) < 2 || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	return out
}

type scoredDocPage struct {
	page  docPage
	score int
	order int
}

func rankDocPages(pages []docPage, terms []string) []docPage {
	var hits []scoredDocPage
	for i, p := range pages {
		s := scoreDocPage(p, terms)
		if s > 0 {
			hits = append(hits, scoredDocPage{page: p, score: s, order: i})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].order < hits[j].order
	})
	if len(hits) > maxDocSearchHits {
		hits = hits[:maxDocSearchHits]
	}
	out := make([]docPage, len(hits))
	for i, h := range hits {
		out[i] = h.page
	}
	return out
}

func scoreDocPage(p docPage, terms []string) int {
	titleLow := strings.ToLower(p.Title)
	pathLow := strings.ToLower(p.Path)
	descLow := strings.ToLower(p.Description)
	score := 0
	for _, t := range terms {
		matched := false
		if strings.Contains(titleLow, t) || strings.Contains(pathLow, t) {
			score += 3
			matched = true
		}
		if strings.Contains(descLow, t) {
			score++
			matched = true
		}
		if matched {
			score += 2
		}
	}
	return score
}
