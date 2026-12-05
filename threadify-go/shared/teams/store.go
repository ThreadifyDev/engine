package teams

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound            = errors.New("team not found")
	ErrSlugTaken           = errors.New("team slug already in use")
	ErrCannotDeleteDefault = errors.New("cannot delete the default team")
	ErrTeamDeleted         = errors.New("target team is deleted")
	ErrInvalidName         = errors.New("team name is required")
	ErrInvalidMoveTarget   = errors.New("move target must be a different active team")
	ErrAdminMustBeDefault  = errors.New("admins must belong to the default team")
	ErrProfileTypeConflict = errors.New("target team already has a profile type with the same ref keys")
	ErrResourceNotFound    = errors.New("resource not found")
)

const maxTeamFieldLen = 255

// HTTPStatus maps sentinel team errors to a consistent HTTP status code.
func HTTPStatus(err error) (int, bool) {
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrResourceNotFound):
		return http.StatusNotFound, true
	case errors.Is(err, ErrSlugTaken), errors.Is(err, ErrProfileTypeConflict):
		return http.StatusConflict, true
	case errors.Is(err, ErrCannotDeleteDefault),
		errors.Is(err, ErrTeamDeleted),
		errors.Is(err, ErrInvalidName),
		errors.Is(err, ErrInvalidMoveTarget),
		errors.Is(err, ErrAdminMustBeDefault):
		return http.StatusBadRequest, true
	default:
		return 0, false
	}
}

// SummaryMap returns the compact JSON map attached to session/profile payloads.
func (t *Team) SummaryMap() map[string]any {
	if t == nil {
		return nil
	}
	return map[string]any{
		"id":         t.ID,
		"name":       t.Name,
		"slug":       t.Slug,
		"is_default": t.IsDefault,
	}
}

