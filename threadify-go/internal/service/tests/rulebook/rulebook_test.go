package service_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"

	shderrors "threadify-go/shared/errors"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/dto"
	"github.com/threadify/engine/internal/service/tests/common"
)

func calculateContentHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func TestRulebookService_CreateRulebook(t *testing.T) {
	const (
		ownerID   = "owner-1"
		companyID = "company-1"
		source    = `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("test-rulebook", [
  buildRule("Check step", {
    on: "step",
    check({ step, violate }) {
      if (!step.context) violate("missing context");
    },
  }),
]);`
	)

	t.Run("successful creation with license check", func(t *testing.T) {
		deps := common.NewMockDeps(t)
		defer deps.Ctrl.Finish()

		ctx := context.Background()
		svc := deps.NewRulebookService()

		deps.PlanSvc.EXPECT().CheckCompany(ctx, companyID).Return(nil)
		deps.RulebookRepo.EXPECT().CreateRulebookWithVersion(ctx, gomock.Any(), gomock.Any()).Return(nil)

		status, _ := svc.CreateRulebook(ctx, ownerID, companyID, ownerID, source)

		require.Equal(t, 200, status)
	})

	t.Run("fails when license verification fails", func(t *testing.T) {
		deps := common.NewMockDeps(t)
		defer deps.Ctrl.Finish()

		ctx := context.Background()
		svc := deps.NewRulebookService()

		deps.PlanSvc.EXPECT().CheckCompany(ctx, companyID).Return(errors.New("license unverified"))

		status, resp := svc.CreateRulebook(ctx, ownerID, companyID, ownerID, source)

		require.Equal(t, 500, status)
		require.Contains(t, resp.(map[string]string)["message"], "Failed to verify Threadify license")
	})

	t.Run("fails when source is not valid code rulebook", func(t *testing.T) {
		deps := common.NewMockDeps(t)
		defer deps.Ctrl.Finish()

		svc := deps.NewRulebookService()
		status, _ := svc.CreateRulebook(context.Background(), ownerID, companyID, ownerID, "not valid javascript {{{")
		require.Equal(t, 400, status)
	})
}

