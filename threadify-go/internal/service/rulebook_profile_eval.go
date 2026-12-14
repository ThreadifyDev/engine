package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"threadify-go/shared/metricbuilder"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/rulebook"
)

type (
	DecisionMetricEvaluator interface {
		EvaluateDecisionMetricsBatch(ctx context.Context, queries []postgres.DecisionMetricQuery, opts postgres.DecisionEvalOptions) (map[string]int64, error)
	}
	ThreadTeamChecker interface {
		ThreadHasTeam(ctx context.Context, threadID, teamID string) (bool, error)
	}
	ProfileDecisionError struct {
		Message string
		Cause   error
	}
	ResolvedProfileInput    = domain.ResolvedProfileInput
	ProfileDecisionSnapshot struct {
		AsOf           time.Time                           `json:"asOf"`
		StepCount      int                                 `json:"stepCount,omitempty"`
		Inputs         []ResolvedProfileInput              `json:"inputs"`
		MemberProfiles map[string]rulebook.ProfileSnapshot `json:"-"`
		ObserveError   string                              `json:"-"`
	}
)

var ErrProfileDecisionUnavailable = errors.New("profile decision data unavailable")

func (e *ProfileDecisionError) Error() string {
	if e == nil {
		return ""
	}
	if e.Cause != nil {
		return strings.TrimPrefix(e.Message+": "+e.Cause.Error(), ": ")
	}
	return e.Message
}
func (e *ProfileDecisionError) Unwrap() error          { return e.Cause }
func (e *ProfileDecisionError) Is(target error) bool   { return target == ErrProfileDecisionUnavailable }
func profileUnavailable(msg string, cause error) error { return &ProfileDecisionError{msg, cause} }

func profileDecisionErrorMessage(err error) string {
	var profErr *ProfileDecisionError
	if errors.As(err, &profErr) && profErr.Message != "" {
		return profErr.Message
	}
	return "Profile decision data unavailable"
}

func resolveThreadEntityRef(threadRefs map[string]string, refKeys []string, slug string) (refKey, refVal string, err error) {
	for _, raw := range refKeys {
		k := strings.TrimSpace(raw)
		if v := strings.TrimSpace(threadRefs[k]); k != "" && v != "" {
			if refKey == "" {
				refKey, refVal = k, v
			} else if v != refVal {
				return "", "", profileUnavailable(fmt.Sprintf("Profile %q has conflicting entity refs on this thread", slug), nil)
			}
		}
	}
	if refKey == "" {
		return "", "", profileUnavailable(fmt.Sprintf("Profile %q entity ref is missing on this thread", slug), nil)
	}
	return refKey, refVal, nil
}

func normRefSet(xs []string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, s := range xs {
		if k := strings.TrimSpace(s); k != "" {
			m[k] = true
		}
	}
	return m
}
func sameRefKeySet(a, b []string) bool { return maps.Equal(normRefSet(a), normRefSet(b)) }

func compileProfileDecisionMetricQuery(b *RulebookProfileBinding, metricKey string, allTime bool, window, refVal string, asOf time.Time, queryKey string) (q postgres.DecisionMetricQuery, normWin string, winMs int64, start *time.Time, err error) {
	metric := b.metric(metricKey)
	var ast metricbuilder.QueryAST
	if metric == nil || len(metric.Query) == 0 || json.Unmarshal(metric.Query, &ast) != nil {
		return q, "", 0, nil, profileUnavailable(fmt.Sprintf("Profile metric %q is unavailable", metricKey), nil)
	}
	timeMode := metricbuilder.DecisionTimeAllTime
	if !allTime {
		timeMode = metricbuilder.DecisionTimeRolling
		if normWin, winMs, err = rulebook.ParseProfileWindow(window); err != nil {
			return q, "", 0, nil, profileUnavailable(fmt.Sprintf("Profile %q metric %q has invalid window", b.Slug, metricKey), err)
		}
		st := asOf.Add(-time.Duration(winMs) * time.Millisecond)
		start = &st
	} else if strings.TrimSpace(window) != "" {
		return q, "", 0, nil, profileUnavailable(fmt.Sprintf("Profile %q metric %q has invalid window", b.Slug, metricKey), nil)
	}
	compiled, err := metricbuilder.CompileDecisionQueryAST(&ast, metricbuilder.DecisionCompileOptions{TimeMode: timeMode, SourceMode: metricbuilder.DecisionSourceLive})
	if err != nil {
		return q, "", 0, nil, profileUnavailable(fmt.Sprintf("Profile %q metric %q is unsupported for decisions", b.Slug, metricKey), err)
	}
	return postgres.DecisionMetricQuery{Key: queryKey, SQL: compiled.SQL, RefValue: refVal, RefKeys: append([]string(nil), b.Refs...), TeamIDs: []string{b.TeamID}, StartTime: start, EndTime: asOf, Params: compiled.Params}, normWin, winMs, start, nil
}

