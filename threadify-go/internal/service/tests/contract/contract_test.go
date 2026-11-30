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
	"github.com/threadify/engine/internal/service"
	"github.com/threadify/engine/internal/service/tests/common"
)

func calculateContentHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func TestContractService_CreateContract(t *testing.T) {
	const (
		ownerID   = "owner-1"
		companyID = "company-1"
		source    = `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("test-contract", [
  buildRule("Check step", {
    on: "step",
    check({ step, violate }) {
      if (!step.context) violate("missing context");
    },
  }),
]);`
	)

	t.Run("successful creation with credit check and charge", func(t *testing.T) {
		deps := common.NewMockDeps(t)
		defer deps.Ctrl.Finish()

		ctx := context.Background()
		svc := deps.NewContractService()

		deps.PlanSvc.EXPECT().CheckCreditAvailable(ctx, companyID, service.MeterContractExecution, int64(1)).Return(nil)
		deps.ContractRepo.EXPECT().CreateContractWithVersion(ctx, gomock.Any(), gomock.Any()).Return(nil)
		deps.PlanSvc.EXPECT().ChargeContract(ctx, companyID).Return(nil)

		status, _ := svc.CreateContract(ctx, ownerID, companyID, ownerID, source)

		require.Equal(t, 200, status)
	})

	t.Run("fails when insufficient credit", func(t *testing.T) {
		deps := common.NewMockDeps(t)
		defer deps.Ctrl.Finish()

		ctx := context.Background()
		svc := deps.NewContractService()

		deps.PlanSvc.EXPECT().CheckCreditAvailable(ctx, companyID, service.MeterContractExecution, int64(1)).Return(service.ErrInsufficientCredit)

		status, resp := svc.CreateContract(ctx, ownerID, companyID, ownerID, source)

		require.Equal(t, 402, status)
		require.Contains(t, resp.(map[string]string)["message"], "insufficient credit balance")
	})

	t.Run("fails when source is not valid code rulebook", func(t *testing.T) {
		deps := common.NewMockDeps(t)
		defer deps.Ctrl.Finish()

		svc := deps.NewContractService()
		status, _ := svc.CreateContract(context.Background(), ownerID, companyID, ownerID, "not valid javascript {{{")
		require.Equal(t, 400, status)
	})
}

