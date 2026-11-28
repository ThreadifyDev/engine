package graphql

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/vektah/gqlparser/v2/gqlerror"

	sharedauth "threadify-go/shared/auth"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/graphql/generated"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/internal/service"
)

// SetRulebooks enables the code rulebook queries (rulebookResults,
// rulebookPaths, rulebookDraft). The RBAC loader applies the same
// `contract.read.*` check as the /v1/rulebooks REST routes.
func (r *Resolver) SetRulebooks(svc *service.RulebookAPIService, rbacLoader domain.RBACLoader) {
	r.rulebooks = svc
	r.rbac = rbacLoader
}

const rulebookReadPermission = "contract.read.*"

// rulebookReader returns the caller's company once they may read rulebooks.
func (r *Resolver) rulebookReader(ctx context.Context) (string, error) {
	auth, err := getUserInfoFromContext(ctx)
	if err != nil {
		return "", fmt.Errorf("authentication required: %w", err)
	}
	if r.rulebooks == nil {
		return "", gqlerror.Errorf("Rulebooks aren't available on this engine")
	}
	if r.rbac != nil {
		roles, _ := ctx.Value(sharedauth.CtxRoles).([]string)
		appRoles := r.rbac.GetRolesByLevel("app_level")
		allowed := false
		for _, name := range roles {
			if role, ok := appRoles[name]; ok && r.rbac.CheckPermission(role.Permissions, rulebookReadPermission) {
				allowed = true
				break
			}
		}
		if !allowed {
			return "", gqlerror.Errorf("You don't have permission to read rulebooks")
		}
	}
	return auth.CompanyID, nil
}

// rulebookError turns a service status and body into a GraphQL error that
// keeps the service's message (and HTTP-style code) for the dashboard.
func rulebookError(status int, body any) error {
	message := "Request failed"
	extensions := map[string]any{"status": status}
	switch b := body.(type) {
	case map[string]string:
		if m := b["message"]; m != "" {
			message = m
		}
	case map[string]any:
		for k, v := range b {
			if k == "message" {
				if m, ok := v.(string); ok && m != "" {
					message = m
				}
				continue
			}
			extensions[k] = v
		}
	}
	return &gqlerror.Error{Message: message, Extensions: extensions}
}

func nonEmptyPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func timeString(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func parseSelectorTime(field, raw string) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return nil, gqlerror.Errorf("%s must be an RFC 3339 time, e.g. 2026-11-01T00:00:00Z", field)
	}
	return &t, nil
}

func toBacktestSelector(in *generated.RulebookThreadSelector) (postgres.BacktestThreadSelector, error) {
	var sel postgres.BacktestThreadSelector
	if in == nil {
		return sel, nil
	}
	deref := func(p *string) string {
		if p == nil {
			return ""
		}
		return strings.TrimSpace(*p)
	}
	sel.Contract, sel.Step, sel.Tag, sel.Status = deref(in.Contract), deref(in.Step), deref(in.Tag), deref(in.Status)
	for _, ref := range in.Refs {
		if ref != nil {
			sel.Refs = append(sel.Refs, postgres.BacktestRefFilter{Key: ref.Key, Value: ref.Value})
		}
	}
	var err error
	if in.Since != nil {
		if sel.Since, err = parseSelectorTime("since", *in.Since); err != nil {
			return sel, err
		}
	}
	if in.Until != nil {
		if sel.Until, err = parseSelectorTime("until", *in.Until); err != nil {
			return sel, err
		}
	}
	if in.Limit != nil {
		sel.Limit = *in.Limit
	}
	return sel, nil
}

func toThresholds(in *generated.RulebookPathThresholds) service.GenerateThresholds {
	var th service.GenerateThresholds
	if in == nil {
		return th
	}
	if in.MinThreads != nil {
		th.MinThreads = *in.MinThreads
	}
	if in.MinPathThreads != nil {
		th.MinPathThreads = *in.MinPathThreads
	}
	if in.CommonShare != nil {
		th.CommonShare = *in.CommonShare
	}
	if in.RareShare != nil {
		th.RareShare = *in.RareShare
	}
	if in.CleanRate != nil {
		th.CleanRate = *in.CleanRate
	}
	if in.FailingRate != nil {
		th.FailingRate = *in.FailingRate
	}
	if in.HeavyRetries != nil {
		th.HeavyRetries = *in.HeavyRetries
	}
	return th
}

