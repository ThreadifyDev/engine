package service

// Generating a rulebook from threads. A cohort of finished threads is mapped
// into the paths they took; each path is scored as most likely right, most
// likely wrong or unsure; and a draft rulebook is written from the paths the
// user accepts as right, containing only rules that every right thread obeys.
// It's all deterministic statistics, and nothing here saves or publishes:
// the dashboard saves a draft through the normal sync endpoint.

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/rulebook"
)

// Path scores.
const (
	PathScoreRight  = "right"
	PathScoreWrong  = "wrong"
	PathScoreUnsure = "unsure"
)

// GenerateThresholds tunes path scoring. Zero values take the defaults.
type GenerateThresholds struct {
	// MinThreads is the fewest finished threads worth mapping (default 20).
	MinThreads int `json:"minThreads,omitempty"`
	// MinPathThreads is the fewest threads a path needs to be scored right (default 3).
	MinPathThreads int `json:"minPathThreads,omitempty"`
	// CommonShare: a path taken by at least this share of threads is common (default 0.10).
	CommonShare float64 `json:"commonShare,omitempty"`
	// RareShare: a path taken by less than this share is rare (default 0.05).
	RareShare float64 `json:"rareShare,omitempty"`
	// CleanRate: share of a path's threads that must finish cleanly for it to be right (default 0.9).
	CleanRate float64 `json:"cleanRate,omitempty"`
	// FailingRate: share of a path's threads that fail before the path counts as failing (default 0.5).
	FailingRate float64 `json:"failingRate,omitempty"`
	// HeavyRetries: average retries per thread that counts as heavy (default 2).
	HeavyRetries float64 `json:"heavyRetries,omitempty"`
}

func (t GenerateThresholds) withDefaults() GenerateThresholds {
	if t.MinThreads <= 0 {
		t.MinThreads = 20
	}
	if t.MinPathThreads <= 0 {
		t.MinPathThreads = 3
	}
	if t.CommonShare <= 0 {
		t.CommonShare = 0.10
	}
	if t.RareShare <= 0 {
		t.RareShare = 0.05
	}
	if t.CleanRate <= 0 {
		t.CleanRate = 0.9
	}
	if t.FailingRate <= 0 {
		t.FailingRate = 0.5
	}
	if t.HeavyRetries <= 0 {
		t.HeavyRetries = 2
	}
	return t
}

// GeneratePathsRequest is what the rulebookPaths GraphQL query asks for.
type GeneratePathsRequest struct {
	Selectors  postgres.BacktestThreadSelector `json:"selectors"`
	Thresholds GenerateThresholds              `json:"thresholds"`
}

// GeneratedPath is one distinct route threads took through the process.
type GeneratedPath struct {
	ID    string   `json:"id"`
	Steps []string `json:"steps"`
	// Threads is how many finished threads took this path; Share is that over the cohort.
	Threads int     `json:"threads"`
	Share   float64 `json:"share"`
	// Clean threads completed with no step left failed.
	Clean int `json:"clean"`
	// Failing threads failed, were cancelled, or left a step failed.
	Failing         int      `json:"failing"`
	AvgRetries      float64  `json:"avgRetries"`
	EndsOnUsualStep bool     `json:"endsOnUsualStep"`
	BreaksLive      *int     `json:"breaksLive,omitempty"`
	Score           string   `json:"score"`
	Reasons         []string `json:"reasons"`
	Examples        []string `json:"examples"`
}

// CohortStep is how often a step appears across the cohort.
type CohortStep struct {
	Name    string  `json:"name"`
	Threads int     `json:"threads"`
	Share   float64 `json:"share"`
}

// GeneratePathsResponse is what the rulebookPaths GraphQL query returns.
type GeneratePathsResponse struct {
	ThreadsMatched  int                `json:"threadsMatched"`
	ThreadsFinished int                `json:"threadsFinished"`
	ThreadsActive   int                `json:"threadsActive"`
	UsualEnd        string             `json:"usualEnd,omitempty"`
	Steps           []CohortStep       `json:"steps"`
	Paths           []GeneratedPath    `json:"paths"`
	Rulebooks       []string           `json:"rulebooks,omitempty"`
	Processes       [][]string         `json:"processes,omitempty"`
	LiveVersion     *int               `json:"liveVersion,omitempty"`
	Warnings        []string           `json:"warnings,omitempty"`
	Thresholds      GenerateThresholds `json:"thresholds"`
}

// GenerateDraftRequest is what the rulebookDraft GraphQL query asks for.
type GenerateDraftRequest struct {
	Name       string                          `json:"name"`
	Selectors  postgres.BacktestThreadSelector `json:"selectors"`
	Thresholds GenerateThresholds              `json:"thresholds"`
	// Decisions settles or overrides path scores: path ID -> "right" | "wrong".
	Decisions map[string]string `json:"decisions"`
	// PrivateKeys are context fields whose values must never appear in the draft.
	PrivateKeys []string `json:"privateKeys,omitempty"`
}

// DraftRule describes one generated rule in plain words.
type DraftRule struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Kind        string `json:"kind"`
	Step        string `json:"step,omitempty"`
	Trigger     string `json:"trigger"`
	Evidence    string `json:"evidence"`
}