// ResolveActive resolves an active team by ID or slug in one query, distinguishing
// ErrTeamDeleted from ErrNotFound. When lockShare is true (inside a transaction),
// locks the team row FOR KEY SHARE to serialize against concurrent Delete calls.
func ResolveActive(ctx context.Context, q Querier, companyID, idOrSlug string, lockShare bool) (*Team, error) {
	idOrSlug = strings.TrimSpace(idOrSlug)
	if idOrSlug == "" {
		return nil, ErrNotFound
	}
	query := `
		SELECT id, company_id, name, slug, COALESCE(description, ''), is_default,
		       COALESCE(created_by, ''), deleted_at, COALESCE(deleted_by, ''), created_at, updated_at
		  FROM teams
		 WHERE company_id = $1
		   AND (id = $2 OR slug = $2)
		 ORDER BY (id = $2) DESC, (deleted_at IS NULL) DESC, deleted_at DESC NULLS FIRST
		 LIMIT 1`
	if lockShare {
		query += ` FOR KEY SHARE`
	}
	var t Team
	err := q.QueryRow(ctx, query, companyID, idOrSlug).Scan(
		&t.ID, &t.CompanyID, &t.Name, &t.Slug, &t.Description, &t.IsDefault,
		&t.CreatedBy, &t.DeletedAt, &t.DeletedBy, &t.CreatedAt, &t.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if t.DeletedAt != nil {
		return nil, ErrTeamDeleted
	}
	return &t, nil
}

// ResolveActiveOrDefault resolves idOrSlug via ResolveActive, falling back to
// the company's Default team when idOrSlug is empty.
func ResolveActiveOrDefault(ctx context.Context, q Querier, companyID, idOrSlug string, lockShare bool) (*Team, error) {
	if strings.TrimSpace(idOrSlug) == "" {
		defID, err := DefaultID(ctx, q, companyID)
		if err != nil {
			return nil, err
		}
		return ResolveActive(ctx, q, companyID, defID, lockShare)
	}
	return ResolveActive(ctx, q, companyID, idOrSlug, lockShare)
}

// Querier is satisfied by *pgxpool.Pool, *pgxpool.Conn, and pgx.Tx.
type Querier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Team represents a row in the teams table.
type Team struct {
	ID          string     `json:"id"`
	CompanyID   string     `json:"company_id"`
	Name        string     `json:"name"`
	Slug        string     `json:"slug"`
	Description string     `json:"description,omitempty"`
	IsDefault   bool       `json:"is_default"`
	CreatedBy   string     `json:"created_by,omitempty"`
	DeletedAt   *time.Time `json:"deleted_at,omitempty"`
	DeletedBy   string     `json:"deleted_by,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// TeamRef is the compact team reference attached to threads, rulebooks, profiles, and principals.
type TeamRef struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Slug      string `json:"slug"`
	IsDefault bool   `json:"is_default"`
	Deleted   bool   `json:"deleted"`
}

var nonSlugChars = regexp.MustCompile(`[^a-z0-9]+`)

// Slugify converts a team name into a lowercase URL-safe slug.
func Slugify(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	s = nonSlugChars.ReplaceAllString(s, "-")
	return strings.Trim(s, "-")
}

// EnsureDefault creates the singleton default team for a company if it does not exist yet
// and returns its ID. The default team is named after the company (falling back to
// "Default" when the company name is empty) while keeping slug "default".
// Safe to call inside bootstrap transactions and test fixtures.
func EnsureDefault(ctx context.Context, q Querier, companyID string) (string, error) {
	if companyID == "" {
		return "", ErrResourceNotFound
	}
	id := uuid.New().String()
	_, err := q.Exec(ctx, `
		INSERT INTO teams (id, company_id, name, slug, is_default)
		VALUES (
			$1,
			$2::varchar,
			COALESCE(
				(SELECT NULLIF(BTRIM(name), '') FROM companies WHERE id = $2::varchar LIMIT 1),
				'Default'
			),
			'default',
			true
		)
		ON CONFLICT DO NOTHING`, id, companyID)
	if err != nil {
		return "", err
	}
	return DefaultID(ctx, q, companyID)
}

// SyncDefaultName updates the default team's name to newName when it still carries
// one of the expected previous/placeholder names (such as "Default" or an old company
// name), without overwriting a custom name chosen by an administrator.
func SyncDefaultName(ctx context.Context, q Querier, companyID, newName string, previousNames ...string) error {
	trimmed := strings.TrimSpace(newName)
	if companyID == "" || trimmed == "" || len(previousNames) == 0 {
		return nil
	}
	candidates := make([]string, 0, len(previousNames))
	for _, prev := range previousNames {
		if p := strings.TrimSpace(prev); p != "" && p != trimmed {
			candidates = append(candidates, p)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	_, err := q.Exec(ctx, `
		UPDATE teams
		   SET name = $2, updated_at = NOW()
		 WHERE company_id = $1
		   AND is_default = true
		   AND name = ANY($3)`, companyID, trimmed, candidates)
	return err
}

// DefaultID returns the default team's ID for the Engine (scoped to companyID if provided).
func DefaultID(ctx context.Context, q Querier, companyID string) (string, error) {
	var id string
	var err error
	if companyID != "" {
		err = q.QueryRow(ctx, `SELECT id FROM teams WHERE company_id = $1 AND is_default = true LIMIT 1`, companyID).Scan(&id)
	} else {
		err = q.QueryRow(ctx, `SELECT id FROM teams WHERE is_default = true LIMIT 1`).Scan(&id)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return id, err
}

// Get resolves a team by ID or slug. When matching by slug and includeDeleted is true,
// an active team takes precedence over an older soft-deleted team with the same slug.
func Get(ctx context.Context, q Querier, companyID, idOrSlug string, includeDeleted bool) (*Team, error) {
	idOrSlug = strings.TrimSpace(idOrSlug)
	if idOrSlug == "" {
		return nil, ErrNotFound
	}
	query := `
		SELECT id, company_id, name, slug, COALESCE(description, ''), is_default,
		       COALESCE(created_by, ''), deleted_at, COALESCE(deleted_by, ''), created_at, updated_at
		  FROM teams
		 WHERE company_id = $1
		   AND (id = $2 OR slug = $2)`
	if !includeDeleted {
		query += ` AND deleted_at IS NULL`
	}
	query += ` ORDER BY (id = $2) DESC, (deleted_at IS NULL) DESC, deleted_at DESC NULLS FIRST LIMIT 1`

	var t Team
	err := q.QueryRow(ctx, query, companyID, idOrSlug).Scan(
		&t.ID, &t.CompanyID, &t.Name, &t.Slug, &t.Description, &t.IsDefault,
		&t.CreatedBy, &t.DeletedAt, &t.DeletedBy, &t.CreatedAt, &t.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// List returns teams in a company ordered with Default first, active before deleted, then by name.
func List(ctx context.Context, q Querier, companyID string, includeDeleted bool) ([]Team, error) {
	query := `
		SELECT id, company_id, name, slug, COALESCE(description, ''), is_default,
		       COALESCE(created_by, ''), deleted_at, COALESCE(deleted_by, ''), created_at, updated_at
		  FROM teams
		 WHERE company_id = $1`
	if !includeDeleted {
		query += ` AND deleted_at IS NULL`
	}
	query += ` ORDER BY is_default DESC, (deleted_at IS NULL) DESC, lower(name) ASC`

	rows, err := q.Query(ctx, query, companyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Team, 0)
	for rows.Next() {
		var t Team
		if err := rows.Scan(
			&t.ID, &t.CompanyID, &t.Name, &t.Slug, &t.Description, &t.IsDefault,
			&t.CreatedBy, &t.DeletedAt, &t.DeletedBy, &t.CreatedAt, &t.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// GetByIDs batch-loads compact TeamRef values by ID (including soft-deleted teams).
func GetByIDs(ctx context.Context, q Querier, companyID string, ids []string) (map[string]TeamRef, error) {
	res := make(map[string]TeamRef, len(ids))
	if len(ids) == 0 {
		return res, nil
	}
	rows, err := q.Query(ctx, `
		SELECT id, name, slug, is_default, (deleted_at IS NOT NULL)
		  FROM teams
		 WHERE company_id = $1 AND id = ANY($2)`, companyID, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r TeamRef
		if err := rows.Scan(&r.ID, &r.Name, &r.Slug, &r.IsDefault, &r.Deleted); err != nil {
			return nil, err
		}
		res[r.ID] = r
	}
	return res, rows.Err()
}

// Create inserts a new active team.
func Create(ctx context.Context, pool *pgxpool.Pool, companyID, createdBy, name, slug, description string) (*Team, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > maxTeamFieldLen {
		return nil, ErrInvalidName
	}
	slug = Slugify(slug)
	if slug == "" {
		slug = Slugify(name)
	}
	if slug == "" || len(slug) > maxTeamFieldLen {
		return nil, ErrInvalidName
	}
	description = strings.TrimSpace(description)
	id := uuid.New().String()

	var t Team
	err := pool.QueryRow(ctx, `
		INSERT INTO teams (id, company_id, name, slug, description, is_default, created_by)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), false, NULLIF($6, ''))
		RETURNING id, company_id, name, slug, COALESCE(description, ''), is_default,
		          COALESCE(created_by, ''), deleted_at, COALESCE(deleted_by, ''), created_at, updated_at`,
		id, companyID, name, slug, description, createdBy,
	).Scan(
		&t.ID, &t.CompanyID, &t.Name, &t.Slug, &t.Description, &t.IsDefault,
		&t.CreatedBy, &t.DeletedAt, &t.DeletedBy, &t.CreatedAt, &t.UpdatedAt,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrSlugTaken
		}
		return nil, err
	}
	return &t, nil
}

// Update renames or updates description/slug on an active team (including Default).
func Update(ctx context.Context, pool *pgxpool.Pool, companyID, id, name, slug string, description *string) (*Team, error) {
	existing, err := Get(ctx, pool, companyID, id, true)
	if err != nil {
		return nil, err
	}
	if existing.DeletedAt != nil {
		return nil, ErrTeamDeleted
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > maxTeamFieldLen {
		return nil, ErrInvalidName
	}
	newSlug := existing.Slug
	if strings.TrimSpace(slug) != "" {
		newSlug = Slugify(slug)
		if newSlug == "" || len(newSlug) > maxTeamFieldLen {
			return nil, ErrInvalidName
		}
	}
	desc := existing.Description
	if description != nil {
		desc = strings.TrimSpace(*description)
	}

	var t Team
	err = pool.QueryRow(ctx, `
		UPDATE teams
		   SET name = $1, slug = $2, description = NULLIF($3, ''), updated_at = NOW()
		 WHERE id = $4 AND company_id = $5 AND deleted_at IS NULL
		RETURNING id, company_id, name, slug, COALESCE(description, ''), is_default,
		          COALESCE(created_by, ''), deleted_at, COALESCE(deleted_by, ''), created_at, updated_at`,
		name, newSlug, desc, existing.ID, companyID,
	).Scan(
		&t.ID, &t.CompanyID, &t.Name, &t.Slug, &t.Description, &t.IsDefault,
		&t.CreatedBy, &t.DeletedAt, &t.DeletedBy, &t.CreatedAt, &t.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrSlugTaken
		}
		return nil, err
	}
	return &t, nil
}

// Delete soft-deletes a non-default team in one transaction: moves all people, service accounts,
// rulebooks, and profile types to moveTo (Default if empty), then sets deleted_at.
// thread_teams rows are intentionally left untouched so the team's threads become admin-only.
func Delete(ctx context.Context, pool *pgxpool.Pool, companyID, id, moveTo, deletedBy string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	target, err := Get(ctx, tx, companyID, id, true)
	if err != nil {
		return err
	}
	if target.IsDefault {
		return ErrCannotDeleteDefault
	}
	if target.DeletedAt != nil {
		return ErrNotFound
	}

	var destID string
	if strings.TrimSpace(moveTo) == "" {
		destID, err = DefaultID(ctx, tx, companyID)
		if err != nil {
			return err
		}
	} else {
		dest, err := Get(ctx, tx, companyID, moveTo, true)
		if err != nil {
			return ErrInvalidMoveTarget
		}
		if dest.DeletedAt != nil || dest.ID == target.ID {
			return ErrInvalidMoveTarget
		}
		destID = dest.ID
	}

	// Lock both teams in deterministic ID order FOR UPDATE to serialize against
	// concurrent deletes and team-assignment writes.
	lockRows, err := tx.Query(ctx, `
		SELECT id, is_default, deleted_at
		  FROM teams
		 WHERE company_id = $1 AND id = ANY($2)
		 ORDER BY id ASC
		 FOR UPDATE`, companyID, []string{target.ID, destID})
	if err != nil {
		return err
	}
	var lockedTarget, lockedDest bool
	for lockRows.Next() {
		var lid string
		var isDef bool
		var delAt *time.Time
		if err := lockRows.Scan(&lid, &isDef, &delAt); err != nil {
			lockRows.Close()
			return err
		}
		if lid == target.ID {
			if isDef {
				lockRows.Close()
				return ErrCannotDeleteDefault
			}
			if delAt != nil {
				lockRows.Close()
				return ErrNotFound
			}
			lockedTarget = true
		}
		if lid == destID {
			if delAt != nil {
				lockRows.Close()
				return ErrInvalidMoveTarget
			}
			lockedDest = true
		}
	}
	lockRows.Close()
	if err := lockRows.Err(); err != nil {
		return err
	}
	if !lockedTarget {
		return ErrNotFound
	}
	if !lockedDest {
		return ErrInvalidMoveTarget
	}

	if _, err := tx.Exec(ctx, `UPDATE users SET team_id = $1, updated_at = NOW() WHERE company_id = $2 AND team_id = $3`, destID, companyID, target.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE service_accounts SET team_id = $1, updated_at = NOW() WHERE company_id = $2 AND team_id = $3`, destID, companyID, target.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE contracts SET team_id = $1, updated_at = NOW() WHERE company_id = $2 AND team_id = $3`, destID, companyID, target.ID); err != nil {
		return err
	}
	// Only move active profile types so archived types cannot brick team deletion;
	// archived rows retain valid FKs against the soft-deleted team row.
	if _, err := tx.Exec(ctx, `UPDATE entity_profile_type SET team_id = $1, updated_at = NOW() WHERE company_id = $2 AND team_id = $3 AND archived_at IS NULL`, destID, companyID, target.ID); err != nil {
		if isUniqueViolation(err) {
			return ErrProfileTypeConflict
		}
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE teams SET deleted_at = NOW(), deleted_by = NULLIF($1, ''), updated_at = NOW() WHERE id = $2 AND company_id = $3`, deletedBy, target.ID, companyID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// MoveUser reassigns a user to another active team inside a serialized
// transaction so role promotions to admin and team deletes cannot race.
func MoveUser(ctx context.Context, pool *pgxpool.Pool, companyID, userID, teamIDOrSlug string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Serialize with BrowserService.ChangeUser / CreateInvitedUserWithRoles.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, companyID+":browser-users"); err != nil {
		return err
	}
	dest, err := ResolveActive(ctx, tx, companyID, teamIDOrSlug, true)
	if err != nil {
		return err
	}
	var isAdmin bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM user_roles WHERE principal_id = $1 AND principal_type = 'user' AND role_name = 'admin')`,
		userID,
	).Scan(&isAdmin); err != nil {
		return err
	}
	if isAdmin && !dest.IsDefault {
		return ErrAdminMustBeDefault
	}
	tag, err := tx.Exec(ctx, `UPDATE users SET team_id = $1, updated_at = NOW() WHERE id = $2 AND company_id = $3`, dest.ID, userID, companyID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrResourceNotFound
	}
	return tx.Commit(ctx)
}

// MoveRulebook reassigns a rulebook's owning team and optionally re-points source='rulebook'
// thread_teams rows on its existing threads.
func MoveRulebook(ctx context.Context, pool *pgxpool.Pool, companyID, name, teamIDOrSlug string, moveThreads bool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	dest, err := ResolveActive(ctx, tx, companyID, teamIDOrSlug, true)
	if err != nil {
		return err
	}

	var contractID, oldTeamID string
	err = tx.QueryRow(ctx,
		`SELECT id::text, team_id FROM contracts WHERE company_id = $1 AND name = $2 AND is_deleted = false FOR UPDATE`,
		companyID, name,
	).Scan(&contractID, &oldTeamID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrResourceNotFound
	}
	if err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `UPDATE contracts SET team_id = $1, updated_at = NOW() WHERE id = $2::uuid`, dest.ID, contractID); err != nil {
		return err
	}

	if moveThreads && oldTeamID != dest.ID {
		if _, err := tx.Exec(ctx, `
			INSERT INTO thread_teams (thread_id, team_id, source)
			SELECT tt.thread_id, $1, 'rulebook'
			  FROM thread_teams tt
			  JOIN threads t ON t.id = tt.thread_id
			 WHERE t.company_id = $2 AND t.contract_name = $3
			   AND tt.team_id = $4 AND tt.source = 'rulebook'
			ON CONFLICT DO NOTHING`, dest.ID, companyID, name, oldTeamID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			DELETE FROM thread_teams tt
			 USING threads t
			 WHERE tt.thread_id = t.id
			   AND t.company_id = $1 AND t.contract_name = $2
			   AND tt.team_id = $3 AND tt.source = 'rulebook'`, companyID, name, oldTeamID); err != nil {
			return err
		}
	}

	return tx.Commit(ctx)
}

