package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/threadify/engine/internal/repository/postgres"
)

const maxProfileValueMetrics = 32

type (
	ProfileMetricValueReq struct {
		Metric  string `json:"metric"`
		Window  string `json:"window,omitempty"`
		AllTime bool   `json:"allTime,omitempty"`
	}
	ProfileValuesRequest struct {
		Slug     string                  `json:"slug"`
		RefValue string                  `json:"refValue"`
		Version  *int                    `json:"version,omitempty"`
		AsOf     *time.Time              `json:"asOf,omitempty"`
		Metrics  []ProfileMetricValueReq `json:"metrics"`
	}
	ProfileMetricValueDTO struct {
		Metric    string     `json:"metric"`
		Window    string     `json:"window,omitempty"`
		AllTime   bool       `json:"allTime"`
		StartTime *time.Time `json:"startTime,omitempty"`
		Value     int64      `json:"value"`
	}
	ProfileValuesSnapshotDTO struct {
		ProfileID string                  `json:"profileId"`
		Slug      string                  `json:"slug"`
		Version   int                     `json:"version"`
		TeamID    string                  `json:"teamId"`
		RefKeys   []string                `json:"refKeys"`
		RefValue  string                  `json:"refValue"`
		AsOf      time.Time               `json:"asOf"`
		Values    []ProfileMetricValueDTO `json:"values"`
	}
	profileValueSlot struct {
		qKey, metric, window string
		allTime              bool
		startTime            *time.Time
	}
)

// SetDecisionProfileResolver overrides profile lookup for snapshot value reads (for tests).
func (s *ProfileCodeService) SetDecisionProfileResolver(r RulebookProfileResolver) {
	if s != nil {
		s.decisionProfiles = r
	}
}

func (s *ProfileCodeService) profileNow() time.Time {
	if s != nil && s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *ProfileCodeService) profileValuesAsOf(asOf *time.Time) time.Time {
	if asOf != nil && !asOf.IsZero() {
		return asOf.UTC().Truncate(time.Microsecond)
	}
	return s.profileNow().UTC().Truncate(time.Microsecond)
}

func profileValuesErr(status int, msg string) (int, any) {
	return status, map[string]string{"message": msg}
}

func validateProfileValuesRequest(companyID string, req ProfileValuesRequest) (string, string, string, int, any) {
	companyID, slug, refValue := strings.TrimSpace(companyID), strings.TrimSpace(req.Slug), strings.TrimSpace(req.RefValue)
	if companyID == "" || slug == "" || refValue == "" {
		return "", "", "", http.StatusBadRequest, map[string]string{"message": "companyId, slug, and refValue are required"}
	}
	if len(req.Metrics) < 1 || len(req.Metrics) > maxProfileValueMetrics {
		return "", "", "", http.StatusBadRequest, map[string]string{"message": "metrics must contain between 1 and 32 entries"}
	}
	if req.Version != nil && *req.Version <= 0 {
		return "", "", "", http.StatusBadRequest, map[string]string{"message": "version must be a positive integer"}
	}
	return companyID, slug, refValue, 0, nil
}