// DraftSuggestion is something the threads show that the draft can't check yet.
type DraftSuggestion struct {
	Text string `json:"text"`
	Soon bool   `json:"soon"`
}

// DraftBasis records what the draft was built from.
type DraftBasis struct {
	Threads      int `json:"threads"`
	RightPaths   int `json:"rightPaths"`
	RightThreads int `json:"rightThreads"`
	WrongPaths   int `json:"wrongPaths"`
}

// GenerateDraftResponse is what the rulebookDraft GraphQL query returns.
type GenerateDraftResponse struct {
	Name        string                    `json:"name"`
	Source      string                    `json:"source"`
	Compiled    string                    `json:"compiled"`
	Rules       []DraftRule               `json:"rules"`
	Suggestions []DraftSuggestion         `json:"suggestions"`
	BasedOn     DraftBasis                `json:"basedOn"`
	Exists      bool                      `json:"exists"`
	Backtest    *BacktestRulebookResponse `json:"backtest,omitempty"`
}

var generatedNameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

// Context fields whose values look personal or secret are only ever checked for presence.
var sensitiveKeyRe = regexp.MustCompile(`(?i)(email|phone|name|address|card|token|secret|password|ssn|birth|dob|iban|account|postcode|zip|ip)`)

// ---------- Mapping and scoring ----------

type threadRun struct {
	data    postgres.BacktestThreadData
	path    []string
	clean   bool
	failing bool
	retries int
	breaks  bool
}

type cohortPath struct {
	GeneratedPath
	runs []*threadRun
}

type cohort struct {
	resp  GeneratePathsResponse
	paths []*cohortPath
	items []postgres.BacktestThreadData
}

func finishedStatus(s domain.ThreadStatus) bool {
	switch s {
	case domain.ThreadStatusCompleted, domain.ThreadStatusFailed, domain.ThreadStatusCancelled, domain.ThreadStatusClosed:
		return true
	}
	return false
}

func newThreadRun(item postgres.BacktestThreadData) *threadRun {
	run := &threadRun{data: item}
	latest := map[string]string{}
	for _, st := range item.Steps {
		if len(run.path) == 0 || run.path[len(run.path)-1] != st.Name {
			run.path = append(run.path, st.Name)
		}
		latest[st.Name] = st.Status
	}
	for _, st := range latestRetries(item.Steps) {
		run.retries += st
	}
	stepFailed := false
	for _, status := range latest {
		if strings.EqualFold(status, "failed") {
			stepFailed = true
		}
	}
	status := item.Thread.Status
	run.failing = status == domain.ThreadStatusFailed || status == domain.ThreadStatusCancelled || stepFailed
	run.clean = status == domain.ThreadStatusCompleted && !stepFailed
	return run
}

// latestRetries is each step's retry count as of its last record.
func latestRetries(steps []rulebook.Step) map[string]int {
	out := map[string]int{}
	for _, st := range steps {
		out[st.Name] = st.Retries
	}
	return out
}