// MoveEntityProfileType reassigns a profile type (by ID or slug) to another active team.
func MoveEntityProfileType(ctx context.Context, pool *pgxpool.Pool, companyID, idOrSlug, teamIDOrSlug string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	dest, err := ResolveActive(ctx, tx, companyID, teamIDOrSlug, true)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE entity_profile_type
		   SET team_id = $1, updated_at = NOW()
		 WHERE company_id = $2 AND (id = $3 OR slug = $3) AND archived_at IS NULL`,
		dest.ID, companyID, idOrSlug,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrProfileTypeConflict
		}
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrResourceNotFound
	}
	return tx.Commit(ctx)
}

// RecordThreadTeams inserts starter/joined, rulebook, and (on create) default
// fallback rows into thread_teams inside an existing transaction. If a team
// previously joined only as observer/external and later receives write-eligible
// participation, its source is upgraded in place.
func RecordThreadTeams(ctx context.Context, q Querier, companyID, threadID, principalID, source, contractName string, creating bool) error {
	_, err := q.Exec(ctx, `
		WITH p AS (SELECT threadify_principal_team($2::text) AS team_id),
		candidates AS (
			SELECT p.team_id, $3::text AS source, 1 AS prio
			  FROM p
			 WHERE p.team_id IS NOT NULL
			UNION ALL
			SELECT c.team_id, 'rulebook'::text AS source, 2 AS prio
			  FROM contracts c
			 WHERE $4::boolean AND c.name = $5::text AND NOT c.is_deleted
			   AND c.team_id IS NOT NULL
			   AND ($6::text = '' OR c.company_id = $6::text)
		)
		INSERT INTO thread_teams (thread_id, team_id, source)
		SELECT DISTINCT ON (team_id) $1::text, team_id, source
		  FROM candidates
		 ORDER BY team_id, prio
		ON CONFLICT (thread_id, team_id) DO UPDATE
		   SET source = EXCLUDED.source
		 WHERE thread_teams.source IN ('joined_observer', 'joined_external')
		   AND EXCLUDED.source NOT IN ('joined_observer', 'joined_external')`,
		threadID, principalID, source, creating, contractName, companyID,
	)
	if err != nil {
		return err
	}
	if creating {
		_, err = q.Exec(ctx, `
			INSERT INTO thread_teams (thread_id, team_id, source)
			SELECT $1::text, id, 'default'
			  FROM teams
			 WHERE is_default = true
			   AND ($2::text = '' OR company_id = $2::text)
			   AND NOT EXISTS (SELECT 1 FROM thread_teams WHERE thread_id = $1::text)
			ON CONFLICT (thread_id, team_id) DO NOTHING`,
			threadID, companyID,
		)
	}
	return err
}

// ThreadHasWriteTeam reports whether threadID belongs to teamID with write-eligible
// participation (excluding read-only observer or restricted external joins).
func ThreadHasWriteTeam(ctx context.Context, q Querier, threadID, teamID string) (bool, error) {
	if teamID == "" {
		return false, nil
	}
	var ok bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM thread_teams
			 WHERE thread_id = $1 AND team_id = $2
			   AND source NOT IN ('joined_observer', 'joined_external')
		)`, threadID, teamID).Scan(&ok)
	return ok, err
}