func (s *CodeRulebookService) decisionNow() time.Time {
	if s != nil && s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *CodeRulebookService) threadAllowsProfileTeam(ctx context.Context, thread *domain.Thread, teamID string) error {
	if thread == nil || teamID == "" {
		return profileUnavailable("Profile team scope is unavailable", nil)
	}
	if thread.TeamsLoaded {
		for _, t := range thread.Teams {
			if t.ID == teamID {
				return nil
			}
		}
		return profileUnavailable("Profile belongs to another team", nil)
	}
	if s.threadTeams == nil {
		return profileUnavailable("Thread team scope unavailable for profile decision", nil)
	}
	if ok, err := s.threadTeams.ThreadHasTeam(ctx, thread.ID, teamID); err != nil {
		return profileUnavailable("Thread team scope unavailable for profile decision", err)
	} else if !ok {
		return profileUnavailable("Profile belongs to another team", nil)
	}
	return nil
}

func (s *CodeRulebookService) resolveBeforeProfileSnapshot(ctx context.Context, rb *rulebook.Bundle, thread *domain.Thread, stepName string) (*ProfileDecisionSnapshot, error) {
	matched := rb.MatchingBeforeProfileReads(stepName)
	if len(matched) == 0 {
		return nil, nil
	}
	if s == nil || s.profiles == nil || s.decisionMetrics == nil || thread == nil {
		return nil, profileUnavailable("Profile decision evaluation is unavailable", nil)
	}
	asOf, timeout := s.decisionNow().UTC().Truncate(time.Microsecond), s.decisionTimeout
	if timeout <= 0 {
		timeout = postgres.DefaultDecisionMetricTimeout
	}
	resCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	plan := profileDecisionPlan{
		asOf:         asOf,
		profiles:     make(map[profileVersionKey]decisionProfile),
		allowedTeams: make(map[string]bool),
		queryIndex:   make(map[profileMetricKey]int),
	}
	for _, m := range matched {
		if err := plan.addRead(resCtx, s, thread, m); err != nil {
			return nil, err
		}
	}
	return plan.evaluate(resCtx, s.decisionMetrics)
}

type profileVersionKey struct {
	slug    string
	version int
}

type decisionProfile struct {
	binding          *RulebookProfileBinding
	refKey, refValue string
}

type profileMetricKey struct {
	profile        profileVersionKey
	metric, window string
	allTime        bool
}

type memberProfileRead struct {
	member, window string
	query          int
}

// A plan is scoped to one thread and one evaluation time. Each pinned version
// resolves to one team and entity, even when several members read the same metric.
type profileDecisionPlan struct {
	asOf         time.Time
	profiles     map[profileVersionKey]decisionProfile
	allowedTeams map[string]bool
	queryIndex   map[profileMetricKey]int
	queries      []postgres.DecisionMetricQuery
	inputs       []ResolvedProfileInput
	reads        []memberProfileRead
}

func (p *profileDecisionPlan) resolveProfile(ctx context.Context, s *CodeRulebookService, thread *domain.Thread, key profileVersionKey, dep rulebook.ProfileRead) (decisionProfile, error) {
	if key.version <= 0 {
		return decisionProfile{}, profileUnavailable(fmt.Sprintf("Rulebook profile read %s.%s is not pinned to a live profile version", dep.Profile, dep.Metric), nil)
	}
	profile, cached := p.profiles[key]
	if !cached {
		b, err := s.profiles.ResolveProfileForRulebook(ctx, thread.CompanyID, key.slug, key.version, false)
		if err != nil || b == nil || b.Version != key.version || b.Status == ProfileVersionStatusDraft {
			return decisionProfile{}, profileUnavailable(fmt.Sprintf("Profile %q v%d is unavailable", key.slug, key.version), err)
		}
		profile.binding = b
	}
	// Check each member's pin, including reads served from the cache.
	if err := p.validateScope(ctx, s, thread, profile.binding, dep); err != nil {
		return decisionProfile{}, err
	}
	if !cached {
		refKey, refValue, err := resolveThreadEntityRef(thread.Refs, profile.binding.Refs, key.slug)
		if err != nil {
			return decisionProfile{}, err
		}
		profile.refKey, profile.refValue = refKey, refValue
		p.profiles[key] = profile
	}
	return profile, nil
}

