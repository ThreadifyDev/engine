package domain

import "time"

type AuthInfo struct {
	OwnerID       string
	CompanyID     string
	Role          string
	Roles         []string
	TeamID        string
	IsDefaultTeam bool
	IsActive      bool
	ExpiresAt     *time.Time
}
