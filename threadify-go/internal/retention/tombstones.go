package retention

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

type tombstoneQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// TombstoneInfo records why and by whom a thread was deleted.
type TombstoneInfo struct {
	ThreadID   string
	CompanyID  string
	DeletedAt  time.Time
	DeletedBy  string
	Reason     string
	WasRunning bool
}

// DeletedIDs lets persistence consumers discard delayed events for purged threads.
func DeletedIDs(ctx context.Context, db tombstoneQuerier, ids []string) (map[string]bool, error) {
	deleted := make(map[string]bool)
	if len(ids) == 0 || db == nil {
		return deleted, nil
	}
	rows, err := db.Query(ctx, `SELECT thread_id FROM thread_retention_tombstones WHERE thread_id=ANY($1::text[])`, ids)
	if err != nil {
		return nil, fmt.Errorf("check retained thread deletions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		deleted[id] = true
	}
	return deleted, rows.Err()
}

// IsDeleted reports whether threadID currently has a deletion tombstone.
func IsDeleted(ctx context.Context, db tombstoneQuerier, threadID string) (bool, error) {
	if db == nil || threadID == "" {
		return false, nil
	}
	deleted, err := DeletedIDs(ctx, db, []string{threadID})
	if err != nil {
		return false, err
	}
	return deleted[threadID], nil
}

// GetTombstone returns tombstone metadata for a deleted thread in companyID, or nil if none exists.
func GetTombstone(ctx context.Context, db tombstoneQuerier, threadID, companyID string) (*TombstoneInfo, error) {
	if db == nil || threadID == "" || companyID == "" {
		return nil, nil
	}
	rows, err := db.Query(ctx, `
		SELECT thread_id, company_id, deleted_at, COALESCE(deleted_by, ''), COALESCE(reason, 'retention'), COALESCE(was_running, false)
		FROM thread_retention_tombstones
		WHERE thread_id = $1 AND company_id = $2
		LIMIT 1`,
		threadID, companyID,
	)
	if err != nil {
		return nil, fmt.Errorf("lookup thread tombstone: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var info TombstoneInfo
	var deletedBy sql.NullString
	if err := rows.Scan(&info.ThreadID, &info.CompanyID, &info.DeletedAt, &deletedBy, &info.Reason, &info.WasRunning); err != nil {
		return nil, err
	}
	info.DeletedBy = deletedBy.String
	return &info, rows.Err()
}
