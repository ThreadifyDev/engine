package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/rulebook"
	sharedauth "threadify-go/shared/auth"
	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/teams"
)

// memoryRulebookStore is an in-memory RulebookStore for testing lifecycle, imports,
// conflicts, reach, and backtest behavior without needing Postgres.
type memoryRulebookStore struct {
	rulebooks map[string]*domain.StoredRulebook              // id -> rulebook
	byName    map[string]*domain.StoredRulebook              // company\0name -> rulebook
	versions  map[string]map[int]*domain.StoredRulebookVersion // rulebookID -> version -> row
}

func newMemoryRulebookStore() *memoryRulebookStore {
	return &memoryRulebookStore{
		rulebooks: map[string]*domain.StoredRulebook{},
		byName:    map[string]*domain.StoredRulebook{},
		versions:  map[string]map[int]*domain.StoredRulebookVersion{},
	}
}

func (m *memoryRulebookStore) key(companyID, name string) string { return companyID + "\x00" + name }

func (m *memoryRulebookStore) CreateRulebookWithVersion(_ context.Context, c *domain.StoredRulebook, v *domain.StoredRulebookVersion) error {
	if _, exists := m.byName[m.key(c.CompanyID, c.Name)]; exists {
		return shderrors.ErrRulebookAlreadyExists
	}
	cp := *c
	m.rulebooks[c.ID] = &cp
	m.byName[m.key(c.CompanyID, c.Name)] = &cp
	if m.versions[c.ID] == nil {
		m.versions[c.ID] = map[int]*domain.StoredRulebookVersion{}
	}
	vp := *v
	m.versions[c.ID][v.Version] = &vp
	return nil
}

func (m *memoryRulebookStore) UpdateAndCreateVersion(_ context.Context, p domain.UpdateRulebookParams, v *domain.StoredRulebookVersion, replacePrevLive bool) (*domain.StoredRulebook, error) {
	c, ok := m.rulebooks[p.RulebookID]
	if !ok {
		return nil, shderrors.ErrRulebookNotFound
	}
	if c.LatestVersion != p.ExpectedVersion {
		return nil, errors.New("concurrent update detected: version mismatch")
	}
	if replacePrevLive && c.LiveVersion != nil && *c.LiveVersion > 0 {
		if prev := m.versions[c.ID][*c.LiveVersion]; prev != nil && (prev.Status == "" || prev.Status == domain.RulebookVersionStatusLive) {
			prev.Status = domain.RulebookVersionStatusReplaced
		}
	}
	c.Description = p.Description
	h := p.ContentHash
	c.ContentHash = &h
	c.LatestVersion = p.LatestVersion
	if p.LiveVersion != nil {
		lv := *p.LiveVersion
		c.LiveVersion = &lv
	}
	c.UpdatedAt = p.UpdatedAt
	if m.versions[v.RulebookID] == nil {
		m.versions[v.RulebookID] = map[int]*domain.StoredRulebookVersion{}
	}
	vp := *v
	m.versions[v.RulebookID][v.Version] = &vp
	cp := *c
	return &cp, nil
}

func (m *memoryRulebookStore) GetByID(_ context.Context, id string) (*domain.StoredRulebook, error) {
	c, ok := m.rulebooks[id]
	if !ok {
		return nil, shderrors.ErrRulebookNotFound
	}
	cp := *c
	return &cp, nil
}

func (m *memoryRulebookStore) GetByIDAndCompany(_ context.Context, id, companyID string) (*domain.StoredRulebook, error) {
	c, ok := m.rulebooks[id]
	if !ok || c.CompanyID != companyID {
		return nil, shderrors.ErrRulebookNotFound
	}
	cp := *c
	return &cp, nil
}

func (m *memoryRulebookStore) GetByNameAndCompany(_ context.Context, name, companyID string) (*domain.StoredRulebook, error) {
	c, ok := m.byName[m.key(companyID, name)]
	if !ok {
		return nil, shderrors.ErrRulebookNotFound
	}
	cp := *c
	return &cp, nil
}

func (m *memoryRulebookStore) resolveVer(c *domain.StoredRulebook, version int) (*domain.StoredRulebookVersion, error) {
	vNum := version
	if vNum == -1 {
		vNum = c.LatestVersion
	} else if vNum == 0 {
		if c.LiveVersion != nil && *c.LiveVersion > 0 {
			vNum = *c.LiveVersion
		} else {
			vNum = c.LatestVersion
		}
	}
	v, ok := m.versions[c.ID][vNum]
	if !ok || v.IsDeleted {
		return nil, shderrors.ErrRulebookNotFound
	}
	vp := *v
	return &vp, nil
}

func (m *memoryRulebookStore) GetRulebookAndVersionByID(_ context.Context, rulebookID string, version int) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error) {
	c, ok := m.rulebooks[rulebookID]
	if !ok || c.IsDeleted {
		return nil, nil, shderrors.ErrRulebookNotFound
	}
	cp := *c
	v, err := m.resolveVer(c, version)
	return &cp, v, err
}

func (m *memoryRulebookStore) GetRulebookAndVersionByName(_ context.Context, name, companyID string, version int) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error) {
	c, ok := m.byName[m.key(companyID, name)]
	if !ok || c.IsDeleted {
		return nil, nil, shderrors.ErrRulebookNotFound
	}
	cp := *c
	v, err := m.resolveVer(c, version)
	return &cp, v, err
}

func (m *memoryRulebookStore) GetRulebooksAndVersionsBatch(_ context.Context, companyID string, names []string, versions []int) (map[string]domain.RulebookWithSelectedVersion, map[string]*domain.StoredRulebook, error) {
	items := make(map[string]domain.RulebookWithSelectedVersion, len(names))
	rulebooks := make(map[string]*domain.StoredRulebook, len(names))
	for i, name := range names {
		c, ok := m.byName[m.key(companyID, name)]
		if !ok || c.IsDeleted {
			continue
		}
		cp := *c
		rulebooks[name] = &cp
		reqVer := 0
		if i < len(versions) {
			reqVer = versions[i]
		}
		if v, err := m.resolveVer(c, reqVer); err == nil && v != nil {
			items[fmt.Sprintf("%s@%d", name, reqVer)] = domain.RulebookWithSelectedVersion{Rulebook: cp, Version: *v}
		}
	}
	return items, rulebooks, nil
}

