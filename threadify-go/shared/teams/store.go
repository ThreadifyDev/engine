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
	ErrDefaultNameEmail    = errors.New("default team name cannot contain an email address")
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
		errors.Is(err, ErrDefaultNameEmail),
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
// the company's Default team in a single SQL query when idOrSlug is empty.
func ResolveActiveOrDefault(ctx context.Context, q Querier, companyID, idOrSlug string, lockShare bool) (*Team, error) {
	if strings.TrimSpace(idOrSlug) != "" {
		return ResolveActive(ctx, q, companyID, idOrSlug, lockShare)
	}
	query := `
		SELECT id, company_id, name, slug, COALESCE(description, ''), is_default,
		       COALESCE(created_by, ''), deleted_at, COALESCE(deleted_by, ''), created_at, updated_at
		  FROM teams
		 WHERE is_default = true
		   AND ($1::text = '' OR company_id = $1::text)
		 LIMIT 1`
	if lockShare {
		query += ` FOR KEY SHARE`
	}
	var t Team
	err := q.QueryRow(ctx, query, companyID).Scan(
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

// DefaultNameEmailPattern is shared by Go and PostgreSQL. Match an address
// anywhere in the name, including the legacy "Threadify <email>" placeholder.
const DefaultNameEmailPattern = `[^[:space:]@]+@[^[:space:]@]+[.][^[:space:]@]+`

var defaultNameEmail = regexp.MustCompile(DefaultNameEmailPattern)

// DefaultName keeps the signup address out of company-derived team names.
func DefaultName(companyName string) string {
	name := strings.TrimSpace(companyName)
	if name == "" || defaultNameEmail.MatchString(name) {
		return "Default"
	}
	return name
}

// EnsureDefault creates the singleton default team for a company if it does not exist yet
// and returns its ID. It keeps slug "default" even when named after the company.
// Safe to call inside bootstrap transactions and test fixtures.
func EnsureDefault(ctx context.Context, q Querier, companyID string) (string, error) {
	if companyID == "" {
		return "", ErrResourceNotFound
	}
	id := uuid.New().String()
	var resolvedID string
	err := q.QueryRow(ctx, `
		WITH ins AS (
			INSERT INTO teams (id, company_id, name, slug, is_default)
			VALUES (
				$1,
				$2::varchar,
				COALESCE(
					(SELECT NULLIF(BTRIM(name), '') FROM companies WHERE id = $2::varchar AND name !~ $3),
					'Default'
				),
				'default',
				true
			)
			ON CONFLICT DO NOTHING
			RETURNING id
		)
		SELECT COALESCE(
			(SELECT id FROM ins),
			(SELECT id FROM teams WHERE company_id = $2::varchar AND is_default = true LIMIT 1)
		)`, id, companyID, DefaultNameEmailPattern).Scan(&resolvedID)
	if errors.Is(err, pgx.ErrNoRows) || resolvedID == "" {
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", err
		}
		return "", ErrNotFound
	}
	return resolvedID, err
}

// SyncDefaultName updates the default team's name to newName when it still carries
// one of the expected previous/placeholder names (such as "Default" or an old company
// name), without overwriting a custom name chosen by an administrator.
func SyncDefaultName(ctx context.Context, q Querier, companyID, newName string, previousNames ...string) error {
	if companyID == "" || strings.TrimSpace(newName) == "" || len(previousNames) == 0 {
		return nil
	}
	teamName := DefaultName(newName)
	candidates := make([]string, 0, len(previousNames))
	for _, prev := range previousNames {
		if p := strings.TrimSpace(prev); p != "" && p != teamName {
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
		   AND name = ANY($3)`, companyID, teamName, candidates)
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

// Lookup resolves a team by ID, slug (case-insensitive), or display name (case-insensitive).
// Precedence prefers exact ID, then slug match, then active teams over soft-deleted teams.
func Lookup(ctx context.Context, q Querier, companyID, ref string, includeDeleted bool) (*Team, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, ErrNotFound
	}
	query := `
		SELECT id, company_id, name, slug, COALESCE(description, ''), is_default,
		       COALESCE(created_by, ''), deleted_at, COALESCE(deleted_by, ''), created_at, updated_at
		  FROM teams
		 WHERE company_id = $1
		   AND (id = $2 OR lower(slug) = lower($2) OR lower(name) = lower($2))`
	if !includeDeleted {
		query += ` AND deleted_at IS NULL`
	}
	query += ` ORDER BY (id = $2) DESC, (lower(slug) = lower($2)) DESC, (deleted_at IS NULL) DESC, deleted_at DESC NULLS FIRST LIMIT 1`

	var t Team
	err := q.QueryRow(ctx, query, companyID, ref).Scan(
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

type teamUpdateInput struct {
	rawName      string
	slugProvided bool
	newSlug      string
	hasDesc      bool
	descVal      string
	invalid      bool
}

func parseTeamUpdateInput(name, slug string, description *string) teamUpdateInput {
	in := teamUpdateInput{
		rawName:      strings.TrimSpace(name),
		slugProvided: strings.TrimSpace(slug) != "",
		hasDesc:      description != nil,
	}
	if in.slugProvided {
		in.newSlug = Slugify(slug)
	}
	if in.hasDesc {
		in.descVal = strings.TrimSpace(*description)
	}
	invalidSlug := in.slugProvided && (in.newSlug == "" || len(in.newSlug) > maxTeamFieldLen)
	in.invalid = in.rawName == "" || len(in.rawName) > maxTeamFieldLen || invalidSlug
	return in
}

func checkTeamUpdateResult(found, deleted, invalidInput, updated bool) error {
	switch {
	case !found:
		return ErrNotFound
	case deleted:
		return ErrTeamDeleted
	case invalidInput:
		return ErrInvalidName
	case !updated:
		return ErrNotFound
	default:
		return nil
	}
}

// Update renames or updates description/slug on an active team (including Default) in a single SQL CTE.
func Update(ctx context.Context, pool *pgxpool.Pool, companyID, id, name, slug string, description *string) (*Team, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrNotFound
	}
	in := parseTeamUpdateInput(name, slug, description)

	var (
		found            bool
		deleted          bool
		updated          bool
		t                Team
		createdAt, updAt *time.Time
	)
	err := pool.QueryRow(ctx, `
		WITH target AS (
			SELECT id, slug, COALESCE(description, '') AS description, (deleted_at IS NOT NULL) AS deleted
			  FROM teams
			 WHERE company_id = $1 AND (id = $2 OR slug = $2)
			 ORDER BY (id = $2) DESC, (deleted_at IS NULL) DESC, deleted_at DESC NULLS FIRST
			 LIMIT 1
			 FOR UPDATE
		),
		upd AS (
			UPDATE teams tm
			   SET name = $3,
			       slug = CASE WHEN $4::boolean THEN $5 ELSE t.slug END,
			       description = NULLIF(CASE WHEN $6::boolean THEN $7 ELSE t.description END, ''),
			       updated_at = NOW()
			  FROM target t
			 WHERE NOT $8::boolean
			   AND tm.id = t.id
			   AND tm.company_id = $1
			   AND NOT t.deleted
			   AND tm.deleted_at IS NULL
			RETURNING tm.id, tm.company_id, tm.name, tm.slug, COALESCE(tm.description, '') AS description,
			          tm.is_default, COALESCE(tm.created_by, '') AS created_by, tm.deleted_at,
			          COALESCE(tm.deleted_by, '') AS deleted_by, tm.created_at, tm.updated_at
		)
		SELECT EXISTS(SELECT 1 FROM target),
		       COALESCE((SELECT deleted FROM target), false),
		       EXISTS(SELECT 1 FROM upd),
		       COALESCE((SELECT id FROM upd), ''),
		       COALESCE((SELECT company_id FROM upd), ''),
		       COALESCE((SELECT name FROM upd), ''),
		       COALESCE((SELECT slug FROM upd), ''),
		       COALESCE((SELECT description FROM upd), ''),
		       COALESCE((SELECT is_default FROM upd), false),
		       COALESCE((SELECT created_by FROM upd), ''),
		       (SELECT deleted_at FROM upd),
		       COALESCE((SELECT deleted_by FROM upd), ''),
		       (SELECT created_at FROM upd),
		       (SELECT updated_at FROM upd)`,
		companyID, id, in.rawName, in.slugProvided, in.newSlug, in.hasDesc, in.descVal, in.invalid,
	).Scan(
		&found, &deleted, &updated,
		&t.ID, &t.CompanyID, &t.Name, &t.Slug, &t.Description,
		&t.IsDefault, &t.CreatedBy, &t.DeletedAt, &t.DeletedBy, &createdAt, &updAt,
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.ConstraintName == "teams_default_name_no_email" {
			return nil, ErrDefaultNameEmail
		}
		if isUniqueViolation(err) {
			return nil, ErrSlugTaken
		}
		return nil, err
	}
	if err := checkTeamUpdateResult(found, deleted, in.invalid, updated); err != nil {
		return nil, err
	}
	if createdAt != nil {
		t.CreatedAt = *createdAt
	}
	if updAt != nil {
		t.UpdatedAt = *updAt
	}
	return &t, nil
}

// Delete soft-deletes a non-default team in one transaction: moves all people, service accounts,
// rulebooks, and profile types to moveTo (Default if empty), then sets deleted_at.
// thread_teams rows are intentionally left untouched so the team's threads become admin-only.
func Delete(ctx context.Context, pool *pgxpool.Pool, companyID, id, moveTo, deletedBy string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return ErrNotFound
	}
	moveTo = strings.TrimSpace(moveTo)

	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	targetID, destID, err := lockTeamsForDelete(ctx, tx, companyID, id, moveTo)
	if err != nil {
		return err
	}

	// Query 2: Move all active resources and soft-delete the team in 1 atomic CTE.
	if _, err := tx.Exec(ctx, `
		WITH upd_users AS (
			UPDATE users SET team_id = $1, updated_at = NOW() WHERE company_id = $2 AND team_id = $3
		),
		upd_sa AS (
			UPDATE service_accounts SET team_id = $1, updated_at = NOW() WHERE company_id = $2 AND team_id = $3
		),
		upd_rulebooks AS (
			UPDATE rulebooks SET team_id = $1, updated_at = NOW() WHERE company_id = $2 AND team_id = $3
		),
		upd_ept AS (
			UPDATE entity_profile_type SET team_id = $1, updated_at = NOW() WHERE company_id = $2 AND team_id = $3 AND archived_at IS NULL
		)
		UPDATE teams
		   SET deleted_at = NOW(), deleted_by = NULLIF($4, ''), updated_at = NOW()
		 WHERE id = $3 AND company_id = $2`,
		destID, companyID, targetID, deletedBy,
	); err != nil {
		if isUniqueViolation(err) {
			return ErrProfileTypeConflict
		}
		return err
	}
	return tx.Commit(ctx)
}

type deleteLockState struct {
	targetID     string
	destID       string
	lockedTarget bool
	lockedDest   bool
}

func (s *deleteLockState) applyLockedRow(lid *string, isDef *bool, delAt *time.Time) error {
	if lid == nil {
		return nil
	}
	if *lid == s.targetID {
		if isDef != nil && *isDef {
			return ErrCannotDeleteDefault
		}
		if delAt != nil {
			return ErrNotFound
		}
		s.lockedTarget = true
	}
	if *lid == s.destID {
		if delAt != nil {
			return ErrInvalidMoveTarget
		}
		s.lockedDest = true
	}
	return nil
}

func (s *deleteLockState) validate(moveTo string) error {
	if s.targetID == "" || !s.lockedTarget {
		return ErrNotFound
	}
	if s.destID == "" {
		if moveTo == "" {
			return ErrNotFound
		}
		return ErrInvalidMoveTarget
	}
	if s.destID == s.targetID || !s.lockedDest {
		return ErrInvalidMoveTarget
	}
	return nil
}

// lockTeamsForDelete resolves target + destination and locks both teams in deterministic ID order FOR UPDATE.
func lockTeamsForDelete(ctx context.Context, tx pgx.Tx, companyID, id, moveTo string) (string, string, error) {
	rows, err := tx.Query(ctx, `
		WITH tgt AS (
			SELECT id
			  FROM teams
			 WHERE company_id = $1 AND (id = $2 OR slug = $2)
			 ORDER BY (id = $2) DESC, (deleted_at IS NULL) DESC, deleted_at DESC NULLS FIRST
			 LIMIT 1
		),
		dst AS (
			SELECT id
			  FROM teams
			 WHERE company_id = $1
			   AND (
			       ($3::text = '' AND is_default = true)
			       OR ($3::text <> '' AND (id = $3 OR slug = $3))
			   )
			 ORDER BY (id = $3) DESC, (deleted_at IS NULL) DESC, deleted_at DESC NULLS FIRST
			 LIMIT 1
		),
		locked AS (
			SELECT tm.id, tm.is_default, tm.deleted_at
			  FROM teams tm
			 WHERE tm.company_id = $1
			   AND tm.id IN ((SELECT id FROM tgt), (SELECT id FROM dst))
			 ORDER BY tm.id ASC
			 FOR UPDATE
		)
		SELECT COALESCE((SELECT id FROM tgt), ''),
		       COALESCE((SELECT id FROM dst), ''),
		       l.id, l.is_default, l.deleted_at
		  FROM (SELECT 1) _anchor
		  LEFT JOIN locked l ON true`,
		companyID, id, moveTo,
	)
	if err != nil {
		return "", "", err
	}
	defer rows.Close()

	var state deleteLockState
	for rows.Next() {
		var (
			lid   *string
			isDef *bool
			delAt *time.Time
		)
		if err := rows.Scan(&state.targetID, &state.destID, &lid, &isDef, &delAt); err != nil {
			return "", "", err
		}
		if err := state.applyLockedRow(lid, isDef, delAt); err != nil {
			return "", "", err
		}
	}
	if err := rows.Err(); err != nil {
		return "", "", err
	}
	if err := state.validate(moveTo); err != nil {
		return "", "", err
	}
	return state.targetID, state.destID, nil
}

// MoveUser reassigns a user to another active team inside a single serialized CTE
// so role promotions to admin and team deletes cannot race.
func MoveUser(ctx context.Context, pool *pgxpool.Pool, companyID, userID, teamIDOrSlug string) error {
	teamIDOrSlug = strings.TrimSpace(teamIDOrSlug)
	if teamIDOrSlug == "" {
		return ErrNotFound
	}
	var (
		destFound     bool
		destDeleted   bool
		isAdmin       bool
		destIsDefault bool
		updated       bool
	)
	err := pool.QueryRow(ctx, `
		WITH _lock AS (
			SELECT pg_advisory_xact_lock(hashtextextended($1, 0))
		),
		dest AS (
			SELECT id, is_default, (deleted_at IS NOT NULL) AS deleted
			  FROM teams
			 WHERE EXISTS (SELECT 1 FROM _lock)
			   AND company_id = $2
			   AND (id = $3 OR slug = $3)
			 ORDER BY (id = $3) DESC, (deleted_at IS NULL) DESC, deleted_at DESC NULLS FIRST
			 LIMIT 1
			 FOR KEY SHARE
		),
		role_chk AS (
			SELECT EXISTS(
				SELECT 1 FROM user_roles
				 WHERE EXISTS (SELECT 1 FROM _lock)
				   AND principal_id = $4 AND principal_type = 'user' AND role_name = 'admin'
			) AS is_admin
		),
		upd AS (
			UPDATE users u
			   SET team_id = d.id, updated_at = NOW()
			  FROM dest d, role_chk rc
			 WHERE u.id = $4
			   AND u.company_id = $2
			   AND NOT d.deleted
			   AND (NOT rc.is_admin OR d.is_default)
			RETURNING u.id
		)
		SELECT EXISTS(SELECT 1 FROM dest),
		       COALESCE((SELECT deleted FROM dest), false),
		       (SELECT is_admin FROM role_chk),
		       COALESCE((SELECT is_default FROM dest), false),
		       EXISTS(SELECT 1 FROM upd)`,
		companyID+":browser-users", companyID, teamIDOrSlug, userID,
	).Scan(&destFound, &destDeleted, &isAdmin, &destIsDefault, &updated)
	if err != nil {
		return err
	}
	if !destFound {
		return ErrNotFound
	}
	if destDeleted {
		return ErrTeamDeleted
	}
	if isAdmin && !destIsDefault {
		return ErrAdminMustBeDefault
	}
	if !updated {
		return ErrResourceNotFound
	}
	return nil
}

// MoveRulebook reassigns a rulebook's owning team and optionally re-points source='rulebook'
// thread_teams rows on its existing threads in a single atomic CTE.
func MoveRulebook(ctx context.Context, pool *pgxpool.Pool, companyID, name, teamIDOrSlug string, moveThreads bool) error {
	teamIDOrSlug = strings.TrimSpace(teamIDOrSlug)
	if teamIDOrSlug == "" {
		return ErrNotFound
	}
	var (
		destFound     bool
		destDeleted   bool
		rulebookFound bool
	)
	err := pool.QueryRow(ctx, `
		WITH dest AS (
			SELECT id, (deleted_at IS NOT NULL) AS deleted
			  FROM teams
			 WHERE company_id = $1 AND (id = $2 OR slug = $2)
			 ORDER BY (id = $2) DESC, (deleted_at IS NULL) DESC, deleted_at DESC NULLS FIRST
			 LIMIT 1
			 FOR KEY SHARE
		),
		cur_c AS (
			SELECT c.id, c.team_id AS old_team_id
			  FROM rulebooks c, dest d
			 WHERE NOT d.deleted
			   AND c.company_id = $1 AND c.name = $3 AND c.is_deleted = false
			 FOR UPDATE OF c
		),
		upd_c AS (
			UPDATE rulebooks c
			   SET team_id = d.id, updated_at = NOW()
			  FROM cur_c cc, dest d
			 WHERE c.id = cc.id
			RETURNING c.id
		),
		ins_tt AS (
			INSERT INTO thread_teams (thread_id, team_id, source)
			SELECT tt.thread_id, d.id, 'rulebook'
			  FROM thread_teams tt
			  JOIN threads t ON t.id = tt.thread_id
			  CROSS JOIN cur_c cc
			  CROSS JOIN dest d
			 WHERE $4::boolean
			   AND cc.old_team_id <> d.id
			   AND t.company_id = $1 AND t.rulebook_name = $3
			   AND tt.team_id = cc.old_team_id AND tt.source = 'rulebook'
			ON CONFLICT DO NOTHING
			RETURNING thread_id
		),
		del_tt AS (
			DELETE FROM thread_teams tt
			 USING threads t, cur_c cc, dest d
			 WHERE $4::boolean
			   AND cc.old_team_id <> d.id
			   AND tt.thread_id = t.id
			   AND t.company_id = $1 AND t.rulebook_name = $3
			   AND tt.team_id = cc.old_team_id AND tt.source = 'rulebook'
			RETURNING tt.thread_id
		),
		notify_all AS (
			SELECT CASE
				WHEN $4::boolean AND (EXISTS (SELECT 1 FROM ins_tt) OR EXISTS (SELECT 1 FROM del_tt))
				THEN pg_notify('thread_wait_changes', '*')
			END
		)
		SELECT EXISTS(SELECT 1 FROM dest),
		       COALESCE((SELECT deleted FROM dest), false),
		       EXISTS(SELECT 1 FROM upd_c)
		  FROM notify_all`,
		companyID, teamIDOrSlug, name, moveThreads,
	).Scan(&destFound, &destDeleted, &rulebookFound)
	if err != nil {
		return err
	}
	if !destFound {
		return ErrNotFound
	}
	if destDeleted {
		return ErrTeamDeleted
	}
	if !rulebookFound {
		return ErrResourceNotFound
	}
	return nil
}

// MoveEntityProfileType reassigns a profile type (by ID or slug) to another active team in a single SQL CTE.
func MoveEntityProfileType(ctx context.Context, pool *pgxpool.Pool, companyID, idOrSlug, teamIDOrSlug string) error {
	teamIDOrSlug = strings.TrimSpace(teamIDOrSlug)
	if teamIDOrSlug == "" {
		return ErrNotFound
	}
	var (
		destFound   bool
		destDeleted bool
		updated     bool
	)
	err := pool.QueryRow(ctx, `
		WITH dest AS (
			SELECT id, (deleted_at IS NOT NULL) AS deleted
			  FROM teams
			 WHERE company_id = $1 AND (id = $2 OR slug = $2)
			 ORDER BY (id = $2) DESC, (deleted_at IS NULL) DESC, deleted_at DESC NULLS FIRST
			 LIMIT 1
			 FOR KEY SHARE
		),
		upd AS (
			UPDATE entity_profile_type ept
			   SET team_id = d.id, updated_at = NOW()
			  FROM dest d
			 WHERE NOT d.deleted
			   AND ept.company_id = $1
			   AND (ept.id = $3 OR ept.slug = $3)
			   AND ept.archived_at IS NULL
			RETURNING ept.id
		)
		SELECT EXISTS(SELECT 1 FROM dest),
		       COALESCE((SELECT deleted FROM dest), false),
		       EXISTS(SELECT 1 FROM upd)`,
		companyID, teamIDOrSlug, idOrSlug,
	).Scan(&destFound, &destDeleted, &updated)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrProfileTypeConflict
		}
		return err
	}
	if !destFound {
		return ErrNotFound
	}
	if destDeleted {
		return ErrTeamDeleted
	}
	if !updated {
		return ErrResourceNotFound
	}
	return nil
}

// RecordThreadTeams inserts starter/joined, rulebook, and (on create) default
// fallback rows into thread_teams inside an existing transaction. If a team
// previously joined only as observer/external and later receives write-eligible
// participation, its source is upgraded in place.
func RecordThreadTeams(ctx context.Context, q Querier, companyID, threadID, principalID, source, rulebookName string, creating bool) error {
	_, err := q.Exec(ctx, `
		WITH p AS (
			SELECT CASE WHEN $2::text <> '' THEN threadify_principal_team($2::text) END AS team_id
		),
		explicit_candidates AS (
			SELECT p.team_id, $3::text AS source, 1 AS prio
			  FROM p
			 WHERE p.team_id IS NOT NULL
			UNION ALL
			SELECT c.team_id, 'rulebook'::text AS source, 2 AS prio
			  FROM rulebooks c
			 WHERE $4::boolean AND $5::text <> '' AND c.name = $5::text AND NOT c.is_deleted
			   AND c.team_id IS NOT NULL
			   AND ($6::text = '' OR c.company_id = $6::text)
		),
		all_candidates AS (
			SELECT team_id, source, prio FROM explicit_candidates
			UNION ALL
			SELECT tm.id AS team_id, 'default'::text AS source, 3 AS prio
			  FROM teams tm
			 WHERE $4::boolean
			   AND NOT EXISTS (SELECT 1 FROM explicit_candidates)
			   AND tm.is_default = true
			   AND ($6::text = '' OR tm.company_id = $6::text)
			   AND NOT EXISTS (SELECT 1 FROM thread_teams tt WHERE tt.thread_id = $1::text)
		)
		INSERT INTO thread_teams (thread_id, team_id, source)
		SELECT DISTINCT ON (team_id) $1::text, team_id, source
		  FROM all_candidates
		 ORDER BY team_id, prio
		ON CONFLICT (thread_id, team_id) DO UPDATE
		   SET source = EXCLUDED.source
		 WHERE thread_teams.source IN ('joined_observer', 'joined_external')
		   AND EXCLUDED.source NOT IN ('joined_observer', 'joined_external', 'default')`,
		threadID, principalID, source, creating, rulebookName, companyID,
	)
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
