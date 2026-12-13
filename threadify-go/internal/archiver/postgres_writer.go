package archiver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"threadify-go/shared/registry"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"

	"go.uber.org/zap"
)

var ErrThreadNotFound = errors.New("wait for thread metadata")

func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "23503"
	}
	// Fallback for wrapped errors or different drivers
	if strings.Contains(err.Error(), "23503") || strings.Contains(err.Error(), "foreign key constraint") {
		return true
	}
	return false
}

type rowBuilder struct {
	cols   int
	rows   []string
	Values []interface{}
}

func newRowBuilder(cols int) *rowBuilder {
	return &rowBuilder{cols: cols}
}

func (rb *rowBuilder) add(vals ...interface{}) {
	rb.addRaw(nil, vals...)
}

func (rb *rowBuilder) addRaw(overrides map[int]string, vals ...interface{}) {
	base := len(rb.rows) * rb.cols
	p := make([]string, rb.cols)
	for j := range p {
		if expr, ok := overrides[j]; ok {
			p[j] = fmt.Sprintf(expr, base+j+1)
		} else {
			p[j] = fmt.Sprintf("$%d", base+j+1)
		}
	}
	rb.rows = append(rb.rows, "("+strings.Join(p, ", ")+")")
	rb.Values = append(rb.Values, vals...)
}

func (rb *rowBuilder) len() int             { return len(rb.rows) }
func (rb *rowBuilder) placeholders() string { return strings.Join(rb.rows, ", ") }

func nullableStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func deterministicID(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, ":")))
	return fmt.Sprintf("%x-%x-%x-%x-%x", h[0:4], h[4:6], h[6:8], h[8:10], h[10:16])
}

var activityTopLevelKeys = map[string]bool{
	"threadId": true, "type": true, "stepId": true,
	"actor": true, "actorService": true, "hash": true,
	"prevHash": true, "status": true, "contentHash": true,
	"timestamp": true, "startedAt": true, "finishedAt": true,
	"metadata": true,
}

type PostgresWriter struct {
	db     DBExecer
	logger *zap.Logger
}

func NewPostgresWriter(db DBExecer, logger *zap.Logger) *PostgresWriter {
	return &PostgresWriter{db: db, logger: logger}
}

func (w *PostgresWriter) batchExec(ctx context.Context, op, query string, values []interface{}) error {
	if _, err := w.db.Exec(ctx, query, values...); err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	return nil
}

func partitionThreadEvents(events []StreamEvent) (insert, completion, ref []StreamEvent) {
	for _, e := range events {
		switch {
		case e.Data["action"] == "ref_added":
			ref = append(ref, e)
		case domain.ThreadStatus(e.Data["status"]).IsTerminal():
			completion = append(completion, e)
		default:
			insert = append(insert, e)
		}
	}
	return
}

func (w *PostgresWriter) WriteThreadMetadata(ctx context.Context, events []StreamEvent) ([]string, error) {
	if len(events) == 0 {
		return nil, nil
	}
	w.logger.Info("received thread metadata events", zap.Int("count", len(events)))

	insert, completion, ref := partitionThreadEvents(events)

	if err := w.writeNewThreads(ctx, insert); err != nil {
		return nil, err
	}
	profileIDs, err := w.WriteThreadRefs(ctx, ref)
	if err != nil {
		return nil, err
	}
	if err := w.batchUpdateThreadStatus(ctx, completion); err != nil {
		return nil, err
	}
	return profileIDs, nil
}

type newThreadBatch struct {
	rb                     *rowBuilder
	candidateThreadIDs     []string
	candidateCompanyIDs    []string
	candidateOwnerIDs      []string
	candidateRulebookNames []string
	tagThreadIDs           []string
	tagValues              []string
	tagCompanyIDs          []string
	skippedEmpty           int
}

func (w *PostgresWriter) writeNewThreads(ctx context.Context, events []StreamEvent) error {
	if len(events) == 0 {
		return nil
	}

	events = dedupeAndSortThreadEvents(events)
	b := w.buildNewThreadBatch(events)
	if b.rb.len() == 0 {
		w.logger.Info("wrote thread metadata", zap.Int("count", 0), zap.Int("skipped", b.skippedEmpty))
		return nil
	}

	threadsQuery := buildUpsertThreadsQuery(b.rb.placeholders())
	writtenCount, err := w.execNewThreadsBatch(ctx, threadsQuery, upsertThreadChildrenQuery, b)
	if err != nil {
		return err
	}

	skipped := b.skippedEmpty + (b.rb.len() - int(writtenCount))
	w.logger.Info("wrote thread metadata", zap.Int64("count", writtenCount), zap.Int("skipped", skipped))
	return nil
}

func dedupeAndSortThreadEvents(events []StreamEvent) []StreamEvent {
	// Keep the latest creation event per threadId so ON CONFLICT (id) DO UPDATE
	// never touches the same target row twice in a single batch (e.g., threadKey reuse).
	dedupIdx := make(map[string]int, len(events))
	deduped := make([]StreamEvent, 0, len(events))
	for _, e := range events {
		tid := e.Data["threadId"]
		if tid == "" {
			deduped = append(deduped, e)
			continue
		}
		if idx, exists := dedupIdx[tid]; exists {
			deduped[idx] = e
		} else {
			dedupIdx[tid] = len(deduped)
			deduped = append(deduped, e)
		}
	}
	sort.Slice(deduped, func(i, j int) bool {
		return deduped[i].Data["threadId"] < deduped[j].Data["threadId"]
	})
	return deduped
}

func (w *PostgresWriter) buildNewThreadBatch(events []StreamEvent) newThreadBatch {
	tsOverride := map[int]string{
		8:  "COALESCE($%d::timestamptz, NOW())",
		9:  "COALESCE($%d::timestamptz, NOW())",
		11: "$%d::timestamptz",
	}
	const cols = 12
	b := newThreadBatch{
		rb:                     newRowBuilder(cols),
		candidateThreadIDs:     make([]string, 0, len(events)),
		candidateCompanyIDs:    make([]string, 0, len(events)),
		candidateOwnerIDs:      make([]string, 0, len(events)),
		candidateRulebookNames: make([]string, 0, len(events)),
	}
	for _, e := range events {
		companyID := e.Data["companyId"]
		if companyID == "" {
			w.logger.Warn("skipping thread with empty company_id",
				zap.String("thread_id", e.Data["threadId"]),
			)
			b.skippedEmpty++
			continue
		}
		b.rb.addRaw(tsOverride,
			e.Data["threadId"],                      // 1
			companyID,                               // 2
			e.Data["rulebookId"],                    // 3
			e.Data["rulebookName"],                  // 4
			nullableRulebookVersion(e.Data),         // 5
			nullableStr(e.Data["ownerId"]),          // 6
			e.Data["error"],                         // 7
			e.Data["status"],                        // 8
			nullableStr(threadCreatedAt(e.Data)),    // 9 (created_at)
			nullableStr(threadCreatedAt(e.Data)),    // 10 (updated_at)
			e.Data["label"],                         // 11
			terminalArchivedTimestamp(e.Data),       // 12
		)
		b.candidateThreadIDs = append(b.candidateThreadIDs, e.Data["threadId"])
		b.candidateCompanyIDs = append(b.candidateCompanyIDs, companyID)
		b.candidateOwnerIDs = append(b.candidateOwnerIDs, e.Data["ownerId"])
		b.candidateRulebookNames = append(b.candidateRulebookNames, e.Data["rulebookName"])
		w.appendThreadTags(e.Data["threadId"], companyID, e.Data["tags"], &b)
	}
	return b
}

