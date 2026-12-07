package service

import (
	"context"
	"strings"
	"testing"
	"time"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/domain"
	serror "threadify-go/shared/errors"
	mgmtdomain "threadify-go/shared/management/domain"
	"threadify-go/shared/repository"

	"go.uber.org/zap"
)

type stubServiceAccountRepo struct {
	mgmtdomain.ServiceAccountRepository
	created *mgmtdomain.ServiceAccount
	updated *mgmtdomain.ServiceAccount
	deleted string
	stored  *mgmtdomain.ServiceAccount
	byID    map[string]*mgmtdomain.ServiceAccount
	list    []*mgmtdomain.ServiceAccount
}

func (r *stubServiceAccountRepo) CreateWithRole(_ context.Context, sa *mgmtdomain.ServiceAccount, _, _ string) error {
	cp := *sa
	r.created = &cp
	return nil
}

func (r *stubServiceAccountRepo) FindByID(_ context.Context, id string) (*mgmtdomain.ServiceAccount, error) {
	if r.byID != nil {
		if sa, ok := r.byID[id]; ok {
			cp := *sa
			return &cp, nil
		}
		return nil, serror.ErrServiceAccountNotFound
	}
	if r.stored == nil {
		return nil, serror.ErrServiceAccountNotFound
	}
	cp := *r.stored
	return &cp, nil
}

func (r *stubServiceAccountRepo) FindByCompanyID(_ context.Context, _ string) ([]*mgmtdomain.ServiceAccount, error) {
	return r.list, nil
}

func (r *stubServiceAccountRepo) FindByCompanyAndTeamID(_ context.Context, _, teamID string) ([]*mgmtdomain.ServiceAccount, error) {
	var out []*mgmtdomain.ServiceAccount
	for _, sa := range r.list {
		if sa != nil && sa.TeamID == teamID {
			out = append(out, sa)
		}
	}
	return out, nil
}

func (r *stubServiceAccountRepo) UpdateScoped(
	ctx context.Context,
	id, companyID, name string,
	description *string,
	isActive bool,
	requestedTeamID string,
	updatedAt time.Time,
	restricted bool,
	callerTeam string,
) (*mgmtdomain.ServiceAccount, error) {
	sa, err := r.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if sa.CompanyID != companyID {
		return nil, ErrUnauthorized
	}
	if restricted && (callerTeam == "" || sa.TeamID == "" || sa.TeamID != callerTeam) {
		return nil, ErrForbidden
	}
	if name == "" {
		return nil, ErrServiceAccountNameRequired
	}
	if tid := strings.TrimSpace(requestedTeamID); tid != "" {
		if restricted && (callerTeam == "" || tid != callerTeam) {
			return nil, ErrForbidden
		}
		sa.TeamID = tid
	}
	sa.Name = name
	sa.Description = description
	sa.IsActive = isActive
	sa.UpdatedAt = updatedAt
	cp := *sa
	r.updated = &cp
	return sa, nil
}

func (r *stubServiceAccountRepo) DeleteScoped(ctx context.Context, id, companyID string, restricted bool, callerTeam string) error {
	sa, err := r.FindByID(ctx, id)
	if err != nil {
		return err
	}
	if sa.CompanyID != companyID {
		return ErrUnauthorized
	}
	if restricted && (callerTeam == "" || sa.TeamID == "" || sa.TeamID != callerTeam) {
		return ErrForbidden
	}
	r.deleted = id
	return nil
}

type stubUserRoleRepo struct {
	mgmtdomain.UserRoleRepository
}

type stubAPIKeyRepo struct {
	mgmtdomain.APIKeyRepository
	created   *mgmtdomain.APIKey
	createdSA *mgmtdomain.ServiceAccount
	byID      map[string]*mgmtdomain.APIKey
	list      []*mgmtdomain.APIKey
	saByID    map[string]*mgmtdomain.ServiceAccount
	revoked   string
}

