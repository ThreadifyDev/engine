package domain

import (
	"encoding/json"
	"time"
)

// Lifecycle statuses for contract / rulebook versions.
const (
	ContractVersionStatusDraft    = "draft"
	ContractVersionStatusTesting  = "testing"
	ContractVersionStatusLive     = "live"
	ContractVersionStatusArchived = "archived"
	// ContractVersionStatusReplaced marks a version that was live until a newer
	// version was published. It can be made live again or archived.
	ContractVersionStatusReplaced = "replaced"
)

// Origins recording where a version came from.
const (
	ContractVersionOriginCLI       = "cli"
	ContractVersionOriginDashboard = "dashboard"
	ContractVersionOriginGenerated = "generated"
)

// RulebookImport represents one imported rulebook dependency on a version.
type RulebookImport struct {
	TargetName    string `json:"name"`
	PinnedVersion *int   `json:"version,omitempty"`
}

// RulebookImporter describes another rulebook that imports a target rulebook.
type RulebookImporter struct {
	Name          string `json:"name"`
	Version       int    `json:"version"`
	Status        string `json:"status"`
	PinnedVersion *int   `json:"pinnedVersion,omitempty"`
}

// RulebookReach summarizes which other rulebooks depend on a shared rulebook.
type RulebookReach struct {
	FollowingLatest []RulebookImporter `json:"followingLatest"`
	Pinned          []RulebookImporter `json:"pinned"`
	HiddenImporters int                `json:"hiddenImporters"`
}

type Contract struct {
	ID            string
	Name          string
	CompanyID     string
	TeamID        string
	Description   string
	ContentHash   *string
	LatestVersion int
	LiveVersion   *int
	OwnerID       string
	IsPublic      bool
	IsDeleted     bool
	CreatedAt     time.Time
	UpdatedAt     time.Time

	TeamName      string `json:"-"`
	TeamSlug      string `json:"-"`
	TeamIsDefault bool   `json:"-"`
	TeamDeleted   bool   `json:"-"`
}

type ContractVersion struct {
	ID                 string
	Version            int
	Content            string
	Source             string // Original authored TypeScript source for code rulebooks.
	ContentHash        string
	ContractID         string
	CreatedBy          string
	Graph              json.RawMessage // Contract graph or code rulebook metadata JSON.
	ExpectedDurationMs *int64
	Status             string
	Origin             string
	GitCommit          *string
	PublishedAt        *time.Time
	PublishedBy        *string
	Imports            []RulebookImport
	IsDeleted          bool
	CreatedAt          time.Time
	UpdatedAt          time.Time
}
