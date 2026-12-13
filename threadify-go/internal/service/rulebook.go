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

type RulebookService struct {
	repo    domain.RulebookRepository
	planSvc domain.PlanService
	logger  *zap.Logger
}

type RulebookResponse struct {
	Rulebook        *dto.Rulebook        `json:"rulebook"`
	RulebookVersion *dto.RulebookVersion `json:"rulebookVersion"`
}

type RulebookWithOwnershipResponse struct {
	Rulebook        *dto.Rulebook        `json:"rulebook"`
	RulebookVersion *dto.RulebookVersion `json:"rulebookVersion"`
	IsOwner         bool                 `json:"isOwner"`
}

func NewRulebookService(repo domain.RulebookRepository, planSvc domain.PlanService, logger *zap.Logger) *RulebookService {
	return &RulebookService{
		repo:    repo,
		planSvc: planSvc,
		logger:  logger,
	}
}

// enforceCredits verifies that the deployment's Registry license permits mutations for companyID.
func (s *RulebookService) enforceCredits(ctx context.Context, companyID string) (int, interface{}) {
	if err := s.planSvc.CheckCompany(ctx, companyID); err != nil {
		return 500, map[string]string{"message": "Failed to verify Threadify license"}
	}
	return 0, nil
}

func (s *RulebookService) CreateRulebook(ctx context.Context, ownerID, companyID, createdBy, source string) (int, interface{}) {
	return s.createCodeRulebook(ctx, ownerID, companyID, createdBy, source)
}

func (s *RulebookService) UpdateRulebook(ctx context.Context, rulebookID, companyID, createdBy, source string) (int, interface{}) {
	return s.updateCodeRulebook(ctx, rulebookID, companyID, createdBy, source)
}

func (s *RulebookService) authorizeRulebookRead(ctx context.Context, rb *domain.StoredRulebook, companyID string) (bool, int, interface{}) {
	isOwner := rb.CompanyID != "" && rb.CompanyID == companyID
	if !rb.IsPublic && !isOwner {
		return false, 403, map[string]string{"message": "Access denied. This rulebook is private."}
	}
	if isOwner && !postgres.TeamScopeFromContext(ctx).AllowsRulebookRead(rb) {
		return false, 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}
	return isOwner, 0, nil
}

func (s *RulebookService) loadAuthorizedRulebookVersion(
	ctx context.Context,
	rulebookID, companyID string,
	targetVer int,
) (*domain.StoredRulebook, *dto.RulebookVersion, bool, int, interface{}) {
	rulebook, rulebookVersion, err := s.repo.GetRulebookAndVersionByID(ctx, rulebookID, targetVer)
	if err != nil && rulebook == nil {
		return nil, nil, false, 404, map[string]string{"message": "Rulebook not found"}
	}
	isOwner, status, resp := s.authorizeRulebookRead(ctx, rulebook, companyID)
	if status != 0 {
		return nil, nil, false, status, resp
	}
	if err != nil || rulebookVersion == nil {
		return nil, nil, false, 404, map[string]string{"message": "Rulebook version not found"}
	}
	versionDTO, err := mapper.ToRulebookVersionDTO(rulebookVersion, rulebook.Name)
	if err != nil {
		return nil, nil, false, 500, map[string]string{"message": "Failed to serialize version"}
	}
	return rulebook, versionDTO, isOwner, 0, nil
}

func (s *RulebookService) GetRulebook(ctx context.Context, rulebookID, companyID string, version *int) (int, interface{}) {
	targetVer := -1
	if version != nil {
		targetVer = *version
	}
	rulebook, versionDTO, isOwner, status, resp := s.loadAuthorizedRulebookVersion(ctx, rulebookID, companyID, targetVer)
	if status != 0 {
		return status, resp
	}
	return 200, RulebookWithOwnershipResponse{
		Rulebook:        mapper.ToRulebookDTO(rulebook),
		RulebookVersion: versionDTO,
		IsOwner:         isOwner,
	}
}

