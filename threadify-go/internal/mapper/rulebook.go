package mapper

import (
	"encoding/json"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/dto"
)

func ToRulebookDTO(d *domain.StoredRulebook) *dto.Rulebook {
	if d == nil {
		return nil
	}
	return &dto.Rulebook{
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

func ToRulebookVersionDTO(d *domain.StoredRulebookVersion, rulebookName string) (*dto.RulebookVersion, error) {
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

	return &dto.RulebookVersion{
		Source:             d.Source,
		SourceFormat:       sourceFormat,
		ID:                 d.ID,
		Version:            d.Version,
		Content:            d.Content,
		ContentHash:        d.ContentHash,
		RulebookID:         d.RulebookID,
		RulebookName:       rulebookName,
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

func ToRulebookDTOs(domainRulebooks []*domain.StoredRulebook) []*dto.Rulebook {
	if domainRulebooks == nil {
		return nil
	}
	rulebooks := make([]*dto.Rulebook, len(domainRulebooks))
	for i, c := range domainRulebooks {
		rulebooks[i] = ToRulebookDTO(c)
	}
	return rulebooks
}

func ToRulebookVersionDTOs(domainVersions []*domain.StoredRulebookVersion, rulebookName string) ([]*dto.RulebookVersion, error) {
	if domainVersions == nil {
		return nil, nil
	}
	versions := make([]*dto.RulebookVersion, len(domainVersions))
	for i, v := range domainVersions {
		versionDTO, err := ToRulebookVersionDTO(v, rulebookName)
		if err != nil {
			return nil, err
		}
		versions[i] = versionDTO
	}
	return versions, nil
}
