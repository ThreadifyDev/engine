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

	"github.com/jackc/pgx/v5/pgconn"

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

func (w *PostgresWriter) queryExistingIDs(ctx context.Context, table, column string, ids []string) (map[string]bool, error) {
	if len(ids) == 0 {
		return map[string]bool{}, nil
	}
	rows, err := w.db.Query(ctx,
		fmt.Sprintf(`SELECT %s FROM %s WHERE %s = ANY($1::text[])`, column, table, column),
		ids,
	)
	if err != nil {
		return nil, fmt.Errorf("query existing %s.%s: %w", table, column, err)
	}
	defer rows.Close()

	existing := make(map[string]bool, len(ids))
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan %s.%s: %w", table, column, err)
		}
		existing[id] = true
	}
	return existing, rows.Err()
}

func partitionThreadEvents(events []StreamEvent) (insert, completion, ref []StreamEvent) {
	otelInitial := make(map[string]StreamEvent)
	for _, e := range events {
		switch {
		case e.Data["action"] == "otel_completed":
			// The trace may finish before the asynchronous creation snapshot arrives.
			// Upsert its original metadata before applying the terminal state.
			initial := e
			initial.Data = make(map[string]string, len(e.Data))
			for key, value := range e.Data {
				initial.Data[key] = value
			}
			initial.Data["status"] = "active"
			otelInitial[e.Data["threadId"]] = initial
			completion = append(completion, e)
		case e.Data["action"] == "ref_added":
			ref = append(ref, e)
		case e.Data["status"] == "completed" || e.Data["status"] == "cancelled":
			completion = append(completion, e)
		default:
			insert = append(insert, e)
		}
	}
	for _, event := range insert {
		delete(otelInitial, event.Data["threadId"])
	}
	for _, event := range otelInitial {
		insert = append(insert, event)
	}
	return
}