func TestRulebookService_UpdateRulebook_Table(t *testing.T) {
	const (
		rulebookID   = "cid"
		rulebookName = "test-rulebook"
		ownerID      = "o1"
		createdBy    = "o1"
		companyID    = "c1"
		validSource  = `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("test-rulebook", [
  buildRule("Check step v2", {
    on: "step",
    check() {},
  }),
]);`
		wrongNameSource = `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("other-rulebook", [
  buildRule("Check step", {
    on: "step",
    check() {},
  }),
]);`
	)

	baseExisting := func(latest int, contentHash *string) *domain.StoredRulebook {
		return &domain.StoredRulebook{
			ID:            rulebookID,
			Name:          rulebookName,
			CompanyID:     companyID,
			OwnerID:       ownerID,
			LatestVersion: latest,
			ContentHash:   contentHash,
		}
	}

	tests := []struct {
		name   string
		setup  func(t *testing.T, deps *common.MockedDependencies, source string)
		source string
		want   int
	}{
		{
			name:   "not found or not owner",
			source: validSource,
			want:   404,
			setup: func(t *testing.T, deps *common.MockedDependencies, source string) {
				deps.RulebookRepo.EXPECT().GetByIDAndCompany(gomock.Any(), rulebookID, companyID).Return(nil, errors.New("nope"))
			},
		},
		{
			name:   "invalid rulebook source",
			source: "not valid javascript {{{",
			want:   400,
			setup: func(t *testing.T, deps *common.MockedDependencies, source string) {
				deps.RulebookRepo.EXPECT().GetByIDAndCompany(gomock.Any(), rulebookID, companyID).Return(baseExisting(1, nil), nil)
			},
		},
		{
			name:   "rulebook name mismatch",
			source: wrongNameSource,
			want:   400,
			setup: func(t *testing.T, deps *common.MockedDependencies, source string) {
				deps.RulebookRepo.EXPECT().GetByIDAndCompany(gomock.Any(), rulebookID, companyID).Return(baseExisting(1, nil), nil)
			},
		},
		{
			name:   "license check fails when updating",
			source: validSource,
			want:   500,
			setup: func(t *testing.T, deps *common.MockedDependencies, source string) {
				deps.RulebookRepo.EXPECT().GetByIDAndCompany(gomock.Any(), rulebookID, companyID).Return(baseExisting(1, nil), nil)
				deps.PlanSvc.EXPECT().CheckCompany(gomock.Any(), companyID).Return(errors.New("license unverified"))
			},
		},
		{
			name:   "content unchanged",
			source: validSource,
			want:   400,
			setup: func(t *testing.T, deps *common.MockedDependencies, source string) {
				unchanged := calculateContentHash(validSource)
				deps.RulebookRepo.EXPECT().GetByIDAndCompany(gomock.Any(), rulebookID, companyID).Return(baseExisting(1, &unchanged), nil)
			},
		},
		{
			name:   "create version fails",
			source: validSource,
			want:   500,
			setup: func(t *testing.T, deps *common.MockedDependencies, source string) {
				deps.RulebookRepo.EXPECT().GetByIDAndCompany(gomock.Any(), rulebookID, companyID).Return(baseExisting(1, nil), nil)
				deps.PlanSvc.EXPECT().CheckCompany(gomock.Any(), companyID).Return(nil)
				deps.RulebookRepo.EXPECT().UpdateAndCreateVersion(gomock.Any(), gomock.Any(), gomock.Any(), true).Return(nil, errors.New("db"))
			},
		},
		{
			name:   "success",
			source: validSource,
			want:   200,
			setup: func(t *testing.T, deps *common.MockedDependencies, source string) {
				deps.RulebookRepo.EXPECT().GetByIDAndCompany(gomock.Any(), rulebookID, companyID).Return(baseExisting(1, nil), nil)
				deps.PlanSvc.EXPECT().CheckCompany(gomock.Any(), companyID).Return(nil)
				deps.RulebookRepo.EXPECT().UpdateAndCreateVersion(gomock.Any(), gomock.Any(), gomock.Any(), true).Return(baseExisting(2, nil), nil)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deps := common.NewMockDeps(t)
			defer deps.Ctrl.Finish()

			svc := deps.NewRulebookService()
			tc.setup(t, deps, tc.source)

			status, _ := svc.UpdateRulebook(context.Background(), rulebookID, companyID, createdBy, tc.source)
			require.Equal(t, tc.want, status)
		})
	}
}

func TestRulebookService_GetRulebook_AccessControlAndVersionLookup(t *testing.T) {
	tests := []struct {
		name    string
		isOwner bool
		public  bool
		version *int
		want    int
	}{
		{name: "private non-owner denied", isOwner: false, public: false, want: 403},
		{name: "public non-owner allowed latest", isOwner: false, public: true, want: 200},
		{name: "owner allowed specific version", isOwner: true, public: false, version: common.Ptr(2), want: 200},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deps := common.NewMockDeps(t)
			defer deps.Ctrl.Finish()

			reqID := "req"
			if tc.isOwner {
				reqID = "o1"
			}

			rulebook := &domain.StoredRulebook{ID: "cid", CompanyID: "o1", OwnerID: "creator", IsPublic: tc.public}
			wantVer := -1
			retVer := &domain.StoredRulebookVersion{Version: 9}
			if tc.version != nil {
				wantVer = *tc.version
				retVer = &domain.StoredRulebookVersion{Version: *tc.version}
			}
			deps.RulebookRepo.EXPECT().GetRulebookAndVersionByID(gomock.Any(), "cid", wantVer).Return(rulebook, retVer, nil)

			svc := deps.NewRulebookService()
			status, _ := svc.GetRulebook(context.Background(), "cid", reqID, tc.version)
			require.Equal(t, tc.want, status)
		})
	}
}