func pathID(steps []string) string {
	sum := sha1.Sum([]byte(strings.Join(steps, "\x00")))
	return hex.EncodeToString(sum[:])[:10]
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

func percent(f float64) string {
	p := f * 100
	if p > 0 && p < 1 {
		return "under 1%"
	}
	return fmt.Sprintf("%.0f%%", math.Round(p))
}

// mapCohort groups finished threads by path and scores each path.
func mapCohort(items []postgres.BacktestThreadData, th GenerateThresholds, live *rulebook.Bundle, liveVersion *int, privateKeys []string) cohort {
	ctx := context.Background()
	out := cohort{resp: GeneratePathsResponse{ThreadsMatched: len(items), Thresholds: th, LiveVersion: liveVersion}}
	var runs []*threadRun
	contracts := map[string]bool{}
	for _, item := range items {
		if item.Thread == nil {
			continue
		}
		if !finishedStatus(item.Thread.Status) {
			out.resp.ThreadsActive++
			continue
		}
		if len(item.Steps) == 0 {
			continue
		}
		run := newThreadRun(item)
		if live != nil {
			if v, err := replayThread(ctx, live, item, privateKeys); err == nil && len(v) > 0 {
				run.breaks = true
			}
		}
		runs = append(runs, run)
		if item.Thread.ContractName != "" {
			contracts[item.Thread.ContractName] = true
		}
	}
	out.resp.ThreadsFinished = len(runs)
	for name := range contracts {
		out.resp.Rulebooks = append(out.resp.Rulebooks, name)
	}
	sort.Strings(out.resp.Rulebooks)
	if len(runs) == 0 {
		out.resp.Steps, out.resp.Paths = []CohortStep{}, []GeneratedPath{}
		return out
	}
	total := float64(len(runs))

	// The usual end is the most common last step among clean threads.
	ends := map[string]int{}
	for _, r := range runs {
		if r.clean {
			ends[r.path[len(r.path)-1]]++
		}
	}
	out.resp.UsualEnd = topKey(ends)

	stepThreads := map[string]int{}
	byPath := map[string]*cohortPath{}
	var order []string
	for _, r := range runs {
		seen := map[string]bool{}
		for _, s := range r.path {
			if !seen[s] {
				seen[s] = true
				stepThreads[s]++
			}
		}
		id := pathID(r.path)
		p := byPath[id]
		if p == nil {
			p = &cohortPath{GeneratedPath: GeneratedPath{ID: id, Steps: r.path}}
			byPath[id] = p
			order = append(order, id)
		}
		p.runs = append(p.runs, r)
	}
	for name, n := range stepThreads {
		out.resp.Steps = append(out.resp.Steps, CohortStep{Name: name, Threads: n, Share: float64(n) / total})
	}
	sort.Slice(out.resp.Steps, func(i, j int) bool {
		a, b := out.resp.Steps[i], out.resp.Steps[j]
		if a.Threads != b.Threads {
			return a.Threads > b.Threads
		}
		return a.Name < b.Name
	})

	for _, id := range order {
		p := byPath[id]
		scorePath(p, total, out.resp.UsualEnd, th, live != nil)
		out.paths = append(out.paths, p)
	}
	sort.SliceStable(out.paths, func(i, j int) bool {
		if out.paths[i].Threads != out.paths[j].Threads {
			return out.paths[i].Threads > out.paths[j].Threads
		}
		return out.paths[i].ID < out.paths[j].ID
	})
	out.resp.Paths = make([]GeneratedPath, len(out.paths))
	for i, p := range out.paths {
		out.resp.Paths[i] = p.GeneratedPath
	}

	if len(out.resp.Rulebooks) > 1 {
		out.resp.Warnings = append(out.resp.Warnings, fmt.Sprintf(
			"These threads follow %d rulebooks (%s). Filter by one rulebook so the draft covers a single process.",
			len(out.resp.Rulebooks), strings.Join(out.resp.Rulebooks, ", ")))
	}
	if groups := stepGroups(runs); len(groups) > 1 {
		out.resp.Processes = groups
		out.resp.Warnings = append(out.resp.Warnings, fmt.Sprintf(
			"These threads look like %d separate processes that share no steps. Narrow the selection, for example by rulebook, step or tag, so the draft covers one of them.",
			len(groups)))
	}
	return out
}

func topKey(counts map[string]int) string {
	best, bestN := "", 0
	for k, n := range counts {
		if n > bestN || (n == bestN && k < best) {
			best, bestN = k, n
		}
	}
	return best
}

func scorePath(p *cohortPath, total float64, usualEnd string, th GenerateThresholds, checkedLive bool) {
	n := len(p.runs)
	p.Threads = n
	p.Share = float64(n) / total
	retries, breaks := 0, 0
	for _, r := range p.runs {
		if r.clean {
			p.Clean++
		}
		if r.failing {
			p.Failing++
		}
		retries += r.retries
		if r.breaks {
			breaks++
		}
		if len(p.Examples) < 3 {
			p.Examples = append(p.Examples, r.data.Thread.ID)
		}
	}
	p.AvgRetries = float64(retries) / float64(n)
	last := p.Steps[len(p.Steps)-1]
	p.EndsOnUsualStep = usualEnd == "" || last == usualEnd
	if checkedLive {
		b := breaks
		p.BreaksLive = &b
	}

	cleanRate := float64(p.Clean) / float64(n)
	failRate := float64(p.Failing) / float64(n)
	common := p.Share >= th.CommonShare
	rare := p.Share < th.RareShare
	clean := cleanRate >= th.CleanRate
	failing := failRate >= th.FailingRate
	heavy := p.AvgRetries >= th.HeavyRetries
	breaksLive := checkedLive && float64(breaks)/float64(n) >= th.FailingRate
	enough := n >= th.MinPathThreads

	var reasons []string
	if rare {
		reasons = append(reasons, fmt.Sprintf("Rare: %s (%s of the cohort)", plural(n, "thread", "threads"), percent(p.Share)))
	} else {
		reasons = append(reasons, fmt.Sprintf("Taken by %s (%s of the cohort)", plural(n, "thread", "threads"), percent(p.Share)))
	}
	switch {
	case p.Clean == n:
		reasons = append(reasons, "Every thread completed with no failed step")
	case failing:
		reasons = append(reasons, fmt.Sprintf("%d of %d failed, were cancelled or left a step failed", p.Failing, n))
	default:
		reasons = append(reasons, fmt.Sprintf("%d of %d completed cleanly", p.Clean, n))
	}
	if !p.EndsOnUsualStep {
		reasons = append(reasons, fmt.Sprintf("Ends on %s; most completed threads end on %s", last, usualEnd))
	}
	if heavy {
		reasons = append(reasons, fmt.Sprintf("Averages %.1f retries per thread", p.AvgRetries))
	}
	if breaksLive {
		reasons = append(reasons, fmt.Sprintf("Breaks the live rulebook on %d of %d threads", breaks, n))
	}

	switch {
	case common && clean && p.EndsOnUsualStep && !heavy && !breaksLive && enough:
		p.Score = PathScoreRight
	case rare && (failing || !p.EndsOnUsualStep || heavy || breaksLive),
		enough && failRate >= 0.9:
		p.Score = PathScoreWrong
	default:
		p.Score = PathScoreUnsure
		if !enough && !rare {
			reasons = append(reasons, fmt.Sprintf("Only %s: too few to judge", plural(n, "thread", "threads")))
		} else if !common && !rare {
			reasons = append(reasons, "Neither common nor rare")
		}
	}
	p.Reasons = reasons
}

// stepGroups splits steps into groups that never share a thread; more than one
// group means the cohort mixes processes.
func stepGroups(runs []*threadRun) [][]string {
	parent := map[string]string{}
	var find func(string) string
	find = func(s string) string {
		if parent[s] != s {
			parent[s] = find(parent[s])
		}
		return parent[s]
	}
	count := map[string]int{}
	for _, r := range runs {
		for _, s := range r.path {
			if _, ok := parent[s]; !ok {
				parent[s] = s
			}
			count[s]++
		}
		for _, s := range r.path[1:] {
			a, b := find(r.path[0]), find(s)
			if a != b {
				parent[a] = b
			}
		}
	}
	groups := map[string][]string{}
	for s := range parent {
		root := find(s)
		groups[root] = append(groups[root], s)
	}
	if len(groups) < 2 {
		return nil
	}
	var out [][]string
	for _, g := range groups {
		sort.Slice(g, func(i, j int) bool {
			if count[g[i]] != count[g[j]] {
				return count[g[i]] > count[g[j]]
			}
			return g[i] < g[j]
		})
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return count[out[i][0]] > count[out[j][0]] })
	return out
}

