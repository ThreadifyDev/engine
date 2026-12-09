package mapper

import (
	"encoding/json"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/dto"
)

func ToContractDTO(d *domain.Contract) *dto.Contract {
	if d == nil {
		return nil
	}
	return &dto.Contract{
		ID:            d.ID,
		Name:          d.Name,
		CompanyID:     d.CompanyID,
		Description:   d.Description,
		ContentHash:   d.ContentHash,
		LatestVersion: d.LatestVersion,
		LiveVersion:   d.LiveVersion,
		OwnerID:       d.OwnerID,
		IsPublic:      d.IsPublic,
		Sharing:       d.EffectiveSharing(),
		Deprecation:   d.Deprecation(),
		IsDeleted:     d.IsDeleted,
		CreatedAt:     d.CreatedAt,
		UpdatedAt:     d.UpdatedAt,
	}
}

func ToContractVersionDTO(d *domain.ContractVersion, contractName string) (*dto.ContractVersion, error) {
	if d == nil {
		return nil, nil
	}

	sourceFormat := "code"
	var marker struct {
		Format  string               `json:"format"`
		Imports []dto.RulebookImport `json:"imports"`
	}
	if len(d.Graph) > 0 && json.Unmarshal(d.Graph, &marker) == nil && marker.Format != "" {
		sourceFormat = marker.Format
	}
	var imports []dto.RulebookImport
	if len(d.Imports) > 0 {
		imports = make([]dto.RulebookImport, len(d.Imports))
		for i, imp := range d.Imports {
			imports[i] = dto.RulebookImport{Name: imp.TargetName, Version: imp.PinnedVersion}
		}
	} else if len(marker.Imports) > 0 {
		imports = marker.Imports
	}
	var normalizedGraph json.RawMessage = d.Graph

	return &dto.ContractVersion{
		Source:             d.Source,
		SourceFormat:       sourceFormat,
		ID:                 d.ID,
		Version:            d.Version,
		Content:            d.Content,
		ContentHash:        d.ContentHash,
		ContractID:         d.ContractID,
		ContractName:       contractName,
		CreatedBy:          d.CreatedBy,
		Graph:              normalizedGraph,
		ExpectedDurationMs: d.ExpectedDurationMs,
		Status:             d.Status,
		Origin:             d.Origin,
		GitCommit:          d.GitCommit,
		PublishedAt:        d.PublishedAt,
		PublishedBy:        d.PublishedBy,
		Imports:            imports,
		IsDeleted:          d.IsDeleted,
		CreatedAt:          d.CreatedAt,
		UpdatedAt:          d.UpdatedAt,
	}, nil
}

func ToContractDTOs(domainContracts []*domain.Contract) []*dto.Contract {
	if domainContracts == nil {
		return nil
	}
	contracts := make([]*dto.Contract, len(domainContracts))
	for i, c := range domainContracts {
		contracts[i] = ToContractDTO(c)
	}
	return contracts
}

func ToContractVersionDTOs(domainVersions []*domain.ContractVersion, contractName string) ([]*dto.ContractVersion, error) {
	if domainVersions == nil {
		return nil, nil
	}
	versions := make([]*dto.ContractVersion, len(domainVersions))
	for i, v := range domainVersions {
		versionDTO, err := ToContractVersionDTO(v, contractName)
		if err != nil {
			return nil, err
		}
		versions[i] = versionDTO
	}
	return versions, nil
}