func (s *RulebookService) DeleteRulebook(ctx context.Context, rulebookID, companyID string) (int, interface{}) {
	status, err := s.repo.SoftDeleteScoped(ctx, rulebookID, companyID)
	switch status {
	case 200:
		return 200, map[string]string{"message": "Rulebook deleted successfully"}
	case 403:
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	case 404:
		return 404, map[string]string{"message": "Rulebook not found or you don't have permission to delete it"}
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
		return 500, map[string]string{"message": "Failed to delete rulebook"}
	}
}

func (s *RulebookService) GetAllRulebooks(ctx context.Context, companyID string, search string, limit, offset int) (int, interface{}) {
	result, err := s.repo.GetAllByCompany(ctx, companyID, domain.RulebookListOptions{
		Search: search,
		Limit:  limit,
		Offset: offset,
	})
	if err != nil {
		return 500, map[string]string{"message": "Failed to retrieve rulebooks"}
	}

	return 200, dto.RulebookListResponse{
		Rulebooks: mapper.ToRulebookDTOs(result.Rulebooks),
		Total:     result.TotalCount,
	}
}

func (s *RulebookService) GetAllRulebookVersions(ctx context.Context, rulebookID, companyID string, limit, offset int) (int, interface{}) {
	rulebook, err := s.repo.GetByID(ctx, rulebookID)
	if err != nil {
		return 404, map[string]string{"message": "Rulebook not found"}
	}

	isOwner := rulebook.CompanyID != "" && rulebook.CompanyID == companyID
	if !rulebook.IsPublic && !isOwner {
		return 403, map[string]string{"message": "Access denied. This rulebook is private."}
	}
	if isOwner && !postgres.TeamScopeFromContext(ctx).AllowsRulebookRead(rulebook) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}

	if offset < 0 {
		offset = 0
	}
	pagedVersions, total, err := s.repo.GetVersionsPage(ctx, rulebookID, limit, offset)
	if err != nil {
		return 500, map[string]string{"message": "Failed to retrieve rulebook versions"}
	}

	versionDTOs, err := mapper.ToRulebookVersionDTOs(pagedVersions, rulebook.Name)
	if err != nil {
		return 500, map[string]string{"message": "Failed to serialize versions"}
	}

	return 200, dto.RulebookVersionsResponse{
		Versions:      versionDTOs,
		RulebookID:    rulebook.ID,
		Name:          rulebook.Name,
		Description:   rulebook.Description,
		LatestVersion: rulebook.LatestVersion,
		IsOwner:       isOwner,
		Total:         total,
		CreatedAt:     rulebook.CreatedAt,
		UpdatedAt:     rulebook.UpdatedAt,
	}
}

func (s *RulebookService) GetRulebookVersion(ctx context.Context, rulebookID string, version int, companyID string) (int, interface{}) {
	_, versionDTO, _, status, resp := s.loadAuthorizedRulebookVersion(ctx, rulebookID, companyID, version)
	if status != 0 {
		return status, resp
	}
	return 200, versionDTO
}

func (s *RulebookService) DeleteRulebookVersion(ctx context.Context, rulebookID string, version int, companyID string) (int, interface{}) {
	status, verIDOrCode, err := s.repo.SoftDeleteVersionScoped(ctx, rulebookID, version, companyID)
	switch status {
	case 200:
		return 200, map[string]interface{}{
			"message": "Rulebook version deleted successfully",
			"version": map[string]interface{}{
				"id":         verIDOrCode,
				"version":    version,
				"rulebookId": rulebookID,
			},
		}
	case 403:
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	case 404:
		if verIDOrCode == "version_not_found" {
			return 404, map[string]string{"message": "Rulebook version not found"}
		}
		return 404, map[string]string{"message": "Rulebook not found or you don't have permission"}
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
		return 500, map[string]string{"message": "Failed to delete rulebook version"}
	}
}

// calculateContentHash returns the hex-encoded SHA-256 hash of content.
func calculateContentHash(content string) string {
	hash := sha256.Sum256([]byte(content))
	return hex.EncodeToString(hash[:])
}