func (s *RulebookAPIService) loadCohort(ctx context.Context, companyID string, sel postgres.BacktestThreadSelector, th GenerateThresholds, privateKeys []string) (cohort, int, any) {
	if s.backtest == nil {
		return cohort{}, 503, map[string]string{"message": "Thread history is not available on this engine"}
	}
	scope := postgres.TeamScopeFromContext(ctx)
	if sel.Contract != "" && !scope.All && s.store != nil {
		if c, cErr := s.store.GetByNameAndCompany(ctx, sel.Contract, companyID); cErr == nil && c != nil && !scope.AllowsTeam(c.TeamID) {
			return cohort{}, 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
		}
	}
	if sel.Limit <= 0 {
		sel.Limit = 500
	}
	items, err := s.backtest.QueryThreads(ctx, companyID, sel)
	if err != nil {
		s.logger.Error("generate: thread query failed", zap.Error(err))
		return cohort{}, 500, map[string]string{"message": "Failed to load threads"}
	}
	// Paths that break the live rulebook count against them, when there is one.
	var live *rulebook.Bundle
	var liveVersion *int
	if sel.Contract != "" && s.codeRulebooks != nil {
		if v, b, err := s.codeRulebooks.ResolveBundle(ctx, sel.Contract, 0, companyID, nil); err == nil {
			live, liveVersion = b, &v
		}
	}
	c := mapCohort(items, th, live, liveVersion, privateKeys)
	c.items = items
	if c.resp.ThreadsFinished < th.MinThreads {
		return c, 422, map[string]any{
			"message": fmt.Sprintf("Found %s that finished; at least %d are needed to judge paths. Widen the selection or lower the minimum.",
				plural(c.resp.ThreadsFinished, "thread", "threads"), th.MinThreads),
			"threadsMatched":  c.resp.ThreadsMatched,
			"threadsFinished": c.resp.ThreadsFinished,
			"threadsActive":   c.resp.ThreadsActive,
		}
	}
	return c, 0, nil
}

// GeneratePaths maps and scores the paths a cohort of threads took.
func (s *RulebookAPIService) GeneratePaths(ctx context.Context, companyID string, req GeneratePathsRequest) (int, any) {
	th := req.Thresholds.withDefaults()
	c, code, errResp := s.loadCohort(ctx, companyID, req.Selectors, th, nil)
	if code != 0 {
		return code, errResp
	}
	return 200, c.resp
}

// ---------- Drafting ----------