func TestRulebookService_DeleteRulebook_Table(t *testing.T) {
	tests := []struct {
		name  string
		setup func(deps *common.MockedDependencies)
		want  int
	}{
		{
			name: "not found",
			want: 404,
			setup: func(deps *common.MockedDependencies) {
				deps.RulebookRepo.EXPECT().SoftDeleteScoped(gomock.Any(), "cid", "o1").Return(404, nil)
			},
		},
		{
			name: "other team forbidden",
			want: 403,
			setup: func(deps *common.MockedDependencies) {
				deps.RulebookRepo.EXPECT().SoftDeleteScoped(gomock.Any(), "cid", "o1").Return(403, nil)
			},
		},
		{
			name: "soft delete error",
			want: 500,
			setup: func(deps *common.MockedDependencies) {
				deps.RulebookRepo.EXPECT().SoftDeleteScoped(gomock.Any(), "cid", "o1").Return(500, errors.New("db"))
			},
		},
		{
			name: "success",
			want: 200,
			setup: func(deps *common.MockedDependencies) {
				deps.RulebookRepo.EXPECT().SoftDeleteScoped(gomock.Any(), "cid", "o1").Return(200, nil)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deps := common.NewMockDeps(t)
			defer deps.Ctrl.Finish()
			tc.setup(deps)
			svc := deps.NewRulebookService()
			status, _ := svc.DeleteRulebook(context.Background(), "cid", "o1")
			require.Equal(t, tc.want, status)
		})
	}
}

func TestRulebookService_GetRulebookVersion_GraphParseFallback(t *testing.T) {
	deps := common.NewMockDeps(t)
	defer deps.Ctrl.Finish()

	rulebook := &domain.StoredRulebook{ID: "cid", CompanyID: "o1", OwnerID: "creator", IsPublic: true, Name: "c"}
	// invalid json in graph field -> mapper passes it through as raw message
	deps.RulebookRepo.EXPECT().GetRulebookAndVersionByID(gomock.Any(), "cid", 1).Return(rulebook, &domain.StoredRulebookVersion{Graph: []byte("{bad-json")}, nil)

	svc := deps.NewRulebookService()
	status, resp := svc.GetRulebookVersion(context.Background(), "cid", 1, "x")
	require.Equal(t, 200, status)
	versionDTO, ok := resp.(*dto.RulebookVersion)
	require.True(t, ok)
	require.Equal(t, "c", versionDTO.RulebookName)
	require.Equal(t, json.RawMessage("{bad-json"), versionDTO.Graph)
}

func TestRulebookService_GetRulebookVersion_ParsesGraphAndShapesResponse(t *testing.T) {
	deps := common.NewMockDeps(t)
	defer deps.Ctrl.Finish()

	rulebook := &domain.StoredRulebook{ID: "cid", CompanyID: "o1", OwnerID: "creator", IsPublic: true, Name: "c"}
	graph := &domain.RulebookGraph{Graph: domain.Graph{Nodes: map[string]domain.GraphNode{"s1": {ID: "s1"}}}}
	graphJSON, err := json.Marshal(graph)
	require.NoError(t, err)

	deps.RulebookRepo.EXPECT().GetRulebookAndVersionByID(gomock.Any(), "cid", 1).Return(rulebook, &domain.StoredRulebookVersion{ID: "v1", Version: 1, RulebookID: "cid", Graph: graphJSON}, nil)

	svc := deps.NewRulebookService()
	status, resp := svc.GetRulebookVersion(context.Background(), "cid", 1, "x")
	require.Equal(t, 200, status)
	versionDTO, ok := resp.(*dto.RulebookVersion)
	require.True(t, ok)
	require.Equal(t, "v1", versionDTO.ID)
	require.Equal(t, "c", versionDTO.RulebookName)
	require.NotNil(t, versionDTO.Graph)
}