func nullableRulebookVersion(data map[string]string) interface{} {
	if cv := data["rulebookVersion"]; cv != "" && cv != "0" {
		return cv
	}
	return nil
}

func threadCreatedAt(data map[string]string) string {
	if ts := data["createdAt"]; ts != "" {
		return ts
	}
	return data["startedAt"]
}

func terminalArchivedTimestamp(data map[string]string) interface{} {
	if domain.ThreadStatus(data["status"]).IsTerminal() {
		return time.Now().UTC()
	}
	return nil
}

func (w *PostgresWriter) appendThreadTags(threadID, companyID, tagsJSON string, b *newThreadBatch) {
	if tagsJSON == "" {
		return
	}
	var tags []string
	if err := json.Unmarshal([]byte(tagsJSON), &tags); err != nil {
		w.logger.Warn("failed to parse tags JSON, skipping tags",
			zap.String("thread_id", threadID),
			zap.String("tags_json", tagsJSON),
			zap.Error(err),
		)
		return
	}
	if len(tags) == 0 {
		return
	}
	seenTags := make(map[string]struct{}, len(tags))
	dedupTags := make([]string, 0, len(tags))
	for _, tg := range tags {
		if _, dup := seenTags[tg]; !dup {
			seenTags[tg] = struct{}{}
			dedupTags = append(dedupTags, tg)
		}
	}
	sort.Strings(dedupTags)
	for _, tag := range dedupTags {
		b.tagThreadIDs = append(b.tagThreadIDs, threadID)
		b.tagValues = append(b.tagValues, tag)
		b.tagCompanyIDs = append(b.tagCompanyIDs, companyID)
	}
}

func buildUpsertThreadsQuery(placeholders string) string {
	return `
		INSERT INTO threads (
			id, company_id, rulebook_id, rulebook_name, rulebook_version,
			owner_id, error, status, created_at, updated_at, label, terminal_archived_at
		)
		SELECT
			v.id,
			v.company_id,
			NULLIF(v.rulebook_id, ''),
			NULLIF(v.rulebook_name, ''),
			v.rulebook_version::integer,
			CASE
				WHEN v.owner_id IS NOT NULL AND v.owner_id <> '' AND (
					EXISTS (SELECT 1 FROM service_accounts sa WHERE sa.id = v.owner_id)
					OR EXISTS (SELECT 1 FROM users u WHERE u.id = v.owner_id)
				) THEN v.owner_id
				ELSE NULL
			END,
			NULLIF(v.error, ''),
			v.status,
			v.created_at,
			v.updated_at,
			NULLIF(v.label, ''),
			v.terminal_archived_at::timestamptz
		FROM (VALUES ` + placeholders + `) AS v(
			id, company_id, rulebook_id, rulebook_name, rulebook_version,
			owner_id, error, status, created_at, updated_at, label, terminal_archived_at
		)
		JOIN companies comp ON comp.id = v.company_id
		ON CONFLICT (id) DO UPDATE SET
			company_id = EXCLUDED.company_id,
			rulebook_id = EXCLUDED.rulebook_id,
			rulebook_name = EXCLUDED.rulebook_name,
			rulebook_version = EXCLUDED.rulebook_version,
			owner_id = COALESCE(EXCLUDED.owner_id, threads.owner_id),
			error = EXCLUDED.error,
			status = CASE WHEN threads.status IN (` + domain.SQLThreadStatusTerminalList + `) THEN threads.status ELSE EXCLUDED.status END,
			updated_at = COALESCE(EXCLUDED.updated_at, NOW()),
			label = EXCLUDED.label,
			terminal_archived_at = CASE WHEN EXCLUDED.status IN (` + domain.SQLThreadStatusTerminalList + `)
				AND threads.status NOT IN (` + domain.SQLThreadStatusTerminalList + `) THEN NOW() ELSE threads.terminal_archived_at END
		WHERE threads.company_id IS DISTINCT FROM EXCLUDED.company_id
		   OR threads.rulebook_id IS DISTINCT FROM EXCLUDED.rulebook_id
		   OR threads.rulebook_name IS DISTINCT FROM EXCLUDED.rulebook_name
		   OR threads.rulebook_version IS DISTINCT FROM EXCLUDED.rulebook_version
		   OR (threads.owner_id IS NULL AND EXCLUDED.owner_id IS NOT NULL)
		   OR threads.error IS DISTINCT FROM EXCLUDED.error
		   OR (threads.status NOT IN (` + domain.SQLThreadStatusTerminalList + `) AND threads.status IS DISTINCT FROM EXCLUDED.status)
		   OR threads.label IS DISTINCT FROM EXCLUDED.label`
}

