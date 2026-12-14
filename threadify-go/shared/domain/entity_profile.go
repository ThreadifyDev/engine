package domain

import (
	"time"
)

// EntityTypeMetric describes one published query. Execution details stay
// inside the Engine, even when profile metadata is serialized directly.
type EntityTypeMetric struct {
	ID      string         `json:"id"`
	Key     string         `json:"key"`
	Name    string         `json:"name"`
	Unit    string         `json:"unit"`
	GroupBy []string       `json:"groupBy"`
	SQL     string         `json:"-"`
	Params  map[string]any `json:"-"`
}

type EntityProfileType struct {
	ID          string
	CompanyID   string
	TeamID      string
	Name        string
	Slug        string
	Type        []string
	Description string
	ArchivedAt  *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time

	TeamName      string
	TeamSlug      string
	TeamIsDefault bool
	TeamDeleted   bool

	Metrics []EntityTypeMetric
}

type EntityProfile struct {
	ID            string
	RefKey        string
	CompanyID     string
	ProfileTypeID string
	Name          string
	CreatedAt     time.Time
	LastActiveAt  time.Time
}
