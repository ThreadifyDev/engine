package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/mapper"
	shderrors "threadify-go/shared/errors"

	"github.com/threadify/engine/pkg/rulebook"
)

// compileUpload checks uploaded rulebook code in the sandbox. The upload is
// the CommonJS JavaScript the CLI compiles from a .rulebook.ts file.
func compileUpload(source string) (*rulebook.Rulebook, int, interface{}) {
	compiled, err := rulebook.Compile(source, rulebook.DefaultLimits)
	if err != nil {
		return nil, 400, map[string]interface{}{
			"message": "Rulebook is not valid",
			"errors":  []string{strings.TrimPrefix(err.Error(), rulebook.ErrInvalidRulebook.Error()+": ")},
		}
	}
	return compiled, 0, nil
}

func (s *ContractService) createCodeRulebook(ctx context.Context, ownerID, companyID, createdBy, source string) (int, interface{}) {
	compiled, status, resp := compileUpload(source)
	if status != 0 {
		return status, resp
	}
	if status, resp := s.enforceCredits(ctx, companyID); status != 0 {
		return status, resp
	}
	graphJSON, err := codeRulebookGraphJSON(compiled)
	if err != nil {
		return 500, map[string]string{"message": "Failed to describe rulebook"}
	}

	hash := calculateContentHash(source)
	now := time.Now()
	liveVer := 1
	contractModel := &domain.Contract{
		ID:            uuid.New().String(),
		Name:          compiled.Name,
		ContentHash:   &hash,
		LatestVersion: 1,
		LiveVersion:   &liveVer,
		OwnerID:       ownerID,
		CompanyID:     companyID,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	versionModel := &domain.ContractVersion{
		ID:          uuid.New().String(),
		Version:     1,
		Content:     source,
		Source:      source,
		ContentHash: hash,
		ContractID:  contractModel.ID,
		CreatedBy:   createdBy,
		Graph:       graphJSON,
		Status:      domain.ContractVersionStatusLive,
		Origin:      domain.ContractVersionOriginDashboard,
		PublishedAt: &now,
		PublishedBy: &createdBy,
		Imports:     domainImportsFromRulebook(compiled),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.repo.CreateContractWithVersion(ctx, contractModel, versionModel); err != nil {
		if errors.Is(err, shderrors.ErrContractAlreadyExists) {
			return 400, map[string]string{"message": "A rulebook with this name already exists; publish a new version instead"}
		}
		s.logger.Error("failed to create rulebook", zap.Error(err))
		return 500, map[string]string{"message": "Failed to create rulebook"}
	}
	if err := s.planSvc.ChargeContract(ctx, companyID); err != nil {
		s.logger.Error("charge contract failed", zap.String("company_id", companyID), zap.Error(err))
		return 402, map[string]string{"message": err.Error()}
	}
	versionDTO, err := mapper.ToContractVersionDTO(versionModel, contractModel.Name)
	if err != nil {
		return 500, map[string]string{"message": "Failed to serialize version"}
	}
	return 200, ContractResponse{Contract: mapper.ToContractDTO(contractModel), ContractVersion: versionDTO}
}

func (s *ContractService) updateCodeRulebook(ctx context.Context, contractID, companyID, createdBy, source string) (int, interface{}) {
	existing, err := s.repo.GetByIDAndCompany(ctx, contractID, companyID)
	if err != nil {
		return 404, map[string]string{"message": "Contract not found or you don't have permission to update it"}
	}
	compiled, status, resp := compileUpload(source)
	if status != 0 {
		return status, resp
	}
	if compiled.Name != existing.Name {
		return 400, map[string]string{"message": "The rulebook is named \"" + compiled.Name + "\" but this contract is \"" + existing.Name + "\""}
	}
	hash := calculateContentHash(source)
	if existing.ContentHash != nil && *existing.ContentHash == hash {
		return 400, map[string]string{"message": "Contract content has not changed"}
	}
	if status, resp := s.enforceCredits(ctx, existing.CompanyID); status != 0 {
		return status, resp
	}
	graphJSON, err := codeRulebookGraphJSON(compiled)
	if err != nil {
		return 500, map[string]string{"message": "Failed to describe rulebook"}
	}

	next := existing.LatestVersion + 1
	now := time.Now()
	updated, err := s.repo.Update(ctx, domain.UpdateContractParams{
		ContractID:      contractID,
		Description:     existing.Description,
		ContentHash:     hash,
		LatestVersion:   next,
		LiveVersion:     &next,
		ExpectedVersion: existing.LatestVersion,
		UpdatedAt:       now,
	})
	if err != nil {
		if strings.Contains(err.Error(), "concurrent update detected") {
			return 409, map[string]string{"message": "The contract was updated by another process. Please refresh and try again."}
		}
		return 500, map[string]string{"message": "Failed to update contract"}
	}
	version := &domain.ContractVersion{
		ID:          uuid.New().String(),
		Version:     next,
		Content:     source,
		Source:      source,
		ContentHash: hash,
		ContractID:  contractID,
		CreatedBy:   createdBy,
		Graph:       graphJSON,
		Status:      domain.ContractVersionStatusLive,
		Origin:      domain.ContractVersionOriginDashboard,
		PublishedAt: &now,
		PublishedBy: &createdBy,
		Imports:     domainImportsFromRulebook(compiled),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.repo.CreateVersion(ctx, version); err != nil {
		return 500, map[string]string{"message": "Failed to create new version"}
	}
	if err := s.planSvc.ChargeContractVersion(ctx, existing.CompanyID); err != nil {
		s.logger.Error("charge contract version failed after creation", zap.String("company_id", existing.CompanyID), zap.Error(err))
	}
	versionDTO, err := mapper.ToContractVersionDTO(version, updated.Name)
	if err != nil {
		return 500, map[string]string{"message": "Failed to serialize version"}
	}
	return 200, ContractResponse{Contract: mapper.ToContractDTO(updated), ContractVersion: versionDTO}
}