// TeamsForThreads batch-loads TeamRef slices for a set of thread IDs.
func TeamsForThreads(ctx context.Context, q Querier, threadIDs []string) (map[string][]TeamRef, error) {
	res := make(map[string][]TeamRef, len(threadIDs))
	if len(threadIDs) == 0 {
		return res, nil
	}
	rows, err := q.Query(ctx, `
		SELECT tt.thread_id, tm.id, tm.name, tm.slug, tm.is_default, (tm.deleted_at IS NOT NULL)
		  FROM thread_teams tt
		  JOIN teams tm ON tm.id = tt.team_id
		 WHERE tt.thread_id = ANY($1)
		 ORDER BY tm.is_default DESC, tt.added_at ASC`, threadIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var tid string
		var r TeamRef
		if err := rows.Scan(&tid, &r.ID, &r.Name, &r.Slug, &r.IsDefault, &r.Deleted); err != nil {
			return nil, err
		}
		res[tid] = append(res[tid], r)
	}
	return res, rows.Err()
}

// ThreadHasTeam reports whether threadID belongs to teamID.
func ThreadHasTeam(ctx context.Context, q Querier, threadID, teamID string) (bool, error) {
	if teamID == "" {
		return false, nil
	}
	var ok bool
	err := q.QueryRow(ctx, `SELECT threadify_thread_in_teams($1, ARRAY[$2]::text[])`, threadID, teamID).Scan(&ok)
	return ok, err
}

// PrincipalTeam returns a user or service account's current team ID and whether it is the default team.
func PrincipalTeam(ctx context.Context, q Querier, principalID string) (string, bool, error) {
	if principalID == "" {
		return "", false, ErrNotFound
	}
	var id string
	var isDefault bool
	err := q.QueryRow(ctx, `
		SELECT tm.id, tm.is_default
		  FROM teams tm
		 WHERE tm.id = threadify_principal_team($1)
		   AND tm.deleted_at IS NULL`, principalID).Scan(&id, &isDefault)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, ErrNotFound
	}
	return id, isDefault, err
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation
}
