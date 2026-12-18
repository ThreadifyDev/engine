package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/teams"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/perf"
	"go.uber.org/zap"
)

// ThreadFetchOptions controls optional inline JSON relations loaded in the same SQL round-trip
// as paginated thread queries.
type ThreadFetchOptions struct {
	IncludeRefs  bool
	IncludeTeams bool
}

type threadFetchOptionsKey struct{}

// WithThreadFetchOptions attaches ThreadFetchOptions to ctx for paginated thread queries.
func WithThreadFetchOptions(ctx context.Context, opts ThreadFetchOptions) context.Context {
	return context.WithValue(ctx, threadFetchOptionsKey{}, opts)
}

func threadFetchOptionsFromContext(ctx context.Context) ThreadFetchOptions {
	if ctx == nil {
		return ThreadFetchOptions{}
	}
	opts, _ := ctx.Value(threadFetchOptionsKey{}).(ThreadFetchOptions)
	return opts
}

const threadBaseCols = `t.id, t.label, t.rulebook_id, t.rulebook_name, t.rulebook_version,
	t.owner_id, t.company_id, t.status, t.error,
	COALESCE(t.last_hash, '') AS last_hash, t.hash_event_count, t.integrity_seal,
	t.created_at, t.updated_at, t.completed_at`

// threadSelectCols is the canonical column list for full thread SELECT queries.
const threadSelectCols = `t.id, t.label, t.rulebook_id, t.rulebook_name, t.rulebook_version,
	t.owner_id, t.company_id, t.status, t.error,
	COALESCE(t.last_hash, '') AS last_hash, t.hash_event_count, t.integrity_seal,
	t.created_at, t.updated_at, t.completed_at,
	(SELECT COALESCE(array_agg(tag), '{}') FROM thread_tags WHERE thread_id = t.id) as tags`

type ThreadRepository struct {
	pool     *pgxpool.Pool
	refsRepo *ThreadRefsRepository
}

func NewThreadRepository(pool *pgxpool.Pool) *ThreadRepository {
	return &ThreadRepository{
		pool:     pool,
		refsRepo: NewThreadRefsRepository(pool),
	}
}

func scanThreadRow(row pgx.Row, thread *domain.Thread) error {
	var createdAt, updatedAt time.Time
	var completedAt *time.Time
	var rulebookID, rulebookName *string
	var rulebookVersion *int
	var ownerID sql.NullString
	var status, errorMsg, label *string
	var lastHash string
	var hashEventCount int
	var integritySeal []byte
	var tags []string

	if err := row.Scan(
		&thread.ID, &label, &rulebookID, &rulebookName, &rulebookVersion,
		&ownerID, &thread.CompanyID,
		&status, &errorMsg,
		&lastHash, &hashEventCount, &integritySeal,
		&createdAt, &updatedAt, &completedAt,
		&tags,
	); err != nil {
		return err
	}

	thread.Tags = tags
	thread.OwnerID = ownerID.String
	thread.LastHash = lastHash
	thread.HashEventCount = hashEventCount
	thread.IntegritySeal = integritySeal

	if label != nil {
		thread.Label = *label
	}

	if rulebookID != nil {
		thread.RulebookID = rulebookID
	}
	if rulebookName != nil {
		thread.RulebookName = *rulebookName
	}
	if rulebookVersion != nil {
		thread.RulebookVersion = rulebookVersion
	}
	if status != nil {
		thread.Status = domain.NormalizeThreadStatus(*status)
	} else {
		thread.Status = domain.ThreadStatusActive
	}
	if errorMsg != nil {
		thread.Error = *errorMsg
	}

	thread.StartedAt = createdAt
	thread.CompletedAt = completedAt
	thread.Refs = make(map[string]string)
	return nil
}

// threadQueryBuilder builds SELECT + COUNT query pairs with shared filter clauses.
type threadQueryBuilder struct {
	where  string
	args   []interface{}
	argIdx int
}

func newThreadQueryBuilder(initialWhere string, initialArgs ...interface{}) *threadQueryBuilder {
	return &threadQueryBuilder{
		where:  initialWhere,
		args:   initialArgs,
		argIdx: len(initialArgs) + 1,
	}
}