func (r *queryResolver) rulebookResults(ctx context.Context, name string, version *int, days *int) (*generated.RulebookResults, error) {
	companyID, err := r.rulebookReader(ctx)
	if err != nil {
		return nil, err
	}
	d := 0
	if days != nil {
		if *days <= 0 {
			return nil, gqlerror.Errorf("days must be between 1 and 365")
		}
		d = *days
	}
	if version != nil && *version <= 0 {
		return nil, gqlerror.Errorf("version must be a positive integer")
	}
	status, body := r.rulebooks.GetResults(ctx, companyID, name, version, d, time.Now())
	if status != 200 {
		return nil, rulebookError(status, body)
	}
	res, ok := body.(service.RulebookResultsResponse)
	if !ok || res.RulebookResults == nil {
		return nil, gqlerror.Errorf("Failed to load rulebook results")
	}
	out := &generated.RulebookResults{
		Name:    res.Name,
		Version: res.Version,
		Days:    res.Days,
		Since:   timeString(res.Since),
		Threads: &generated.RulebookResultCounts{
			Total: res.Threads.Total, Violated: res.Threads.Violated, Clean: res.Threads.Clean,
			Running: res.Threads.Running, Failed: res.Threads.Failed,
		},
		Rules:  make([]*generated.RulebookRuleCount, 0, len(res.Rules)),
		Recent: make([]*generated.RulebookRecentViolation, 0, len(res.Recent)),
	}
	for _, rc := range res.Rules {
		out.Rules = append(out.Rules, &generated.RulebookRuleCount{
			Rule: rc.Rule, Severity: nonEmptyPtr(rc.Severity), Violations: rc.Violations, Threads: rc.Threads, LastAt: timeString(rc.LastAt),
		})
	}
	for _, v := range res.Recent {
		out.Recent = append(out.Recent, &generated.RulebookRecentViolation{
			ThreadID: v.ThreadID, ThreadLabel: nonEmptyPtr(v.ThreadLabel), StepName: v.StepName, Rule: v.Rule,
			Severity: nonEmptyPtr(v.Severity), Message: v.Message, At: timeString(v.At),
		})
	}
	return out, nil
}

func (r *queryResolver) rulebookPaths(ctx context.Context, selectors generated.RulebookThreadSelector, thresholds *generated.RulebookPathThresholds) (*generated.RulebookPaths, error) {
	companyID, err := r.rulebookReader(ctx)
	if err != nil {
		return nil, err
	}
	sel, err := toBacktestSelector(&selectors)
	if err != nil {
		return nil, err
	}
	status, body := r.rulebooks.GeneratePaths(ctx, companyID, service.GeneratePathsRequest{Selectors: sel, Thresholds: toThresholds(thresholds)})
	if status != 200 {
		return nil, rulebookError(status, body)
	}
	res, ok := body.(service.GeneratePathsResponse)
	if !ok {
		return nil, gqlerror.Errorf("Failed to map threads")
	}
	out := &generated.RulebookPaths{
		ThreadsMatched:  res.ThreadsMatched,
		ThreadsFinished: res.ThreadsFinished,
		ThreadsActive:   res.ThreadsActive,
		UsualEnd:        nonEmptyPtr(res.UsualEnd),
		Steps:           make([]*generated.RulebookCohortStep, 0, len(res.Steps)),
		Paths:           make([]*generated.RulebookPath, 0, len(res.Paths)),
		Rulebooks:       append([]string{}, res.Rulebooks...),
		Processes:       make([][]string, 0, len(res.Processes)),
		LiveVersion:     res.LiveVersion,
		Warnings:        append([]string{}, res.Warnings...),
		Thresholds: &generated.RulebookPathThresholdsUsed{
			MinThreads: res.Thresholds.MinThreads, MinPathThreads: res.Thresholds.MinPathThreads,
			CommonShare: res.Thresholds.CommonShare, RareShare: res.Thresholds.RareShare,
			CleanRate: res.Thresholds.CleanRate, FailingRate: res.Thresholds.FailingRate, HeavyRetries: res.Thresholds.HeavyRetries,
		},
	}
	for _, s := range res.Steps {
		out.Steps = append(out.Steps, &generated.RulebookCohortStep{Name: s.Name, Threads: s.Threads, Share: s.Share})
	}
	for _, p := range res.Paths {
		out.Paths = append(out.Paths, &generated.RulebookPath{
			ID: p.ID, Steps: append([]string{}, p.Steps...), Threads: p.Threads, Share: p.Share, Clean: p.Clean, Failing: p.Failing,
			AvgRetries: p.AvgRetries, EndsOnUsualStep: p.EndsOnUsualStep, BreaksLive: p.BreaksLive, Score: p.Score,
			Reasons: append([]string{}, p.Reasons...), Examples: append([]string{}, p.Examples...),
		})
	}
	for _, group := range res.Processes {
		out.Processes = append(out.Processes, append([]string{}, group...))
	}
	return out, nil
}