func (m *memoryRulebookStore) ListForFlowGraph(_ context.Context, companyID, rulebookFilter string, includeDrafts bool, _ int) ([]domain.RulebookWithSelectedVersion, error) {
	var out []domain.RulebookWithSelectedVersion
	for _, c := range m.rulebooks {
		if c.CompanyID != companyID || c.IsDeleted {
			continue
		}
		if rulebookFilter != "" && c.Name != rulebookFilter {
			continue
		}
		verNum := 0
		if includeDrafts {
			verNum = c.LatestVersion
		} else if c.LiveVersion != nil && *c.LiveVersion > 0 {
			verNum = *c.LiveVersion
		}
		if verNum <= 0 {
			continue
		}
		if v, ok := m.versions[c.ID][verNum]; ok && !v.IsDeleted {
			out = append(out, domain.RulebookWithSelectedVersion{Rulebook: *c, Version: *v})
		}
	}
	return out, nil
}

func (m *memoryRulebookStore) GetAllByCompany(ctx context.Context, companyID string, _ domain.RulebookListOptions) (domain.RulebookListResult, error) {
	scope := postgres.TeamScopeFromContext(ctx)
	var list []*domain.StoredRulebook
	for _, c := range m.rulebooks {
		if c.CompanyID == companyID && !c.IsDeleted && scope.AllowsRulebookRead(c) {
			cp := *c
			list = append(list, &cp)
		}
	}
	return domain.RulebookListResult{Rulebooks: list, TotalCount: len(list)}, nil
}

func (m *memoryRulebookStore) GetVersionsPage(_ context.Context, rulebookID string, limit, offset int) ([]*domain.StoredRulebookVersion, int, error) {
	c, ok := m.rulebooks[rulebookID]
	if !ok {
		return nil, 0, shderrors.ErrRulebookNotFound
	}
	var all []*domain.StoredRulebookVersion
	for v := c.LatestVersion; v >= 1; v-- {
		if row, ok := m.versions[rulebookID][v]; ok {
			cp := *row
			all = append(all, &cp)
		}
	}
	total := len(all)
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		offset = total
	}
	end := total
	if limit > 0 && offset+limit < end {
		end = offset + limit
	}
	return all[offset:end], total, nil
}