const upsertThreadChildrenQuery = `
		WITH input AS MATERIALIZED (
			SELECT v.thread_id,
			       v.company_id,
			       CASE WHEN v.owner_id <> '' THEN threadify_principal_team(v.owner_id) END AS owner_team_id,
			       v.rulebook_name
			  FROM unnest($1::text[], $2::text[], $3::text[], $4::text[]) AS v(thread_id, company_id, owner_id, rulebook_name)
			  JOIN threads t ON t.id = v.thread_id
		),
		explicit_candidates AS MATERIALIZED (
			SELECT i.thread_id, i.owner_team_id AS team_id, 'starter'::text AS source, 1 AS prio
			  FROM input i
			 WHERE i.owner_team_id IS NOT NULL
			UNION ALL
			SELECT i.thread_id, c.team_id, 'rulebook'::text AS source, 2 AS prio
			  FROM input i
			  JOIN rulebooks c ON c.company_id = i.company_id AND c.name = i.rulebook_name AND NOT c.is_deleted
			 WHERE i.rulebook_name <> '' AND c.team_id IS NOT NULL
		),
		all_candidates AS (
			SELECT thread_id, team_id, source, prio FROM explicit_candidates
			UNION ALL
			SELECT DISTINCT i.thread_id, tm.id AS team_id, 'default'::text AS source, 3 AS prio
			  FROM input i
			  JOIN teams tm ON tm.company_id = i.company_id AND tm.is_default = true
			 WHERE NOT EXISTS (SELECT 1 FROM explicit_candidates ec WHERE ec.thread_id = i.thread_id)
			   AND NOT EXISTS (SELECT 1 FROM thread_teams tt WHERE tt.thread_id = i.thread_id)
		),
		ins_teams AS (
			INSERT INTO thread_teams (thread_id, team_id, source)
			SELECT DISTINCT ON (thread_id, team_id) thread_id, team_id, source
			  FROM all_candidates
			 ORDER BY thread_id, team_id, prio
			ON CONFLICT (thread_id, team_id) DO UPDATE
			   SET source = EXCLUDED.source
			 WHERE thread_teams.source IN ('joined_observer', 'joined_external')
			   AND EXCLUDED.source NOT IN ('joined_observer', 'joined_external', 'default')
		)
		INSERT INTO thread_tags (thread_id, tag, company_id)
		SELECT tg.tid, tg.tag, tg.cid
		  FROM unnest($5::text[], $6::text[], $7::text[]) AS tg(tid, tag, cid)
		  JOIN threads t ON t.id = tg.tid
		ON CONFLICT (thread_id, tag) DO NOTHING`

func (w *PostgresWriter) execNewThreadsBatch(ctx context.Context, threadsQuery, childrenQuery string, b newThreadBatch) (int64, error) {
	if pool, ok := w.db.(*pgxpool.Pool); ok {
		return w.execNewThreadsPipelined(ctx, pool, threadsQuery, childrenQuery, b)
	}
	tagThreads, err := w.db.Exec(ctx, threadsQuery, b.rb.Values...)
	if err != nil {
		return 0, fmt.Errorf("batch upsert threads: %w", err)
	}
	if _, err := w.db.Exec(ctx, childrenQuery, b.candidateThreadIDs, b.candidateCompanyIDs, b.candidateOwnerIDs, b.candidateRulebookNames, b.tagThreadIDs, b.tagValues, b.tagCompanyIDs); err != nil {
		return 0, fmt.Errorf("batch upsert thread teams and tags: %w", err)
	}
	return tagThreads.RowsAffected(), nil
}

func (w *PostgresWriter) execNewThreadsPipelined(ctx context.Context, pool *pgxpool.Pool, threadsQuery, childrenQuery string, b newThreadBatch) (int64, error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return 0, fmt.Errorf("acquire writeNewThreads conn: %w", err)
	}
	defer releasePoolConnClean(conn)

	// Pipeline both autocommit statements in 1 network round-trip without wrapping them
	// in BEGIN/COMMIT so row locks from threadsQuery are released immediately before childrenQuery runs.
	batch := &pgx.Batch{}
	batch.Queue(threadsQuery, b.rb.Values...)
	batch.Queue(childrenQuery, b.candidateThreadIDs, b.candidateCompanyIDs, b.candidateOwnerIDs, b.candidateRulebookNames, b.tagThreadIDs, b.tagValues, b.tagCompanyIDs)

	br := conn.SendBatch(ctx, batch)
	tagThreads, errThreads := br.Exec()
	_, errChildren := br.Exec()
	errClose := br.Close()

	if errThreads != nil {
		w.logger.Error("batch upsert threads failed",
			zap.Int("cols", b.rb.cols),
			zap.Int("values", len(b.rb.Values)),
			zap.Int("rows", b.rb.len()),
			zap.Error(errThreads),
		)
		return 0, fmt.Errorf("batch upsert threads: %w", errThreads)
	}
	if errChildren != nil {
		return 0, fmt.Errorf("batch upsert thread teams and tags: %w", errChildren)
	}
	if errClose != nil {
		return 0, fmt.Errorf("close writeNewThreads batch: %w", errClose)
	}
	return tagThreads.RowsAffected(), nil
}

func releasePoolConnClean(conn *pgxpool.Conn) {
	if conn.Conn().PgConn().TxStatus() != 'I' {
		rbCtx, rbCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, _ = conn.Exec(rbCtx, "ROLLBACK")
		rbCancel()
	}
	conn.Release()
}

func (w *PostgresWriter) batchUpdateThreadStatus(ctx context.Context, events []StreamEvent) error {
	if len(events) == 0 {
		return nil
	}

	dedupIdx := make(map[string]int, len(events))
	deduped := make([]StreamEvent, 0, len(events))
	for _, e := range events {
		tid := e.Data["threadId"]
		if tid == "" {
			continue
		}
		if idx, ok := dedupIdx[tid]; ok {
			deduped[idx] = e
		} else {
			dedupIdx[tid] = len(deduped)
			deduped = append(deduped, e)
		}
	}
	if len(deduped) == 0 {
		return nil
	}
	sort.Slice(deduped, func(i, j int) bool {
		return deduped[i].Data["threadId"] < deduped[j].Data["threadId"]
	})

	const cols = 4
	rb := newRowBuilder(cols)
	for _, e := range deduped {
		completedAt := e.Data["completedAt"]
		if completedAt == "" {
			completedAt = e.Data["startedAt"]
		}

		rb.add(
			e.Data["threadId"],
			e.Data["status"],
			nullableStr(completedAt),
			nullableStr(e.Data["companyId"]),
		)
	}

	query := `UPDATE threads SET
		status       = v.status,
		completed_at = CASE WHEN v.status = ` + domain.SQLThreadStatusCompleted + ` THEN COALESCE(threads.completed_at, v.completed_at::timestamptz) ELSE threads.completed_at END,
		closed_at    = CASE WHEN v.status IN (` + domain.SQLThreadStatusClosedAtList + `) THEN COALESCE(threads.closed_at, v.completed_at::timestamptz) ELSE threads.closed_at END,
		updated_at   = v.completed_at::timestamptz,
		terminal_archived_at = NOW(),
		company_id   = COALESCE(v.company_id, threads.company_id)
	FROM (VALUES ` + rb.placeholders() + `) AS v(thread_id, status, completed_at, company_id)
	WHERE threads.id::text = v.thread_id
	  AND threads.status NOT IN (` + domain.SQLThreadStatusTerminalList + `)`

	if err := w.batchExec(ctx, "batch update thread status", query, rb.Values); err != nil {
		return err
	}

	w.logger.Info("updated thread statuses", zap.Int("count", rb.len()))
	return nil
}