func isTerminalStatus(status string) bool {
	switch status {
	case "completed", "cancelled", "closed", "failed":
		return true
	default:
		return false
	}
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

func (w *PostgresWriter) writeNewThreads(ctx context.Context, events []StreamEvent) error {
	if len(events) == 0 {
		return nil
	}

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
	events = deduped

	companyIDs := make([]string, 0, len(events))
	ownerIDs := make([]string, 0, len(events))
	for _, e := range events {
		if id := e.Data["companyId"]; id != "" {
			companyIDs = append(companyIDs, id)
		}
		if id := e.Data["ownerId"]; id != "" {
			ownerIDs = append(ownerIDs, id)
		}
	}

	validCompanies, err := w.queryExistingIDs(ctx, "companies", "id", companyIDs)
	if err != nil {
		return err
	}
	validOwners, err := w.queryExistingIDs(ctx, "service_accounts", "id", ownerIDs)
	if err != nil {
		return err
	}
	missingOwners := make([]string, 0, len(ownerIDs))
	for _, id := range ownerIDs {
		if !validOwners[id] {
			missingOwners = append(missingOwners, id)
		}
	}
	if len(missingOwners) > 0 {
		validUsers, err := w.queryExistingIDs(ctx, "users", "id", missingOwners)
		if err != nil {
			return err
		}
		for id := range validUsers {
			validOwners[id] = true
		}
	}

	tsOverride := map[int]string{
		8: "COALESCE($%d::timestamptz, NOW())",
		9: "COALESCE($%d::timestamptz, NOW())",
	}

	const cols = 12
	rb := newRowBuilder(cols)
	writtenThreadIDs := make([]string, 0, len(events))
	writtenCompanyIDs := make([]string, 0, len(events))
	writtenOwnerIDs := make([]string, 0, len(events))
	writtenContractNames := make([]string, 0, len(events))
	var skipped int

	for _, e := range events {
		companyID := e.Data["companyId"]
		if companyID == "" || !validCompanies[companyID] {
			w.logger.Warn("skipping thread with invalid company_id",
				zap.String("thread_id", e.Data["threadId"]),
				zap.String("company_id", companyID),
			)
			skipped++
			continue
		}

		var ownerID interface{}
		var validOwnerID string
		if id := e.Data["ownerId"]; id != "" && validOwners[id] {
			ownerID = id
			validOwnerID = id
		}

		var contractVersion interface{}
		if cv := e.Data["contractVersion"]; cv != "" && cv != "0" {
			contractVersion = cv
		}

		ts := e.Data["createdAt"]
		if ts == "" {
			ts = e.Data["startedAt"]
		}
		var terminalArchivedAt interface{}
		if isTerminalStatus(e.Data["status"]) {
			terminalArchivedAt = time.Now().UTC()
		}

		rb.addRaw(tsOverride,
			e.Data["threadId"],     // 1
			companyID,              // 2
			e.Data["contractId"],   // 3
			e.Data["contractName"], // 4
			contractVersion,        // 5
			ownerID,                // 6
			e.Data["error"],        // 7
			e.Data["status"],       // 8
			nullableStr(ts),        // 9 (created_at)
			nullableStr(ts),        // 10 (updated_at)
			e.Data["label"],        // 11
			terminalArchivedAt,     // 12
		)
		writtenThreadIDs = append(writtenThreadIDs, e.Data["threadId"])
		writtenCompanyIDs = append(writtenCompanyIDs, companyID)
		writtenOwnerIDs = append(writtenOwnerIDs, validOwnerID)
		writtenContractNames = append(writtenContractNames, e.Data["contractName"])
	}

	if rb.len() == 0 {
		w.logger.Info("wrote thread metadata", zap.Int("count", 0), zap.Int("skipped", skipped))
		return nil
	}

	tx, err := w.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin writeNewThreads tx: %w", err)
	}
	defer tx.Rollback(ctx)

	query := "INSERT INTO threads (" +
		"id, company_id, contract_id, contract_name, contract_version, " +
		"owner_id, error, status, created_at, updated_at, label, terminal_archived_at" +
		") VALUES " + rb.placeholders() +
		" ON CONFLICT (id) DO UPDATE SET " +
		"company_id = EXCLUDED.company_id, " +
		"contract_id = EXCLUDED.contract_id, " +
		"contract_name = EXCLUDED.contract_name, " +
		"contract_version = EXCLUDED.contract_version, " +
		"owner_id = COALESCE(EXCLUDED.owner_id, threads.owner_id), " +
		"error = EXCLUDED.error, " +
		"status = CASE WHEN threads.status IN ('completed', 'cancelled', 'closed', 'failed') THEN threads.status ELSE EXCLUDED.status END, " +
		"updated_at = COALESCE(EXCLUDED.updated_at, NOW()), " +
		"label = EXCLUDED.label, " +
		"terminal_archived_at = CASE WHEN EXCLUDED.status IN ('completed','cancelled','closed','failed') " +
		"AND threads.status NOT IN ('completed','cancelled','closed','failed') THEN NOW() ELSE threads.terminal_archived_at END"

	if _, err := tx.Exec(ctx, query, rb.Values...); err != nil {
		w.logger.Error("batch upsert threads failed",
			zap.Int("cols", cols),
			zap.Int("values", len(rb.Values)),
			zap.Int("rows", rb.len()),
			zap.String("query", query),
			zap.Error(err),
		)
		return fmt.Errorf("batch upsert threads: %w", err)
	}

	// Populate thread_teams atomically with threads (starter + rulebook + default fallback).
	if len(writtenThreadIDs) > 0 {
		teamQuery := `
			WITH input AS MATERIALIZED (
				SELECT v.thread_id,
				       v.company_id,
				       CASE WHEN v.owner_id <> '' THEN threadify_principal_team(v.owner_id) END AS owner_team_id,
				       v.contract_name
				  FROM unnest($1::text[], $2::text[], $3::text[], $4::text[]) AS v(thread_id, company_id, owner_id, contract_name)
			),
			candidates AS (
				SELECT i.thread_id, i.owner_team_id AS team_id, 'starter'::text AS source, 1 AS prio
				  FROM input i
				 WHERE i.owner_team_id IS NOT NULL
				UNION ALL
				SELECT i.thread_id, c.team_id, 'rulebook'::text AS source, 2 AS prio
				  FROM input i
				  JOIN contracts c ON c.company_id = i.company_id AND c.name = i.contract_name AND NOT c.is_deleted
				 WHERE i.contract_name <> '' AND c.team_id IS NOT NULL
			)
			INSERT INTO thread_teams (thread_id, team_id, source)
			SELECT DISTINCT ON (thread_id, team_id) thread_id, team_id, source
			  FROM candidates
			 ORDER BY thread_id, team_id, prio
			ON CONFLICT (thread_id, team_id) DO UPDATE
			   SET source = EXCLUDED.source
			 WHERE thread_teams.source IN ('joined_observer', 'joined_external')
			   AND EXCLUDED.source NOT IN ('joined_observer', 'joined_external')`
		if _, err := tx.Exec(ctx, teamQuery, writtenThreadIDs, writtenCompanyIDs, writtenOwnerIDs, writtenContractNames); err != nil {
			return fmt.Errorf("batch upsert thread teams: %w", err)
		}
		defaultTeamQuery := `
			INSERT INTO thread_teams (thread_id, team_id, source)
			SELECT DISTINCT v.thread_id, tm.id, 'default'
			  FROM unnest($1::text[], $2::text[]) AS v(thread_id, company_id)
			  JOIN teams tm ON tm.company_id = v.company_id AND tm.is_default = true
			 WHERE NOT EXISTS (SELECT 1 FROM thread_teams tt WHERE tt.thread_id = v.thread_id)
			ON CONFLICT (thread_id, team_id) DO NOTHING`
		if _, err := tx.Exec(ctx, defaultTeamQuery, writtenThreadIDs, writtenCompanyIDs); err != nil {
			return fmt.Errorf("batch upsert default thread teams: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit writeNewThreads tx: %w", err)
	}

	w.logger.Info("wrote thread metadata", zap.Int("count", rb.len()), zap.Int("skipped", skipped))

	// Batch insert tags into thread_tags table
	tagRows := newRowBuilder(3)
	for _, e := range events {
		companyID := e.Data["companyId"]
		if companyID == "" || !validCompanies[companyID] {
			continue
		}
		tagsJSON := e.Data["tags"]
		if tagsJSON == "" {
			continue
		}
		var tags []string
		if err := json.Unmarshal([]byte(tagsJSON), &tags); err != nil {
			w.logger.Warn("failed to parse tags JSON, skipping tags",
				zap.String("thread_id", e.Data["threadId"]),
				zap.String("tags_json", tagsJSON),
				zap.Error(err),
			)
			continue
		}
		for _, tag := range tags {
			tagRows.add(e.Data["threadId"], tag, companyID)
		}
	}
	if tagRows.len() > 0 {
		tagQuery := "INSERT INTO thread_tags (thread_id, tag, company_id) VALUES " + tagRows.placeholders() +
			" ON CONFLICT (thread_id, tag) DO NOTHING"
		if err := w.batchExec(ctx, "batch upsert thread tags", tagQuery, tagRows.Values); err != nil {
			w.logger.Error("batch upsert thread tags failed",
				zap.Int("values", len(tagRows.Values)),
				zap.Int("rows", tagRows.len()),
				zap.Error(err),
			)
			// Don't fail the whole operation if tags fail; thread metadata already written
		} else {
			w.logger.Info("wrote thread tags", zap.Int("count", tagRows.len()))
		}
	}

	return nil
}

func (w *PostgresWriter) batchUpdateThreadStatus(ctx context.Context, events []StreamEvent) error {
	if len(events) == 0 {
		return nil
	}

	const cols = 4
	rb := newRowBuilder(cols)
	for _, e := range events {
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
		completed_at = CASE WHEN v.status = 'completed' THEN COALESCE(threads.completed_at, v.completed_at::timestamptz) ELSE threads.completed_at END,
		closed_at    = CASE WHEN v.status IN ('cancelled', 'closed', 'failed') THEN COALESCE(threads.closed_at, v.completed_at::timestamptz) ELSE threads.closed_at END,
		updated_at   = v.completed_at::timestamptz,
		terminal_archived_at = NOW(),
		company_id   = COALESCE(v.company_id, threads.company_id)
	FROM (VALUES ` + rb.placeholders() + `) AS v(thread_id, status, completed_at, company_id)
	WHERE threads.id::text = v.thread_id
	  AND threads.status NOT IN ('completed', 'cancelled', 'closed', 'failed')`

	if err := w.batchExec(ctx, "batch update thread status", query, rb.Values); err != nil {
		return err
	}

	w.logger.Info("updated thread statuses", zap.Int("count", rb.len()))
	return nil
}

func (w *PostgresWriter) WriteThreadRefs(ctx context.Context, events []StreamEvent) ([]string, error) {
	if len(events) == 0 {
		return nil, nil
	}

	// Extract all thread IDs for validation query
	threadIDs := make([]string, 0, len(events))
	for _, e := range events {
		threadIDs = append(threadIDs, e.Data["threadId"])
	}

	// Deduplicate refs by (threadID, refKey) composite key
	// Keep last occurrence of each unique ref (latest value wins)
	type refKey struct {
		threadID string
		key      string
	}
	unique := make(map[refKey]StreamEvent, len(events))
	ordered := make([]refKey, 0, len(events))
	for _, e := range events {
		k := refKey{e.Data["threadId"], e.Data["refKey"]}
		if _, exists := unique[k]; !exists {
			ordered = append(ordered, k)
		}
		unique[k] = e
	}

	// Sort refs for deterministic batch insert order
	// Primary sort: threadID, Secondary sort: refKey
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].threadID != ordered[j].threadID {
			return ordered[i].threadID < ordered[j].threadID
		}
		return ordered[i].key < ordered[j].key
	})

	// Begin transaction for atomic refs + entity profile sync
	tx, err := w.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin WriteThreadRefs tx: %w", err)
	}
	defer tx.Rollback(ctx)

	// Validate all threads exist before writing refs
	// Prevents foreign key violations and orphaned refs
	validRows, err := tx.Query(ctx, `SELECT id FROM threads WHERE id = ANY($1::text[])`, threadIDs)
	if err != nil {
		return nil, fmt.Errorf("query existing threads: %w", err)
	}
	validThreads := make(map[string]bool, len(threadIDs))
	for validRows.Next() {
		var id string
		if err := validRows.Scan(&id); err != nil {
			validRows.Close()
			return nil, fmt.Errorf("scan thread id: %w", err)
		}
		validThreads[id] = true
	}
	validRows.Close()
	if err := validRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate thread rows: %w", err)
	}
	// A second Engine may receive references before the first Engine commits
	// their thread metadata. Retry the entire batch instead of acknowledging a
	// partially written batch and permanently losing the missing references.
	for _, id := range threadIDs {
		if !validThreads[id] {
			return nil, ErrThreadNotFound
		}
	}

	// Build batch insert for valid refs only
	// Skip refs for non-existent threads (log warning)
	const cols = 3
	rb := newRowBuilder(cols)
	var skipped int
	for _, k := range ordered {
		e := unique[k]
		if !validThreads[k.threadID] {
			w.logger.Warn("skipping ref for non-existent thread",
				zap.String("thread_id", k.threadID),
			)
			skipped++
			continue
		}
		rb.add(k.threadID, k.key, e.Data["refValue"])
	}

	// Early return if all refs were invalid
	if rb.len() == 0 {
		if skipped > 0 {
			return nil, ErrThreadNotFound
		}
		return nil, nil
	}

	// Upsert thread refs (update ref_value if key already exists)
	refsQuery := `
		INSERT INTO thread_refs (thread_id, ref_key, ref_value)
		VALUES ` + rb.placeholders() + `
		ON CONFLICT (thread_id, ref_key) DO UPDATE SET
			ref_value  = EXCLUDED.ref_value,
			updated_at = NOW()`

	if _, err := tx.Exec(ctx, refsQuery, rb.Values...); err != nil {
		return nil, fmt.Errorf("write thread refs: %w", err)
	}

	// Auto-create entity profiles for refs matching configured profile types
	// This syncs external entities (customers, orders, etc.) into entity_profile table
	// matched_types: Get active profile types for each company
	// candidates: Match refs to profile types by refKey and include thread_id
	// INSERT: Create new profiles or update last_active_at for existing ones
	// RETURNING: Get back profile id and the thread_id that triggered creation

	// Serialize automatic creation with explicit profile creation. At capacity,
	// retain thread data and continue updating existing profiles; new derived
	// profiles are omitted until capacity becomes available.
	profileLimit := int64(-1)
	if licensed := registry.Default(); licensed != nil {
		snapshot, err := licensed.Snapshot()
		if err != nil {
			return nil, err
		}
		profileLimit = snapshot.Entitlements.EntityProfileLimit
		companies, err := tx.Query(ctx, `SELECT DISTINCT t.company_id FROM (VALUES `+rb.placeholders()+`) AS v(thread_id,ref_key,ref_value) JOIN threads t ON t.id=v.thread_id ORDER BY t.company_id`, rb.Values...)
		if err != nil {
			return nil, err
		}
		companyIDs := []string{}
		for companies.Next() {
			var id string
			if err := companies.Scan(&id); err != nil {
				companies.Close()
				return nil, err
			}
			companyIDs = append(companyIDs, id)
		}
		companies.Close()
		if err := companies.Err(); err != nil {
			return nil, err
		}
		for _, id := range companyIDs {
			if err := registry.GuardProfileCreation(ctx, tx, id, 0); err != nil {
				return nil, err
			}
		}
	}
	profilesQuery := `
    WITH matched_types AS (
        SELECT id AS type_id, company_id, team_id, type
        FROM entity_profile_type
        WHERE archived_at IS NULL AND COALESCE(status, 'live') = 'live'
    ),
    candidates AS (
        SELECT DISTINCT ON (t.company_id, mt.type_id, v.ref_value)
            t.company_id,
            mt.type_id,
            v.ref_value::varchar,
            v.thread_id
        FROM (VALUES ` + rb.placeholders() + `) AS v(thread_id, ref_key, ref_value)
        JOIN threads t ON t.id = v.thread_id
        JOIN matched_types mt ON mt.company_id = t.company_id AND v.ref_key = ANY(mt.type)
        JOIN thread_teams tt ON tt.thread_id = t.id AND tt.team_id = mt.team_id
    ),
    eligible AS (
      SELECT c.*, p.id AS existing_id,
        SUM(CASE WHEN p.id IS NULL THEN 1 ELSE 0 END) OVER(PARTITION BY c.company_id ORDER BY c.type_id,c.ref_value) AS new_number
      FROM candidates c LEFT JOIN entity_profile p ON p.company_id=c.company_id AND p.entity_profile_type_id=c.type_id AND p.ref_key=c.ref_value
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
        WHERE c.existing_id IS NOT NULL OR ` + fmt.Sprint(profileLimit) + ` = -1
           OR c.new_number <= ` + fmt.Sprint(profileLimit) + ` - (SELECT COUNT(*) FROM entity_profile p WHERE p.company_id=c.company_id)
        ON CONFLICT (entity_profile_type_id, ref_key)
        DO UPDATE SET last_active_at = NOW()
        RETURNING id, company_id, entity_profile_type_id, ref_key
    )
    SELECT i.id, c.thread_id
    FROM inserted i
    JOIN candidates c ON c.company_id = i.company_id 
        AND c.type_id = i.entity_profile_type_id 
        AND c.ref_value = i.ref_key`

	profileRows, err := tx.Query(ctx, profilesQuery, rb.Values...)
	if err != nil {
		return nil, fmt.Errorf("auto-create entity profiles: %w", err)
	}

	// Collect unique profile IDs and thread IDs
	seenProfiles := make(map[string]struct{})
	threadIDsWithProfiles := make(map[string]bool)
	var profileIDs []string

	for profileRows.Next() {
		var profileID, threadID string
		if err := profileRows.Scan(&profileID, &threadID); err != nil {
			profileRows.Close()
			return nil, fmt.Errorf("scan profile id and thread id: %w", err)
		}
		if _, exists := seenProfiles[profileID]; !exists {
			seenProfiles[profileID] = struct{}{}
			profileIDs = append(profileIDs, profileID)
		}
		threadIDsWithProfiles[threadID] = true
	}
	profileRows.Close()
	if err := profileRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate profile rows: %w", err)
	}

	// Mark threads as having entity refs if any profiles were created/updated
	if len(threadIDsWithProfiles) > 0 {
		threadIDList := make([]string, 0, len(threadIDsWithProfiles))
		for tid := range threadIDsWithProfiles {
			threadIDList = append(threadIDList, tid)
		}

		_, err = tx.Exec(ctx, `
			UPDATE threads 
			SET has_entity_refs = true 
			WHERE id = ANY($1::text[])`,
			threadIDList,
		)
		if err != nil {
			return nil, fmt.Errorf("update has_entity_refs: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit WriteThreadRefs tx: %w", err)
	}

	w.logger.Info("wrote thread refs and synced profiles",
		zap.Int("refs", rb.len()),
		zap.Int("profiles_touched", len(profileIDs)),
		zap.Int("skipped", skipped),
	)
	return profileIDs, nil
}

func (w *PostgresWriter) WriteThreadAccess(ctx context.Context, events []StreamEvent) error {
	if len(events) == 0 {
		return nil
	}

	threadIDs := make([]string, 0, len(events))
	for _, e := range events {
		threadIDs = append(threadIDs, e.Data["threadId"])
	}
	validThreads, err := w.queryExistingIDs(ctx, "threads", "id", threadIDs)
	if err != nil {
		return err
	}

	const cols = 8
	rb := newRowBuilder(cols)
	accessThreadIDs := make([]string, 0, len(events))
	accessUserIDs := make([]string, 0, len(events))
	accessSources := make([]string, 0, len(events))
	var skipped int

	// A participant may join or reconnect several times before a batch flush.
	// PostgreSQL cannot upsert the same conflict key twice in one INSERT.
	// Keep the last state in stream order for each thread/participant pair.
	lastAccess := make(map[[2]string]int, len(events))
	for i, e := range events {
		lastAccess[[2]string{e.Data["threadId"], e.Data["userId"]}] = i
	}
	for i, e := range events {
		if lastAccess[[2]string{e.Data["threadId"], e.Data["userId"]}] != i {
			continue
		}
		if !validThreads[e.Data["threadId"]] {
			w.logger.Debug("skipping access for non-existent thread",
				zap.String("thread_id", e.Data["threadId"]),
			)
			skipped++
			continue
		}

		var permissions []string
		if permStr := e.Data["permissions"]; permStr != "" {
			if err := json.Unmarshal([]byte(permStr), &permissions); err != nil {
				w.logger.Error("failed to parse permissions JSON",
					zap.String("thread_id", e.Data["threadId"]),
					zap.Error(err),
				)
				permissions = []string{}
			}
		}

		rb.add(
			e.Data["threadId"],
			e.Data["userId"],
			e.Data["roles"],
			e.Data["runtime_role"],
			permissions,
			e.Data["grantedBy"],
			nullableStr(e.Data["grantedAt"]),
			e.Data["status"],
		)
		if e.Data["status"] == "active" {
			source := "joined"
			switch e.Data["runtime_role"] {
			case "observer":
				source = "joined_observer"
			case "external":
				source = "joined_external"
			}
			accessThreadIDs = append(accessThreadIDs, e.Data["threadId"])
			accessUserIDs = append(accessUserIDs, e.Data["userId"])
			accessSources = append(accessSources, source)
		}
	}

	if rb.len() == 0 {
		if skipped > 0 {
			return ErrThreadNotFound
		}
		return nil
	}

	tx, err := w.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin WriteThreadAccess tx: %w", err)
	}
	defer tx.Rollback(ctx)

	query := `INSERT INTO thread_access (
		thread_id, user_id, roles, runtime_role, permissions, granted_by, granted_at, status
	) VALUES ` + rb.placeholders() + `
	ON CONFLICT (thread_id, user_id) DO UPDATE SET
		roles        = EXCLUDED.roles,
		runtime_role = EXCLUDED.runtime_role,
		permissions  = EXCLUDED.permissions,
		granted_by   = EXCLUDED.granted_by,
		granted_at   = EXCLUDED.granted_at,
		status       = EXCLUDED.status`

	if _, err := tx.Exec(ctx, query, rb.Values...); err != nil {
		if isForeignKeyViolation(err) {
			return ErrThreadNotFound
		}
		return fmt.Errorf("write thread access: %w", err)
	}

	if len(accessThreadIDs) > 0 {
		teamQuery := `
			WITH candidates AS MATERIALIZED (
				SELECT v.thread_id,
				       threadify_principal_team(v.user_id) AS team_id,
				       v.source,
				       CASE WHEN v.source IN ('joined_observer', 'joined_external') THEN 2 ELSE 1 END AS prio
				  FROM unnest($1::text[], $2::text[], $3::text[]) AS v(thread_id, user_id, source)
				 WHERE v.user_id <> ''
			)
			INSERT INTO thread_teams (thread_id, team_id, source)
			SELECT DISTINCT ON (thread_id, team_id) thread_id, team_id, source
			  FROM candidates
			 WHERE team_id IS NOT NULL
			 ORDER BY thread_id, team_id, prio
			ON CONFLICT (thread_id, team_id) DO UPDATE
			   SET source = EXCLUDED.source
			 WHERE thread_teams.source IN ('joined_observer', 'joined_external')
			   AND EXCLUDED.source NOT IN ('joined_observer', 'joined_external')`
		if _, err := tx.Exec(ctx, teamQuery, accessThreadIDs, accessUserIDs, accessSources); err != nil {
			if isForeignKeyViolation(err) {
				return ErrThreadNotFound
			}
			return fmt.Errorf("write thread access teams: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit WriteThreadAccess tx: %w", err)
	}

	w.logger.Info("wrote thread access events",
		zap.Int("success", rb.len()),
		zap.Int("skipped", skipped),
	)
	return nil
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

	const cols = 14
	rb := newRowBuilder(cols)
	for _, e := range events {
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

	const cols = 14
	rb := newRowBuilder(cols)
	for _, e := range events {
		if rawList := strings.TrimSpace(e.Data["notifications"]); rawList != "" {
			var items []map[string]interface{}
			if err := json.Unmarshal([]byte(rawList), &items); err == nil {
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
				continue
			}
		}
		if e.Data["notificationID"] == "" && e.Data["notificationId"] == "" {
			continue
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

func (w *PostgresWriter) WriteActivityLog(ctx context.Context, events []StreamEvent) error {
	if len(events) == 0 {
		return nil
	}
	// Validation is archived through activity logs. Populate the notification
	// projection used by cross-thread queries and Entity Profile metrics before
	// acknowledging that batch. Its stable notification ID makes replay safe.
	if err := w.WriteThreadNotifications(ctx, activityNotifications(events)); err != nil {
		return err
	}

	seen := make(map[string]struct{}, len(events))
	deduped := make([]StreamEvent, 0, len(events))
	for _, e := range events {
		h := e.Data["hash"]
		if h == "" {
			if e.Data["type"] == "step_recorded" {
				w.logger.Warn("step activity event missing hash, including without dedup",
					zap.String("thread_id", e.Data["threadId"]),
				)
			} else {
				w.logger.Debug("non-step activity lacks hash, including without dedup",
					zap.String("type", e.Data["type"]),
				)
			}
			deduped = append(deduped, e)
			continue
		}
		if _, dup := seen[h]; !dup {
			seen[h] = struct{}{}
			deduped = append(deduped, e)
		}
	}

	if len(seen) > 0 {
		hashes := make([]string, 0, len(seen))
		for h := range seen {
			hashes = append(hashes, h)
		}
		existing, err := w.queryExistingIDs(ctx, "thread_activities", "hash", hashes)
		if err != nil {
			return err
		}
		filtered := deduped[:0]
		for _, e := range deduped {
			if !existing[e.Data["hash"]] {
				filtered = append(filtered, e)
			}
		}
		deduped = filtered
	}

	if len(deduped) == 0 {
		return nil
	}

	tsOverride := map[int]string{6: "COALESCE($%d::timestamptz, NOW())"}

	const cols = 14
	rb := newRowBuilder(cols)

	for _, e := range deduped {
		payload := make(map[string]interface{})
		for k, v := range e.Data {
			if !activityTopLevelKeys[k] {
				payload[k] = v
			}
		}
		payloadJSON, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("marshal activity payload: %w", err)
		}

		var metadata interface{}
		if s := e.Data["metadata"]; s != "" {
			var m map[string]interface{}
			if err := json.Unmarshal([]byte(s), &m); err == nil {
				metadata = m
			}
		}

		rb.addRaw(tsOverride,
			e.Data["threadId"],
			e.Data["type"],
			e.Data["stepId"],
			e.Data["actor"],
			e.Data["actorService"],
			string(payloadJSON),
			nullableStr(e.Data["timestamp"]),
			e.Data["hash"],
			e.Data["prevHash"],
			e.Data["status"],
			e.Data["contentHash"],
			nullableStr(e.Data["startedAt"]),
			nullableStr(e.Data["finishedAt"]),
			metadata,
		)
	}

	query := `INSERT INTO thread_activities (
		thread_id, activity_type, step_id, actor, actor_service, payload,
		recorded_at, hash, prev_hash, status, content_hash, started_at, finished_at, metadata
	) VALUES ` + rb.placeholders()

	if err := w.batchExec(ctx, "write activity log", query, rb.Values); err != nil {
		if isForeignKeyViolation(err) {
			return ErrThreadNotFound
		}
		return err
	}

	w.logger.Info("wrote activity log events",
		zap.Int("total", len(events)),
		zap.Int("unique", rb.len()),
	)
	return nil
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