func (m *memoryRulebookStore) SoftDeleteScoped(ctx context.Context, rulebookID, companyID string) (int, error) {
	c, ok := m.rulebooks[rulebookID]
	if !ok || c.CompanyID != companyID || c.IsDeleted {
		return 404, nil
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(c.TeamID) {
		return 403, nil
	}
	importers, err := m.ActiveImporters(ctx, companyID, c.Name, domain.ActiveImportersFilter{})
	if err != nil {
		return 500, err
	}
	if len(importers) > 0 {
		return 409, &domain.RulebookHasImportersError{Importers: importers}
	}
	c.IsDeleted = true
	return 200, nil
}

func (m *memoryRulebookStore) SoftDeleteVersionScoped(ctx context.Context, rulebookID string, version int, companyID string) (int, string, error) {
	c, ok := m.rulebooks[rulebookID]
	if !ok || c.CompanyID != companyID || c.IsDeleted {
		return 404, "rulebook_not_found", nil
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(c.TeamID) {
		return 403, "", nil
	}
	v, ok := m.versions[rulebookID][version]
	if !ok || v.IsDeleted {
		return 404, "version_not_found", nil
	}
	isLive := (c.LiveVersion != nil && *c.LiveVersion == version) || v.Status == domain.RulebookVersionStatusLive
	verCopy := version
	importers, err := m.ActiveImporters(ctx, companyID, c.Name, domain.ActiveImportersFilter{
		PinnedVersion:        &verCopy,
		IncludeFollowingLive: isLive,
	})
	if err != nil {
		return 500, "", err
	}
	if len(importers) > 0 {
		return 409, "rulebook_has_importers", &domain.RulebookHasImportersError{Importers: importers}
	}
	v.IsDeleted = true
	return 200, v.ID, nil
}

func (m *memoryRulebookStore) ActiveImporters(_ context.Context, companyID, targetName string, filter domain.ActiveImportersFilter) ([]domain.RulebookImporter, error) {
	out := []domain.RulebookImporter{}
	for _, c := range m.rulebooks {
		if c.CompanyID != companyID || c.IsDeleted {
			continue
		}
		if len(filter.OnlyTeamIDs) > 0 {
			found := false
			for _, t := range filter.OnlyTeamIDs {
				if c.TeamID == t {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		if len(filter.ExcludeTeamIDs) > 0 {
			excluded := false
			for _, t := range filter.ExcludeTeamIDs {
				if c.TeamID == t {
					excluded = true
					break
				}
			}
			if excluded {
				continue
			}
		}
		for _, v := range m.versions[c.ID] {
			if v == nil || v.IsDeleted {
				continue
			}
			switch v.Status {
			case domain.RulebookVersionStatusLive, domain.RulebookVersionStatusTesting, domain.RulebookVersionStatusDraft:
			default:
				continue
			}
			for _, imp := range v.Imports {
				if imp.TargetName != targetName {
					continue
				}
				if filter.PinnedVersion != nil {
					matchesPinned := imp.PinnedVersion != nil && *imp.PinnedVersion == *filter.PinnedVersion
					matchesLive := filter.IncludeFollowingLive && imp.PinnedVersion == nil
					if !matchesPinned && !matchesLive {
						continue
					}
				} else if filter.IncludeFollowingLive && imp.PinnedVersion != nil {
					continue
				}
				out = append(out, domain.RulebookImporter{
					Name:          c.Name,
					Version:       v.Version,
					Status:        v.Status,
					PinnedVersion: imp.PinnedVersion,
					TeamID:        c.TeamID,
					TeamName:      c.TeamName,
					TeamSlug:      c.TeamSlug,
				})
			}
		}
	}
	return out, nil
}

func (m *memoryRulebookStore) UpdateRulebookSharing(ctx context.Context, companyID, rulebookID, sharing string, teamIDs []string, _ string) (*domain.StoredRulebook, []domain.RulebookImporter, error) {
	c, ok := m.rulebooks[rulebookID]
	if !ok || c.CompanyID != companyID || c.IsDeleted {
		return nil, nil, shderrors.ErrRulebookNotFound
	}
	oldState := c.SharingState()
	var cleaned []string
	if sharing == domain.RulebookSharingTeams {
		for _, tid := range teamIDs {
			if tid != "" && tid != c.TeamID {
				cleaned = append(cleaned, tid)
			}
		}
	}
	c.Sharing = sharing
	c.SharedTeamIDs = cleaned
	newState := c.SharingState()

	allActive, err := m.ActiveImporters(ctx, companyID, c.Name, domain.ActiveImportersFilter{})
	if err != nil {
		return nil, nil, err
	}
	affected := []domain.RulebookImporter{}
	for _, imp := range allActive {
		if oldState.AllowsTeamImport(imp.TeamID) && !newState.AllowsTeamImport(imp.TeamID) {
			affected = append(affected, imp)
		}
	}
	cp := *c
	cp.SharedTeamIDs = append([]string(nil), c.SharedTeamIDs...)
	return &cp, affected, nil
}

func (m *memoryRulebookStore) SetRulebookDeprecation(_ context.Context, companyID, rulebookID, message string, date *string, actorID string) (*domain.StoredRulebook, error) {
	c, ok := m.rulebooks[rulebookID]
	if !ok || c.CompanyID != companyID || c.IsDeleted {
		return nil, shderrors.ErrRulebookNotFound
	}
	now := time.Now().UTC()
	c.DeprecatedAt = &now
	c.DeprecatedBy = &actorID
	c.DeprecationMessage = &message
	c.DeprecationDate = date
	cp := *c
	return &cp, nil
}

func (m *memoryRulebookStore) ClearRulebookDeprecation(_ context.Context, companyID, rulebookID string) (*domain.StoredRulebook, error) {
	c, ok := m.rulebooks[rulebookID]
	if !ok || c.CompanyID != companyID || c.IsDeleted {
		return nil, shderrors.ErrRulebookNotFound
	}
	c.DeprecatedAt = nil
	c.DeprecatedBy = nil
	c.DeprecationMessage = nil
	c.DeprecationDate = nil
	cp := *c
	return &cp, nil
}

func (m *memoryRulebookStore) GetImportStatusesBatch(_ context.Context, companyID string, rulebookIDs []string) (map[string]domain.RulebookImportStatuses, error) {
	out := make(map[string]domain.RulebookImportStatuses, len(rulebookIDs))
	for _, id := range rulebookIDs {
		ic, ok := m.rulebooks[id]
		if !ok || ic.CompanyID != companyID || ic.IsDeleted {
			continue
		}
		verNum := ic.LatestVersion
		if ic.LiveVersion != nil && *ic.LiveVersion > 0 {
			verNum = *ic.LiveVersion
		}
		v := m.versions[ic.ID][verNum]
		if v == nil {
			continue
		}
		var st domain.RulebookImportStatuses
		for _, imp := range v.Imports {
			tc := m.byName[m.key(companyID, imp.TargetName)]
			if tc == nil || tc.IsDeleted {
				continue
			}
			if dep := tc.Deprecation(); dep != nil {
				st.Deprecated = append(st.Deprecated, domain.DeprecatedImportWarning{
					Name:        tc.Name,
					Version:     imp.PinnedVersion,
					Deprecation: *dep,
				})
			}
			if !tc.AllowsTeamImport(ic.TeamID) {
				st.Unshared = append(st.Unshared, domain.UnsharedImportWarning{
					Name:    tc.Name,
					Version: imp.PinnedVersion,
				})
			}
		}
		if len(st.Deprecated) > 0 || len(st.Unshared) > 0 {
			out[id] = st
		}
	}
	return out, nil
}

func (m *memoryRulebookStore) GetRulebookReachByName(ctx context.Context, companyID, targetName string) (*domain.StoredRulebook, *domain.RulebookReach, error) {
	c, err := m.GetByNameAndCompany(ctx, targetName, companyID)
	if err != nil {
		return nil, nil, err
	}
	reach, err := m.GetImporters(ctx, companyID, targetName)
	return c, reach, err
}

func (m *memoryRulebookStore) GetRulebookWithAllVersions(ctx context.Context, companyID string, id, name *string, includeReach bool) (*domain.StoredRulebook, []*domain.StoredRulebookVersion, *domain.RulebookReach, error) {
	var (
		c   *domain.StoredRulebook
		err error
	)
	if id != nil && strings.TrimSpace(*id) != "" {
		c, err = m.GetByID(ctx, strings.TrimSpace(*id))
	} else if name != nil && strings.TrimSpace(*name) != "" {
		c, err = m.GetByNameAndCompany(ctx, strings.TrimSpace(*name), companyID)
	} else {
		return nil, nil, nil, shderrors.ErrRulebookNotFound
	}
	if err != nil {
		return nil, nil, nil, err
	}
	vers, _, err := m.GetVersionsPage(ctx, c.ID, 0, 0)
	if err != nil {
		return nil, nil, nil, err
	}
	var reach *domain.RulebookReach
	if includeReach {
		reach, _ = m.GetImporters(ctx, companyID, c.Name)
	}
	return c, vers, reach, nil
}

func (m *memoryRulebookStore) SetVersionStatus(
	_ context.Context,
	rulebookID string,
	version int,
	status string,
	publishedBy *string,
	publishedAt *time.Time,
	setLive bool,
) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error) {
	c, ok := m.rulebooks[rulebookID]
	if !ok {
		return nil, nil, shderrors.ErrRulebookNotFound
	}
	v, ok := m.versions[rulebookID][version]
	if !ok {
		return nil, nil, shderrors.ErrRulebookNotFound
	}
	if setLive && c.LiveVersion != nil && *c.LiveVersion > 0 && *c.LiveVersion != version {
		if prev := m.versions[rulebookID][*c.LiveVersion]; prev != nil && (prev.Status == "" || prev.Status == domain.RulebookVersionStatusLive) {
			prev.Status = domain.RulebookVersionStatusReplaced
		}
	}
	v.Status = status
	if publishedBy != nil {
		v.PublishedBy = publishedBy
	}
	if publishedAt != nil {
		v.PublishedAt = publishedAt
	}
	if setLive {
		lv := version
		c.LiveVersion = &lv
	}
	cp, vp := *c, *v
	return &cp, &vp, nil
}

func (m *memoryRulebookStore) GetImporters(_ context.Context, companyID, targetName string) (*domain.RulebookReach, error) {
	reach := &domain.RulebookReach{
		FollowingLatest: []domain.RulebookImporter{},
		Pinned:          []domain.RulebookImporter{},
	}
	for _, c := range m.rulebooks {
		if c.CompanyID != companyID || c.IsDeleted {
			continue
		}
		verNum := c.LatestVersion
		if c.LiveVersion != nil && *c.LiveVersion > 0 {
			verNum = *c.LiveVersion
		}
		v := m.versions[c.ID][verNum]
		if v == nil {
			continue
		}
		for _, imp := range v.Imports {
			if imp.TargetName != targetName {
				continue
			}
			item := domain.RulebookImporter{
				Name:          c.Name,
				Version:       v.Version,
				Status:        v.Status,
				PinnedVersion: imp.PinnedVersion,
			}
			if imp.PinnedVersion == nil {
				reach.FollowingLatest = append(reach.FollowingLatest, item)
			} else {
				reach.Pinned = append(reach.Pinned, item)
			}
		}
	}
	return reach, nil
}

type memoryBacktestReader struct {
	threads []postgres.BacktestThreadData
}

func (r *memoryBacktestReader) QueryThreads(_ context.Context, _ string, _ postgres.BacktestThreadSelector) ([]postgres.BacktestThreadData, error) {
	return r.threads, nil
}

const paymentsV1 = `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("payments", [
  buildRule("positive amount", {
    on: "take_payment",
    severity: "critical",
    check({ step, violate }) {
      if (Number(step.context.amount) <= 0) violate("Amount must be positive");
    },
  }),
]);`

const paymentsV2 = `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("payments", [
  buildRule("positive amount", {
    on: "take_payment",
    severity: "critical",
    check({ step, violate }) {
      if (Number(step.context.amount) <= 0) violate("Amount must be positive");
    },
  }),
  buildRule("max amount", {
    on: "take_payment",
    severity: "major",
    check({ step, violate }) {
      if (Number(step.context.amount) > 100) violate("Amount exceeds 100");
    },
  }),
]);`

const refundsImportingPayments = `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("refunds", [
  buildRule("refund <= payment", {
    on: "issue_refund",
    severity: "critical",
    check({ thread, step, violate }) {
      const paid = Number(thread.step("take_payment")?.context.amount ?? 0);
      if (Number(step.context.amount) > paid) violate("Refund exceeds paid");
    },
  }),
], { imports: ["payments"] });`

const checkoutPinnedPayments = `const { rulebook } = require("@threadify/rules");
module.exports = rulebook("checkout", [], { imports: ["payments@1"] });`

func TestRulebookSyncDraftLifecycleConflictAndReach(t *testing.T) {
	ctx := context.Background()
	store := newMemoryRulebookStore()
	codeSvc := NewCodeRulebookService(store, memoryStepLog{}, zap.NewNop())
	api := NewRulebookAPIService(store, nil, codeSvc, nil, zap.NewNop())

	// 1. Sync payments as draft by default; live resolution must reject unpublished draft.
	commit := "abc1234"
	status, resp := api.SyncRulebook(ctx, "u1", "co", "u1", SyncRulebookRequest{
		Source:    "// ts payments v1\n" + paymentsV1,
		Compiled:  paymentsV1,
		Origin:    "cli",
		GitCommit: &commit,
	})
	require.Equal(t, 200, status, "%v", resp)
	syncResp := resp.(SyncRulebookResponse)
	require.True(t, syncResp.Created)
	require.Equal(t, 1, syncResp.RulebookVersion.Version)
	require.Equal(t, domain.RulebookVersionStatusDraft, syncResp.RulebookVersion.Status)
	require.Nil(t, syncResp.Rulebook.LiveVersion)
	require.Contains(t, syncResp.RulebookVersion.Source, "// ts payments v1")

	_, _, err := codeSvc.Resolve(ctx, "payments", 0, "co")
	require.ErrorIs(t, err, ErrNoLiveRulebookVersion)

	// 2. Transition draft -> testing -> live.
	status, resp = api.TransitionStatus(ctx, "co", "u1", "payments", 1, "testing")
	require.Equal(t, 200, status, "%v", resp)
	require.Equal(t, domain.RulebookVersionStatusTesting, resp.(RulebookDetailResponse).Version.Status)

	status, resp = api.TransitionStatus(ctx, "co", "u1", "payments", 1, "live")
	require.Equal(t, 200, status, "%v", resp)
	detail := resp.(RulebookDetailResponse)
	require.Equal(t, domain.RulebookVersionStatusLive, detail.Version.Status)
	require.NotNil(t, detail.Rulebook.LiveVersion)
	require.Equal(t, 1, *detail.Rulebook.LiveVersion)

	// 3. Publish refunds (follows latest payments) and checkout (pinned payments@1).
	status, resp = api.SyncRulebook(ctx, "u1", "co", "u1", SyncRulebookRequest{
		Source:   refundsImportingPayments,
		Compiled: refundsImportingPayments,
		Publish:  true,
	})
	require.Equal(t, 200, status, "%v", resp)

	status, resp = api.SyncRulebook(ctx, "u1", "co", "u1", SyncRulebookRequest{
		Source:   checkoutPinnedPayments,
		Compiled: checkoutPinnedPayments,
		Publish:  true,
	})
	require.Equal(t, 200, status, "%v", resp)

	// 4. Verify reach on payments: 1 following latest (refunds), 1 pinned to v1 (checkout).
	status, resp = api.GetReach(ctx, "co", "payments")
	require.Equal(t, 200, status)
	reach := resp.(*domain.RulebookReach)
	require.Len(t, reach.FollowingLatest, 1)
	require.Equal(t, "refunds", reach.FollowingLatest[0].Name)
	require.Len(t, reach.Pinned, 1)
	require.Equal(t, "checkout", reach.Pinned[0].Name)
	require.Equal(t, 1, *reach.Pinned[0].PinnedVersion)

	// 5. Sync payments v2 (draft), then test conflict when another caller submits stale baseVersion=1.
	base1 := 1
	status, resp = api.SyncRulebook(ctx, "u1", "co", "u1", SyncRulebookRequest{
		Source:      "// ts payments v2\n" + paymentsV2,
		Compiled:    paymentsV2,
		BaseVersion: &base1,
	})
	require.Equal(t, 200, status, "%v", resp)
	require.Equal(t, 2, resp.(SyncRulebookResponse).RulebookVersion.Version)
	require.Equal(t, 1, *resp.(SyncRulebookResponse).Rulebook.LiveVersion, "draft sync must not advance live_version")

	// Stale baseVersion=1 should return 409 Conflict with remote source.
	status, resp = api.SyncRulebook(ctx, "u2", "co", "u2", SyncRulebookRequest{
		Source:      paymentsV1 + "\n// edit",
		Compiled:    paymentsV1,
		BaseVersion: &base1,
	})
	require.Equal(t, 409, status)
	conflict := resp.(SyncConflictResponse)
	require.Equal(t, 1, conflict.ExpectedBaseVersion)
	require.Equal(t, 2, conflict.RemoteLatestVersion)
	require.Contains(t, conflict.RemoteSource, "// ts payments v2")
}

func TestRulebookCircularImportRejected(t *testing.T) {
	ctx := context.Background()
	store := newMemoryRulebookStore()
	codeSvc := NewCodeRulebookService(store, memoryStepLog{}, zap.NewNop())
	api := NewRulebookAPIService(store, nil, codeSvc, nil, zap.NewNop())

	aV1 := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("alpha", [buildRule("r1", { on: "s", check() {} })]);`
	bV1 := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("beta", [buildRule("r2", { on: "s", check() {} })], { imports: ["alpha"] });`
	aCycle := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("alpha", [buildRule("r1", { on: "s", check() {} })], { imports: ["beta"] });`

	status, _ := api.SyncRulebook(ctx, "u1", "co", "u1", SyncRulebookRequest{Compiled: aV1, Publish: true})
	require.Equal(t, 200, status)
	status, _ = api.SyncRulebook(ctx, "u1", "co", "u1", SyncRulebookRequest{Compiled: bV1, Publish: true})
	require.Equal(t, 200, status)
	status, resp := api.SyncRulebook(ctx, "u1", "co", "u1", SyncRulebookRequest{Compiled: aCycle, Publish: true})
	require.Equal(t, 400, status, "%v", resp)
	require.Contains(t, resp.(map[string]any)["errors"].([]string)[0], "circular")
}

func TestBacktestWithLocalImportedOverrideAndPrivateScrubbing(t *testing.T) {
	ctx := context.Background()
	store := newMemoryRulebookStore()
	codeSvc := NewCodeRulebookService(store, memoryStepLog{}, zap.NewNop())

	reader := &memoryBacktestReader{
		threads: []postgres.BacktestThreadData{
			{
				Thread: &domain.Thread{ID: "th-1", RulebookName: "refunds", Status: domain.ThreadStatusCompleted, Refs: map[string]string{"tier": "enterprise"}},
				Steps: []rulebook.Step{
					{Name: "take_payment", Status: "success", Context: map[string]any{"amount": 150, "card": "4111-secret"}, At: "2026-11-26T10:00:00Z"},
					{Name: "issue_refund", Status: "success", Context: map[string]any{"amount": 100}, At: "2026-11-26T10:05:00Z"},
				},
			},
			{
				Thread: &domain.Thread{ID: "th-2", RulebookName: "refunds", Status: domain.ThreadStatusCompleted},
				Steps: []rulebook.Step{
					{Name: "take_payment", Status: "success", Context: map[string]any{"amount": 50}, At: "2026-11-26T11:00:00Z"},
					{Name: "issue_refund", Status: "success", Context: map[string]any{"amount": 80}, At: "2026-11-26T11:05:00Z"},
				},
			},
		},
	}
	api := NewRulebookAPIService(store, nil, codeSvc, reader, zap.NewNop())

	// Publish live payments v1 (only checks > 0) and refunds v1 (imports payments).
	status, _ := api.SyncRulebook(ctx, "u1", "co", "u1", SyncRulebookRequest{Compiled: paymentsV1, Publish: true})
	require.Equal(t, 200, status)
	status, _ = api.SyncRulebook(ctx, "u1", "co", "u1", SyncRulebookRequest{Compiled: refundsImportingPayments, Publish: true})
	require.Equal(t, 200, status)

	// Backtest refunds with a local unsynced override for payments (paymentsV2 adds max amount <= 100).
	status, resp := api.BacktestRulebook(ctx, "co", BacktestRulebookRequest{
		Compiled: refundsImportingPayments,
		Overrides: map[string]BacktestOverride{
			"payments": {Compiled: paymentsV2},
		},
		PrivateKeys: []string{"card"},
	})
	require.Equal(t, 200, status, "%v", resp)
	bt := resp.(BacktestRulebookResponse)
	require.Equal(t, 2, bt.ThreadsEvaluated)
	require.Equal(t, 0, bt.WouldPass)
	require.Equal(t, 2, bt.WouldFail)
	require.Equal(t, 1, bt.BaselineViolations, "baseline only violates th-2 refund > paid")
	require.Equal(t, 2, bt.CandidateViolations, "candidate also violates th-1 via overridden paymentsV2")
	require.Equal(t, 1, bt.NewViolations)
	require.Equal(t, 0, bt.ResolvedViolations)
	require.Equal(t, 1, bt.UnchangedViolations)
	require.Equal(t, []string{"payments"}, bt.OverridesUsed)
	require.Len(t, bt.Examples, 2)
	require.Equal(t, "payments", bt.Examples[0].Added[0].SourceRulebook)
	require.Equal(t, "max amount", bt.Examples[0].Added[0].Rule)
}

func TestPublishingMarksReplacedAndLiveCannotBeArchived(t *testing.T) {
	ctx := context.Background()
	store := newMemoryRulebookStore()
	codeSvc := NewCodeRulebookService(store, memoryStepLog{}, zap.NewNop())
	api := NewRulebookAPIService(store, nil, codeSvc, nil, zap.NewNop())
	versionStatus := func(v int) string {
		status, resp := api.GetRulebook(ctx, "co", "payments", &v, "")
		require.Equal(t, 200, status, "%v", resp)
		return resp.(RulebookDetailResponse).Version.Status
	}

	// v1 is synced and published in one go.
	status, resp := api.SyncRulebook(ctx, "u1", "co", "u1", SyncRulebookRequest{Compiled: paymentsV1, Publish: true})
	require.Equal(t, 200, status, "%v", resp)

	// The live version can't be archived: threads would keep using it.
	status, resp = api.TransitionStatus(ctx, "co", "u1", "payments", 1, "archived")
	require.Equal(t, 400, status)
	require.Contains(t, resp.(map[string]string)["message"], "Publish another version")
	require.Equal(t, domain.RulebookVersionStatusLive, versionStatus(1))

	// A draft doesn't replace anything; publishing it does.
	status, resp = api.SyncRulebook(ctx, "u1", "co", "u1", SyncRulebookRequest{Compiled: paymentsV2})
	require.Equal(t, 200, status, "%v", resp)
	require.Equal(t, domain.RulebookVersionStatusLive, versionStatus(1))
	status, resp = api.TransitionStatus(ctx, "co", "u1", "payments", 2, "live")
	require.Equal(t, 200, status, "%v", resp)
	require.Equal(t, domain.RulebookVersionStatusReplaced, versionStatus(1))
	require.Equal(t, domain.RulebookVersionStatusLive, versionStatus(2))

	// Rolling back: v1 goes live again and v2 becomes the replaced one.
	status, resp = api.TransitionStatus(ctx, "co", "u1", "payments", 1, "live")
	require.Equal(t, 200, status, "%v", resp)
	require.Equal(t, 1, *resp.(RulebookDetailResponse).Rulebook.LiveVersion)
	require.Equal(t, domain.RulebookVersionStatusReplaced, versionStatus(2))
	resolved, _, err := codeSvc.Resolve(ctx, "payments", 0, "co")
	require.NoError(t, err)
	require.Equal(t, 1, resolved)

	// A replaced version can be archived, and threads that name it still resolve.
	status, resp = api.TransitionStatus(ctx, "co", "u1", "payments", 2, "archived")
	require.Equal(t, 200, status, "%v", resp)
	named, _, err := codeSvc.Resolve(ctx, "payments", 2, "co")
	require.NoError(t, err)
	require.Equal(t, 2, named)

	// `rule sync --publish` of a new version replaces the current live one too.
	status, resp = api.SyncRulebook(ctx, "u1", "co", "u1", SyncRulebookRequest{Compiled: paymentsV2 + "\n// v3", Publish: true})
	require.Equal(t, 200, status, "%v", resp)
	require.Equal(t, 3, resp.(SyncRulebookResponse).RulebookVersion.Version)
	require.Equal(t, domain.RulebookVersionStatusReplaced, versionStatus(1))
	require.Equal(t, domain.RulebookVersionStatusArchived, versionStatus(2), "archived stays archived")
	require.Equal(t, domain.RulebookVersionStatusLive, versionStatus(3))
}

// resultsBacktestReader records which version results were asked for.
type resultsBacktestReader struct {
	memoryBacktestReader
	name    string
	version int
	since   time.Time
}

func (r *resultsBacktestReader) VersionResults(_ context.Context, _ string, name string, version int, since time.Time, _ int) (*postgres.RulebookResults, error) {
	r.name, r.version, r.since = name, version, since
	return &postgres.RulebookResults{
		Threads: postgres.RulebookResultCounts{Total: 3, Violated: 1, Clean: 1, Running: 1},
		Rules:   []postgres.RulebookRuleCount{{Rule: "approve-first", Violations: 1, Threads: 1}},
		Recent:  []postgres.RulebookRecentViolation{{ThreadID: "t1", Rule: "approve-first", Message: "No approval"}},
	}, nil
}

func TestRulebookResultsPicksTheVersion(t *testing.T) {
	ctx := context.Background()
	store := newMemoryRulebookStore()
	codeSvc := NewCodeRulebookService(store, memoryStepLog{}, zap.NewNop())
	reader := &resultsBacktestReader{}
	api := NewRulebookAPIService(store, nil, codeSvc, reader, zap.NewNop())
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

	// No results without a store that can count them.
	status, _ := NewRulebookAPIService(store, nil, codeSvc, nil, zap.NewNop()).GetResults(ctx, "co", "payments", nil, 0, now)
	require.Equal(t, 503, status)

	status, _ = api.GetResults(ctx, "co", "payments", nil, 0, now)
	require.Equal(t, 404, status)

	status, resp := api.SyncRulebook(ctx, "u1", "co", "u1", SyncRulebookRequest{Compiled: paymentsV1, Publish: true})
	require.Equal(t, 200, status, "%v", resp)
	status, resp = api.SyncRulebook(ctx, "u1", "co", "u1", SyncRulebookRequest{Compiled: paymentsV2})
	require.Equal(t, 200, status, "%v", resp)

	// Without a version: the live one, not the newer draft. Default 30 days.
	status, resp = api.GetResults(ctx, "co", "payments", nil, 0, now)
	require.Equal(t, 200, status, "%v", resp)
	out := resp.(RulebookResultsResponse)
	require.Equal(t, 1, out.Version)
	require.Equal(t, 30, out.Days)
	require.Equal(t, now.Add(-30*24*time.Hour), out.Since)
	require.Equal(t, "payments", reader.name)
	require.Equal(t, 1, reader.version)
	require.Equal(t, 1, out.Threads.Violated)
	require.Len(t, out.Recent, 1)

	// A named version and window.
	v := 2
	status, resp = api.GetResults(ctx, "co", "payments", &v, 7, now)
	require.Equal(t, 200, status, "%v", resp)
	require.Equal(t, 2, reader.version)
	require.Equal(t, now.Add(-7*24*time.Hour), reader.since)

	missing := 9
	status, _ = api.GetResults(ctx, "co", "payments", &missing, 0, now)
	require.Equal(t, 404, status)
	status, _ = api.GetResults(ctx, "co", "payments", nil, 400, now)
	require.Equal(t, 400, status)
}

type recordingBacktestReader struct {
	lastSelector postgres.BacktestThreadSelector
}

func (r *recordingBacktestReader) QueryThreads(_ context.Context, _ string, sel postgres.BacktestThreadSelector) ([]postgres.BacktestThreadData, error) {
	r.lastSelector = sel
	return nil, nil
}

func TestBacktestDefaultsToOwnRulebookAndSupportsWildcard(t *testing.T) {
	ctx := context.Background()
	store := newMemoryRulebookStore()
	codeSvc := NewCodeRulebookService(store, memoryStepLog{}, zap.NewNop())
	reader := &recordingBacktestReader{}
	api := NewRulebookAPIService(store, nil, codeSvc, reader, zap.NewNop())

	// Default with no explicit filters -> scoped to candidate rulebook's own rulebook.
	status, _ := api.BacktestRulebook(ctx, "co", BacktestRulebookRequest{
		Compiled:  paymentsV1,
		Selectors: postgres.BacktestThreadSelector{Limit: 20},
	})
	require.Equal(t, 200, status)
	require.Equal(t, "payments", reader.lastSelector.Rulebook)

	// Explicit wildcard "*" -> queries across all rulebooks.
	status, _ = api.BacktestRulebook(ctx, "co", BacktestRulebookRequest{
		Compiled:  paymentsV1,
		Selectors: postgres.BacktestThreadSelector{Rulebook: "*", Limit: 20},
	})
	require.Equal(t, 200, status)
	require.Equal(t, "", reader.lastSelector.Rulebook)

	// Explicit parent rulebook -> preserves requested rulebook.
	status, _ = api.BacktestRulebook(ctx, "co", BacktestRulebookRequest{
		Compiled:  paymentsV1,
		Selectors: postgres.BacktestThreadSelector{Rulebook: "refunds", Limit: 20},
	})
	require.Equal(t, 200, status)
	require.Equal(t, "refunds", reader.lastSelector.Rulebook)
}

type teamAwareRulebookStore struct {
	*memoryRulebookStore
	teamsBySlug map[string]*teams.Team
}

func (s *teamAwareRulebookStore) ResolveTeam(_ context.Context, _, idOrSlug string) (*teams.Team, error) {
	if t, ok := s.teamsBySlug[idOrSlug]; ok {
		return t, nil
	}
	return nil, teams.ErrNotFound
}

func TestSyncRulebookTeamResolution(t *testing.T) {
	now := time.Now()
	store := &teamAwareRulebookStore{
		memoryRulebookStore: newMemoryRulebookStore(),
		teamsBySlug: map[string]*teams.Team{
			"payments-team": {ID: "team-pay-id", Slug: "payments-team"},
			"deleted-team":  {ID: "team-del-id", Slug: "deleted-team", DeletedAt: &now},
		},
	}
	codeSvc := NewCodeRulebookService(store, memoryStepLog{}, zap.NewNop())
	api := NewRulebookAPIService(store, nil, codeSvc, nil, zap.NewNop())

	// 1. Explicit team slug resolves to team ID.
	status, resp := api.SyncRulebook(context.Background(), "u1", "co", "u1", SyncRulebookRequest{
		Compiled: paymentsV1,
		Team:     "payments-team",
	})
	require.Equal(t, 200, status, "%v", resp)
	saved, err := store.GetByNameAndCompany(context.Background(), "payments", "co")
	require.NoError(t, err)
	require.Equal(t, "team-pay-id", saved.TeamID)

	// 2. Deleted team slug returns 400.
	status, _ = api.SyncRulebook(context.Background(), "u1", "co", "u1", SyncRulebookRequest{
		Compiled: refundsImportingPayments,
		Team:     "deleted-team",
	})
	require.Equal(t, 400, status)

	// 3. Unknown team slug returns 404.
	status, _ = api.SyncRulebook(context.Background(), "u1", "co", "u1", SyncRulebookRequest{
		Compiled: refundsImportingPayments,
		Team:     "no-such-team",
	})
	require.Equal(t, 404, status)

	// 4. Empty req.Team falls back to caller's CtxTeamID from ctx (same-team import succeeds).
	ctxWithTeam := context.WithValue(context.Background(), sharedauth.CtxTeamID, "team-pay-id")
	ctxWithTeam = context.WithValue(ctxWithTeam, sharedauth.CtxSeesAllTeams, false)
	status, resp = api.SyncRulebook(ctxWithTeam, "u1", "co", "u1", SyncRulebookRequest{
		Compiled: refundsImportingPayments,
	})
	require.Equal(t, 200, status, "%v", resp)
	savedRefunds, err := store.GetByNameAndCompany(context.Background(), "refunds", "co")
	require.NoError(t, err)
	require.Equal(t, "team-pay-id", savedRefunds.TeamID)
}

func TestRulebookTeamWriteAndImportEnforcement(t *testing.T) {
	store := &teamAwareRulebookStore{
		memoryRulebookStore: newMemoryRulebookStore(),
		teamsBySlug: map[string]*teams.Team{
			"team-a": {ID: "team-a-id", Slug: "team-a"},
			"team-b": {ID: "team-b-id", Slug: "team-b"},
		},
	}
	codeSvc := NewCodeRulebookService(store, memoryStepLog{}, zap.NewNop())
	api := NewRulebookAPIService(store, nil, codeSvc, nil, zap.NewNop())
	rulebookSvc := NewRulebookService(store, nil, zap.NewNop())

	adminCtx := context.WithValue(context.Background(), sharedauth.CtxTeamID, "team-default")
	adminCtx = context.WithValue(adminCtx, sharedauth.CtxSeesAllTeams, true)

	teamACtx := context.WithValue(context.Background(), sharedauth.CtxTeamID, "team-a-id")
	teamACtx = context.WithValue(teamACtx, sharedauth.CtxSeesAllTeams, false)

	teamBCtx := context.WithValue(context.Background(), sharedauth.CtxTeamID, "team-b-id")
	teamBCtx = context.WithValue(teamBCtx, sharedauth.CtxSeesAllTeams, false)

	// Admin creates "payments" in team-a (published live).
	status, resp := api.SyncRulebook(adminCtx, "admin", "co", "admin", SyncRulebookRequest{
		Compiled: paymentsV1,
		Publish:  true,
		Team:     "team-a",
	})
	require.Equal(t, 200, status, "%v", resp)
	payments, err := store.GetByNameAndCompany(context.Background(), "payments", "co")
	require.NoError(t, err)
	require.Equal(t, "team-a-id", payments.TeamID)

	// Team B non-admin cannot sync an update to team-a's rulebook.
	status, _ = api.SyncRulebook(teamBCtx, "u-b", "co", "u-b", SyncRulebookRequest{
		Compiled: paymentsV2,
	})
	require.Equal(t, 403, status)

	// Team B non-admin cannot transition status of team-a's rulebook.
	status, _ = api.TransitionStatus(teamBCtx, "co", "u-b", "payments", 1, domain.RulebookVersionStatusArchived)
	require.Equal(t, 403, status)

	// Team B non-admin cannot update/delete/delete-version of team-a's rulebook via RulebookService.
	status, _ = rulebookSvc.UpdateRulebook(teamBCtx, payments.ID, "co", "u-b", paymentsV2)
	require.Equal(t, 403, status)
	status, _ = rulebookSvc.DeleteRulebook(teamBCtx, payments.ID, "co")
	require.Equal(t, 403, status)
	status, _ = rulebookSvc.DeleteRulebookVersion(teamBCtx, payments.ID, 1, "co")
	require.Equal(t, 403, status)

	// Team B non-admin cannot create a new rulebook specifying team-a.
	standaloneJS := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("shipping", [
  buildRule("check", { on: "ship", check() {} }),
]);`
	status, _ = api.SyncRulebook(teamBCtx, "u-b", "co", "u-b", SyncRulebookRequest{
		Compiled: standaloneJS,
		Team:     "team-a",
	})
	require.Equal(t, 403, status)

	// Team B non-admin cannot import team-a's rulebook (both draft and live publish).
	status, _ = api.SyncRulebook(teamBCtx, "u-b", "co", "u-b", SyncRulebookRequest{
		Compiled: refundsImportingPayments,
		Publish:  false,
	})
	require.Equal(t, 403, status)
	status, _ = api.SyncRulebook(teamBCtx, "u-b", "co", "u-b", SyncRulebookRequest{
		Compiled: refundsImportingPayments,
		Publish:  true,
	})
	require.Equal(t, 403, status)

	// Team B non-admin cannot create a code rulebook importing team-a via RulebookService.
	status, _ = rulebookSvc.CreateRulebook(teamBCtx, "u-b", "co", "u-b", refundsImportingPayments)
	require.Equal(t, 403, status)

	// Team A non-admin CAN import team-a's rulebook and update its own rulebook.
	status, resp = api.SyncRulebook(teamACtx, "u-a", "co", "u-a", SyncRulebookRequest{
		Compiled: refundsImportingPayments,
		Publish:  true,
	})
	require.Equal(t, 200, status, "%v", resp)

	// Admin CAN update team-a's rulebook.
	status, resp = api.SyncRulebook(adminCtx, "admin", "co", "admin", SyncRulebookRequest{
		Compiled: paymentsV2,
		Publish:  true,
	})
	require.Equal(t, 200, status, "%v", resp)

	// Non-admin with empty callerTeamID fails closed (403) on rulebook creation.
	noTeamNonAdminCtx := context.WithValue(context.Background(), sharedauth.CtxSeesAllTeams, false)
	status, _ = api.SyncRulebook(noTeamNonAdminCtx, "u-x", "co", "u-x", SyncRulebookRequest{
		Compiled: standaloneJS,
	})
	require.Equal(t, 403, status)
	status, _ = rulebookSvc.CreateRulebook(noTeamNonAdminCtx, "u-x", "co", "u-x", standaloneJS)
	require.Equal(t, 403, status)
}

func TestBacktestTransitiveImportAndOverrideTeamChecksAndCohortScope(t *testing.T) {
	store := &teamAwareRulebookStore{
		memoryRulebookStore: newMemoryRulebookStore(),
		teamsBySlug: map[string]*teams.Team{
			"team-a": {ID: "team-a-id", Slug: "team-a"},
			"team-b": {ID: "team-b-id", Slug: "team-b"},
		},
	}
	codeSvc := NewCodeRulebookService(store, memoryStepLog{}, zap.NewNop())
	reader := &memoryBacktestReader{threads: refundsCohort()}
	api := NewRulebookAPIService(store, nil, codeSvc, reader, zap.NewNop())

	adminCtx := context.WithValue(context.Background(), sharedauth.CtxSeesAllTeams, true)
	teamACtx := context.WithValue(context.Background(), sharedauth.CtxTeamID, "team-a-id")
	teamACtx = context.WithValue(teamACtx, sharedauth.CtxSeesAllTeams, false)

	// Admin publishes secret (team-b) and bridge (team-a, importing secret).
	secretJS := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("secret_b", [buildRule("r", { on: "take_payment", check() {} })]);`
	bridgeJS := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("bridge_a", [buildRule("r", { on: "take_payment", check() {} })], { imports: ["secret_b"] });`
	candJS := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("cand_a", [buildRule("r", { on: "take_payment", check() {} })], { imports: ["bridge_a"] });`

	st, resp := api.SyncRulebook(adminCtx, "admin", "co", "admin", SyncRulebookRequest{Compiled: secretJS, Publish: true, Team: "team-b"})
	require.Equal(t, 200, st, "%v", resp)
	// Admins do not bypass sharing checks: syncing team-a's bridge importing private team-b secret_b is refused.
	st, _ = api.SyncRulebook(adminCtx, "admin", "co", "admin", SyncRulebookRequest{Compiled: bridgeJS, Publish: true, Team: "team-a"})
	require.Equal(t, 403, st)
	// Share secret_b with team-a, publish bridge_a, then unshare secret_b to simulate a revoked transitive share.
	st, resp = api.UpdateSharing(adminCtx, "co", "admin", "secret_b", UpdateRulebookSharingRequest{Sharing: domain.RulebookSharingTeams, Teams: []string{"team-a"}})
	require.Equal(t, 200, st, "%v", resp)
	st, resp = api.SyncRulebook(adminCtx, "admin", "co", "admin", SyncRulebookRequest{Compiled: bridgeJS, Publish: true, Team: "team-a"})
	require.Equal(t, 200, st, "%v", resp)
	st, resp = api.UpdateSharing(adminCtx, "co", "admin", "secret_b", UpdateRulebookSharingRequest{Sharing: domain.RulebookSharingPrivate})
	require.Equal(t, 200, st, "%v", resp)

	// 1. Transitive import of team-b's rulebook via team-a's bridge_a must return 403.
	st, _ = api.BacktestRulebook(teamACtx, "co", BacktestRulebookRequest{Compiled: candJS})
	require.Equal(t, 403, st)

	// 2. Local override of bridge_a that still transitively imports team-b's secret_b must return 403.
	st, _ = api.BacktestRulebook(teamACtx, "co", BacktestRulebookRequest{
		Compiled:  candJS,
		Overrides: map[string]BacktestOverride{"bridge_a": {Compiled: bridgeJS}},
	})
	require.Equal(t, 403, st)

	// 3. loadCohort (GeneratePaths / GenerateDraft) must reject another team's sel.Rulebook with 403.
	st, _ = api.GeneratePaths(teamACtx, "co", GeneratePathsRequest{
		Selectors: postgres.BacktestThreadSelector{Rulebook: "secret_b"},
	})
	require.Equal(t, 403, st)
}
