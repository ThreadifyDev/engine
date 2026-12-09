package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"go.uber.org/zap"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/dto"
	"github.com/threadify/engine/internal/mapper"
	"github.com/threadify/engine/internal/repository/postgres"
)

type ContractService struct {
	repo    domain.ContractRepository
	planSvc domain.PlanService
	logger  *zap.Logger
}

type ContractResponse struct {
	Contract        *dto.Contract        `json:"contract"`
	ContractVersion *dto.ContractVersion `json:"contractVersion"`
}

type ContractWithOwnershipResponse struct {
	Contract        *dto.Contract        `json:"contract"`
	ContractVersion *dto.ContractVersion `json:"contractVersion"`
	IsOwner         bool                 `json:"isOwner"`
}

func NewContractService(repo domain.ContractRepository, planSvc domain.PlanService, logger *zap.Logger) *ContractService {
	return &ContractService{
		repo:    repo,
		planSvc: planSvc,
		logger:  logger,
	}
}

// enforceCredits verifies that the deployment's Registry license permits mutations for companyID.
func (s *ContractService) enforceCredits(ctx context.Context, companyID string) (int, interface{}) {
	if err := s.planSvc.CheckCompany(ctx, companyID); err != nil {
		return 500, map[string]string{"message": "Failed to verify Threadify license"}
	}
	return 0, nil
}

func (s *ContractService) CreateContract(ctx context.Context, ownerID, companyID, createdBy, source string) (int, interface{}) {
	return s.createCodeRulebook(ctx, ownerID, companyID, createdBy, source)
}

func (s *ContractService) UpdateContract(ctx context.Context, contractID, companyID, createdBy, source string) (int, interface{}) {
	return s.updateCodeRulebook(ctx, contractID, companyID, createdBy, source)
}

func (s *ContractService) GetContract(ctx context.Context, contractID, companyID string, version *int) (int, interface{}) {
	targetVer := -1
	if version != nil {
		targetVer = *version
	}
	contract, contractVersion, err := s.repo.GetContractAndVersionByID(ctx, contractID, targetVer)
	if err != nil && contract == nil {
		return 404, map[string]string{"message": "Contract not found"}
	}
	isOwner := contract.CompanyID != "" && contract.CompanyID == companyID
	if !contract.IsPublic && !isOwner {
		return 403, map[string]string{"message": "Access denied. This contract is private."}
	}
	if isOwner && !postgres.TeamScopeFromContext(ctx).AllowsRulebookRead(contract) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}
	if err != nil || contractVersion == nil {
		return 404, map[string]string{"message": "Contract version not found"}
	}
	versionDTO, err := mapper.ToContractVersionDTO(contractVersion, contract.Name)
	if err != nil {
		return 500, map[string]string{"message": "Failed to serialize version"}
	}
	return 200, ContractWithOwnershipResponse{
		Contract:        mapper.ToContractDTO(contract),
		ContractVersion: versionDTO,
		IsOwner:         isOwner,
	}
}

func (s *ContractService) DeleteContract(ctx context.Context, contractID, companyID string) (int, interface{}) {
	status, err := s.repo.SoftDeleteScoped(ctx, contractID, companyID)
	switch status {
	case 200:
		return 200, map[string]string{"message": "Contract deleted successfully"}
	case 403:
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	case 404:
		return 404, map[string]string{"message": "Contract not found or you don't have permission to delete it"}
	case 409:
		importers := []domain.RulebookImporter{}
		var impErr *domain.RulebookHasImportersError
		if errors.As(err, &impErr) && impErr.Importers != nil {
			importers = impErr.Importers
		}
		return 409, map[string]any{
			"error":     "rulebook_has_importers",
			"message":   "Cannot delete rulebook while it has active importers",
			"importers": importers,
		}
	default:
		_ = err
		return 500, map[string]string{"message": "Failed to delete contract"}
	}
}