func (r *stubAPIKeyRepo) CreateForExistingServiceAccount(_ context.Context, k *mgmtdomain.APIKey, restricted bool, callerTeam string) error {
	if k.ServiceAccountID == nil {
		return ErrServiceAccountNotFound
	}
	sa := r.saByID[*k.ServiceAccountID]
	if sa == nil {
		return ErrServiceAccountNotFound
	}
	if sa.CompanyID != k.CompanyID {
		return ErrUnauthorizedCompany
	}
	if restricted && (callerTeam == "" || sa.TeamID == "" || sa.TeamID != callerTeam) {
		return ErrForbidden
	}
	cp := *k
	r.created = &cp
	return nil
}

func (r *stubAPIKeyRepo) CreateWithNewServiceAccountAndRole(_ context.Context, sa *mgmtdomain.ServiceAccount, _, _ string, k *mgmtdomain.APIKey) error {
	cpSA := *sa
	r.createdSA = &cpSA
	cp := *k
	r.created = &cp
	return nil
}

func (r *stubAPIKeyRepo) FindByCompanyID(_ context.Context, _ string) ([]*mgmtdomain.APIKey, error) {
	return r.list, nil
}

func (r *stubAPIKeyRepo) FindByCompanyAndTeamScope(_ context.Context, _, teamID, userID string) ([]*mgmtdomain.APIKey, error) {
	var out []*mgmtdomain.APIKey
	for _, k := range r.list {
		if k == nil {
			continue
		}
		if k.ServiceAccountID != nil && *k.ServiceAccountID != "" {
			if sa := r.saByID[*k.ServiceAccountID]; sa != nil && sa.TeamID == teamID {
				out = append(out, k)
			}
		} else if userID != "" && k.UserID != nil && *k.UserID == userID {
			out = append(out, k)
		}
	}
	return out, nil
}

func (r *stubAPIKeyRepo) RevokeScoped(_ context.Context, keyID, companyID string, restricted bool, callerTeam, callerUserID string) error {
	k := r.byID[keyID]
	if k == nil {
		return ErrApiKeyNotFound
	}
	if k.CompanyID != companyID {
		return ErrUnauthorized
	}
	if restricted {
		if callerTeam == "" {
			return ErrForbidden
		}
		if k.ServiceAccountID != nil && *k.ServiceAccountID != "" {
			sa := r.saByID[*k.ServiceAccountID]
			if sa == nil || sa.CompanyID != companyID || sa.TeamID != callerTeam {
				return ErrForbidden
			}
		} else if callerUserID == "" || k.UserID == nil || *k.UserID != callerUserID {
			return ErrForbidden
		}
	}
	r.revoked = keyID
	return nil
}

type stubProfileTypeRepo struct {
	repository.EntityProfileTypeRepository
	existing *domain.EntityProfileType
	archived string
}

func (r *stubProfileTypeRepo) ArchiveProfileTypeBySlug(ctx context.Context, _, _ string) (bool, error) {
	if r.existing == nil {
		return false, serror.ErrEntityProfileTypeNotFound
	}
	if err := requireTeamAccess(ctx, r.existing.TeamID); err != nil {
		return false, nil
	}
	r.archived = r.existing.ID
	return true, nil
}

func adminCtx(teamID string) context.Context {
	ctx := context.WithValue(context.Background(), sharedauth.CtxTeamID, teamID)
	return context.WithValue(ctx, sharedauth.CtxSeesAllTeams, true)
}

func memberCtx(teamID string) context.Context {
	ctx := context.WithValue(context.Background(), sharedauth.CtxTeamID, teamID)
	return context.WithValue(ctx, sharedauth.CtxSeesAllTeams, false)
}