func (b *threadQueryBuilder) addOptionalFilter(condition string, val *string) {
	if val != nil && *val != "" {
		b.where += fmt.Sprintf(" AND "+condition, b.argIdx)
		b.args = append(b.args, *val)
		b.argIdx++
	}
}

func (b *threadQueryBuilder) addOptionalIntFilter(condition string, val *int) {
	if val != nil {
		b.where += fmt.Sprintf(" AND "+condition, b.argIdx)
		b.args = append(b.args, *val)
		b.argIdx++
	}
}

func (b *threadQueryBuilder) addOptionalTagsFilter(tags []string) {
	if len(tags) > 0 {
		b.where += fmt.Sprintf(" AND EXISTS (SELECT 1 FROM thread_tags tt WHERE tt.thread_id = t.id AND tt.tag = ANY($%d))", b.argIdx)
		b.args = append(b.args, tags)
		b.argIdx++
	}
}

func (b *threadQueryBuilder) addTeamScope(ctx context.Context) {
	if clause, args, ok := TeamScopeFromContext(ctx).ThreadClauses("t", b.argIdx); ok {
		b.where += " AND " + clause
		b.args = append(b.args, args...)
		b.argIdx += len(args)
	}
}

func (b *threadQueryBuilder) buildSelect(cols, from, orderLimit string) string {
	return "SELECT " + cols + " FROM " + from + " WHERE " + b.where + orderLimit
}

func (b *threadQueryBuilder) buildCount(from string) string {
	return "SELECT COUNT(DISTINCT t.id) FROM " + from + " WHERE " + b.where
}

func (b *threadQueryBuilder) paginatedArgs(limit, offset int) []interface{} {
	return append(b.args, limit, offset)
}

// --- Repository methods ---