func (s *ContractService) GetAllContracts(ctx context.Context, companyID string, search string, limit, offset int) (int, interface{}) {
	result, err := s.repo.GetAllByCompany(ctx, companyID, domain.ContractListOptions{
		Search: search,
		Limit:  limit,
		Offset: offset,
	})
	if err != nil {
		return 500, map[string]string{"message": "Failed to retrieve contracts"}
	}

	return 200, dto.ContractListResponse{
		Contracts: mapper.ToContractDTOs(result.Contracts),
		Total:     result.TotalCount,
	}
}

func (s *ContractService) GetAllContractVersions(ctx context.Context, contractID, companyID string, limit, offset int) (int, interface{}) {
	contract, err := s.repo.GetByID(ctx, contractID)
	if err != nil {
		return 404, map[string]string{"message": "Contract not found"}
	}

	isOwner := contract.CompanyID != "" && contract.CompanyID == companyID
	if !contract.IsPublic && !isOwner {
		return 403, map[string]string{"message": "Access denied. This contract is private."}
	}
	if isOwner && !postgres.TeamScopeFromContext(ctx).AllowsRulebookRead(contract) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}

	if offset < 0 {
		offset = 0
	}
	pagedVersions, total, err := s.repo.GetVersionsPage(ctx, contractID, limit, offset)
	if err != nil {
		return 500, map[string]string{"message": "Failed to retrieve contract versions"}
	}

	versionDTOs, err := mapper.ToContractVersionDTOs(pagedVersions, contract.Name)
	if err != nil {
		return 500, map[string]string{"message": "Failed to serialize versions"}
	}

	return 200, dto.ContractVersionsResponse{
		Versions:      versionDTOs,
		ContractID:    contract.ID,
		Name:          contract.Name,
		Description:   contract.Description,
		LatestVersion: contract.LatestVersion,
		IsOwner:       isOwner,
		Total:         total,
		CreatedAt:     contract.CreatedAt,
		UpdatedAt:     contract.UpdatedAt,
	}
}

func (s *ContractService) GetContractVersion(ctx context.Context, contractID string, version int, companyID string) (int, interface{}) {
	contract, contractVersion, err := s.repo.GetContractAndVersionByID(ctx, contractID, version)
	if err != nil && contract == nil {
		return 404, map[string]string{"message": "Contract not found"}
	}
	isOwner := contract.CompanyID != "" && contract.CompanyID == companyID
	if !contract.IsPublic && !isOwner {
		return 403, map[string]string{"message": "Access denied. This contract is private."}
	}
	if isOwner && !postgres.TeamScopeFromContext(ctx).AllowsRulebookRead(contract) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}
	if err != nil || contractVersion == nil {
		return 404, map[string]string{"message": "Contract version not found"}
	}
	versionDTO, err := mapper.ToContractVersionDTO(contractVersion, contract.Name)
	if err != nil {
		return 500, map[string]string{"message": "Failed to serialize version"}
	}
	return 200, versionDTO
}

func (s *ContractService) DeleteContractVersion(ctx context.Context, contractID string, version int, companyID string) (int, interface{}) {
	status, verIDOrCode, err := s.repo.SoftDeleteVersionScoped(ctx, contractID, version, companyID)
	switch status {
	case 200:
		return 200, map[string]interface{}{
			"message": "Contract version deleted successfully",
			"version": map[string]interface{}{
				"id":         verIDOrCode,
				"version":    version,
				"contractId": contractID,
			},
		}
	case 403:
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	case 404:
		if verIDOrCode == "version_not_found" {
			return 404, map[string]string{"message": "Contract version not found"}
		}
		return 404, map[string]string{"message": "Contract not found or you don't have permission"}
	case 409:
		importers := []domain.RulebookImporter{}
		var impErr *domain.RulebookHasImportersError
		if errors.As(err, &impErr) && impErr.Importers != nil {
			importers = impErr.Importers
		}
		return 409, map[string]any{
			"error":     "rulebook_has_importers",
			"message":   "Cannot delete rulebook version while it has active importers",
			"importers": importers,
		}
	default:
		_ = err
		return 500, map[string]string{"message": "Failed to delete contract version"}
	}
}

// calculateContentHash returns the hex-encoded SHA-256 hash of content.
func calculateContentHash(content string) string {
	hash := sha256.Sum256([]byte(content))
	return hex.EncodeToString(hash[:])
}