func TestServiceAccountTeamIDResolutionAndUpdatePreservation(t *testing.T) {
	repo := &stubServiceAccountRepo{}
	svc := NewServiceAccountService(zap.NewNop(), repo, &stubUserRoleRepo{})

	// Admin: explicit TeamID takes precedence over caller context.
	ctxAdmin := adminCtx("team-ctx")
	sa, err := svc.CreateServiceAccount(ctxAdmin, "co-1", "u-1", &mgmtdomain.CreateServiceAccountCmd{
		Name:   "svc-explicit",
		Role:   "reader",
		TeamID: "team-explicit",
	})
	if err != nil {
		t.Fatalf("create explicit team: %v", err)
	}
	if sa.TeamID != "team-explicit" || repo.created.TeamID != "team-explicit" {
		t.Fatalf("expected team-explicit, got sa=%q repo=%q", sa.TeamID, repo.created.TeamID)
	}

	// Empty req.TeamID falls back to caller's CtxTeamID.
	sa, err = svc.CreateServiceAccount(ctxAdmin, "co-1", "u-1", &mgmtdomain.CreateServiceAccountCmd{
		Name: "svc-ctx",
		Role: "reader",
	})
	if err != nil {
		t.Fatalf("create ctx team: %v", err)
	}
	if sa.TeamID != "team-ctx" || repo.created.TeamID != "team-ctx" {
		t.Fatalf("expected team-ctx, got sa=%q repo=%q", sa.TeamID, repo.created.TeamID)
	}

	// Update with empty TeamID preserves existing TeamID.
	repo.stored = &mgmtdomain.ServiceAccount{
		ID:        "sa-1",
		CompanyID: "co-1",
		TeamID:    "team-existing",
		Name:      "old",
		IsActive:  true,
	}
	updated, err := svc.UpdateServiceAccount(ctxAdmin, "sa-1", "co-1", &mgmtdomain.UpdateServiceAccountCmd{
		Name:     "renamed",
		IsActive: true,
	})
	if err != nil {
		t.Fatalf("update preserve team: %v", err)
	}
	if updated.TeamID != "team-existing" || repo.updated.TeamID != "team-existing" {
		t.Fatalf("expected team-existing preserved, got updated=%q repo=%q", updated.TeamID, repo.updated.TeamID)
	}

	// Admin update with explicit TeamID replaces existing TeamID.
	updated, err = svc.UpdateServiceAccount(ctxAdmin, "sa-1", "co-1", &mgmtdomain.UpdateServiceAccountCmd{
		Name:     "moved",
		IsActive: true,
		TeamID:   "team-new",
	})
	if err != nil {
		t.Fatalf("update new team: %v", err)
	}
	if updated.TeamID != "team-new" || repo.updated.TeamID != "team-new" {
		t.Fatalf("expected team-new, got updated=%q repo=%q", updated.TeamID, repo.updated.TeamID)
	}
}

