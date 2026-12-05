package service

import (
	"context"
	"testing"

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

func (r *stubServiceAccountRepo) Create(_ context.Context, sa *mgmtdomain.ServiceAccount) error {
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

func (r *stubServiceAccountRepo) Update(_ context.Context, sa *mgmtdomain.ServiceAccount) error {
	cp := *sa
	r.updated = &cp
	return nil
}

func (r *stubServiceAccountRepo) Delete(_ context.Context, id string) error {
	r.deleted = id
	return nil
}

type stubUserRoleRepo struct {
	mgmtdomain.UserRoleRepository
}

func (r *stubUserRoleRepo) AssignRoleToServiceAccount(_ context.Context, _, _, _ string) error {
	return nil
}

type stubAPIKeyRepo struct {
	mgmtdomain.APIKeyRepository
	created *mgmtdomain.APIKey
	byID    map[string]*mgmtdomain.APIKey
	list    []*mgmtdomain.APIKey
	revoked string
}

func (r *stubAPIKeyRepo) Create(_ context.Context, k *mgmtdomain.APIKey) error {
	cp := *k
	r.created = &cp
	return nil
}

func (r *stubAPIKeyRepo) FindByID(_ context.Context, id string) (*mgmtdomain.APIKey, error) {
	if r.byID != nil {
		if k, ok := r.byID[id]; ok {
			cp := *k
			return &cp, nil
		}
	}
	return nil, nil
}

func (r *stubAPIKeyRepo) FindByCompanyID(_ context.Context, _ string) ([]*mgmtdomain.APIKey, error) {
	return r.list, nil
}

func (r *stubAPIKeyRepo) Revoke(_ context.Context, id string) error {
	r.revoked = id
	return nil
}

type stubProfileTypeRepo struct {
	repository.EntityProfileTypeRepository
	existing *domain.EntityProfileType
	created  *domain.EntityProfileType
	updated  *domain.EntityProfileType
	archived string
}

func (r *stubProfileTypeRepo) CreateProfileType(_ context.Context, pt *domain.EntityProfileType) error {
	cp := *pt
	r.created = &cp
	return nil
}

func (r *stubProfileTypeRepo) GetProfileTypeByID(_ context.Context, _ string) (*domain.EntityProfileType, error) {
	if r.existing == nil {
		return nil, serror.ErrEntityProfileTypeNotFound
	}
	cp := *r.existing
	return &cp, nil
}

func (r *stubProfileTypeRepo) GetProfileTypeByType(_ context.Context, _, _ string) (*domain.EntityProfileType, error) {
	if r.existing == nil {
		return nil, serror.ErrEntityProfileTypeNotFound
	}
	cp := *r.existing
	return &cp, nil
}

func (r *stubProfileTypeRepo) UpdateProfileType(_ context.Context, pt *domain.EntityProfileType) error {
	cp := *pt
	r.updated = &cp
	return nil
}

func (r *stubProfileTypeRepo) ArchiveProfileType(_ context.Context, _, id string) error {
	r.archived = id
	return nil
}

func (r *stubProfileTypeRepo) ListMetricsTemplates(_ context.Context) ([]*domain.MetricsTemplate, error) {
	return nil, nil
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
	keys := &expiryKeyRepository{}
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
	if saRepo.created == nil || saRepo.created.TeamID != "team-req" {
		t.Fatalf("expected auto-SA team-req, got %+v", saRepo.created)
	}

	// Fallback to CtxTeamID from context.
	saRepo.created = nil
	_, err = svc.CreateAPIKey(ctxAdmin, "u-1", "co-1", &mgmtdomain.CreateAPIKeyCmd{
		Name: "auto-ctx",
	})
	if err != nil {
		t.Fatalf("create api key ctx team: %v", err)
	}
	if saRepo.created == nil || saRepo.created.TeamID != "team-ctx" {
		t.Fatalf("expected auto-SA team-ctx, got %+v", saRepo.created)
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
		byID: map[string]*mgmtdomain.APIKey{"k-a": keyA, "k-b": keyB, "k-u": keyPersonalOther},
		list: []*mgmtdomain.APIKey{keyA, keyB, keyPersonalOther},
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

func TestEntityProfileTypeTeamIDCreateAndApply(t *testing.T) {
	repo := &stubProfileTypeRepo{}
	svc := NewEntityProfileTypeService(repo, zap.NewNop())

	ctxAdmin := adminCtx("team-ctx")

	// Admin: Create uses explicit TeamID over ctx.
	pt, err := svc.CreateEntityProfileType(ctxAdmin, "co-1", &mgmtdomain.CreateEntityProfileTypeCmd{
		Name:        "Customer",
		Type:        []string{"customer_id"},
		Description: "desc",
		TeamID:      "team-req",
	})
	if err != nil {
		t.Fatalf("create profile type: %v", err)
	}
	if pt.TeamID != "team-req" || repo.created.TeamID != "team-req" {
		t.Fatalf("expected team-req, got pt=%q repo=%q", pt.TeamID, repo.created.TeamID)
	}

	// Apply (create path) falls back to CtxTeamID when req.TeamID is empty.
	repo.created = nil
	res, err := svc.ApplyEntityProfileType(ctxAdmin, "co-1", "order", &mgmtdomain.ApplyEntityProfileTypeCmd{
		Name:        "Order",
		Type:        []string{"order_id"},
		Description: "desc",
	}, false)
	if err != nil {
		t.Fatalf("apply create profile type: %v", err)
	}
	if res.Status != "created" || repo.created == nil || repo.created.TeamID != "team-ctx" {
		t.Fatalf("expected created with team-ctx, got status=%q created=%+v", res.Status, repo.created)
	}

	// Admin: Apply (update path) preserves existing profile type's TeamID.
	repo.existing = &domain.EntityProfileType{
		ID:          "pt-1",
		CompanyID:   "co-1",
		TeamID:      "team-owner",
		Name:        "Order",
		Slug:        "order",
		Type:        []string{"order_id"},
		Description: "old",
	}
	res, err = svc.ApplyEntityProfileType(ctxAdmin, "co-1", "order", &mgmtdomain.ApplyEntityProfileTypeCmd{
		Name:        "Order",
		Type:        []string{"order_id"},
		Description: "updated",
		TeamID:      "team-other",
	}, false)
	if err != nil {
		t.Fatalf("apply update profile type: %v", err)
	}
	if res.Status != "updated" || repo.updated == nil || repo.updated.TeamID != "team-owner" {
		t.Fatalf("expected existing team-owner preserved on update, got status=%q updated=%+v", res.Status, repo.updated)
	}
}

func TestEntityProfileTypeNonAdminTeamEnforcement(t *testing.T) {
	repo := &stubProfileTypeRepo{}
	svc := NewEntityProfileTypeService(repo, zap.NewNop())
	ctxA := memberCtx("team-a")

	// Non-admin cannot create profile type in another team.
	if _, err := svc.CreateEntityProfileType(ctxA, "co-1", &mgmtdomain.CreateEntityProfileTypeCmd{
		Name: "Customer", Type: []string{"customer_id"}, TeamID: "team-b",
	}); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden creating profile type in other team, got %v", err)
	}
	if _, err := svc.ApplyEntityProfileType(ctxA, "co-1", "customer", &mgmtdomain.ApplyEntityProfileTypeCmd{
		Name: "Customer", Type: []string{"customer_id"}, TeamID: "team-b",
	}, false); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden applying new profile type in other team, got %v", err)
	}

	// Non-admin can create in own team.
	pt, err := svc.CreateEntityProfileType(ctxA, "co-1", &mgmtdomain.CreateEntityProfileTypeCmd{
		Name: "Customer", Type: []string{"customer_id"},
	})
	if err != nil || pt.TeamID != "team-a" {
		t.Fatalf("expected own-team create to succeed, got pt=%+v err=%v", pt, err)
	}

	// Non-admin cannot update, apply, rename, or archive another team's profile type.
	repo.existing = &domain.EntityProfileType{
		ID: "pt-b", CompanyID: "co-1", TeamID: "team-b", Name: "Order", Slug: "order", Type: []string{"order_id"},
	}
	if _, err := svc.ApplyEntityProfileType(ctxA, "co-1", "order", &mgmtdomain.ApplyEntityProfileTypeCmd{
		Name: "Order", Type: []string{"order_id"}, Description: "hacked",
	}, false); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden applying other team profile type, got %v", err)
	}
	if _, err := svc.UpdateEntityProfileType(ctxA, "co-1", "pt-b", &mgmtdomain.UpdateEntityProfileTypeCmd{
		Name: "Order", Description: "hacked",
	}); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden updating other team profile type, got %v", err)
	}
	if _, err := svc.RenameEntityProfileType(ctxA, "co-1", "order", "Hacked Order"); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden renaming other team profile type, got %v", err)
	}
	if err := svc.ArchiveEntityProfileType(ctxA, "co-1", "order"); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden archiving other team profile type, got %v", err)
	}

	// Non-admin can update, rename, and archive own team's profile type.
	repo.existing = &domain.EntityProfileType{
		ID: "pt-a", CompanyID: "co-1", TeamID: "team-a", Name: "Order", Slug: "order", Type: []string{"order_id"},
	}
	if _, err := svc.UpdateEntityProfileType(ctxA, "co-1", "pt-a", &mgmtdomain.UpdateEntityProfileTypeCmd{
		Name: "Order", Description: "updated",
	}); err != nil {
		t.Fatalf("expected own-team update to succeed, got %v", err)
	}
	if _, err := svc.RenameEntityProfileType(ctxA, "co-1", "order", "Order"); err != nil {
		t.Fatalf("expected own-team rename to succeed, got %v", err)
	}
	if err := svc.ArchiveEntityProfileType(ctxA, "co-1", "order"); err != nil || repo.archived != "pt-a" {
		t.Fatalf("expected own-team archive to succeed, got archived=%q err=%v", repo.archived, err)
	}
}
