package dto

import (
	"encoding/json"
	"time"
)

type Rulebook struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	CompanyID     string    `json:"companyId"`
	Description   string    `json:"description"`
	ContentHash   *string   `json:"contentHash"`
	LatestVersion int       `json:"latestVersion"`
	OwnerID       string    `json:"ownerId"`
	IsPublic      bool      `json:"isPublic"`
	IsDeleted     bool      `json:"isDeleted"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

type RulebookVersion struct {
	Source             string          `json:"source"`
	SourceFormat       string          `json:"sourceFormat"`
	ID                 string          `json:"id"`
	Version            int             `json:"version"`
	Content            string          `json:"content"`
	ContentHash        string          `json:"contentHash"`
	RulebookID         string          `json:"rulebookId"`
	CreatedBy          string          `json:"createdBy"`
	Graph              json.RawMessage `json:"graph"`
	ExpectedDurationMs *int64          `json:"expectedDurationMs"`
	IsDeleted          bool            `json:"isDeleted"`
	CreatedAt          time.Time       `json:"createdAt"`
	UpdatedAt          time.Time       `json:"updatedAt"`
}

type RulebookListResponse struct {
	Rulebooks []*Rulebook `json:"rulebooks"`
	Total     int         `json:"total"`
}

type RulebookWithOwnershipResponse struct {
	Rulebook *Rulebook `json:"rulebook"`
	IsOwner  bool      `json:"isOwner"`
}

type RulebookVersionsResponse struct {
	Versions []*RulebookVersion `json:"versions"`
	Name     string             `json:"name"`
	Total    int                `json:"totalVersions"`
}