func (r *ThreadRepository) Save(ctx context.Context, thread *domain.Thread) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, `
		INSERT INTO threads (
			id, label, rulebook_id, rulebook_name, rulebook_version, owner_id, company_id,
			status, created_at, updated_at, error
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		ON CONFLICT (id) DO UPDATE SET
			label            = EXCLUDED.label,
			rulebook_id      = EXCLUDED.rulebook_id,
			rulebook_name    = EXCLUDED.rulebook_name,
			rulebook_version = EXCLUDED.rulebook_version,
			status           = EXCLUDED.status,
			updated_at       = EXCLUDED.updated_at,
			error            = EXCLUDED.error`,
		thread.ID, thread.Label, thread.RulebookID, thread.RulebookName, thread.RulebookVersion,
		thread.OwnerID, thread.CompanyID,
		thread.Status, thread.StartedAt, time.Now(), thread.Error,
	)
	if err != nil {
		return fmt.Errorf("save thread: %w", err)
	}

	// Bulk write tags into the normalised thread_tags table.
	if len(thread.Tags) > 0 {
		placeholders := make([]string, 0, len(thread.Tags))
		args := make([]interface{}, 0, len(thread.Tags)*3)
		argIdx := 1
		for _, tag := range thread.Tags {
			placeholders = append(placeholders, fmt.Sprintf("($%d,$%d,$%d)", argIdx, argIdx+1, argIdx+2))
			args = append(args, thread.ID, tag, thread.CompanyID)
			argIdx += 3
		}

		query := "INSERT INTO thread_tags (thread_id, tag, company_id) VALUES " +
			strings.Join(placeholders, ", ") +
			" ON CONFLICT (thread_id, tag) DO NOTHING"

		_, err = tx.Exec(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("save thread tags: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}

func (r *ThreadRepository) Get(ctx context.Context, threadID string, opts ...domain.ThreadReadOptions) (*domain.Thread, error) {
	row := r.pool.QueryRow(ctx, `SELECT `+threadSelectCols+` FROM threads t WHERE t.id = $1`, threadID)
	var thread domain.Thread
	if err := scanThreadRow(row, &thread); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, shderrors.ErrThreadNotFound
		}
		return nil, fmt.Errorf("get thread: %w", err)
	}
	return &thread, nil
}

func (r *ThreadRepository) GetThreadsByRef(ctx context.Context, refKey, refValue string) ([]string, error) {
	return r.refsRepo.GetThreadsByRef(ctx, refKey, refValue)
}

func (r *ThreadRepository) GetThreadsByRefWithFilters(
	ctx context.Context,
	companyID string,
	refKeys []string,
	refValue string,
	status, startedAfter, startedBefore *string,
	limit, offset int,
) ([]*domain.Thread, int, error) {
	var from string
	var b *threadQueryBuilder

	like := "%" + refValue + "%"
	if len(refKeys) == 0 {
		from = "threads t JOIN thread_refs tr ON t.id = tr.thread_id"
		b = newThreadQueryBuilder("t.company_id = $1 AND tr.ref_value ILIKE $2", companyID, like)
	} else if len(refKeys) == 1 {
		from = "threads t JOIN thread_refs tr ON t.id = tr.thread_id"
		b = newThreadQueryBuilder("t.company_id = $1 AND tr.ref_key = $2 AND tr.ref_value ILIKE $3", companyID, refKeys[0], like)
	} else {
		from = "threads t JOIN thread_refs tr ON t.id = tr.thread_id"
		b = newThreadQueryBuilder("t.company_id = $1 AND tr.ref_key = ANY($2) AND tr.ref_value ILIKE $3", companyID, refKeys, like)
	}

	b.addTeamScope(ctx)
	b.addOptionalFilter("t.status = $%d", status)
	b.addOptionalFilter("t.created_at >= $%d", startedAfter)
	b.addOptionalFilter("t.created_at <= $%d", startedBefore)

	fetchOpts := threadFetchOptionsFromContext(ctx)
	refsSelect, teamsSelect := buildInlineThreadRelationSelects("t.id", fetchOpts)

	query := fmt.Sprintf(`
		WITH matched AS (
			SELECT DISTINCT t.id, t.created_at
			FROM %s
			WHERE %s
		),
		page_ids AS (
			SELECT m.id, m.created_at, COUNT(*) OVER() AS total_count
			FROM matched m
			ORDER BY m.created_at DESC
			LIMIT $%d OFFSET $%d
		)
		SELECT %s,
		       p.total_count,
		       %s,
		       %s
		FROM page_ids p
		JOIN threads t ON t.id = p.id
		ORDER BY p.created_at DESC`,
		from, b.where, b.argIdx, b.argIdx+1, threadSelectCols, refsSelect, teamsSelect,
	)

	rows, err := r.pool.Query(ctx, query, b.paginatedArgs(limit, offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("query threads by ref: %w", err)
	}
	defer rows.Close()

	threads, totalCount, err := scanPaginatedThreadRows(rows, fetchOpts)
	if err != nil {
		return nil, 0, err
	}
	if len(threads) == 0 && offset > 0 {
		if err := r.pool.QueryRow(ctx, b.buildCount(from), b.args...).Scan(&totalCount); err != nil {
			return nil, 0, fmt.Errorf("count threads by ref: %w", err)
		}
	}
	return threads, totalCount, nil
}

func (r *ThreadRepository) QueryThreads(
	ctx context.Context,
	companyID string,
	actor, rulebookName *string,
	rulebookVersion *int,
	status *string,
	tags []string,
	startedAfter, startedBefore, completedAfter, completedBefore *string,
	limit, offset int,
) ([]*domain.Thread, error) {
	repoStart := perf.Now()
	defer func() {
		perf.LogStructured("QueryThreads.total", zap.Duration("duration", perf.Since(repoStart)))
	}()

	from := "threads t"
	if actor != nil && *actor != "" {
		from += " LEFT JOIN thread_activities ta ON t.id = ta.thread_id"
	}

	b := newThreadQueryBuilder("t.company_id = $1", companyID)
	b.addTeamScope(ctx)
	if actor != nil && *actor != "" {
		b.where += fmt.Sprintf(" AND (ta.actor = $%d OR ta.actor_service = $%d)", b.argIdx, b.argIdx)
		b.args = append(b.args, *actor)
		b.argIdx++
	}
	b.addOptionalFilter("t.rulebook_name = $%d", rulebookName)
	b.addOptionalIntFilter("t.rulebook_version = $%d", rulebookVersion)
	b.addOptionalFilter("t.status = $%d", status)
	b.addOptionalTagsFilter(tags)
	b.addOptionalFilter("t.created_at >= $%d", startedAfter)
	b.addOptionalFilter("t.created_at <= $%d", startedBefore)
	b.addOptionalFilter("t.completed_at >= $%d", completedAfter)
	b.addOptionalFilter("t.completed_at <= $%d", completedBefore)

	orderLimit := fmt.Sprintf(" ORDER BY t.created_at DESC LIMIT $%d OFFSET $%d", b.argIdx, b.argIdx+1)
	rows, err := r.pool.Query(ctx, b.buildSelect("DISTINCT "+threadSelectCols, from, orderLimit), b.paginatedArgs(limit, offset)...)
	if err != nil {
		return nil, fmt.Errorf("query threads: %w", err)
	}
	defer rows.Close()
	return scanThreadRows(rows)
}

// ThreadFilter defines the shared filter criteria for listing and deleting threads.
type ThreadFilter struct {
	Actor           *string
	RulebookName    *string
	RulebookVersion *int
	Status          *string
	Tags            []string
	Refs            map[string]string
	RefKey          *string
	RefValue        *string
	StartedAfter    *string
	StartedBefore   *string
	CompletedAfter  *string
	CompletedBefore *string
}

// DeleteTarget identifies a thread row locked for deletion.
type DeleteTarget struct {
	ID     string
	Status string
}

func (b *threadQueryBuilder) applyThreadFilter(f ThreadFilter) {
	if f.Actor != nil && *f.Actor != "" {
		// Filter by owner_id since actor column doesn't exist in threads table
		b.addOptionalFilter("t.owner_id = $%d", f.Actor)
	}
	if f.RulebookName != nil && *f.RulebookName != "" {
		b.addOptionalFilter("t.rulebook_name = $%d", f.RulebookName)
		b.addOptionalIntFilter("t.rulebook_version = $%d", f.RulebookVersion)
	}
	b.addOptionalFilter("t.status = $%d", f.Status)
	b.addOptionalTagsFilter(f.Tags)
	b.addExactRefsFilter(f.Refs)
	b.addRefValueSearchFilter(f.RefKey, f.RefValue)
	b.addOptionalFilter("t.created_at >= $%d", f.StartedAfter)
	b.addOptionalFilter("t.created_at <= $%d", f.StartedBefore)
	b.addOptionalFilter("t.completed_at >= $%d", f.CompletedAfter)
	b.addOptionalFilter("t.completed_at <= $%d", f.CompletedBefore)
}

func (b *threadQueryBuilder) addExactRefsFilter(refs map[string]string) {
	if len(refs) == 0 {
		return
	}
	keys := make([]string, 0, len(refs))
	for k := range refs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b.where += fmt.Sprintf(" AND EXISTS (SELECT 1 FROM thread_refs tr WHERE tr.thread_id = t.id AND tr.ref_key = $%d AND tr.ref_value = $%d)", b.argIdx, b.argIdx+1)
		b.args = append(b.args, k, refs[k])
		b.argIdx += 2
	}
}

func (b *threadQueryBuilder) addRefValueSearchFilter(refKey, refValue *string) {
	if refValue == nil || strings.TrimSpace(*refValue) == "" {
		return
	}
	like := "%" + strings.TrimSpace(*refValue) + "%"
	if refKey != nil && strings.TrimSpace(*refKey) != "" {
		b.where += fmt.Sprintf(" AND EXISTS (SELECT 1 FROM thread_refs tr WHERE tr.thread_id = t.id AND tr.ref_key = $%d AND tr.ref_value ILIKE $%d)", b.argIdx, b.argIdx+1)
		b.args = append(b.args, strings.TrimSpace(*refKey), like)
		b.argIdx += 2
		return
	}
	b.where += fmt.Sprintf(" AND EXISTS (SELECT 1 FROM thread_refs tr WHERE tr.thread_id = t.id AND tr.ref_value ILIKE $%d)", b.argIdx)
	b.args = append(b.args, like)
	b.argIdx++
}

func (r *ThreadRepository) QueryThreadsWithAccess(
	ctx context.Context,
	companyID, userID string,
	actor, rulebookName *string,
	rulebookVersion *int,
	status *string,
	tags []string,
	startedAfter, startedBefore, completedAfter, completedBefore *string,
	limit, offset int,
) ([]*domain.Thread, int, error) {
	return r.QueryThreadsWithFilter(ctx, companyID, ThreadFilter{
		Actor:           actor,
		RulebookName:    rulebookName,
		RulebookVersion: rulebookVersion,
		Status:          status,
		Tags:            tags,
		StartedAfter:    startedAfter,
		StartedBefore:   startedBefore,
		CompletedAfter:  completedAfter,
		CompletedBefore: completedBefore,
	}, limit, offset)
}

// QueryThreadsWithFilter queries threads using the canonical ThreadFilter shared with bulk delete.
func (r *ThreadRepository) QueryThreadsWithFilter(
	ctx context.Context,
	companyID string,
	filter ThreadFilter,
	limit, offset int,
) ([]*domain.Thread, int, error) {
	repoStart := perf.Now()
	defer func() {
		perf.LogStructured("QueryThreadsWithAccess.total", zap.Duration("duration", perf.Since(repoStart)))
	}()

	from := "threads t"
	b := newThreadQueryBuilder("t.company_id = $1", companyID)
	b.addTeamScope(ctx)
	b.applyThreadFilter(filter)

	fetchOpts := threadFetchOptionsFromContext(ctx)
	refsSelect, teamsSelect := buildInlineThreadRelationSelects("p.id", fetchOpts)

	query := fmt.Sprintf(`
		WITH page AS (
			SELECT %s, COUNT(*) OVER() AS total_count
			FROM %s
			WHERE %s
			ORDER BY t.created_at DESC
			LIMIT $%d OFFSET $%d
		)
		SELECT p.id, p.label, p.rulebook_id, p.rulebook_name, p.rulebook_version,
		       p.owner_id, p.company_id, p.status, p.error,
		       p.last_hash, p.hash_event_count, p.integrity_seal,
		       p.created_at, p.updated_at, p.completed_at,
		       (SELECT COALESCE(array_agg(tag), '{}') FROM thread_tags WHERE thread_id = p.id) AS tags,
		       p.total_count,
		       %s,
		       %s
		FROM page p
		ORDER BY p.created_at DESC`,
		threadBaseCols, from, b.where, b.argIdx, b.argIdx+1, refsSelect, teamsSelect,
	)

	execStart := perf.Now()
	rows, err := r.pool.Query(ctx, query, b.paginatedArgs(limit, offset)...)
	perf.LogStructured("QueryThreadsWithAccess.exec", zap.Duration("duration", perf.Since(execStart)))
	if err != nil {
		return nil, 0, fmt.Errorf("query threads with access: %w", err)
	}
	defer rows.Close()

	threads, totalCount, err := scanPaginatedThreadRows(rows, fetchOpts)
	if err != nil {
		return nil, 0, err
	}
	if len(threads) == 0 && offset > 0 {
		if err := r.pool.QueryRow(ctx, b.buildCount(from), b.args...).Scan(&totalCount); err != nil {
			return nil, 0, fmt.Errorf("count threads: %w", err)
		}
	}
	return threads, totalCount, nil
}

func buildDeleteScope(ctx context.Context, companyID string, ids []string, filter *ThreadFilter) *threadQueryBuilder {
	b := newThreadQueryBuilder("t.company_id = $1", companyID)
	b.addTeamScope(ctx)
	if len(ids) > 0 {
		b.where += fmt.Sprintf(" AND t.id = ANY($%d::text[])", b.argIdx)
		b.args = append(b.args, ids)
		b.argIdx++
	}
	if filter != nil {
		b.applyThreadFilter(*filter)
	}
	return b
}

// CountThreadsForDelete returns total matched threads and how many of them are currently open (non-terminal).
func (r *ThreadRepository) CountThreadsForDelete(ctx context.Context, companyID string, ids []string, filter *ThreadFilter) (matched int, running int, err error) {
	b := buildDeleteScope(ctx, companyID, ids, filter)
	query := "SELECT COUNT(*), COUNT(*) FILTER (WHERE COALESCE(t.status, " + domain.SQLThreadStatusActive + ") NOT IN (" + domain.SQLThreadStatusTerminalList + ")) FROM threads t WHERE " + b.where
	if err := r.pool.QueryRow(ctx, query, b.args...).Scan(&matched, &running); err != nil {
		return 0, 0, fmt.Errorf("count threads for delete: %w", err)
	}
	return matched, running, nil
}

// SelectThreadsForDeleteTx locks up to limit threads matching ids or filter with FOR UPDATE SKIP LOCKED.
func (r *ThreadRepository) SelectThreadsForDeleteTx(
	ctx context.Context,
	tx pgx.Tx,
	companyID string,
	ids []string,
	filter *ThreadFilter,
	includeRunning bool,
	limit int,
) ([]DeleteTarget, error) {
	b := buildDeleteScope(ctx, companyID, ids, filter)
	if !includeRunning {
		b.where += " AND t.status IN (" + domain.SQLThreadStatusTerminalList + ")"
	}
	query := fmt.Sprintf(
		"SELECT t.id, COALESCE(t.status, %s) FROM threads t WHERE %s ORDER BY t.created_at, t.id LIMIT $%d FOR UPDATE SKIP LOCKED",
		domain.SQLThreadStatusActive, b.where, b.argIdx,
	)
	args := append(b.args, limit)
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("select threads for delete: %w", err)
	}
	defer rows.Close()
	var targets []DeleteTarget
	for rows.Next() {
		var tgt DeleteTarget
		if err := rows.Scan(&tgt.ID, &tgt.Status); err != nil {
			return nil, err
		}
		targets = append(targets, tgt)
	}
	return targets, rows.Err()
}