// GenerateDraft writes a rulebook from the right paths and backtests it on the same threads.
func (s *RulebookAPIService) GenerateDraft(ctx context.Context, companyID string, req GenerateDraftRequest) (int, any) {
	name := strings.TrimSpace(req.Name)
	if !generatedNameRe.MatchString(name) {
		return 400, map[string]string{"message": "Name the rulebook with lowercase letters, numbers, - or _, starting with a letter"}
	}
	for id, d := range req.Decisions {
		if d != PathScoreRight && d != PathScoreWrong {
			return 400, map[string]string{"message": fmt.Sprintf("Decision for path %s must be right or wrong", id)}
		}
	}
	th := req.Thresholds.withDefaults()
	c, code, errResp := s.loadCohort(ctx, companyID, req.Selectors, th, req.PrivateKeys)
	if code != 0 {
		return code, errResp
	}

	var right []*cohortPath
	var undecided []string
	wrong := 0
	for _, p := range c.paths {
		score := p.Score
		if d, ok := req.Decisions[p.ID]; ok {
			score = d
		}
		switch score {
		case PathScoreRight:
			right = append(right, p)
		case PathScoreWrong:
			wrong++
		default:
			undecided = append(undecided, p.ID)
		}
	}
	if len(undecided) > 0 {
		return 409, map[string]any{
			"message":   fmt.Sprintf("Decide %s first: is each one right or wrong?", plural(len(undecided), "unsure path", "unsure paths")),
			"undecided": undecided,
		}
	}
	if len(right) == 0 {
		return 422, map[string]string{"message": "Mark at least one path as right; the draft is built from right paths"}
	}

	private := map[string]bool{}
	for _, k := range req.PrivateKeys {
		private[k] = true
	}
	d := draftRulebook(name, right, th, private)
	d.BasedOn.Threads = c.resp.ThreadsFinished
	d.BasedOn.WrongPaths = wrong

	if _, err := rulebook.Compile(d.Compiled, rulebook.DefaultLimits); err != nil {
		s.logger.Error("generated rulebook doesn't compile", zap.String("name", name), zap.Error(err))
		return 500, map[string]string{"message": "The generated rulebook didn't compile; please report this"}
	}
	var existing *domain.Contract
	if ex, err := s.store.GetByNameAndCompany(ctx, name, companyID); err == nil && ex != nil {
		d.Exists = true
		existing = ex
	}
	status, bt := s.backtestRulebookWithThreads(ctx, companyID, BacktestRulebookRequest{
		Compiled:    d.Compiled,
		Source:      d.Source,
		PrivateKeys: req.PrivateKeys,
		Selectors:   req.Selectors,
	}, c.items, existing)
	if status == 200 {
		if resp, ok := bt.(BacktestRulebookResponse); ok {
			d.Backtest = &resp
		}
	} else {
		s.logger.Warn("generated rulebook backtest failed", zap.Int("status", status))
	}
	return 200, d
}

// stepFacts collects what the right threads show about one step.
type stepFacts struct {
	name        string
	threads     int // right threads containing the step
	occurrences []rulebook.Step
	firstIndex  float64
	// before[a] counts right threads where a came before this step's first
	// occurrence; succeeded[a] counts those where a had succeeded by then.
	before    map[string]int
	succeeded map[string]int
}