func TestContractService_UpdateContract_Table(t *testing.T) {
	const (
		contractID   = "cid"
		contractName = "test-contract"
		ownerID      = "o1"
		createdBy    = "o1"
		companyID    = "c1"
		validSource  = `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("test-contract", [
  buildRule("Check step v2", {
    on: "step",
    check() {},
  }),
]);`
		wrongNameSource = `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("other-contract", [
  buildRule("Check step", {
    on: "step",
    check() {},
  }),
]);`
	)

	baseExisting := func(latest int, contentHash *string) *domain.Contract {
		return &domain.Contract{
			ID:            contractID,
			Name:          contractName,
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
				deps.ContractRepo.EXPECT().GetByIDAndCompany(gomock.Any(), contractID, companyID).Return(nil, errors.New("nope"))
			},
		},
		{
			name:   "invalid contract source",
			source: "not valid javascript {{{",
			want:   400,
			setup: func(t *testing.T, deps *common.MockedDependencies, source string) {
				deps.ContractRepo.EXPECT().GetByIDAndCompany(gomock.Any(), contractID, companyID).Return(baseExisting(1, nil), nil)
			},
		},
		{
			name:   "rulebook name mismatch",
			source: wrongNameSource,
			want:   400,
			setup: func(t *testing.T, deps *common.MockedDependencies, source string) {
				deps.ContractRepo.EXPECT().GetByIDAndCompany(gomock.Any(), contractID, companyID).Return(baseExisting(1, nil), nil)
			},
		},
		{
			name:   "insufficient credit when updating",
			source: validSource,
			want:   402,
			setup: func(t *testing.T, deps *common.MockedDependencies, source string) {
				deps.ContractRepo.EXPECT().GetByIDAndCompany(gomock.Any(), contractID, companyID).Return(baseExisting(1, nil), nil)
				deps.PlanSvc.EXPECT().CheckCreditAvailable(gomock.Any(), companyID, service.MeterContractExecution, int64(1)).Return(service.ErrInsufficientCredit)
			},
		},
		{
			name:   "content unchanged",
			source: validSource,
			want:   400,
			setup: func(t *testing.T, deps *common.MockedDependencies, source string) {
				unchanged := calculateContentHash(validSource)
				deps.ContractRepo.EXPECT().GetByIDAndCompany(gomock.Any(), contractID, companyID).Return(baseExisting(1, &unchanged), nil)
			},
		},
		{
			name:   "charge failure does not undo persisted version",
			source: validSource,
			want:   200,
			setup: func(t *testing.T, deps *common.MockedDependencies, source string) {
				deps.ContractRepo.EXPECT().GetByIDAndCompany(gomock.Any(), contractID, companyID).Return(baseExisting(1, nil), nil)
				deps.PlanSvc.EXPECT().CheckCreditAvailable(gomock.Any(), companyID, service.MeterContractExecution, int64(1)).Return(nil)
				deps.ContractRepo.EXPECT().Update(gomock.Any(), gomock.Any()).Return(baseExisting(2, nil), nil)
				// Charging happens after persistence; a billing failure is logged.
				gomock.InOrder(
					deps.ContractRepo.EXPECT().CreateVersion(gomock.Any(), gomock.Any()).Return(nil),
					deps.PlanSvc.EXPECT().ChargeContractVersion(gomock.Any(), companyID).Return(errors.New("nope")),
				)
			},
		},
		{
			name:   "create version fails",
			source: validSource,
			want:   500,
			setup: func(t *testing.T, deps *common.MockedDependencies, source string) {
				deps.ContractRepo.EXPECT().GetByIDAndCompany(gomock.Any(), contractID, companyID).Return(baseExisting(1, nil), nil)
				deps.PlanSvc.EXPECT().CheckCreditAvailable(gomock.Any(), companyID, service.MeterContractExecution, int64(1)).Return(nil)
				deps.ContractRepo.EXPECT().Update(gomock.Any(), gomock.Any()).Return(baseExisting(2, nil), nil)
				deps.ContractRepo.EXPECT().CreateVersion(gomock.Any(), gomock.Any()).Return(errors.New("db"))
			},
		},
		{
			name:   "success",
			source: validSource,
			want:   200,
			setup: func(t *testing.T, deps *common.MockedDependencies, source string) {
				deps.ContractRepo.EXPECT().GetByIDAndCompany(gomock.Any(), contractID, companyID).Return(baseExisting(1, nil), nil)
				deps.PlanSvc.EXPECT().CheckCreditAvailable(gomock.Any(), companyID, service.MeterContractExecution, int64(1)).Return(nil)
				deps.ContractRepo.EXPECT().Update(gomock.Any(), gomock.Any()).Return(baseExisting(2, nil), nil)
				gomock.InOrder(
					deps.ContractRepo.EXPECT().CreateVersion(gomock.Any(), gomock.Any()).Return(nil),
					deps.PlanSvc.EXPECT().ChargeContractVersion(gomock.Any(), companyID).Return(nil),
				)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deps := common.NewMockDeps(t)
			defer deps.Ctrl.Finish()

			svc := deps.NewContractService()
			tc.setup(t, deps, tc.source)

			status, _ := svc.UpdateContract(context.Background(), contractID, companyID, createdBy, tc.source)
			require.Equal(t, tc.want, status)
		})
	}
}

func TestContractService_GetContract_AccessControlAndVersionLookup(t *testing.T) {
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

			contract := &domain.Contract{ID: "cid", CompanyID: "o1", OwnerID: "creator", IsPublic: tc.public}
			deps.ContractRepo.EXPECT().GetByID(gomock.Any(), "cid").Return(contract, nil)

			if tc.want == 200 {
				if tc.version != nil {
					deps.ContractRepo.EXPECT().GetVersion(gomock.Any(), "cid", *tc.version).Return(&domain.ContractVersion{Version: *tc.version}, nil)
				} else {
					deps.ContractRepo.EXPECT().GetLatestVersion(gomock.Any(), "cid").Return(&domain.ContractVersion{Version: 9}, nil)
				}
			}

			svc := deps.NewContractService()
			status, _ := svc.GetContract(context.Background(), "cid", reqID, tc.version)
			require.Equal(t, tc.want, status)
		})
	}
}