func (r *ThreadRepository) Delete(ctx context.Context, threadID string) error {
	if _, err := r.pool.Exec(ctx, `DELETE FROM threads WHERE id = $1`, threadID); err != nil {
		return fmt.Errorf("delete thread: %w", err)
	}
	return nil
}

func (r *ThreadRepository) Count(ctx context.Context, ownerID string) (int, error) {
	var count int
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM threads WHERE owner_id = $1`, ownerID).Scan(&count); err != nil {
		return 0, fmt.Errorf("count threads: %w", err)
	}
	return count, nil
}

func (r *ThreadRepository) UpdateThreadStatus(ctx context.Context, threadID string, status domain.ThreadStatus, timestamp time.Time) error {
	var currentStatusRaw string
	var updated bool
	err := r.pool.QueryRow(ctx, `
		WITH cur AS (
			SELECT id, COALESCE(status, `+domain.SQLThreadStatusActive+`) AS status
			FROM threads
			WHERE id = $5
			FOR NO KEY UPDATE
		),
		upd AS (
			UPDATE threads t SET
				status       = $1,
				closed_at    = CASE WHEN $3 THEN COALESCE(t.closed_at, $2) ELSE t.closed_at END,
				completed_at = CASE WHEN $4 THEN COALESCE(t.completed_at, $2) ELSE t.completed_at END,
				updated_at   = $2
			FROM cur
			WHERE t.id = cur.id
			  AND cur.status NOT IN (`+domain.SQLThreadStatusTerminalList+`)
			RETURNING t.id
		)
		SELECT cur.status, (upd.id IS NOT NULL)
		FROM cur
		LEFT JOIN upd ON true`,
		status.String(), timestamp, status.RecordsClosedAt(), status == domain.ThreadStatusCompleted, threadID,
	).Scan(&currentStatusRaw, &updated)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return shderrors.ErrThreadNotFound
		}
		return fmt.Errorf("update thread status: %w", err)
	}

	currentStatus := domain.NormalizeThreadStatus(currentStatusRaw)
	switch {
	case currentStatus == domain.ThreadStatusCompleted && status == domain.ThreadStatusCompleted:
		return nil // idempotent
	case currentStatus == domain.ThreadStatusClosed:
		return fmt.Errorf("thread already closed")
	case currentStatus.IsTerminal():
		return fmt.Errorf("thread already %s, cannot change to %s", currentStatus, status)
	}
	return nil
}

func (r *ThreadRepository) GetCompletedSteps(ctx context.Context, threadID string) ([]domain.StepWithTimestamp, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT step_name, last_updated_at
		FROM thread_step_states
		WHERE thread_id=$1 AND NOT validation_pending AND status IN ('success', 'completed')
		ORDER BY last_updated_at ASC`,
		threadID,
	)
	if err != nil {
		return nil, fmt.Errorf("query completed steps: %w", err)
	}
	defer rows.Close()

	var steps []domain.StepWithTimestamp
	for rows.Next() {
		var step domain.StepWithTimestamp
		if err := rows.Scan(&step.StepName, &step.CompletedAt); err != nil {
			continue
		}
		steps = append(steps, step)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate completed steps: %w", err)
	}
	return steps, nil
}