type threadRefBatch struct {
	distinctThreadIDs []string
	distinctRefKeys   []string
	refThreads        []string
	refKeys           []string
	refVals           []string
	count             int
}

func (w *PostgresWriter) WriteThreadRefs(ctx context.Context, events []StreamEvent) ([]string, error) {
	if len(events) == 0 {
		return nil, nil
	}

	b := buildThreadRefBatch(events)
	allExist, matchedCompanies, err := w.writeThreadRefsFastPath(ctx, b)
	if err != nil {
		return nil, err
	}
	if !allExist {
		return nil, ErrThreadNotFound
	}
	if len(matchedCompanies) == 0 {
		w.logger.Info("wrote thread refs (no matching profile types)",
			zap.Int("refs", b.count),
		)
		return nil, nil
	}
	return w.writeThreadRefsWithProfiles(ctx, b, matchedCompanies)
}

func buildThreadRefBatch(events []StreamEvent) threadRefBatch {
	// Deduplicate refs by (threadID, refKey) composite key (latest value wins)
	// and collect distinct threadIDs + refKeys.
	type refKey struct {
		threadID string
		key      string
	}
	unique := make(map[refKey]StreamEvent, len(events))
	ordered := make([]refKey, 0, len(events))
	threadIDSet := make(map[string]struct{}, len(events))
	distinctThreadIDs := make([]string, 0, len(events))
	for _, e := range events {
		tid := e.Data["threadId"]
		if _, seen := threadIDSet[tid]; !seen {
			threadIDSet[tid] = struct{}{}
			distinctThreadIDs = append(distinctThreadIDs, tid)
		}
		k := refKey{tid, e.Data["refKey"]}
		if _, exists := unique[k]; !exists {
			ordered = append(ordered, k)
		}
		unique[k] = e
	}

	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].threadID != ordered[j].threadID {
			return ordered[i].threadID < ordered[j].threadID
		}
		return ordered[i].key < ordered[j].key
	})

	refKeySet := make(map[string]struct{}, len(ordered))
	b := threadRefBatch{
		distinctThreadIDs: distinctThreadIDs,
		distinctRefKeys:   make([]string, 0, len(ordered)),
		refThreads:        make([]string, 0, len(ordered)),
		refKeys:           make([]string, 0, len(ordered)),
		refVals:           make([]string, 0, len(ordered)),
		count:             len(ordered),
	}
	for _, k := range ordered {
		if _, seen := refKeySet[k.key]; !seen {
			refKeySet[k.key] = struct{}{}
			b.distinctRefKeys = append(b.distinctRefKeys, k.key)
		}
		b.refThreads = append(b.refThreads, k.threadID)
		b.refKeys = append(b.refKeys, k.key)
		b.refVals = append(b.refVals, unique[k].Data["refValue"])
	}
	return b
}

func (w *PostgresWriter) writeThreadRefsFastPath(ctx context.Context, b threadRefBatch) (bool, []string, error) {
	// Single autocommit CTE fast path: validates all distinct threads exist, checks whether
	// any active entity_profile_type matches, and upserts thread_refs in 1 round-trip when
	// no profile types match (99% of batches). If any thread is missing, 0 rows are inserted.
	fastRows, err := w.db.Query(ctx, `
		WITH found_threads AS MATERIALIZED (
			SELECT t.id,
			       COALESCE(t.company_id, '') AS company_id,
			       EXISTS (
			           SELECT 1
			             FROM entity_profile_type mt
			            WHERE mt.company_id = t.company_id
			              AND mt.archived_at IS NULL
			              AND COALESCE(mt.status, 'live') = 'live'
			              AND mt.type && $2::text[]
			       ) AS has_match
			  FROM threads t
			 WHERE t.id = ANY($1::text[])
		),
		meta AS (
			SELECT (COUNT(*) = cardinality($1::text[])) AS all_exist,
			       COALESCE(array_agg(DISTINCT company_id) FILTER (WHERE has_match AND company_id <> ''), '{}'::text[]) AS matched_companies
			  FROM found_threads
		),
		ins_fast AS (
			INSERT INTO thread_refs (thread_id, ref_key, ref_value)
			SELECT u.tid, u.rk, u.rv
			  FROM unnest($3::text[], $4::text[], $5::text[]) AS u(tid, rk, rv), meta
			 WHERE meta.all_exist AND cardinality(meta.matched_companies) = 0
			ON CONFLICT (thread_id, ref_key) DO UPDATE SET
				ref_value  = EXCLUDED.ref_value,
				updated_at = NOW()
			WHERE thread_refs.ref_value IS DISTINCT FROM EXCLUDED.ref_value
		)
		SELECT meta.all_exist, meta.matched_companies
		  FROM meta`,
		b.distinctThreadIDs, b.distinctRefKeys, b.refThreads, b.refKeys, b.refVals,
	)
	if err != nil {
		return false, nil, fmt.Errorf("write thread refs fast path: %w", err)
	}
	defer fastRows.Close()

	var (
		allExist         bool
		matchedCompanies []string
	)
	if fastRows.Next() {
		if err := fastRows.Scan(&allExist, &matchedCompanies); err != nil {
			return false, nil, fmt.Errorf("scan thread refs fast path: %w", err)
		}
	}
	if err := fastRows.Err(); err != nil {
		return false, nil, fmt.Errorf("iterate thread refs fast path: %w", err)
	}
	return allExist, matchedCompanies, nil
}

