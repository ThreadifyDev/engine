package domain

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// Lifecycle statuses for rulebook / rulebook versions.
const (
	RulebookVersionStatusDraft    = "draft"
	RulebookVersionStatusTesting  = "testing"
	RulebookVersionStatusLive     = "live"
	RulebookVersionStatusArchived = "archived"
	// RulebookVersionStatusReplaced marks a version that was live until a newer
	// version was published. It can be made live again or archived.
	RulebookVersionStatusReplaced = "replaced"
)

// Sharing modes for rulebooks.
const (
	RulebookSharingPrivate = "private"
	RulebookSharingTeams   = "teams"
	RulebookSharingEngine  = "engine"
)

// Origins recording where a version came from.
const (
	RulebookVersionOriginCLI       = "cli"
	RulebookVersionOriginDashboard = "dashboard"
	RulebookVersionOriginGenerated = "generated"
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
	TeamID        string `json:"teamId,omitempty"`
	TeamName      string `json:"teamName,omitempty"`
	TeamSlug      string `json:"teamSlug,omitempty"`
	TeamIsDefault bool   `json:"teamIsDefault,omitempty"`
	TeamDeleted   bool   `json:"teamDeleted,omitempty"`
}

// ActiveImportersFilter narrows active importer queries by team or target version.
type ActiveImportersFilter struct {
	ExcludeTeamIDs       []string
	OnlyTeamIDs          []string
	PinnedVersion        *int
	IncludeFollowingLive bool
}

// RulebookHasImportersError is returned when deleting a rulebook or version
// is blocked by one or more active importers.
type RulebookHasImportersError struct {
	Importers []RulebookImporter
}

func (e *RulebookHasImportersError) Error() string {
	return fmt.Sprintf("rulebook has %d active importer(s)", len(e.Importers))
}

// RulebookSharingState captures the minimal sharing metadata cached on the thread-start hot path.
type RulebookSharingState struct {
	TeamID        string
	TeamName      string
	TeamSlug      string
	Sharing       string
	SharedTeamIDs []string
}

// EffectiveSharing normalizes an empty sharing value to RulebookSharingPrivate.
func (s RulebookSharingState) EffectiveSharing() string {
	if s.Sharing == "" {
		return RulebookSharingPrivate
	}
	return s.Sharing
}

// AllowsTeamImport reports whether a rulebook owned by importerTeamID may import this rulebook.
func (s RulebookSharingState) AllowsTeamImport(importerTeamID string) bool {
	if s.TeamID == importerTeamID {
		return true
	}
	switch s.EffectiveSharing() {
	case RulebookSharingEngine:
		return true
	case RulebookSharingTeams:
		if importerTeamID == "" {
			return false
		}
		return slices.Contains(s.SharedTeamIDs, importerTeamID)
	default:
		return false
	}
}

// TeamLabel returns the best human-readable label for the owning team.
func (s RulebookSharingState) TeamLabel() string {
	if s.TeamName != "" {
		return s.TeamName
	}
	if s.TeamSlug != "" {
		return s.TeamSlug
	}
	return s.TeamID
}

// RulebookDeprecation captures optional deprecation notice metadata on a rulebook.
type RulebookDeprecation struct {
	Message      string    `json:"message"`
	Date         *string   `json:"date,omitempty"`
	DeprecatedAt time.Time `json:"deprecatedAt"`
	DeprecatedBy *string   `json:"deprecatedBy,omitempty"`
}

// DeprecatedImportWarning describes a deprecated rulebook imported by another rulebook.
type DeprecatedImportWarning struct {
	Name        string              `json:"name"`
	Version     *int                `json:"version,omitempty"`
	Deprecation RulebookDeprecation `json:"deprecation"`
}

// UnsharedImportWarning describes an import that is no longer shared with the importing rulebook's team.
type UnsharedImportWarning struct {
	Name    string `json:"name"`
	Version *int   `json:"version,omitempty"`
}

// RulebookImportStatuses summarizes deprecated and unshared imports for a rulebook.
type RulebookImportStatuses struct {
	Deprecated []DeprecatedImportWarning
	Unshared   []UnsharedImportWarning
}

// RulebookReach summarizes which other rulebooks depend on a shared rulebook.
type RulebookReach struct {
	FollowingLatest []RulebookImporter `json:"followingLatest"`
	Pinned          []RulebookImporter `json:"pinned"`
	HiddenImporters int                `json:"hiddenImporters"`
}

type StoredRulebook struct {
	ID                 string
	Name               string
	CompanyID          string
	TeamID             string
	Description        string
	ContentHash        *string
	LatestVersion      int
	LiveVersion        *int
	OwnerID            string
	IsPublic           bool
	Sharing            string
	SharedTeamIDs      []string   `json:"-"`
	DeprecatedAt       *time.Time `json:"-"`
	DeprecatedBy       *string    `json:"-"`
	DeprecationMessage *string    `json:"-"`
	DeprecationDate    *string    `json:"-"`
	IsDeleted          bool
	CreatedAt          time.Time
	UpdatedAt          time.Time

	TeamName      string `json:"-"`
	TeamSlug      string `json:"-"`
	TeamIsDefault bool   `json:"-"`
	TeamDeleted   bool   `json:"-"`
}

// Deprecation returns the structured deprecation notice if this rulebook is deprecated.
func (c *StoredRulebook) Deprecation() *RulebookDeprecation {
	if c == nil || c.DeprecatedAt == nil {
		return nil
	}
	msg := ""
	if c.DeprecationMessage != nil {
		msg = *c.DeprecationMessage
	}
	return &RulebookDeprecation{
		Message:      msg,
		Date:         c.DeprecationDate,
		DeprecatedAt: *c.DeprecatedAt,
		DeprecatedBy: c.DeprecatedBy,
	}
}

// EffectiveSharing normalizes an empty sharing value to RulebookSharingPrivate.
func (c *StoredRulebook) EffectiveSharing() string {
	if c == nil || c.Sharing == "" {
		return RulebookSharingPrivate
	}
	return c.Sharing
}

// SharingState extracts the Rulebook's sharing metadata.
func (c *StoredRulebook) SharingState() RulebookSharingState {
	if c == nil {
		return RulebookSharingState{Sharing: RulebookSharingPrivate}
	}
	return RulebookSharingState{
		TeamID:        c.TeamID,
		TeamName:      c.TeamName,
		TeamSlug:      c.TeamSlug,
		Sharing:       c.EffectiveSharing(),
		SharedTeamIDs: c.SharedTeamIDs,
	}
}

// AllowsTeamImport reports whether a rulebook owned by importerTeamID may import c.
func (c *StoredRulebook) AllowsTeamImport(importerTeamID string) bool {
	if c == nil {
		return false
	}
	return c.SharingState().AllowsTeamImport(importerTeamID)
}

type StoredRulebookVersion struct {
	ID                 string
	Version            int
	Content            string
	Source             string // Original authored TypeScript source for code rulebooks.
	ContentHash        string
	RulebookID         string
	CreatedBy          string
	Graph              json.RawMessage // Rulebook metadata JSON, including rules and imports.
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
