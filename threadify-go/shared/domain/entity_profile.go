package domain

import (
	"time"
)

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