func TestRulebookService_DeleteRulebookVersion_Table(t *testing.T) {
	tests := []struct {
		name  string
		setup func(deps *common.MockedDependencies)
		want  int
	}{
		{
			name: "not owner",
			want: 404,
			setup: func(deps *common.MockedDependencies) {
				deps.RulebookRepo.EXPECT().SoftDeleteVersionScoped(gomock.Any(), "cid", 1, "o1").Return(404, "", shderrors.ErrRulebookNotFound)
			},
		},
		{
			name: "version not found",
			want: 404,
			setup: func(deps *common.MockedDependencies) {
				deps.RulebookRepo.EXPECT().SoftDeleteVersionScoped(gomock.Any(), "cid", 1, "o1").Return(404, "version_not_found", shderrors.ErrRulebookNotFound)
			},
		},
		{
			name: "other team forbidden",
			want: 403,
			setup: func(deps *common.MockedDependencies) {
				deps.RulebookRepo.EXPECT().SoftDeleteVersionScoped(gomock.Any(), "cid", 1, "o1").Return(403, "", nil)
			},
		},
		{
			name: "soft delete fails",
			want: 500,
			setup: func(deps *common.MockedDependencies) {
				deps.RulebookRepo.EXPECT().SoftDeleteVersionScoped(gomock.Any(), "cid", 1, "o1").Return(500, "", errors.New("db"))
			},
		},
		{
			name: "success",
			want: 200,
			setup: func(deps *common.MockedDependencies) {
				deps.RulebookRepo.EXPECT().SoftDeleteVersionScoped(gomock.Any(), "cid", 1, "o1").Return(200, "v1", nil)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deps := common.NewMockDeps(t)
			defer deps.Ctrl.Finish()
			tc.setup(deps)
			svc := deps.NewRulebookService()
			status, _ := svc.DeleteRulebookVersion(context.Background(), "cid", 1, "o1")
			require.Equal(t, tc.want, status)
		})
	}
}

func TestPrivateRulebookRejectsOtherCompany(t *testing.T) {
	for _, operation := range []string{"rulebook", "versions", "version"} {
		t.Run(operation, func(t *testing.T) {
			deps := common.NewMockDeps(t)
			defer deps.Ctrl.Finish()
			priv := &domain.StoredRulebook{ID: "cid", CompanyID: "company-a", OwnerID: "creator"}
			svc := deps.NewRulebookService()
			var status int
			switch operation {
			case "rulebook":
				deps.RulebookRepo.EXPECT().GetRulebookAndVersionByID(gomock.Any(), "cid", -1).Return(priv, nil, nil)
				status, _ = svc.GetRulebook(context.Background(), "cid", "company-b", nil)
			case "versions":
				deps.RulebookRepo.EXPECT().GetByID(gomock.Any(), "cid").Return(priv, nil)
				status, _ = svc.GetAllRulebookVersions(context.Background(), "cid", "company-b", 20, 0)
			case "version":
				deps.RulebookRepo.EXPECT().GetRulebookAndVersionByID(gomock.Any(), "cid", 1).Return(priv, nil, nil)
				status, _ = svc.GetRulebookVersion(context.Background(), "cid", 1, "company-b")
			}
			require.Equal(t, 403, status)
		})
	}
}

func TestRulebookService_GetAllRulebookVersions_DelegatesPaginationAndClampsOffset(t *testing.T) {
	deps := common.NewMockDeps(t)
	defer deps.Ctrl.Finish()

	rulebook := &domain.StoredRulebook{ID: "cid", CompanyID: "co-1", OwnerID: "creator", Name: "checkout", LatestVersion: 5}
	deps.RulebookRepo.EXPECT().GetByID(gomock.Any(), "cid").Return(rulebook, nil)
	deps.RulebookRepo.EXPECT().GetVersionsPage(gomock.Any(), "cid", 2, 0).Return([]*domain.StoredRulebookVersion{
		{ID: "v5", RulebookID: "cid", Version: 5},
		{ID: "v4", RulebookID: "cid", Version: 4},
	}, 5, nil)

	svc := deps.NewRulebookService()
	status, raw := svc.GetAllRulebookVersions(context.Background(), "cid", "co-1", 2, -10)
	require.Equal(t, 200, status)
	resp, ok := raw.(dto.RulebookVersionsResponse)
	require.True(t, ok)
	require.Equal(t, 5, resp.Total)
	require.Len(t, resp.Versions, 2)
	require.Equal(t, 5, resp.Versions[0].Version)
	require.Equal(t, 4, resp.Versions[1].Version)
}
