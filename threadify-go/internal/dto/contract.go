package dto

import (
	"encoding/json"
	"time"

	"github.com/threadify/engine/internal/domain"
)

// Contract represents a workflow contract or rulebook for JSON serialization
type Contract struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	CompanyID     string    `json:"companyId"`
	Description   string    `json:"description"`
	ContentHash   *string   `json:"contentHash"`
	LatestVersion int       `json:"latestVersion"`
	LiveVersion   *int      `json:"liveVersion,omitempty"`
	OwnerID       string    `json:"ownerId"`
	IsPublic      bool                        `json:"isPublic"`
	Sharing       string                      `json:"sharing,omitempty"`
	Deprecation   *domain.RulebookDeprecation `json:"deprecation,omitempty"`
	IsDeleted     bool                        `json:"isDeleted"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// RulebookImport represents a dependency declared by a code rulebook version.
type RulebookImport struct {
	Name    string `json:"name"`
	Version *int   `json:"version,omitempty"`
}

// ContractVersion represents a specific version of a contract or rulebook
type ContractVersion struct {
	Source             string           `json:"source"`
	SourceFormat       string           `json:"sourceFormat"`
	ID                 string           `json:"id"`
	Version            int              `json:"version"`
	Content            string           `json:"content"`
	ContentHash        string           `json:"contentHash"`
	ContractID         string           `json:"contractId"`
	ContractName       string           `json:"contractName"`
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

// ContractListResponse represents paginated list of contracts
type ContractListResponse struct {
	Contracts []*Contract `json:"contracts"`
	Total     int         `json:"total"`
}

// ContractWithOwnershipResponse includes contract and ownership check
type ContractWithOwnershipResponse struct {
	Contract *Contract `json:"contract"`
	IsOwner  bool      `json:"isOwner"`
}

// ContractVersionsResponse represents list of versions for a contract
type ContractVersionsResponse struct {
	Versions      []*ContractVersion `json:"versions"`
	ContractID    string             `json:"contractId"`
	Name          string             `json:"name"`
	Description   string             `json:"description"`
	LatestVersion int                `json:"latestVersion"`
	IsOwner       bool               `json:"isOwner"`
	Total         int                `json:"totalVersions"`
	CreatedAt     time.Time          `json:"createdAt"`
	UpdatedAt     time.Time          `json:"updatedAt"`
}