func (r *ThreadRepository) GetThreadWithPermissionCheck(ctx context.Context, threadID, companyID string) (*domain.Thread, error) {
	query := `
		SELECT ` + threadSelectCols + `
		FROM threads t
		WHERE t.id=$1 AND t.company_id=$2`
	args := []interface{}{threadID, companyID}
	if clause, scopeArgs, ok := TeamScopeFromContext(ctx).ThreadClauses("t", 3); ok {
		query += " AND " + clause
		args = append(args, scopeArgs...)
	}
	query += `
		LIMIT 1`

	var thread domain.Thread
	err := scanThreadRow(r.pool.QueryRow(ctx, query, args...), &thread)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, shderrors.ErrAccessDenied
		}
		return nil, fmt.Errorf("get thread with permission check: %w", err)
	}
	return &thread, nil
}

func (r *ThreadRepository) GetThreadChainWithPermissionCheck(ctx context.Context, rootID, companyID string, maxDepth *int) ([]*domain.Thread, error) {
	depth := 10
	if maxDepth != nil && *maxDepth > 0 {
		depth = *maxDepth
	}

	args := []interface{}{rootID, companyID, depth}
	teamPred := ""
	if clause, arg, ok := TeamScopeFromContext(ctx).ThreadClause("t", 4); ok {
		teamPred = " AND " + clause
		args = append(args, arg)
	}

	rows, err := r.pool.Query(ctx, `
		WITH RECURSIVE thread_chain AS (
			SELECT t.id, t.label, t.rulebook_id, t.rulebook_name, t.rulebook_version,
			       t.owner_id, t.company_id, t.status, t.error,
			       COALESCE(t.last_hash, '') AS last_hash, t.hash_event_count, t.integrity_seal,
			       t.created_at, t.updated_at, t.completed_at, 1 AS depth
			FROM threads t
			WHERE t.id=$1 AND t.company_id=$2`+teamPred+`
			
			UNION ALL
			
			SELECT t.id, t.label, t.rulebook_id, t.rulebook_name, t.rulebook_version,
			       t.owner_id, t.company_id, t.status, t.error,
			       COALESCE(t.last_hash, '') AS last_hash, t.hash_event_count, t.integrity_seal,
			       t.created_at, t.updated_at, t.completed_at, tc.depth+1
			FROM threads t
			INNER JOIN thread_refs tr ON t.id = tr.ref_value
			INNER JOIN thread_chain tc ON tr.thread_id = tc.id
			WHERE tr.ref_key LIKE 'linkedThread:%'
			  AND tc.depth < $3
			  AND t.company_id = $2`+teamPred+`
		)
		SELECT tc.id, tc.label, tc.rulebook_id, tc.rulebook_name, tc.rulebook_version,
		       tc.owner_id, tc.company_id, tc.status, tc.error,
		       tc.last_hash, tc.hash_event_count, tc.integrity_seal,
		       tc.created_at, tc.updated_at, tc.completed_at,
		       (SELECT COALESCE(array_agg(tag), '{}') FROM thread_tags WHERE thread_id = tc.id) as tags
		FROM thread_chain tc ORDER BY tc.depth ASC`,
		args...,
	)
	if err != nil {
		return nil, fmt.Errorf("query thread chain: %w", err)
	}
	defer rows.Close()
	return scanThreadRows(rows)
}