func TestServiceAccountNonAdminTeamEnforcement(t *testing.T) {
	saA := &mgmtdomain.ServiceAccount{ID: "sa-a", CompanyID: "co-1", TeamID: "team-a", Name: "A", IsActive: true}
	saB := &mgmtdomain.ServiceAccount{ID: "sa-b", CompanyID: "co-1", TeamID: "team-b", Name: "B", IsActive: true}
	repo := &stubServiceAccountRepo{
		byID: map[string]*mgmtdomain.ServiceAccount{"sa-a": saA, "sa-b": saB},
		list: []*mgmtdomain.ServiceAccount{saA, saB},
	}
	svc := NewServiceAccountService(zap.NewNop(), repo, &stubUserRoleRepo{})
	ctxA := memberCtx("team-a")

	// Non-admin cannot create SA in another team.
	if _, err := svc.CreateServiceAccount(ctxA, "co-1", "u-1", &mgmtdomain.CreateServiceAccountCmd{
		Name: "bad", Role: "reader", TeamID: "team-b",
	}); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden creating SA in other team, got %v", err)
	}

	// Non-admin can create SA in own team (empty defaults to own team).
	sa, err := svc.CreateServiceAccount(ctxA, "co-1", "u-1", &mgmtdomain.CreateServiceAccountCmd{
		Name: "good", Role: "reader",
	})
	if err != nil || sa.TeamID != "team-a" {
		t.Fatalf("expected own-team create to succeed, got sa=%+v err=%v", sa, err)
	}

	// Non-admin list only sees own team's SAs.
	listed, err := svc.ListServiceAccounts(ctxA, "co-1")
	if err != nil || len(listed) != 1 || listed[0].ID != "sa-a" {
		t.Fatalf("expected only sa-a, got %+v err=%v", listed, err)
	}

	// Non-admin cannot get, update, or delete other team's SA.
	if _, err := svc.GetServiceAccount(ctxA, "sa-b", "co-1"); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden getting other team SA, got %v", err)
	}
	if _, err := svc.UpdateServiceAccount(ctxA, "sa-b", "co-1", &mgmtdomain.UpdateServiceAccountCmd{Name: "x", IsActive: true}); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden updating other team SA, got %v", err)
	}
	if err := svc.DeleteServiceAccount(ctxA, "sa-b", "co-1"); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden deleting other team SA, got %v", err)
	}

	// Non-admin cannot move own team's SA to another team.
	if _, err := svc.UpdateServiceAccount(ctxA, "sa-a", "co-1", &mgmtdomain.UpdateServiceAccountCmd{Name: "x", IsActive: true, TeamID: "team-b"}); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden moving own SA to other team, got %v", err)
	}

	// Non-admin can update and delete own team's SA.
	if _, err := svc.UpdateServiceAccount(ctxA, "sa-a", "co-1", &mgmtdomain.UpdateServiceAccountCmd{Name: "renamed", IsActive: true}); err != nil {
		t.Fatalf("expected own-team update to succeed, got %v", err)
	}
	if err := svc.DeleteServiceAccount(ctxA, "sa-a", "co-1"); err != nil || repo.deleted != "sa-a" {
		t.Fatalf("expected own-team delete to succeed, got deleted=%q err=%v", repo.deleted, err)
	}
}

func TestAPIKeyAutoCreatedServiceAccountUsesTeamID(t *testing.T) {
	keys := &stubAPIKeyRepo{}
	saRepo := &stubServiceAccountRepo{}
	svc := NewAPIKeyService(keys, saRepo, &stubUserRoleRepo{}, nil, zap.NewNop())

	// Admin: explicit TeamID on CreateAPIKeyCmd.
	ctxAdmin := adminCtx("team-ctx")
	_, err := svc.CreateAPIKey(ctxAdmin, "u-1", "co-1", &mgmtdomain.CreateAPIKeyCmd{
		Name:   "auto-explicit",
		TeamID: "team-req",
	})
	if err != nil {
		t.Fatalf("create api key explicit team: %v", err)
	}
	if keys.createdSA == nil || keys.createdSA.TeamID != "team-req" {
		t.Fatalf("expected auto-SA team-req, got %+v", keys.createdSA)
	}

	// Fallback to CtxTeamID from context.
	keys.createdSA = nil
	_, err = svc.CreateAPIKey(ctxAdmin, "u-1", "co-1", &mgmtdomain.CreateAPIKeyCmd{
		Name: "auto-ctx",
	})
	if err != nil {
		t.Fatalf("create api key ctx team: %v", err)
	}
	if keys.createdSA == nil || keys.createdSA.TeamID != "team-ctx" {
		t.Fatalf("expected auto-SA team-ctx, got %+v", keys.createdSA)
	}
}