const syncThreadRefProfilesQuery = `
		WITH ins_refs AS (
			INSERT INTO thread_refs (thread_id, ref_key, ref_value)
			SELECT u.tid, u.rk, u.rv
			  FROM unnest($1::text[], $2::text[], $3::text[]) AS u(tid, rk, rv)
			ON CONFLICT (thread_id, ref_key) DO UPDATE SET
				ref_value  = EXCLUDED.ref_value,
				updated_at = NOW()
			WHERE thread_refs.ref_value IS DISTINCT FROM EXCLUDED.ref_value
		),
		matched_types AS (
			SELECT id AS type_id, company_id, team_id, type
			  FROM entity_profile_type
			 WHERE archived_at IS NULL AND COALESCE(status, 'live') = 'live'
		),
		candidates AS MATERIALIZED (
			SELECT DISTINCT ON (t.company_id, mt.type_id, v.ref_value)
				t.company_id,
				mt.type_id,
				v.ref_value::varchar,
				v.thread_id
			  FROM unnest($1::text[], $2::text[], $3::text[]) AS v(thread_id, ref_key, ref_value)
			  JOIN threads t ON t.id = v.thread_id
			  JOIN matched_types mt ON mt.company_id = t.company_id AND v.ref_key = ANY(mt.type)
			  JOIN thread_teams tt ON tt.thread_id = t.id AND tt.team_id = mt.team_id
		),
		eligible AS (
			SELECT c.*, p.id AS existing_id,
				SUM(CASE WHEN p.id IS NULL THEN 1 ELSE 0 END) OVER(PARTITION BY c.company_id ORDER BY c.type_id, c.ref_value) AS new_number
			  FROM candidates c
			  LEFT JOIN entity_profile p ON p.company_id = c.company_id AND p.entity_profile_type_id = c.type_id AND p.ref_key = c.ref_value
		),
		inserted AS (
			INSERT INTO entity_profile (
				id, company_id, entity_profile_type_id,
				name, ref_key, created_at, last_active_at
			)
			SELECT
				gen_random_uuid()::varchar,
				company_id,
				type_id,
				ref_value,
				ref_value,
				NOW(),
				NOW()
			  FROM eligible c
			 WHERE c.existing_id IS NOT NULL OR $4::bigint = -1
			    OR c.new_number <= $4::bigint - (SELECT COUNT(*) FROM entity_profile p WHERE p.company_id = c.company_id)
			ON CONFLICT (entity_profile_type_id, ref_key)
			DO UPDATE SET last_active_at = NOW()
			RETURNING id, company_id, entity_profile_type_id, ref_key
		),
		matched_pairs AS MATERIALIZED (
			SELECT i.id AS profile_id, c.thread_id
			  FROM inserted i
			  JOIN candidates c ON c.company_id = i.company_id
			                   AND c.type_id = i.entity_profile_type_id
			                   AND c.ref_value = i.ref_key
		),
		upd_threads AS (
			UPDATE threads
			   SET has_entity_refs = true
			 WHERE id IN (SELECT DISTINCT thread_id FROM matched_pairs)
		)
		SELECT DISTINCT profile_id FROM matched_pairs`

func (w *PostgresWriter) writeThreadRefsWithProfiles(ctx context.Context, b threadRefBatch, matchedCompanies []string) ([]string, error) {
	// Profile-matching path: serialize automatic profile creation under company advisory lock,
	// then upsert thread_refs + entity_profile + threads.has_entity_refs in 1 single CTE inside tx.
	tx, err := w.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin WriteThreadRefs tx: %w", err)
	}
	defer tx.Rollback(ctx)

	profileLimit, err := guardLicensedProfileCreation(ctx, tx, matchedCompanies)
	if err != nil {
		return nil, err
	}

	profileRows, err := tx.Query(ctx, syncThreadRefProfilesQuery, b.refThreads, b.refKeys, b.refVals, profileLimit)
	if err != nil {
		if isForeignKeyViolation(err) {
			return nil, ErrThreadNotFound
		}
		return nil, fmt.Errorf("auto-create entity profiles: %w", err)
	}
	profileIDs, err := scanProfileIDs(profileRows)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit WriteThreadRefs tx: %w", err)
	}

	w.logger.Info("wrote thread refs and synced profiles",
		zap.Int("refs", b.count),
		zap.Int("profiles_touched", len(profileIDs)),
	)
	return profileIDs, nil
}

func guardLicensedProfileCreation(ctx context.Context, tx pgx.Tx, matchedCompanies []string) (int64, error) {
	licensed := registry.Default()
	if licensed == nil {
		return -1, nil
	}
	snapshot, err := licensed.Snapshot()
	if err != nil {
		return 0, err
	}
	sort.Strings(matchedCompanies)
	for _, id := range matchedCompanies {
		if err := registry.GuardProfileCreation(ctx, tx, id, 0); err != nil {
			return 0, err
		}
	}
	return snapshot.Entitlements.EntityProfileLimit, nil
}

func scanProfileIDs(rows pgx.Rows) ([]string, error) {
	defer rows.Close()
	var profileIDs []string
	for rows.Next() {
		var pid string
		if err := rows.Scan(&pid); err != nil {
			return nil, fmt.Errorf("scan profile id: %w", err)
		}
		profileIDs = append(profileIDs, pid)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate profile rows: %w", err)
	}
	return profileIDs, nil
}

func (w *PostgresWriter) WriteThreadAccess(ctx context.Context, events []StreamEvent) error {
	if len(events) == 0 {
		return nil
	}

	accessKeys, lastAccess := dedupeAndSortAccessKeys(events)
	rb := w.buildThreadAccessRows(events, accessKeys, lastAccess)
	if rb.len() == 0 {
		return nil
	}

	query := fmt.Sprintf(upsertThreadAccessQueryFmt, rb.placeholders())
	written, err := w.queryThreadAccessWrittenCount(ctx, query, rb.Values)
	if err != nil {
		return err
	}
	skipped := rb.len() - written
	if written == 0 && skipped > 0 {
		return ErrThreadNotFound
	}

	w.logger.Info("wrote thread access events",
		zap.Int("success", written),
		zap.Int("skipped", skipped),
	)
	return nil
}

func dedupeAndSortAccessKeys(events []StreamEvent) ([][2]string, map[[2]string]int) {
	// Keep the last state in stream order for each (threadId, userId) pair.
	lastAccess := make(map[[2]string]int, len(events))
	accessKeys := make([][2]string, 0, len(events))
	for i, e := range events {
		k := [2]string{e.Data["threadId"], e.Data["userId"]}
		if _, exists := lastAccess[k]; !exists {
			accessKeys = append(accessKeys, k)
		}
		lastAccess[k] = i
	}
	sort.Slice(accessKeys, func(i, j int) bool {
		if accessKeys[i][0] != accessKeys[j][0] {
			return accessKeys[i][0] < accessKeys[j][0]
		}
		return accessKeys[i][1] < accessKeys[j][1]
	})
	return accessKeys, lastAccess
}

func (w *PostgresWriter) buildThreadAccessRows(events []StreamEvent, accessKeys [][2]string, lastAccess map[[2]string]int) *rowBuilder {
	const cols = 8
	accessOverrides := map[int]string{
		4: "$%d::text[]",
	}
	rb := newRowBuilder(cols)
	for _, k := range accessKeys {
		e := events[lastAccess[k]]
		permissions := w.parseAccessPermissions(e.Data["threadId"], e.Data["permissions"])
		rb.addRaw(accessOverrides,
			e.Data["threadId"],
			e.Data["userId"],
			e.Data["roles"],
			e.Data["runtime_role"],
			permissions,
			e.Data["grantedBy"],
			nullableStr(e.Data["grantedAt"]),
			e.Data["status"],
		)
	}
	return rb
}

