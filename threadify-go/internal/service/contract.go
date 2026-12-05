package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"go.uber.org/zap"

	"threadify-go/shared/actionmapping"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/dto"
	"github.com/threadify/engine/internal/mapper"
	"github.com/threadify/engine/internal/repository/postgres"
)

type ContractService struct {
	repo           domain.ContractRepository
	planSvc        domain.PlanService
	actionMappings actionmapping.Store
	logger         *zap.Logger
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

func (s *ContractService) SetActionMappings(store actionmapping.Store) {
	s.actionMappings = store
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
	contract, err := s.repo.GetByID(ctx, contractID)
	if err != nil {
		return 404, map[string]string{"message": "Contract not found"}
	}

	isOwner := contract.CompanyID != "" && contract.CompanyID == companyID
	if !contract.IsPublic && !isOwner {
		return 403, map[string]string{"message": "Access denied. This contract is private."}
	}
	if isOwner && !postgres.TeamScopeFromContext(ctx).AllowsTeam(contract.TeamID) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}

	var contractVersion *domain.ContractVersion
	if version != nil {
		contractVersion, err = s.repo.GetVersion(ctx, contractID, *version)
	} else {
		contractVersion, err = s.repo.GetLatestVersion(ctx, contractID)
	}
	if err != nil {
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
	contract, err := s.repo.GetByIDAndCompany(ctx, contractID, companyID)
	if err != nil {
		return 404, map[string]string{"message": "Contract not found or you don't have permission to delete it"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(contract.TeamID) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}

	if contract.IsDeleted {
		return 400, map[string]string{"message": "Contract is already deleted"}
	}

	if err := s.repo.SoftDelete(ctx, contractID); err != nil {
		return 500, map[string]string{"message": "Failed to delete contract"}
	}

	return 200, map[string]string{"message": "Contract deleted successfully"}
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
	if isOwner && !postgres.TeamScopeFromContext(ctx).AllowsTeam(contract.TeamID) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}

	versions, err := s.repo.GetAllVersions(ctx, contractID)
	if err != nil {
		return 500, map[string]string{"message": "Failed to retrieve contract versions"}
	}

	total := len(versions)
	start := offset
	if start > total {
		start = total
	}
	end := start + limit
	if limit <= 0 || end > total {
		end = total
	}
	pagedVersions := versions[start:end]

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
	contract, err := s.repo.GetByID(ctx, contractID)
	if err != nil {
		return 404, map[string]string{"message": "Contract not found"}
	}

	isOwner := contract.CompanyID != "" && contract.CompanyID == companyID
	if !contract.IsPublic && !isOwner {
		return 403, map[string]string{"message": "Access denied. This contract is private."}
	}
	if isOwner && !postgres.TeamScopeFromContext(ctx).AllowsTeam(contract.TeamID) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}

	contractVersion, err := s.repo.GetVersion(ctx, contractID, version)
	if err != nil {
		return 404, map[string]string{"message": "Contract version not found"}
	}

	versionDTO, err := mapper.ToContractVersionDTO(contractVersion, contract.Name)
	if err != nil {
		return 500, map[string]string{"message": "Failed to serialize version"}
	}

	return 200, versionDTO
}

func (s *ContractService) DeleteContractVersion(ctx context.Context, contractID string, version int, companyID string) (int, interface{}) {
	contract, err := s.repo.GetByIDAndCompany(ctx, contractID, companyID)
	if err != nil {
		return 404, map[string]string{"message": "Contract not found or you don't have permission"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(contract.TeamID) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}

	contractVersion, err := s.repo.GetVersion(ctx, contractID, version)
	if err != nil {
		return 404, map[string]string{"message": "Contract version not found"}
	}

	if contractVersion.IsDeleted {
		return 400, map[string]string{"message": "Contract version is already deleted"}
	}

	if err := s.repo.SoftDeleteVersion(ctx, contractID, version); err != nil {
		return 500, map[string]string{"message": "Failed to delete contract version"}
	}

	return 200, map[string]interface{}{
		"message": "Contract version deleted successfully",
		"version": map[string]interface{}{
			"id":         contractVersion.ID,
			"version":    contractVersion.Version,
			"contractId": contractVersion.ContractID,
		},
	}
}

// calculateContentHash returns the hex-encoded SHA-256 hash of content.
func calculateContentHash(content string) string {
	hash := sha256.Sum256([]byte(content))
	return hex.EncodeToString(hash[:])
}