func TestContractService_DeleteContract_Table(t *testing.T) {
	tests := []struct {
		name  string
		setup func(deps *common.MockedDependencies)
		want  int
	}{
		{
			name: "not found",
			want: 404,
			setup: func(deps *common.MockedDependencies) {
				deps.ContractRepo.EXPECT().GetByIDAndCompany(gomock.Any(), "cid", "o1").Return(nil, errors.New("nope"))
			},
		},
		{
			name: "already deleted",
			want: 400,
			setup: func(deps *common.MockedDependencies) {
				deps.ContractRepo.EXPECT().GetByIDAndCompany(gomock.Any(), "cid", "o1").Return(&domain.Contract{IsDeleted: true}, nil)
			},
		},
		{
			name: "soft delete error",
			want: 500,
			setup: func(deps *common.MockedDependencies) {
				deps.ContractRepo.EXPECT().GetByIDAndCompany(gomock.Any(), "cid", "o1").Return(&domain.Contract{}, nil)
				deps.ContractRepo.EXPECT().SoftDelete(gomock.Any(), "cid").Return(errors.New("db"))
			},
		},
		{
			name: "success",
			want: 200,
			setup: func(deps *common.MockedDependencies) {
				deps.ContractRepo.EXPECT().GetByIDAndCompany(gomock.Any(), "cid", "o1").Return(&domain.Contract{}, nil)
				deps.ContractRepo.EXPECT().SoftDelete(gomock.Any(), "cid").Return(nil)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deps := common.NewMockDeps(t)
			defer deps.Ctrl.Finish()
			tc.setup(deps)
			svc := deps.NewContractService()
			status, _ := svc.DeleteContract(context.Background(), "cid", "o1")
			require.Equal(t, tc.want, status)
		})
	}
}

func TestContractService_GetContractVersion_GraphParseFallback(t *testing.T) {
	deps := common.NewMockDeps(t)
	defer deps.Ctrl.Finish()

	contract := &domain.Contract{ID: "cid", CompanyID: "o1", OwnerID: "creator", IsPublic: true, Name: "c"}
	deps.ContractRepo.EXPECT().GetByID(gomock.Any(), "cid").Return(contract, nil)

	// invalid json in graph field -> mapper passes it through as raw message
	deps.ContractRepo.EXPECT().GetVersion(gomock.Any(), "cid", 1).Return(&domain.ContractVersion{Graph: []byte("{bad-json")}, nil)

	svc := deps.NewContractService()
	status, resp := svc.GetContractVersion(context.Background(), "cid", 1, "x")
	require.Equal(t, 200, status)
	versionDTO, ok := resp.(*dto.ContractVersion)
	require.True(t, ok)
	require.Equal(t, "c", versionDTO.ContractName)
	require.Equal(t, json.RawMessage("{bad-json"), versionDTO.Graph)
}

func TestContractService_GetContractVersion_ParsesGraphAndShapesResponse(t *testing.T) {
	deps := common.NewMockDeps(t)
	defer deps.Ctrl.Finish()

	contract := &domain.Contract{ID: "cid", CompanyID: "o1", OwnerID: "creator", IsPublic: true, Name: "c"}
	deps.ContractRepo.EXPECT().GetByID(gomock.Any(), "cid").Return(contract, nil)

	graph := &domain.ContractGraph{Graph: domain.Graph{Nodes: map[string]domain.GraphNode{"s1": {ID: "s1"}}}}
	graphJSON, err := json.Marshal(graph)
	require.NoError(t, err)

	deps.ContractRepo.EXPECT().GetVersion(gomock.Any(), "cid", 1).Return(&domain.ContractVersion{ID: "v1", Version: 1, ContractID: "cid", Graph: graphJSON}, nil)

	svc := deps.NewContractService()
	status, resp := svc.GetContractVersion(context.Background(), "cid", 1, "x")
	require.Equal(t, 200, status)
	versionDTO, ok := resp.(*dto.ContractVersion)
	require.True(t, ok)
	require.Equal(t, "v1", versionDTO.ID)
	require.Equal(t, "c", versionDTO.ContractName)
	require.NotNil(t, versionDTO.Graph)
}