func (w *PostgresWriter) parseAccessPermissions(threadID, permStr string) []string {
	if permStr == "" {
		return nil
	}
	var permissions []string
	if err := json.Unmarshal([]byte(permStr), &permissions); err != nil {
		w.logger.Error("failed to parse permissions JSON",
			zap.String("thread_id", threadID),
			zap.Error(err),
		)
		return []string{}
	}
	return permissions
}

const upsertThreadAccessQueryFmt = `
		WITH input(thread_id, user_id, roles, runtime_role, permissions, granted_by, granted_at, status) AS (
			VALUES %s
		),
		valid_input AS MATERIALIZED (
			SELECT i.*
			  FROM input i
			  JOIN threads t ON t.id = i.thread_id
		),
		ins_access AS (
			INSERT INTO thread_access (
				thread_id, user_id, roles, runtime_role, permissions, granted_by, granted_at, status
			)
			SELECT thread_id, user_id, roles::jsonb, runtime_role, permissions::text[], granted_by, granted_at::timestamptz, status
			  FROM valid_input
			ON CONFLICT (thread_id, user_id) DO UPDATE SET
				roles        = EXCLUDED.roles,
				runtime_role = EXCLUDED.runtime_role,
				permissions  = EXCLUDED.permissions,
				granted_by   = EXCLUDED.granted_by,
				granted_at   = EXCLUDED.granted_at,
				status       = EXCLUDED.status
			WHERE thread_access.status IS DISTINCT FROM EXCLUDED.status
			   OR thread_access.runtime_role IS DISTINCT FROM EXCLUDED.runtime_role
			   OR thread_access.roles IS DISTINCT FROM EXCLUDED.roles
			   OR thread_access.permissions IS DISTINCT FROM EXCLUDED.permissions
			RETURNING thread_id
		),
		candidates AS MATERIALIZED (
			SELECT vi.thread_id,
			       threadify_principal_team(vi.user_id) AS team_id,
			       CASE
			           WHEN vi.runtime_role = 'observer' THEN 'joined_observer'
			           WHEN vi.runtime_role = 'external' THEN 'joined_external'
			           ELSE 'joined'
			       END AS source,
			       CASE WHEN vi.runtime_role IN ('observer', 'external') THEN 2 ELSE 1 END AS prio
			  FROM valid_input vi
			 WHERE vi.status = 'active' AND vi.user_id <> ''
		),
		ins_teams AS (
			INSERT INTO thread_teams (thread_id, team_id, source)
			SELECT DISTINCT ON (thread_id, team_id) thread_id, team_id, source
			  FROM candidates
			 WHERE team_id IS NOT NULL
			 ORDER BY thread_id, team_id, prio
			ON CONFLICT (thread_id, team_id) DO UPDATE
			   SET source = EXCLUDED.source
			 WHERE thread_teams.source IN ('joined_observer', 'joined_external')
			   AND EXCLUDED.source NOT IN ('joined_observer', 'joined_external')
		)
		SELECT (SELECT COUNT(*) FROM valid_input)::int`

func (w *PostgresWriter) queryThreadAccessWrittenCount(ctx context.Context, query string, values []interface{}) (int, error) {
	rows, err := w.db.Query(ctx, query, values...)
	if err != nil {
		if isForeignKeyViolation(err) {
			return 0, ErrThreadNotFound
		}
		return 0, fmt.Errorf("write thread access: %w", err)
	}
	defer rows.Close()

	var written int
	if rows.Next() {
		if err := rows.Scan(&written); err != nil {
			return 0, fmt.Errorf("scan thread access count: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate thread access count: %w", err)
	}
	return written, nil
}

func parseIntOrZero(s string) int {
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0
	}
	return v
}

func (w *PostgresWriter) WriteThreadValidations(ctx context.Context, events []StreamEvent) error {
	if len(events) == 0 {
		return nil
	}

	sortedEvents := append([]StreamEvent(nil), events...)
	sort.SliceStable(sortedEvents, func(i, j int) bool {
		ti := firstNonEmpty(sortedEvents[i].Data["threadID"], sortedEvents[i].Data["threadId"])
		tj := firstNonEmpty(sortedEvents[j].Data["threadID"], sortedEvents[j].Data["threadId"])
		if ti != tj {
			return ti < tj
		}
		return sortedEvents[i].Data["validationID"] < sortedEvents[j].Data["validationID"]
	})
	const cols = 14
	rb := newRowBuilder(cols)
	for _, e := range sortedEvents {
		validationsJSON := strings.TrimSpace(e.Data["validations"])
		if validationsJSON == "" {
			validationsJSON = "[]"
		}
		rb.add(
			e.Data["validationID"],
			firstNonEmpty(e.Data["threadID"], e.Data["threadId"]),
			firstNonEmpty(e.Data["stepID"], e.Data["stepId"]),
			e.Data["stepName"],
			e.Data["idempotencyKey"],
			nullableStr(e.Data["timestamp"]),
			validationsJSON,
			firstNonEmpty(e.Data["overallStatus"], "passed"),
			strings.EqualFold(strings.TrimSpace(e.Data["hasCriticalViolation"]), "true"),
			parseIntOrZero(e.Data["criticalCount"]),
			parseIntOrZero(e.Data["warningCount"]),
			parseIntOrZero(e.Data["minorCount"]),
			parseIntOrZero(e.Data["infoCount"]),
			parseIntOrZero(e.Data["totalValidations"]),
		)
	}

	query := `INSERT INTO thread_validations (
		validation_id, thread_id, step_id, step_name, idempotency_key,
		timestamp, validations, overall_status, has_critical_violation,
		critical_count, warning_count, minor_count, info_count, total_validations
	) VALUES ` + rb.placeholders() + ` ON CONFLICT (validation_id) DO NOTHING`

	if err := w.batchExec(ctx, "write validation results", query, rb.Values); err != nil {
		if isForeignKeyViolation(err) {
			return ErrThreadNotFound
		}
		return err
	}

	w.logger.Info("wrote validation results", zap.Int("count", rb.len()))
	return nil
}

