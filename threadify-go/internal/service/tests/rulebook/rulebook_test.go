package service_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/service"
	enginemocks "github.com/threadify/engine/internal/service/mocks/engine"
	"go.uber.org/zap"
)

func newRulebookTestSvc(t *testing.T) (*gomock.Controller, *enginemocks.MockRulebookRepository, *enginemocks.MockPlanService, *service.RulebookService) {
	t.Helper()
	ctrl := gomock.NewController(t)
	repo := enginemocks.NewMockRulebookRepository(ctrl)
	plan := enginemocks.NewMockPlanService(ctrl)
	svc := service.NewRulebookService(repo, plan, zap.NewNop())
	return ctrl, repo, plan, svc
}

func TestRulebookService_LicenseAndValidationGuards(t *testing.T) {
	const (
		validSource = `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("test-rulebook", [
  buildRule("Check step", { on: "step", check() {} }),
]);`
		wrongNameSource = `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("other-rulebook", [
  buildRule("Check step", { on: "step", check() {} }),
]);`
	)

	t.Run("create blocks when license check fails", func(t *testing.T) {
		ctrl, _, plan, svc := newRulebookTestSvc(t)
		defer ctrl.Finish()
		plan.EXPECT().CheckCompany(gomock.Any(), "co-1").Return(errors.New("license unverified"))
		status, resp := svc.CreateRulebook(context.Background(), "o1", "co-1", "o1", validSource)
		require.Equal(t, 500, status)
		require.Contains(t, resp.(map[string]string)["message"], "Failed to verify Threadify license")
	})

	t.Run("update rejects name mismatch", func(t *testing.T) {
		ctrl, repo, _, svc := newRulebookTestSvc(t)
		defer ctrl.Finish()
		existing := &domain.StoredRulebook{ID: "cid", Name: "test-rulebook", CompanyID: "co-1", OwnerID: "o1", LatestVersion: 1}
		repo.EXPECT().GetByIDAndCompany(gomock.Any(), "cid", "co-1").Return(existing, nil)
		status, _ := svc.UpdateRulebook(context.Background(), "cid", "co-1", "o1", wrongNameSource)
		require.Equal(t, 400, status)
	})

	t.Run("update rejects unchanged content hash", func(t *testing.T) {
		ctrl, repo, _, svc := newRulebookTestSvc(t)
		defer ctrl.Finish()
		sum := sha256.Sum256([]byte(validSource))
		hash := hex.EncodeToString(sum[:])
		existing := &domain.StoredRulebook{ID: "cid", Name: "test-rulebook", CompanyID: "co-1", OwnerID: "o1", LatestVersion: 1, ContentHash: &hash}
		repo.EXPECT().GetByIDAndCompany(gomock.Any(), "cid", "co-1").Return(existing, nil)
		status, _ := svc.UpdateRulebook(context.Background(), "cid", "co-1", "o1", validSource)
		require.Equal(t, 400, status)
	})

	t.Run("update blocks when license check fails", func(t *testing.T) {
		ctrl, repo, plan, svc := newRulebookTestSvc(t)
		defer ctrl.Finish()
		existing := &domain.StoredRulebook{ID: "cid", Name: "test-rulebook", CompanyID: "co-1", OwnerID: "o1", LatestVersion: 1}
		repo.EXPECT().GetByIDAndCompany(gomock.Any(), "cid", "co-1").Return(existing, nil)
		plan.EXPECT().CheckCompany(gomock.Any(), "co-1").Return(errors.New("license unverified"))
		status, _ := svc.UpdateRulebook(context.Background(), "cid", "co-1", "o1", validSource)
		require.Equal(t, 500, status)
	})
}

func TestPrivateRulebookRejectsOtherCompany(t *testing.T) {
	for _, operation := range []string{"rulebook", "versions", "version"} {
		t.Run(operation, func(t *testing.T) {
			ctrl, repo, _, svc := newRulebookTestSvc(t)
			defer ctrl.Finish()
			priv := &domain.StoredRulebook{ID: "cid", CompanyID: "company-a", OwnerID: "creator"}
			var status int
			switch operation {
			case "rulebook":
				repo.EXPECT().GetRulebookAndVersionByID(gomock.Any(), "cid", -1).Return(priv, nil, nil)
				status, _ = svc.GetRulebook(context.Background(), "cid", "company-b", nil)
			case "versions":
				repo.EXPECT().GetByID(gomock.Any(), "cid").Return(priv, nil)
				status, _ = svc.GetAllRulebookVersions(context.Background(), "cid", "company-b", 20, 0)
			case "version":
				repo.EXPECT().GetRulebookAndVersionByID(gomock.Any(), "cid", 1).Return(priv, nil, nil)
				status, _ = svc.GetRulebookVersion(context.Background(), "cid", 1, "company-b")
			}
			require.Equal(t, 403, status)
		})
	}
}