func toBacktestViolations(in []service.BacktestViolation) []*generated.RulebookBacktestViolation {
	out := make([]*generated.RulebookBacktestViolation, 0, len(in))
	for _, v := range in {
		var version *int
		if v.SourceVersion > 0 {
			sv := v.SourceVersion
			version = &sv
		}
		out = append(out, &generated.RulebookBacktestViolation{
			Step: v.Step, Rule: v.Rule, SourceRulebook: v.SourceRulebook, SourceVersion: version,
			Severity: v.Severity, Outcome: v.Outcome, Message: v.Message, Evidence: v.Evidence,
		})
	}
	return out
}

func (r *queryResolver) rulebookDraft(ctx context.Context, input generated.RulebookDraftInput) (*generated.RulebookDraft, error) {
	companyID, err := r.rulebookReader(ctx)
	if err != nil {
		return nil, err
	}
	sel, err := toBacktestSelector(input.Selectors)
	if err != nil {
		return nil, err
	}
	decisions := map[string]string{}
	for _, d := range input.Decisions {
		if d != nil {
			decisions[d.PathID] = d.Decision
		}
	}
	status, body := r.rulebooks.GenerateDraft(ctx, companyID, service.GenerateDraftRequest{
		Name:        input.Name,
		Selectors:   sel,
		Thresholds:  toThresholds(input.Thresholds),
		Decisions:   decisions,
		PrivateKeys: input.PrivateKeys,
	})
	if status != 200 {
		return nil, rulebookError(status, body)
	}
	res, ok := body.(service.GenerateDraftResponse)
	if !ok {
		return nil, gqlerror.Errorf("Failed to draft the rulebook")
	}
	out := &generated.RulebookDraft{
		Name:        res.Name,
		Source:      res.Source,
		Compiled:    res.Compiled,
		Rules:       make([]*generated.RulebookDraftRule, 0, len(res.Rules)),
		Suggestions: make([]*generated.RulebookDraftSuggestion, 0, len(res.Suggestions)),
		BasedOn: &generated.RulebookDraftBasis{
			Threads: res.BasedOn.Threads, RightPaths: res.BasedOn.RightPaths,
			RightThreads: res.BasedOn.RightThreads, WrongPaths: res.BasedOn.WrongPaths,
		},
		Exists: res.Exists,
	}
	for _, rule := range res.Rules {
		out.Rules = append(out.Rules, &generated.RulebookDraftRule{
			Name: rule.Name, Description: rule.Description, Kind: rule.Kind, Step: nonEmptyPtr(rule.Step),
			Trigger: rule.Trigger, Evidence: rule.Evidence,
		})
	}
	for _, s := range res.Suggestions {
		out.Suggestions = append(out.Suggestions, &generated.RulebookDraftSuggestion{Text: s.Text, Soon: s.Soon})
	}
	if bt := res.Backtest; bt != nil {
		out.Backtest = &generated.RulebookBacktest{
			Rulebook: bt.Rulebook, BaselineVersion: bt.BaselineVersion, ThreadsEvaluated: bt.ThreadsEvaluated,
			WouldPass: bt.WouldPass, WouldFail: bt.WouldFail, BaselineViolations: bt.BaselineViolations,
			CandidateViolations: bt.CandidateViolations, NewViolations: bt.NewViolations,
			ResolvedViolations: bt.ResolvedViolations, UnchangedViolations: bt.UnchangedViolations,
			Examples: make([]*generated.RulebookBacktestExample, 0, len(bt.Examples)),
		}
		for _, ex := range bt.Examples {
			out.Backtest.Examples = append(out.Backtest.Examples, &generated.RulebookBacktestExample{
				ThreadID: ex.ThreadID, Status: ex.Status, Tags: append([]string{}, ex.Tags...),
				Added: toBacktestViolations(ex.Added), Resolved: toBacktestViolations(ex.Resolved),
				Unchanged: toBacktestViolations(ex.Unchanged), WouldPass: ex.WouldPass,
			})
		}
	}
	return out, nil
}