func draftRulebook(name string, right []*cohortPath, th GenerateThresholds, private map[string]bool) GenerateDraftResponse {
	var runs []*threadRun
	for _, p := range right {
		runs = append(runs, p.runs...)
	}
	facts := map[string]*stepFacts{}
	firsts := map[string]int{}
	var completed []*threadRun
	for _, r := range runs {
		steps := r.data.Steps
		firsts[steps[0].Name]++
		if r.data.Thread.Status == domain.ThreadStatusCompleted {
			completed = append(completed, r)
		}
		firstAt := map[string]int{}
		for i, st := range steps {
			if _, ok := firstAt[st.Name]; !ok {
				firstAt[st.Name] = i
			}
		}
		for stepName, idx := range firstAt {
			f := facts[stepName]
			if f == nil {
				f = &stepFacts{name: stepName, before: map[string]int{}, succeeded: map[string]int{}}
				facts[stepName] = f
			}
			f.threads++
			f.firstIndex += float64(idx)
			latest := map[string]string{}
			for _, st := range steps[:idx] {
				latest[st.Name] = st.Status
			}
			for a, status := range latest {
				if a == stepName {
					continue
				}
				f.before[a]++
				if strings.EqualFold(status, "success") || strings.EqualFold(status, "completed") {
					f.succeeded[a]++
				}
			}
		}
		for _, st := range steps {
			facts[st.Name].occurrences = append(facts[st.Name].occurrences, st)
		}
	}
	var names []string
	for n, f := range facts {
		f.firstIndex /= float64(f.threads)
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := facts[names[i]], facts[names[j]]
		if a.firstIndex != b.firstIndex {
			return a.firstIndex < b.firstIndex
		}
		return a.name < b.name
	})

	g := &codeGen{}
	var rules []DraftRule
	var suggestions []DraftSuggestion
	evidence := func(n int, what string) string {
		return strings.TrimSpace(fmt.Sprintf("True in all %s %s", plural(n, "right thread", "right threads"), what))
	}

	// Where threads start.
	starts := sortedKeys(firsts, names)
	if len(starts) > 0 {
		r := DraftRule{
			Name:        "Starts with " + orList(starts),
			Description: "Threads start with " + orList(starts) + ".",
			Kind:        "start", Trigger: "$thread.*",
			Evidence: evidence(len(runs), ""),
		}
		g.rule(r.Name, r.Description, `on: "$thread.*"`, "{ thread, violate }", []string{
			"const first = thread.steps[0]?.name;",
			fmt.Sprintf("if (first !== undefined && !%s.includes(first)) {", jsArray(starts)),
			fmt.Sprintf("  violate(%s + first);", jsString("Threads start with "+orList(starts)+", not ")),
			"}",
		})
		rules = append(rules, r)
	}

	// Per step: what must come first, who runs it, and the details it carries.
	for _, b := range names {
		f := facts[b]
		if f.threads < th.MinPathThreads {
			continue
		}
		var preds []string
		for _, a := range names {
			if a != b && f.before[a] == f.threads {
				preds = append(preds, a)
			}
		}
		preds = reducePreds(preds, facts)
		if len(preds) > 0 {
			var lines []string
			var descs []string
			for _, a := range preds {
				if f.succeeded[a] == f.threads {
					lines = append(lines, fmt.Sprintf("if (!thread.succeeded(%s)) {", jsString(a)),
						fmt.Sprintf("  return violate(%s);", jsString(a+" must succeed before "+b)), "}")
					descs = append(descs, a+" has succeeded")
				} else {
					lines = append(lines, fmt.Sprintf("if (!thread.has(%s)) {", jsString(a)),
						fmt.Sprintf("  return violate(%s);", jsString(a+" must happen before "+b)), "}")
					descs = append(descs, a+" has happened")
				}
			}
			r := DraftRule{
				Name:        b + " after " + andList(preds),
				Description: "When " + b + " lands, " + andList(descs) + ".",
				Kind:        "order", Step: b, Trigger: "on",
				Evidence: evidence(f.threads, "with "+b),
			}
			g.rule(r.Name, r.Description, "on: "+jsString(b), "{ thread, violate }", lines)
			rules = append(rules, r)
			tRules, tSuggestions := appendTimingRules(g, b, preds, runs)
			rules = append(rules, tRules...)
			suggestions = append(suggestions, tSuggestions...)
		}

		if len(f.occurrences) >= 5 {
			if actor := singleActor(f.occurrences); actor != "" {
				r := DraftRule{
					Name:        b + " is run by " + actor,
					Description: "Only " + actor + " runs " + b + ".",
					Kind:        "owner", Step: b, Trigger: "on",
					Evidence: fmt.Sprintf("True in all %s of %s", plural(len(f.occurrences), "run", "runs"), b),
				}
				g.rule(r.Name, r.Description, "on: "+jsString(b), "{ step, violate }", []string{
					fmt.Sprintf("if (step.actor !== %s) {", jsString(actor)),
					fmt.Sprintf("  violate(%s + step.actor);", jsString(b+" must be run by "+actor+", not ")),
					"}",
				})
				rules = append(rules, r)
			}
			if lines, desc := detailChecks(b, f.occurrences, private); len(lines) > 0 {
				r := DraftRule{
					Name:        b + " details",
					Description: desc,
					Kind:        "details", Step: b, Trigger: "on",
					Evidence: fmt.Sprintf("True in all %s of %s", plural(len(f.occurrences), "run", "runs"), b),
				}
				g.rule(r.Name, r.Description, "on: "+jsString(b), "{ step, violate }", lines)
				rules = append(rules, r)
			}
		}
	}

	// How completed threads finish.
	if len(completed) >= th.MinPathThreads {
		inAll := map[string]int{}
		lasts := map[string]int{}
		for _, r := range completed {
			seen := map[string]bool{}
			for _, st := range r.data.Steps {
				if !seen[st.Name] {
					seen[st.Name] = true
					inAll[st.Name]++
				}
			}
			lasts[r.data.Steps[len(r.data.Steps)-1].Name]++
		}
		var required []string
		for _, n := range names {
			if inAll[n] == len(completed) {
				required = append(required, n)
			}
		}
		if len(required) > 0 {
			r := DraftRule{
				Name:        "Completed threads include " + andList(required),
				Description: "A completed thread has " + andList(required) + ".",
				Kind:        "required", Trigger: "$thread.completed",
				Evidence: evidence(len(completed), "that completed"),
			}
			g.rule(r.Name, r.Description, `on: "$thread.completed"`, "{ thread, violate }", []string{
				fmt.Sprintf("const missing = %s.filter((name) => !thread.has(name));", jsArray(required)),
				"if (missing.length > 0) {",
				fmt.Sprintf(`  violate(%s + missing.join(", "));`, jsString("Completed without ")),
				"}",
			})
			rules = append(rules, r)
		}
		ends := sortedKeys(lasts, names)
		r := DraftRule{
			Name:        "Completed threads end on " + orList(ends),
			Description: "A completed thread's last step is " + orList(ends) + ".",
			Kind:        "end", Trigger: "$thread.completed",
			Evidence: evidence(len(completed), "that completed"),
		}
		g.rule(r.Name, r.Description, `on: "$thread.completed"`, "{ thread, violate }", []string{
			"const last = thread.steps[thread.steps.length - 1]?.name;",
			fmt.Sprintf("if (last !== undefined && !%s.includes(last)) {", jsArray(ends)),
			fmt.Sprintf("  violate(%s + last);", jsString("Completed threads end on "+orList(ends)+", not ")),
			"}",
		})
		rules = append(rules, r)
	}

	header := []string{
		`import { rulebook, buildRule } from "@threadify/rules";`,
		"",
		fmt.Sprintf("// Drafted by Threadify from %s on %s.",
			plural(len(runs), "thread", "threads"), plural(len(right), "right path", "right paths")),
		"// Every rule held on all of them. Review it, test it with `threadify rule test`,",
		"// then sync it. Nothing is live until you publish.",
	}
	source := strings.Join(header, "\n") + "\n" + fmt.Sprintf("export default rulebook(%s, [\n%s]);\n", jsString(name), g.String())
	compiled := strings.Replace(source, `import { rulebook, buildRule } from "@threadify/rules";`,
		`const { rulebook, buildRule } = require("@threadify/rules");`, 1)
	compiled = strings.Replace(compiled, "export default rulebook(", "module.exports = rulebook(", 1)

	if suggestions == nil {
		suggestions = []DraftSuggestion{}
	}
	return GenerateDraftResponse{
		Name:        name,
		Source:      source,
		Compiled:    compiled,
		Rules:       rules,
		Suggestions: suggestions,
		BasedOn:     DraftBasis{RightPaths: len(right), RightThreads: len(runs)},
	}
}