func (r *ThreadRepository) GetPool() *pgxpool.Pool {
	return r.pool
}

// --- row scanning helpers ---

// rowScanner is satisfied by both pgx.Rows (in a loop) and pgx.Row.
type rowScanner interface {
	Scan(dest ...interface{}) error
}

func buildInlineThreadRelationSelects(idCol string, opts ThreadFetchOptions) (refsSelect, teamsSelect string) {
	refsSelect = "NULL::jsonb AS refs_json"
	if opts.IncludeRefs {
		refsSelect = fmt.Sprintf(`(SELECT COALESCE(jsonb_object_agg(tr.ref_key, tr.ref_value), '{}'::jsonb) FROM thread_refs tr WHERE tr.thread_id = %s) AS refs_json`, idCol)
	}
	teamsSelect = "NULL::jsonb AS teams_json"
	if opts.IncludeTeams {
		teamsSelect = fmt.Sprintf(`(
			SELECT COALESCE(
				jsonb_agg(
					jsonb_build_object(
						'id', tm.id,
						'name', tm.name,
						'slug', tm.slug,
						'isDefault', tm.is_default,
						'deleted', (tm.deleted_at IS NOT NULL)
					) ORDER BY tm.is_default DESC, tt.added_at ASC
				),
				'[]'::jsonb
			)
			FROM thread_teams tt
			JOIN teams tm ON tm.id = tt.team_id
			WHERE tt.thread_id = %s
		) AS teams_json`, idCol)
	}
	return refsSelect, teamsSelect
}