func nullableJSON(raw string) interface{} {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	return trimmed
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func (w *PostgresWriter) WriteThreadNotifications(ctx context.Context, events []StreamEvent) error {
	if len(events) == 0 {
		return nil
	}

	sortedEvents := sortEventsByThreadAndKey(events, "validationID")
	const cols = 14
	rb := newRowBuilder(cols)
	for _, e := range sortedEvents {
		appendThreadNotificationRows(rb, e)
	}
	if rb.len() == 0 {
		return nil
	}

	query := `INSERT INTO thread_notifications (
		notification_id, thread_id, step_id, step_name, idempotency_key,
		source, notification_type, step_status, validation_status,
		violation_type, severity, message, details, timestamp
	) VALUES ` + rb.placeholders() + ` ON CONFLICT (notification_id) DO NOTHING`

	if err := w.batchExec(ctx, "write thread notifications", query, rb.Values); err != nil {
		if isForeignKeyViolation(err) {
			return ErrThreadNotFound
		}
		return err
	}

	w.logger.Info("wrote thread notifications", zap.Int("count", rb.len()))
	return nil
}

func sortEventsByThreadAndKey(events []StreamEvent, secondaryKey string) []StreamEvent {
	sorted := append([]StreamEvent(nil), events...)
	sort.SliceStable(sorted, func(i, j int) bool {
		ti := firstNonEmpty(sorted[i].Data["threadID"], sorted[i].Data["threadId"])
		tj := firstNonEmpty(sorted[j].Data["threadID"], sorted[j].Data["threadId"])
		if ti != tj {
			return ti < tj
		}
		return sorted[i].Data[secondaryKey] < sorted[j].Data[secondaryKey]
	})
	return sorted
}

func appendThreadNotificationRows(rb *rowBuilder, e StreamEvent) {
	if appendEmbeddedNotificationItems(rb, e) {
		return
	}
	if e.Data["notificationID"] == "" && e.Data["notificationId"] == "" {
		return
	}
	rb.add(
		firstNonEmpty(e.Data["notificationID"], e.Data["notificationId"]),
		firstNonEmpty(e.Data["threadID"], e.Data["threadId"]),
		firstNonEmpty(e.Data["stepID"], e.Data["stepId"]),
		e.Data["stepName"],
		e.Data["idempotencyKey"],
		e.Data["source"],
		e.Data["notificationType"],
		e.Data["stepStatus"],
		firstNonEmpty(e.Data["validationStatus"], e.Data["status"]),
		e.Data["violationType"],
		e.Data["severity"],
		e.Data["message"],
		nullableJSON(e.Data["details"]),
		nullableStr(e.Data["timestamp"]),
	)
}

func appendEmbeddedNotificationItems(rb *rowBuilder, e StreamEvent) bool {
	rawList := strings.TrimSpace(e.Data["notifications"])
	if rawList == "" {
		return false
	}
	var items []map[string]interface{}
	if err := json.Unmarshal([]byte(rawList), &items); err != nil {
		return false
	}
	parentThreadID := firstNonEmpty(e.Data["threadId"], e.Data["threadID"])
	parentStepID := firstNonEmpty(e.Data["stepId"], e.Data["stepID"])
	parentStepName := e.Data["stepName"]
	for _, item := range items {
		m := convertToStringMap(item)
		notifID := firstNonEmpty(m["notificationId"], m["notificationID"])
		threadID := firstNonEmpty(m["threadId"], m["threadID"], parentThreadID)
		if notifID == "" || threadID == "" {
			continue
		}
		rb.add(
			notifID,
			threadID,
			firstNonEmpty(m["stepId"], m["stepID"], parentStepID),
			firstNonEmpty(m["stepName"], parentStepName),
			m["idempotencyKey"],
			firstNonEmpty(m["source"], "rule"),
			firstNonEmpty(m["notificationType"], "rule.violated"),
			m["stepStatus"],
			firstNonEmpty(m["validationStatus"], m["status"]),
			m["violationType"],
			m["severity"],
			m["message"],
			nullableJSON(m["details"]),
			nullableStr(m["timestamp"]),
		)
	}
	return true
}

func (w *PostgresWriter) WriteActivityLog(ctx context.Context, events []StreamEvent) error {
	if len(events) == 0 {
		return nil
	}

	notifications := activityNotifications(events)
	_, isLivePool := w.db.(*pgxpool.Pool)
	if !isLivePool {
		if err := w.WriteThreadNotifications(ctx, notifications); err != nil {
			return err
		}
	}

	deduped, hasHashes := w.dedupeActivityEvents(events)
	if len(deduped) == 0 {
		if isLivePool && len(notifications) > 0 {
			return w.WriteThreadNotifications(ctx, notifications)
		}
		return nil
	}
	sort.SliceStable(deduped, func(i, j int) bool {
		return deduped[i].Data["threadId"] < deduped[j].Data["threadId"]
	})

	rb, err := buildActivityLogRows(deduped)
	if err != nil {
		return err
	}

	withPrefix, allArgs := maybeBuildActivityNotificationsCTE(isLivePool, notifications, rb.Values)
	query := buildActivityLogQuery(rb, hasHashes, withPrefix)
	if err := w.execActivityLogBatch(ctx, query, allArgs); err != nil {
		return err
	}

	w.logger.Info("wrote activity log events",
		zap.Int("total", len(events)),
		zap.Int("unique", rb.len()),
	)
	return nil
}

func maybeBuildActivityNotificationsCTE(isLivePool bool, notifications []StreamEvent, baseArgs []interface{}) (string, []interface{}) {
	if !isLivePool || len(notifications) == 0 {
		return "", baseArgs
	}
	return buildActivityNotificationsCTE(notifications, baseArgs)
}

func (w *PostgresWriter) execActivityLogBatch(ctx context.Context, query string, args []interface{}) error {
	if err := w.batchExec(ctx, "write activity log", query, args); err != nil {
		if isForeignKeyViolation(err) {
			return ErrThreadNotFound
		}
		return err
	}
	return nil
}

func (w *PostgresWriter) dedupeActivityEvents(events []StreamEvent) ([]StreamEvent, bool) {
	seen := make(map[string]struct{}, len(events))
	deduped := make([]StreamEvent, 0, len(events))
	for _, e := range events {
		h := e.Data["hash"]
		if h == "" {
			w.logUnhashedActivity(e)
			deduped = append(deduped, e)
			continue
		}
		if _, dup := seen[h]; !dup {
			seen[h] = struct{}{}
			deduped = append(deduped, e)
		}
	}
	return deduped, len(seen) > 0
}

func (w *PostgresWriter) logUnhashedActivity(e StreamEvent) {
	if e.Data["type"] == "step_recorded" {
		w.logger.Warn("step activity event missing hash, including without dedup",
			zap.String("thread_id", e.Data["threadId"]),
		)
		return
	}
	w.logger.Debug("non-step activity lacks hash, including without dedup",
		zap.String("type", e.Data["type"]),
	)
}

func buildActivityLogRows(deduped []StreamEvent) (*rowBuilder, error) {
	tsOverride := map[int]string{6: "COALESCE($%d::timestamptz, NOW())"}
	const cols = 14
	rb := newRowBuilder(cols)

	for _, e := range deduped {
		payloadJSON, err := marshalActivityPayload(e.Data)
		if err != nil {
			return nil, err
		}
		rb.addRaw(tsOverride,
			e.Data["threadId"],
			e.Data["type"],
			e.Data["stepId"],
			e.Data["actor"],
			e.Data["actorService"],
			payloadJSON,
			nullableStr(e.Data["timestamp"]),
			e.Data["hash"],
			e.Data["prevHash"],
			e.Data["status"],
			e.Data["contentHash"],
			nullableStr(e.Data["startedAt"]),
			nullableStr(e.Data["finishedAt"]),
			parseActivityMetadata(e.Data["metadata"]),
		)
	}
	return rb, nil
}

func marshalActivityPayload(data map[string]string) (string, error) {
	payload := make(map[string]interface{})
	for k, v := range data {
		if !activityTopLevelKeys[k] {
			payload[k] = v
		}
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal activity payload: %w", err)
	}
	return string(payloadJSON), nil
}

func parseActivityMetadata(raw string) interface{} {
	if raw == "" {
		return nil
	}
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &m); err == nil {
		return raw
	}
	return nil
}