func TestContractService_DeleteContractVersion_Table(t *testing.T) {
	tests := []struct {
		name  string
		setup func(deps *common.MockedDependencies)
		want  int
	}{
		{
			name: "not owner",
			want: 404,
			setup: func(deps *common.MockedDependencies) {
				deps.ContractRepo.EXPECT().GetByIDAndCompany(gomock.Any(), "cid", "o1").Return(nil, shderrors.ErrContractNotFound)
			},
		},
		{
			name: "version not found",
			want: 404,
			setup: func(deps *common.MockedDependencies) {
				deps.ContractRepo.EXPECT().GetByIDAndCompany(gomock.Any(), "cid", "o1").Return(&domain.Contract{}, nil)
				deps.ContractRepo.EXPECT().GetVersion(gomock.Any(), "cid", 1).Return(nil, shderrors.ErrContractNotFound)
			},
		},
		{
			name: "already deleted",
			want: 400,
			setup: func(deps *common.MockedDependencies) {
				deps.ContractRepo.EXPECT().GetByIDAndCompany(gomock.Any(), "cid", "o1").Return(&domain.Contract{}, nil)
				deps.ContractRepo.EXPECT().GetVersion(gomock.Any(), "cid", 1).Return(&domain.ContractVersion{IsDeleted: true}, nil)
			},
		},
		{
			name: "soft delete fails",
			want: 500,
			setup: func(deps *common.MockedDependencies) {
				deps.ContractRepo.EXPECT().GetByIDAndCompany(gomock.Any(), "cid", "o1").Return(&domain.Contract{}, nil)
				deps.ContractRepo.EXPECT().GetVersion(gomock.Any(), "cid", 1).Return(&domain.ContractVersion{}, nil)
				deps.ContractRepo.EXPECT().SoftDeleteVersion(gomock.Any(), "cid", 1).Return(errors.New("db"))
			},
		},
		{
			name: "success",
			want: 200,
			setup: func(deps *common.MockedDependencies) {
				deps.ContractRepo.EXPECT().GetByIDAndCompany(gomock.Any(), "cid", "o1").Return(&domain.Contract{}, nil)
				deps.ContractRepo.EXPECT().GetVersion(gomock.Any(), "cid", 1).Return(&domain.ContractVersion{ID: "v1", Version: 1, ContractID: "cid"}, nil)
				deps.ContractRepo.EXPECT().SoftDeleteVersion(gomock.Any(), "cid", 1).Return(nil)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deps := common.NewMockDeps(t)
			defer deps.Ctrl.Finish()
			tc.setup(deps)
			svc := deps.NewContractService()
			status, _ := svc.DeleteContractVersion(context.Background(), "cid", 1, "o1")
			require.Equal(t, tc.want, status)
		})
	}
}

func TestPrivateContractRejectsOtherCompany(t *testing.T) {
	for _, operation := range []string{"contract", "versions", "version"} {
		t.Run(operation, func(t *testing.T) {
			deps := common.NewMockDeps(t)
			defer deps.Ctrl.Finish()
			deps.ContractRepo.EXPECT().GetByID(gomock.Any(), "cid").Return(&domain.Contract{ID: "cid", CompanyID: "company-a", OwnerID: "creator"}, nil)
			svc := deps.NewContractService()
			var status int
			switch operation {
			case "contract":
				status, _ = svc.GetContract(context.Background(), "cid", "company-b", nil)
			case "versions":
				status, _ = svc.GetAllContractVersions(context.Background(), "cid", "company-b", 20, 0)
			case "version":
				status, _ = svc.GetContractVersion(context.Background(), "cid", 1, "company-b")
			}
			require.Equal(t, 403, status)
		})
	}
}