func scanPaginatedThreadRows(rows pgx.Rows, opts ThreadFetchOptions) ([]*domain.Thread, int, error) {
	var threads []*domain.Thread
	var totalCount int
	for rows.Next() {
		thread, rowTotal, err := scanPaginatedThreadRow(rows, opts)
		if err != nil {
			return nil, 0, err
		}
		totalCount = rowTotal
		threads = append(threads, thread)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate threads: %w", err)
	}
	return threads, totalCount, nil
}

func scanPaginatedThreadRow(rows pgx.Rows, opts ThreadFetchOptions) (*domain.Thread, int, error) {
	var thread domain.Thread
	var createdAt, updatedAt time.Time
	var completedAt *time.Time
	var rulebookID, rulebookName *string
	var rulebookVersion *int
	var ownerID sql.NullString
	var status, errorMsg, label *string
	var lastHash string
	var hashEventCount int
	var integritySeal []byte
	var tags []string
	var rowTotal int
	var refsRaw, teamsRaw []byte

	if err := rows.Scan(
		&thread.ID, &label, &rulebookID, &rulebookName, &rulebookVersion,
		&ownerID, &thread.CompanyID,
		&status, &errorMsg,
		&lastHash, &hashEventCount, &integritySeal,
		&createdAt, &updatedAt, &completedAt,
		&tags,
		&rowTotal,
		&refsRaw,
		&teamsRaw,
	); err != nil {
		return nil, 0, fmt.Errorf("scan thread: %w", err)
	}

	thread.Tags = tags
	thread.OwnerID = ownerID.String
	thread.LastHash = lastHash
	thread.HashEventCount = hashEventCount
	thread.IntegritySeal = integritySeal
	thread.StartedAt = createdAt
	thread.CompletedAt = completedAt
	applyNullableThreadFields(&thread, label, rulebookID, rulebookName, rulebookVersion, status, errorMsg)
	populateThreadRefsAndTeams(&thread, refsRaw, teamsRaw, opts)
	return &thread, rowTotal, nil
}