func (p *profileDecisionPlan) validateScope(ctx context.Context, s *CodeRulebookService, thread *domain.Thread, b *RulebookProfileBinding, dep rulebook.ProfileRead) error {
	if b.TeamID == "" || b.TeamID != dep.ProfileTeamID {
		return profileUnavailable(fmt.Sprintf("Profile %q team scope mismatch", dep.Profile), nil)
	}
	if !p.allowedTeams[b.TeamID] {
		if err := s.threadAllowsProfileTeam(ctx, thread, b.TeamID); err != nil {
			return err
		}
		p.allowedTeams[b.TeamID] = true
	}
	if len(b.Refs) == 0 || (len(dep.Refs) > 0 && !sameRefKeySet(dep.Refs, b.Refs)) {
		return profileUnavailable(fmt.Sprintf("Profile %q entity ref definition mismatch", dep.Profile), nil)
	}
	return nil
}

func (p *profileDecisionPlan) addRead(ctx context.Context, s *CodeRulebookService, thread *domain.Thread, m rulebook.MatchedProfileRead) error {
	dep := m.Read
	key := profileVersionKey{dep.Profile, dep.ProfileVersion}
	profile, err := p.resolveProfile(ctx, s, thread, key, dep)
	if err != nil {
		return err
	}
	window := strings.TrimSpace(dep.Window)
	metric := profileMetricKey{key, dep.Metric, window, dep.AllTime}
	index, exists := p.queryIndex[metric]
	if !exists {
		index = len(p.queries)
		b := profile.binding
		query, norm, ms, start, err := compileProfileDecisionMetricQuery(b, dep.Metric, dep.AllTime, dep.Window, profile.refValue, p.asOf, fmt.Sprintf("q%d", index))
		if err != nil {
			return err
		}
		p.queryIndex[metric] = index
		p.queries = append(p.queries, query)
		p.inputs = append(p.inputs, ResolvedProfileInput{
			ProfileID: b.ProfileID, Profile: dep.Profile, ProfileVersion: dep.ProfileVersion, ProfileTeamID: b.TeamID,
			Metric: dep.Metric, Window: norm, WindowMs: ms, AllTime: dep.AllTime, StartTime: start,
			RefKey: profile.refKey, RefKeys: append([]string(nil), b.Refs...), RefValue: profile.refValue,
		})
	}
	if dep.AllTime {
		window = rulebook.ProfileAllTimeKey
	}
	p.reads = append(p.reads, memberProfileRead{m.MemberKey, window, index})
	return nil
}

func (p *profileDecisionPlan) evaluate(ctx context.Context, evaluator DecisionMetricEvaluator) (*ProfileDecisionSnapshot, error) {
	deadline, _ := ctx.Deadline()
	remaining := time.Until(deadline)
	if remaining <= 0 || ctx.Err() != nil {
		return nil, profileUnavailable("Profile decision timed out", ctx.Err())
	}
	vals, err := evaluator.EvaluateDecisionMetricsBatch(ctx, p.queries, postgres.DecisionEvalOptions{Timeout: remaining})
	if err != nil {
		return nil, profileUnavailable("Profile decision metrics unavailable", err)
	}
	return p.snapshot(vals)
}

func (p *profileDecisionPlan) snapshot(vals map[string]int64) (*ProfileDecisionSnapshot, error) {
	for i, q := range p.queries {
		val, ok := vals[q.Key]
		if !ok {
			return nil, profileUnavailable("Profile decision metrics unavailable", fmt.Errorf("missing metric %q", q.Key))
		}
		p.inputs[i].Value = val
	}
	members := make(map[string]rulebook.ProfileSnapshot)
	for _, read := range p.reads {
		input := p.inputs[read.query]
		if members[read.member] == nil {
			members[read.member] = rulebook.ProfileSnapshot{}
		}
		profiles := members[read.member]
		if profiles[input.Profile] == nil {
			profiles[input.Profile] = map[string]map[string]int64{}
		}
		metrics := profiles[input.Profile]
		if metrics[input.Metric] == nil {
			metrics[input.Metric] = map[string]int64{}
		}
		metrics[input.Metric][read.window] = input.Value
	}
	return &ProfileDecisionSnapshot{AsOf: p.asOf, Inputs: p.inputs, MemberProfiles: members}, nil
}