func buildActivityNotificationsCTE(notifications []StreamEvent, allArgs []interface{}) (string, []interface{}) {
	sortedNotifs := sortEventsByThreadAndKey(notifications, "notificationID")
	var notifPlaceholders []string
	for _, ne := range sortedNotifs {
		if ne.Data["notificationID"] == "" && ne.Data["notificationId"] == "" {
			continue
		}
		base := len(allArgs)
		notifPlaceholders = append(notifPlaceholders, fmt.Sprintf(
			"($%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d::jsonb,$%d::timestamptz)",
			base+1, base+2, base+3, base+4, base+5, base+6, base+7,
			base+8, base+9, base+10, base+11, base+12, base+13, base+14,
		))
		allArgs = append(allArgs,
			firstNonEmpty(ne.Data["notificationID"], ne.Data["notificationId"]),
			firstNonEmpty(ne.Data["threadID"], ne.Data["threadId"]),
			firstNonEmpty(ne.Data["stepID"], ne.Data["stepId"]),
			ne.Data["stepName"],
			ne.Data["idempotencyKey"],
			ne.Data["source"],
			ne.Data["notificationType"],
			ne.Data["stepStatus"],
			firstNonEmpty(ne.Data["validationStatus"], ne.Data["status"]),
			ne.Data["violationType"],
			ne.Data["severity"],
			ne.Data["message"],
			nullableJSON(ne.Data["details"]),
			nullableStr(ne.Data["timestamp"]),
		)
	}
	if len(notifPlaceholders) == 0 {
		return "", allArgs
	}
	withPrefix := `WITH ins_notif AS (
				INSERT INTO thread_notifications (
					notification_id, thread_id, step_id, step_name, idempotency_key,
					source, notification_type, step_status, validation_status,
					violation_type, severity, message, details, timestamp
				) VALUES ` + strings.Join(notifPlaceholders, ", ") + `
				ON CONFLICT (notification_id) DO NOTHING
			)
			`
	return withPrefix, allArgs
}

func buildActivityLogQuery(rb *rowBuilder, hasHashes bool, withPrefix string) string {
	if !hasHashes && withPrefix == "" {
		return `INSERT INTO thread_activities (
			thread_id, activity_type, step_id, actor, actor_service, payload,
			recorded_at, hash, prev_hash, status, content_hash, started_at, finished_at, metadata
		) VALUES ` + rb.placeholders()
	}
	return withPrefix + `INSERT INTO thread_activities (
			thread_id, activity_type, step_id, actor, actor_service, payload,
			recorded_at, hash, prev_hash, status, content_hash, started_at, finished_at, metadata
		)
		SELECT
			v.thread_id, v.activity_type, v.step_id, v.actor, v.actor_service, v.payload::jsonb,
			v.recorded_at, v.hash, v.prev_hash, v.status, v.content_hash,
			v.started_at::timestamp, v.finished_at::timestamp, v.metadata::jsonb
		FROM (VALUES ` + rb.placeholders() + `) AS v(
			thread_id, activity_type, step_id, actor, actor_service, payload,
			recorded_at, hash, prev_hash, status, content_hash, started_at, finished_at, metadata
		)
		WHERE v.hash = ''
		   OR NOT EXISTS (
			   SELECT 1 FROM thread_activities ex
			   WHERE ex.hash = v.hash
		   )`
}

func activityNotifications(events []StreamEvent) []StreamEvent {
	var notifications []StreamEvent
	for _, event := range events {
		d := event.Data
		if d["type"] != "validation_result" || d["notificationId"] == "" {
			continue
		}
		step, key, _ := strings.Cut(d["stepId"], ":")
		stepID := d["notificationStepId"]
		if stepID == "" {
			stepID = d["stepId"]
		}
		details := d["details"]
		if details == "" {
			details = "{}"
		}
		notifications = append(notifications, StreamEvent{Data: map[string]string{
			"notificationID": d["notificationId"], "threadID": d["threadId"],
			"stepID": stepID, "stepName": step, "idempotencyKey": key,
			"source": d["source"], "notificationType": d["notificationType"],
			"stepStatus": d["stepStatus"], "validationStatus": d["status"],
			"violationType": d["violationType"], "severity": d["severity"],
			"message": d["message"], "details": details, "timestamp": d["timestamp"],
		}})
	}
	return notifications
}

func (w *PostgresWriter) WriteSubSteps(ctx context.Context, subSteps []map[string]interface{}) error {
	if len(subSteps) == 0 {
		return nil
	}

	tsOverride := map[int]string{6: "COALESCE($%d::timestamptz, NOW())"}

	const cols = 7
	rb := newRowBuilder(cols)

	for _, ss := range subSteps {
		str := func(key string) string { s, _ := ss[key].(string); return s }

		payloadJSON := []byte("{}")
		if p, ok := ss["payload"].(map[string]interface{}); ok && len(p) > 0 {
			payloadJSON, _ = json.Marshal(p)
		}

		rb.addRaw(tsOverride,
			deterministicID(str("threadId"), str("stepId"), str("name")),
			str("threadId"),
			str("stepId"),
			str("name"),
			str("status"),
			string(payloadJSON),
			nullableStr(str("recordedAt")),
		)
	}

	query := `INSERT INTO step_substeps (
		id, thread_id, step_id, name, status, payload, recorded_at
	) VALUES ` + rb.placeholders() + ` ON CONFLICT (id) DO NOTHING`

	if err := w.batchExec(ctx, "write sub-steps", query, rb.Values); err != nil {
		return err
	}

	w.logger.Info("wrote sub-steps", zap.Int("count", rb.len()))
	return nil
}