func applyNullableThreadFields(
	thread *domain.Thread,
	label, rulebookID, rulebookName *string,
	rulebookVersion *int,
	status, errorMsg *string,
) {
	if label != nil {
		thread.Label = *label
	}
	if rulebookID != nil {
		thread.RulebookID = rulebookID
	}
	if rulebookName != nil {
		thread.RulebookName = *rulebookName
	}
	if rulebookVersion != nil {
		thread.RulebookVersion = rulebookVersion
	}
	if status != nil {
		thread.Status = domain.NormalizeThreadStatus(*status)
	} else {
		thread.Status = domain.ThreadStatusActive
	}
	if errorMsg != nil {
		thread.Error = *errorMsg
	}
}

func populateThreadRefsAndTeams(thread *domain.Thread, refsRaw, teamsRaw []byte, opts ThreadFetchOptions) {
	thread.Refs = make(map[string]string)
	if opts.IncludeRefs {
		if len(refsRaw) > 0 {
			_ = json.Unmarshal(refsRaw, &thread.Refs)
		}
		thread.RefsLoaded = true
	}
	if opts.IncludeTeams {
		thread.Teams = []teams.TeamRef{}
		if len(teamsRaw) > 0 {
			_ = json.Unmarshal(teamsRaw, &thread.Teams)
		}
		thread.TeamsLoaded = true
	}
}

func scanThreadRows(rows pgx.Rows) ([]*domain.Thread, error) {
	var threads []*domain.Thread
	for rows.Next() {
		var t domain.Thread
		if err := scanThreadRow(rows, &t); err != nil {
			return nil, fmt.Errorf("scan thread: %w", err)
		}
		threads = append(threads, &t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate threads: %w", err)
	}
	return threads, nil
}
