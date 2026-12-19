package dto

import (
	"time"
)

type EntityProfileType struct {
	ID          string     `json:"id"`
	CompanyID   string     `json:"company_id"`
	TeamID      string     `json:"team_id,omitempty"`
	Name        string     `json:"name"`
	Slug        string     `json:"slug"`
	Type        []string   `json:"type"`
	Description string     `json:"description,omitempty"`
	ArchivedAt  *time.Time `json:"archived_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}