// reducePreds keeps only the nearest required steps: if a must come before c
// and c before b, "a before b" adds nothing.
func reducePreds(preds []string, facts map[string]*stepFacts) []string {
	var out []string
	for _, a := range preds {
		implied := false
		for _, c := range preds {
			if c == a {
				continue
			}
			if fc := facts[c]; fc != nil && fc.threads > 0 && fc.before[a] == fc.threads {
				implied = true
				break
			}
		}
		if !implied {
			out = append(out, a)
		}
	}
	return out
}

func singleActor(steps []rulebook.Step) string {
	actor := ""
	for _, st := range steps {
		if st.Actor == "" {
			return ""
		}
		if actor == "" {
			actor = st.Actor
		} else if st.Actor != actor {
			return ""
		}
	}
	return actor
}

func present(v any) bool {
	if v == nil {
		return false
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s) != ""
	}
	return true
}

// detailChecks writes checks for context fields every run of a step carried.
func detailChecks(stepName string, occ []rulebook.Step, private map[string]bool) ([]string, string) {
	keyCount := map[string]int{}
	for _, st := range occ {
		for k, v := range st.Context {
			if present(v) {
				keyCount[k]++
			}
		}
	}
	var keys []string
	for k, n := range keyCount {
		if n == len(occ) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var lines, descs []string
	for _, k := range keys {
		ref := "step.context" + jsProp(k)
		lines = append(lines, fmt.Sprintf(`if (%s == null || %s === "") {`, ref, ref),
			fmt.Sprintf("  return violate(%s);", jsString(stepName+" needs "+k)), "}")
		desc := k + " is set"
		hidden := private[k] || sensitiveKeyRe.MatchString(k)
		allPositive, allStrings := true, true
		distinct := map[string]bool{}
		for _, st := range occ {
			v := st.Context[k]
			switch val := v.(type) {
			case float64:
				allStrings = false
				if !(val > 0) {
					allPositive = false
				}
			case int, int64:
				allStrings = false
				if fmt.Sprint(val) == "0" || strings.HasPrefix(fmt.Sprint(val), "-") {
					allPositive = false
				}
			case string:
				allPositive = false
				if len(val) > 32 {
					allStrings = false
				}
				distinct[val] = true
			default:
				allPositive, allStrings = false, false
			}
		}
		switch {
		case allPositive:
			lines = append(lines, fmt.Sprintf("if (!(Number(%s) > 0)) {", ref),
				fmt.Sprintf("  return violate(%s);", jsString(k+" must be above 0")), "}")
			desc = k + " is above 0"
		case !hidden && allStrings && len(distinct) <= 5 && len(occ) >= 10 && len(distinct)*2 <= len(occ):
			values := make([]string, 0, len(distinct))
			for v := range distinct {
				values = append(values, v)
			}
			sort.Strings(values)
			lines = append(lines, fmt.Sprintf("if (!%s.includes(%s)) {", jsArray(values), ref),
				fmt.Sprintf("  return violate(%s);", jsString(k+" must be "+orList(values))), "}")
			desc = k + " is " + orList(values)
		}
		descs = append(descs, desc)
	}
	if len(lines) == 0 {
		return nil, ""
	}
	return lines, "When " + stepName + " lands, " + andList(descs) + "."
}

// appendTimingRules emits real `after: { step, wait }` rules whenever every
// right thread where predecessor `a` succeeded was followed by `b` within the
// supported 100ms–7d window, and emits a suggestion if the observed gap exceeds 7d.
func appendTimingRules(g *codeGen, b string, preds []string, runs []*threadRun) ([]DraftRule, []DraftSuggestion) {
	var outRules []DraftRule
	var outSuggestions []DraftSuggestion
	for _, a := range preds {
		var longest time.Duration
		aSuccessThreads := 0
		allFollowed := true
		allBSucceeded := true
		for _, r := range runs {
			hasASuccess := false
			for i, st := range r.data.Steps {
				if st.Name != a || !strings.EqualFold(st.Status, "success") {
					continue
				}
				aAt, err := time.Parse(time.RFC3339Nano, st.At)
				if err != nil {
					allFollowed = false
					break
				}
				hasASuccess = true
				foundB := false
				for _, later := range r.data.Steps[i+1:] {
					if later.Name != b {
						continue
					}
					bAt, err := time.Parse(time.RFC3339Nano, later.At)
					if err != nil || bAt.Before(aAt) {
						continue
					}
					foundB = true
					if gap := bAt.Sub(aAt); gap > longest {
						longest = gap
					}
					if !strings.EqualFold(later.Status, "success") && !strings.EqualFold(later.Status, "completed") {
						allBSucceeded = false
					}
					break
				}
				if !foundB {
					allFollowed = false
					break
				}
			}
			if hasASuccess {
				aSuccessThreads++
			}
		}
		if aSuccessThreads < 5 || !allFollowed || longest <= 0 {
			continue
		}
		waitStr, ok := formatAfterWait(longest)
		if !ok {
			outSuggestions = append(outSuggestions, DraftSuggestion{
				Text: fmt.Sprintf("%s came within %s of %s in all %s (exceeds the 7d maximum for after rules).", b, roundUp(longest), a, plural(aSuccessThreads, "right thread", "right threads")),
				Soon: false,
			})
			continue
		}
		checkFn := "thread.has"
		verb := "land"
		descVerb := "lands"
		if allBSucceeded {
			checkFn = "thread.succeeded"
			verb = "succeed"
			descVerb = "succeeds"
		}
		ruleName := fmt.Sprintf("%s within %s of %s", b, waitStr, a)
		desc := fmt.Sprintf("%s %s within %s of %s.", b, descVerb, waitStr, a)
		trigger := fmt.Sprintf("after: { step: %s, wait: %s }", jsString(a), jsString(waitStr))
		g.rule(ruleName, desc, trigger, "{ thread, violate }", []string{
			fmt.Sprintf("if (!%s(%s)) {", checkFn, jsString(b)),
			fmt.Sprintf("  violate(%s);", jsString(fmt.Sprintf("%s did not %s within %s of %s", b, verb, waitStr, a))),
			"}",
		})
		outRules = append(outRules, DraftRule{
			Name:        ruleName,
			Description: desc,
			Kind:        "timing",
			Step:        b,
			Trigger:     "after",
			Evidence:    fmt.Sprintf("True in all %s with %s (max observed %s)", plural(aSuccessThreads, "right thread", "right threads"), a, roundUp(longest)),
		})
	}
	return outRules, outSuggestions
}

// formatAfterWait rounds an observed gap up into a valid `@threadify/rules`
// `after` duration (100ms–7d). Returns ok=false when the rounded duration exceeds 7d.
func formatAfterWait(d time.Duration) (string, bool) {
	if d <= 0 {
		return "", false
	}
	if d < 100*time.Millisecond {
		return "100ms", true
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", int(math.Ceil(float64(d)/float64(time.Millisecond)))), true
	}
	if d <= time.Minute {
		secs := int(math.Ceil(d.Seconds()))
		if secs == 60 {
			return "1m", true
		}
		return fmt.Sprintf("%ds", secs), true
	}
	if d <= time.Hour {
		mins := int(math.Ceil(d.Minutes()))
		if mins == 60 {
			return "1h", true
		}
		return fmt.Sprintf("%dm", mins), true
	}
	if d <= 48*time.Hour {
		return fmt.Sprintf("%dh", int(math.Ceil(d.Hours()))), true
	}
	days := int(math.Ceil(d.Hours() / 24))
	if days > 7 {
		return "", false
	}
	return fmt.Sprintf("%dd", days), true
}

func roundUp(d time.Duration) string {
	switch {
	case d <= time.Minute:
		return fmt.Sprintf("%ds", int(math.Ceil(d.Seconds())))
	case d <= time.Hour:
		return fmt.Sprintf("%dm", int(math.Ceil(d.Minutes())))
	case d <= 48*time.Hour:
		return fmt.Sprintf("%dh", int(math.Ceil(d.Hours())))
	default:
		return fmt.Sprintf("%dd", int(math.Ceil(d.Hours()/24)))
	}
}

// ---------- Code writing ----------

type codeGen struct{ b strings.Builder }

func (g *codeGen) rule(name, description, trigger, params string, body []string) {
	fmt.Fprintf(&g.b, "  buildRule(%s, {\n", jsString(name))
	fmt.Fprintf(&g.b, "    description: %s,\n", jsString(description))
	fmt.Fprintf(&g.b, "    %s,\n", trigger)
	fmt.Fprintf(&g.b, "    check(%s) {\n", params)
	for _, line := range body {
		fmt.Fprintf(&g.b, "      %s\n", line)
	}
	g.b.WriteString("    },\n  }),\n")
}

func (g *codeGen) String() string { return g.b.String() }

func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func jsArray(items []string) string {
	parts := make([]string, len(items))
	for i, s := range items {
		parts[i] = jsString(s)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

var jsIdentRe = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

func jsProp(key string) string {
	if jsIdentRe.MatchString(key) {
		return "." + key
	}
	return "[" + jsString(key) + "]"
}

// sortedKeys returns the keys of counts in the canonical step order.
func sortedKeys(counts map[string]int, order []string) []string {
	var out []string
	for _, n := range order {
		if counts[n] > 0 {
			out = append(out, n)
		}
	}
	for n := range counts {
		found := false
		for _, o := range out {
			if o == n {
				found = true
				break
			}
		}
		if !found {
			out = append(out, n)
		}
	}
	return out
}

func joinList(items []string, word string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	case 2:
		return items[0] + " " + word + " " + items[1]
	}
	return strings.Join(items[:len(items)-1], ", ") + " " + word + " " + items[len(items)-1]
}

func orList(items []string) string  { return joinList(items, "or") }
func andList(items []string) string { return joinList(items, "and") }