func TestAPIKeyNonAdminTeamEnforcement(t *testing.T) {
	saAID := "sa-a"
	saBID := "sa-b"
	otherUID := "u-other"
	saA := &mgmtdomain.ServiceAccount{ID: saAID, CompanyID: "co-1", TeamID: "team-a", Name: "A", IsActive: true}
	saB := &mgmtdomain.ServiceAccount{ID: saBID, CompanyID: "co-1", TeamID: "team-b", Name: "B", IsActive: true}
	keyA := &mgmtdomain.APIKey{ID: "k-a", CompanyID: "co-1", ServiceAccountID: &saAID, Name: "Key A"}
	keyB := &mgmtdomain.APIKey{ID: "k-b", CompanyID: "co-1", ServiceAccountID: &saBID, Name: "Key B"}
	keyPersonalOther := &mgmtdomain.APIKey{ID: "k-u", CompanyID: "co-1", UserID: &otherUID, Name: "Other User Key"}

	keyRepo := &stubAPIKeyRepo{
		byID:   map[string]*mgmtdomain.APIKey{"k-a": keyA, "k-b": keyB, "k-u": keyPersonalOther},
		list:   []*mgmtdomain.APIKey{keyA, keyB, keyPersonalOther},
		saByID: map[string]*mgmtdomain.ServiceAccount{"sa-a": saA, "sa-b": saB},
	}
	saRepo := &stubServiceAccountRepo{
		byID: map[string]*mgmtdomain.ServiceAccount{"sa-a": saA, "sa-b": saB},
		list: []*mgmtdomain.ServiceAccount{saA, saB},
	}
	svc := NewAPIKeyService(keyRepo, saRepo, &stubUserRoleRepo{}, nil, zap.NewNop())
	ctxA := memberCtx("team-a")

	// Non-admin cannot create API key for another team's SA.
	if _, err := svc.CreateAPIKey(ctxA, "u-1", "co-1", &mgmtdomain.CreateAPIKeyCmd{
		Name: "bad-sa", ServiceAccountID: &saBID,
	}); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden creating key for other team SA, got %v", err)
	}

	// Non-admin cannot auto-create SA in another team.
	if _, err := svc.CreateAPIKey(ctxA, "u-1", "co-1", &mgmtdomain.CreateAPIKeyCmd{
		Name: "bad-team", TeamID: "team-b",
	}); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden creating key in other team, got %v", err)
	}

	// Non-admin can create API key for own team's SA.
	if _, err := svc.CreateAPIKey(ctxA, "u-1", "co-1", &mgmtdomain.CreateAPIKeyCmd{
		Name: "ok-sa", ServiceAccountID: &saAID,
	}); err != nil {
		t.Fatalf("expected own-team SA key create to succeed, got %v", err)
	}

	// Non-admin ListAPIKeys only returns own team's keys.
	listed, err := svc.ListAPIKeys(ctxA, "co-1")
	if err != nil || len(listed) != 1 || listed[0].ID != "k-a" {
		t.Fatalf("expected only k-a, got %+v err=%v", listed, err)
	}

	// Non-admin cannot revoke other team's SA key or another user's personal key.
	if err := svc.RevokeAPIKey(ctxA, "k-b", "co-1"); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden revoking other team key, got %v", err)
	}
	if err := svc.RevokeAPIKey(ctxA, "k-u", "co-1"); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden revoking other user key, got %v", err)
	}

	// Non-admin can revoke own team's SA key.
	if err := svc.RevokeAPIKey(ctxA, "k-a", "co-1"); err != nil || keyRepo.revoked != "k-a" {
		t.Fatalf("expected own-team revoke to succeed, got revoked=%q err=%v", keyRepo.revoked, err)
	}
}

func TestEntityProfileTypeNonAdminTeamEnforcement(t *testing.T) {
	repo := &stubProfileTypeRepo{}
	svc := NewEntityProfileTypeService(repo, zap.NewNop())
	ctxA := memberCtx("team-a")

	// Non-admin cannot archive another team's profile type.
	repo.existing = &domain.EntityProfileType{
		ID: "pt-b", CompanyID: "co-1", TeamID: "team-b", Name: "Order", Slug: "order", Type: []string{"order_id"},
	}
	if err := svc.ArchiveEntityProfileType(ctxA, "co-1", "order"); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden archiving other team profile type, got %v", err)
	}

	// Non-admin can archive own team's profile type.
	repo.existing = &domain.EntityProfileType{
		ID: "pt-a", CompanyID: "co-1", TeamID: "team-a", Name: "Order", Slug: "order", Type: []string{"order_id"},
	}
	if err := svc.ArchiveEntityProfileType(ctxA, "co-1", "order"); err != nil || repo.archived != "pt-a" {
		t.Fatalf("expected own-team archive to succeed, got archived=%q err=%v", repo.archived, err)
	}
}
