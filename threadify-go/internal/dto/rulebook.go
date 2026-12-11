package dto

import (
	"encoding/json"
	"time"

	"github.com/threadify/engine/internal/domain"
)

// Rulebook represents a workflow rulebook or rulebook for JSON serialization
type Rulebook struct {
	ID            string                      `json:"id"`
	Name          string                      `json:"name"`
	CompanyID     string                      `json:"companyId"`
	Description   string                      `json:"description"`
	ContentHash   *string                     `json:"contentHash"`
	LatestVersion int                         `json:"latestVersion"`
	LiveVersion   *int                        `json:"liveVersion,omitempty"`
	OwnerID       string                      `json:"ownerId"`
	IsPublic      bool                        `json:"isPublic"`
	Sharing       string                      `json:"sharing,omitempty"`
	Deprecation   *domain.RulebookDeprecation `json:"deprecation,omitempty"`
	IsDeleted     bool                        `json:"isDeleted"`
	CreatedAt     time.Time                   `json:"createdAt"`
	UpdatedAt     time.Time                   `json:"updatedAt"`
}

// RulebookImport represents a dependency declared by a code rulebook version.
type RulebookImport struct {
	Name    string `json:"name"`
	Version *int   `json:"version,omitempty"`
}

// RulebookVersion represents a specific version of a rulebook or rulebook
type RulebookVersion struct {
	Source             string           `json:"source"`
	SourceFormat       string           `json:"sourceFormat"`
	ID                 string           `json:"id"`
	Version            int              `json:"version"`
	Content            string           `json:"content"`
	ContentHash        string           `json:"contentHash"`
	RulebookID         string           `json:"rulebookId"`
	RulebookName       string           `json:"rulebookName"`
	CreatedBy          string           `json:"createdBy"`
	Graph              json.RawMessage  `json:"graph"`
	ExpectedDurationMs *int64           `json:"expectedDurationMs"`
	Status             string           `json:"status,omitempty"`
	Origin             string           `json:"origin,omitempty"`
	GitCommit          *string          `json:"gitCommit,omitempty"`
	PublishedAt        *time.Time       `json:"publishedAt,omitempty"`
	PublishedBy        *string          `json:"publishedBy,omitempty"`
	Imports            []RulebookImport `json:"imports,omitempty"`
	IsDeleted          bool             `json:"isDeleted"`
	CreatedAt          time.Time        `json:"createdAt"`
	UpdatedAt          time.Time        `json:"updatedAt"`
}

// RulebookListResponse represents paginated list of rulebooks
type RulebookListResponse struct {
	Rulebooks []*Rulebook `json:"rulebooks"`
	Total     int         `json:"total"`
}

// RulebookWithOwnershipResponse includes rulebook and ownership check
type RulebookWithOwnershipResponse struct {
	Rulebook *Rulebook `json:"rulebook"`
	IsOwner  bool      `json:"isOwner"`
}

// RulebookVersionsResponse represents list of versions for a rulebook
type RulebookVersionsResponse struct {
	Versions      []*RulebookVersion `json:"versions"`
	RulebookID    string             `json:"rulebookId"`
	Name          string             `json:"name"`
	Description   string             `json:"description"`
	LatestVersion int                `json:"latestVersion"`
	IsOwner       bool               `json:"isOwner"`
	Total         int                `json:"totalVersions"`
	CreatedAt     time.Time          `json:"createdAt"`
	UpdatedAt     time.Time          `json:"updatedAt"`
}
