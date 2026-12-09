package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"
	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/teams"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/mapper"
	"github.com/threadify/engine/internal/repository/postgres"

	"github.com/threadify/engine/pkg/rulebook"
)

// validateImportSharing rejects importing any non-overridden rulebook
// (directly or transitively, including through local overrides) when the
// target rulebook is not shared with the importing rulebook's owning team.
// Admins do not bypass this check.
func validateImportSharing(
	ctx context.Context,
	repo domain.ContractRepository,
	companyID string,
	rootTeamID string,
	rb *rulebook.Rulebook,
	overrides map[string]*rulebook.Rulebook,
) error {
	if rb == nil || len(rb.Imports) == 0 || repo == nil {
		return nil
	}
	visited := map[string]bool{}
	var walk func(parentName, parentTeamID, parentTeamLabel string, imports []rulebook.ImportRef, depth int) error
	walk = func(parentName, parentTeamID, parentTeamLabel string, imports []rulebook.ImportRef, depth int) error {
		if depth > rulebook.MaxImportDepth {
			return nil
		}
		var batchItems map[string]domain.ContractWithSelectedVersion
		var batchContracts map[string]*domain.Contract
		if len(imports) > 0 {
			bNames := make([]string, 0, len(imports))
			bVers := make([]int, 0, len(imports))
			for _, imp := range imports {
				if overrides[imp.Name] != nil {
					continue
				}
				reqVer := 0
				if imp.Version != nil {
					reqVer = *imp.Version
				}
				bNames = append(bNames, imp.Name)
				bVers = append(bVers, reqVer)
			}
			if len(bNames) > 0 {
				var err error
				batchItems, batchContracts, err = repo.GetContractsAndVersionsBatch(ctx, companyID, bNames, bVers)
				if err != nil {
					return err
				}
			}
		}

		for _, imp := range imports {
			if ov := overrides[imp.Name]; ov != nil {
				key := ov.Name + "@override"
				if visited[key] {
					continue
				}
				visited[key] = true
				if len(ov.Imports) > 0 {
					if err := walk(ov.Name, rootTeamID, parentTeamLabel, ov.Imports, depth+1); err != nil {
						return err
					}
				}
				continue
			}
			c := batchContracts[imp.Name]
			if c == nil {
				continue
			}
			if !c.AllowsTeamImport(parentTeamID) {
				if depth == 1 {
					return &ImportNotSharedError{
						Message: fmt.Sprintf("%s is no longer shared with your team. Remove the import to publish.", imp.Name),
					}
				}
				label := parentTeamLabel
				if label == "" {
					label = parentTeamID
				}
				return &ImportNotSharedError{
					Message: fmt.Sprintf("%s imports %s, which is no longer shared with team %s.", parentName, imp.Name, label),
				}
			}
			verNum := c.LatestVersion
			reqVer := 0
			if imp.Version != nil {
				verNum = *imp.Version
				reqVer = *imp.Version
			} else if c.LiveVersion != nil && *c.LiveVersion > 0 {
				verNum = *c.LiveVersion
			}
			key := fmt.Sprintf("%s@%d", c.Name, verNum)
			if visited[key] {
				continue
			}
			visited[key] = true
			item, ok := batchItems[fmt.Sprintf("%s@%d", imp.Name, reqVer)]
			if !ok {
				continue
			}
			vCopy := item.Version
			if !isCodeRulebookVersion(&vCopy) {
				continue
			}
			depRB, err := rulebook.Compile(vCopy.Content, rulebook.DefaultLimits)
			if err != nil || len(depRB.Imports) == 0 {
				continue
			}
			if err := walk(c.Name, c.TeamID, c.SharingState().TeamLabel(), depRB.Imports, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(rb.Name, rootTeamID, "", rb.Imports, 1)
}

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
	callerTeamID, restricted := sharedauth.CallerTeamScope(ctx)
	if restricted && callerTeamID == "" {
		return 403, map[string]string{"message": "Access denied: caller has no assigned team"}
	}
	compiled, status, resp := compileUpload(source)
	if status != 0 {
		return status, resp
	}
	importerTeamID := callerTeamID
	if importerTeamID == "" {
		if pp, ok := s.repo.(rulebookPoolProvider); ok && pp.Pool() != nil {
			if defID, err := teams.DefaultID(ctx, pp.Pool(), companyID); err == nil {
				importerTeamID = defID
			}
		}
	}
	if err := validateImportSharing(ctx, s.repo, companyID, importerTeamID, compiled, nil); err != nil {
		return 403, map[string]string{"message": err.Error()}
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
		TeamID:        callerTeamID,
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
		if status, ok := teams.HTTPStatus(err); ok {
			return status, map[string]string{"message": err.Error()}
		}
		s.logger.Error("failed to create rulebook", zap.Error(err))
		return 500, map[string]string{"message": "Failed to create rulebook"}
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
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(existing.TeamID) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}
	compiled, status, resp := compileUpload(source)
	if status != 0 {
		return status, resp
	}
	if err := validateImportSharing(ctx, s.repo, existing.CompanyID, existing.TeamID, compiled, nil); err != nil {
		return 403, map[string]string{"message": err.Error()}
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
	updated, err := s.repo.UpdateAndCreateVersion(ctx, domain.UpdateContractParams{
		ContractID:      contractID,
		Description:     existing.Description,
		ContentHash:     hash,
		LatestVersion:   next,
		LiveVersion:     &next,
		ExpectedVersion: existing.LatestVersion,
		UpdatedAt:       now,
	}, version, true)
	if err != nil {
		if strings.Contains(err.Error(), "concurrent update detected") {
			return 409, map[string]string{"message": "The contract was updated by another process. Please refresh and try again."}
		}
		return 500, map[string]string{"message": "Failed to update contract"}
	}
	versionDTO, err := mapper.ToContractVersionDTO(version, updated.Name)
	if err != nil {
		return 500, map[string]string{"message": "Failed to serialize version"}
	}
	return 200, ContractResponse{Contract: mapper.ToContractDTO(updated), ContractVersion: versionDTO}
}