func (s *ProfileCodeService) resolveValuesBinding(ctx context.Context, companyID, slug string, reqVersion *int) (*RulebookProfileBinding, int, any) {
	reqVer := 0
	if reqVersion != nil {
		reqVer = *reqVersion
	}
	resolve := s.ResolveProfileForRulebook
	if s.decisionProfiles != nil {
		resolve = s.decisionProfiles.ResolveProfileForRulebook
	}
	b, err := resolve(ctx, companyID, slug, reqVer, reqVersion == nil)
	if err != nil {
		s.logger.Error("resolve profile for values failed", zap.String("slug", slug), zap.Error(err))
		return nil, http.StatusInternalServerError, map[string]string{"message": "Failed to load profile definition"}
	}
	if b == nil {
		return nil, http.StatusNotFound, map[string]string{"message": "profile not found"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(b.TeamID) {
		return nil, http.StatusForbidden, map[string]string{"message": "profile belongs to another team"}
	}
	if status, errBody := validateProfileValuesBinding(b, reqVersion); status != 0 {
		return nil, status, errBody
	}
	return b, 0, nil
}

func validateProfileValuesBinding(b *RulebookProfileBinding, reqVersion *int) (int, any) {
	if reqVersion == nil {
		if b.LiveVersion == nil || *b.LiveVersion <= 0 || b.Version != *b.LiveVersion {
			return profileValuesErr(http.StatusNotFound, "profile has no published live version")
		}
	} else if b.Version != *reqVersion {
		return profileValuesErr(http.StatusNotFound, "profile version not found")
	} else if b.Status == ProfileVersionStatusDraft {
		return profileValuesErr(http.StatusBadRequest, "draft profile versions cannot be read as decision values")
	}
	if b.TeamID == "" || len(b.Refs) == 0 {
		return profileValuesErr(http.StatusBadRequest, "profile has invalid team or entity ref definition")
	}
	return 0, nil
}

func compileProfileValueQueries(b *RulebookProfileBinding, reqs []ProfileMetricValueReq, refValue string, asOf time.Time) ([]postgres.DecisionMetricQuery, []profileValueSlot, string) {
	seen := make(map[string]profileValueSlot, len(reqs))
	queries, slots := make([]postgres.DecisionMetricQuery, 0, len(reqs)), make([]profileValueSlot, 0, len(reqs))
	for _, m := range reqs {
		metric := strings.TrimSpace(m.Metric)
		if metric == "" {
			return nil, nil, "metric key is required"
		}
		key := fmt.Sprintf("%s\x00%t\x00%s", metric, m.AllTime, strings.TrimSpace(m.Window))
		if prev, ok := seen[key]; ok {
			slots = append(slots, prev)
			continue
		}
		qKey := fmt.Sprintf("q%d", len(queries))
		dq, nw, _, start, err := compileProfileDecisionMetricQuery(b, metric, m.AllTime, m.Window, refValue, asOf, qKey)
		if err != nil {
			var pe *ProfileDecisionError
			if errors.As(err, &pe) && pe.Message != "" {
				return nil, nil, pe.Message
			}
			return nil, nil, "invalid profile metric request"
		}
		slot := profileValueSlot{qKey: qKey, metric: metric, window: nw, allTime: m.AllTime, startTime: start}
		seen[key], queries, slots = slot, append(queries, dq), append(slots, slot)
	}
	return queries, slots, ""
}

func (s *ProfileCodeService) runProfileValuesBatch(ctx context.Context, slug string, version int, queries []postgres.DecisionMetricQuery, slots []profileValueSlot) ([]ProfileMetricValueDTO, bool) {
	if s.decisionMetrics == nil {
		return nil, false
	}
	timeout := s.decisionTimeout
	if timeout <= 0 {
		timeout = postgres.DefaultDecisionMetricTimeout
	}
	vals, err := s.decisionMetrics.EvaluateDecisionMetricsBatch(ctx, queries, postgres.DecisionEvalOptions{Timeout: timeout})
	if err != nil {
		s.logger.Warn("evaluate profile values batch failed", zap.String("slug", slug), zap.Int("version", version), zap.Error(err))
		return nil, false
	}
	out := make([]ProfileMetricValueDTO, 0, len(slots))
	for _, sl := range slots {
		val, ok := vals[sl.qKey]
		if !ok {
			return nil, false
		}
		out = append(out, ProfileMetricValueDTO{Metric: sl.metric, Window: sl.window, AllTime: sl.allTime, StartTime: sl.startTime, Value: val})
	}
	return out, true
}

// EvaluateProfileValues evaluates scalar decision metrics for a profile entity at
// a single REPEATABLE READ snapshot keyed by (slug, version, asOf).
func (s *ProfileCodeService) EvaluateProfileValues(ctx context.Context, companyID string, req ProfileValuesRequest) (int, any) {
	if s == nil {
		return profileValuesErr(http.StatusServiceUnavailable, "profile decision metrics unavailable")
	}
	companyID, slug, refValue, status, errBody := validateProfileValuesRequest(companyID, req)
	if status != 0 {
		return status, errBody
	}
	asOf := s.profileValuesAsOf(req.AsOf)
	b, status, errBody := s.resolveValuesBinding(ctx, companyID, slug, req.Version)
	if status != 0 {
		return status, errBody
	}
	queries, slots, errMsg := compileProfileValueQueries(b, req.Metrics, refValue, asOf)
	if errMsg != "" {
		return profileValuesErr(http.StatusBadRequest, errMsg)
	}
	values, ok := s.runProfileValuesBatch(ctx, slug, b.Version, queries, slots)
	if !ok {
		return profileValuesErr(http.StatusServiceUnavailable, "profile decision metrics unavailable")
	}
	return http.StatusOK, ProfileValuesSnapshotDTO{
		ProfileID: b.ProfileID, Slug: b.Slug, Version: b.Version, TeamID: b.TeamID,
		RefKeys: append([]string{}, b.Refs...), RefValue: refValue, AsOf: asOf, Values: values,
	}
}
