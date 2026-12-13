package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/ledger"
)

// ActivityRepository handles activity log retrieval from PostgreSQL
type ActivityRepository struct {
	pool        *pgxpool.Pool
	signingKeys *SigningKeyRepository
}

// NewActivityRepository creates a new PostgreSQL activity repository
func NewActivityRepository(pool *pgxpool.Pool, signingKeys *SigningKeyRepository) *ActivityRepository {
	return &ActivityRepository{
		pool:        pool,
		signingKeys: signingKeys,
	}
}

// SetSigningKeyRepository attaches the hybrid PQ signing key repository used to
// verify thread integrity seals.
func (r *ActivityRepository) SetSigningKeyRepository(signingKeys *SigningKeyRepository) {
	r.signingKeys = signingKeys
}

// GetActivityLog retrieves activity log from thread_activities table.
func (r *ActivityRepository) GetActivityLog(ctx context.Context, threadID string) ([]map[string]interface{}, error) {
	query := `
		SELECT 
			id,
			activity_type,
			thread_id,
			step_id,
			user_id,
			actor,
			actor_service,
			role,
			permissions,
			granted_by,
			granted_at,
			method,
			payload,
			recorded_at
		FROM thread_activities
		WHERE thread_id = $1
		ORDER BY recorded_at ASC
	`

	rows, err := r.pool.Query(ctx, query, threadID)
	if err != nil {
		return nil, fmt.Errorf("failed to query activity log: %w", err)
	}
	defer rows.Close()

	var activities []map[string]interface{}

	for rows.Next() {
		activity, ok := scanActivityLogRow(rows)
		if !ok {
			continue // Skip invalid entries
		}
		activities = append(activities, activity)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows error: %w", err)
	}

	return activities, nil
}

func scanActivityLogRow(rows pgx.Rows) (map[string]interface{}, bool) {
	var id, activityType, threadIDVal string
	var stepID, userID, actor, actorService, role, permissions, grantedBy, grantedAt, method sql.NullString
	var payload sql.NullString
	var recordedAt sql.NullTime

	err := rows.Scan(
		&id, &activityType, &threadIDVal,
		&stepID, &userID, &actor, &actorService, &role, &permissions, &grantedBy, &grantedAt, &method,
		&payload, &recordedAt,
	)
	if err != nil {
		return nil, false
	}

	activity := map[string]interface{}{
		"id":        id,
		"type":      activityType,
		"thread_id": threadIDVal,
	}
	for _, field := range []struct {
		key string
		val sql.NullString
	}{
		{"step_id", stepID},
		{"user_id", userID},
		{"actor", actor},
		{"actor_service", actorService},
		{"role", role},
		{"permissions", permissions},
		{"granted_by", grantedBy},
		{"granted_at", grantedAt},
		{"method", method},
	} {
		if field.val.Valid {
			activity[field.key] = field.val.String
		}
	}
	if recordedAt.Valid {
		activity["timestamp"] = recordedAt.Time.Format("2006-01-02T15:04:05Z07:00")
	}
	mergeActivityPayload(activity, payload)
	return activity, true
}

func mergeActivityPayload(activity map[string]interface{}, payload sql.NullString) {
	if !payload.Valid || payload.String == "" {
		return
	}
	var payloadData map[string]interface{}
	if err := json.Unmarshal([]byte(payload.String), &payloadData); err != nil {
		return
	}
	for k, v := range payloadData {
		if _, exists := activity[k]; !exists {
			activity[k] = v
		}
	}
}

// activityRow holds the fields of a single chained ledger activity
// (step_recorded, validation_result, or step_denied) needed for chain verification.
type activityRow struct {
	activityType string
	stepID       string
	hash         string
	prevHash     string // empty string means genesis
	threadID     string
	stepUUID     string
	stepName     string
	status       string
	actor        string
	actorService string
	contentHash  string
	contextJSON  string
	payloadJSON  string
	recordedAt   time.Time
}

// VerifyActivityChain verifies the cryptographic integrity of a thread's
// secret-free SHA3-256 ledger chain (steps, violations, and denials) and its
// hybrid Ed25519 + ML-DSA-65 seal.
//
// IMPORTANT: it must NOT rely on recorded_at ordering to reconstruct chain sequence.
// With concurrent writers, multiple rows can be committed within microseconds of each
// other, meaning recorded_at order can differ from hash-chain order. Instead we load
// all rows into a map keyed by prev_hash and walk the chain from the genesis event —
// exactly mirroring how the chain was originally built.
type activityChainSnapshot struct {
	threadLastHash   string
	threadEventCount int
	threadStatus     string
	sealRaw          []byte
	byPrevHash       map[string]*activityRow
	totalRows        int
	foundThread      bool
}

func failHashChain(status *domain.HashChainStatus, msg string, brokenAt *time.Time, totalEvents *int) *domain.HashChainStatus {
	status.Verified = false
	status.SignatureVerified = false
	status.Error = &msg
	if brokenAt != nil {
		t := *brokenAt
		status.BrokenAt = &t
	}
	if totalEvents != nil {
		status.TotalEvents = *totalEvents
	}
	return status
}

func (r *ActivityRepository) VerifyActivityChain(ctx context.Context, threadID string) (*domain.HashChainStatus, error) {
	status := &domain.HashChainStatus{
		Verified:          true,
		LastVerifiedAt:    time.Now().UTC(),
		Algorithm:         ledger.CombinedAlgorithm,
		SignatureVerified: false,
	}

	snap, earlyFail, err := r.loadActivityChainSnapshot(ctx, threadID, status)
	if err != nil {
		return nil, err
	}
	if earlyFail {
		return status, nil
	}
	if !snap.foundThread {
		return failHashChain(status, "Thread record not found for activity chain", nil, nil), nil
	}
	if snap.totalRows == 0 {
		return verifyEmptyActivityChain(snap, status), nil
	}

	prevHash, eventCount, ok := walkActivityChain(snap.byPrevHash, snap.totalRows, status)
	if !ok {
		return status, nil
	}
	status.TotalEvents = snap.totalRows
	if errMsg := verifyChainEndpoints(snap, prevHash, eventCount); errMsg != "" {
		return failHashChain(status, errMsg, nil, nil), nil
	}
	if err := r.verifyThreadIntegritySeal(ctx, threadID, snap, prevHash, eventCount, status); err != nil {
		return nil, err
	}
	return status, nil
}

func (r *ActivityRepository) loadActivityChainSnapshot(ctx context.Context, threadID string, status *domain.HashChainStatus) (*activityChainSnapshot, bool, error) {
	// Load thread tip, count, status, hybrid PQ seal, and every chained activity row
	// (step_recorded, validation_result, step_denied) in a single LEFT JOIN query so
	// total-deletion tampering (DELETE FROM thread_activities) is always caught without
	// a second round-trip.
	query := `
		SELECT
			COALESCE(t.last_hash, ''),
			t.hash_event_count,
			COALESCE(t.status, ` + domain.SQLThreadStatusActive + `),
			t.integrity_seal,
			(ta.id IS NOT NULL) AS has_activity,
			COALESCE(ta.activity_type, '') AS activity_type,
			COALESCE(ta.step_id, '') AS step_id,
			COALESCE(ta.hash, '') AS hash,
			COALESCE(ta.prev_hash, '') AS prev_hash,
			t.id,
			COALESCE(ta.payload->>'step_uuid', '') AS step_uuid,
			COALESCE(ta.payload->>'step_name', '') AS step_name,
			COALESCE(ta.status, '') AS status,
			COALESCE(ta.actor, '') AS actor,
			COALESCE(ta.actor_service, '') AS actor_service,
			COALESCE(ta.content_hash, '') AS content_hash,
			COALESCE(ta.payload->>'context', '') AS context_json,
			COALESCE(ta.payload::text, '') AS payload_json,
			COALESCE(ta.recorded_at, 'epoch'::timestamp) AS recorded_at
		FROM threads t
		LEFT JOIN thread_activities ta
			ON ta.thread_id = t.id
			AND ta.activity_type IN ('step_recorded', 'validation_result', 'step_denied')
		WHERE t.id = $1
	`

	rows, err := r.pool.Query(ctx, query, threadID)
	if err != nil {
		return nil, false, fmt.Errorf("failed to query activity chain: %w", err)
	}
	defer rows.Close()

	snap := &activityChainSnapshot{
		byPrevHash: make(map[string]*activityRow),
	}

	for rows.Next() {
		var hasActivity bool
		row := &activityRow{}
		if err := rows.Scan(
			&snap.threadLastHash, &snap.threadEventCount, &snap.threadStatus, &snap.sealRaw,
			&hasActivity,
			&row.activityType, &row.stepID, &row.hash, &row.prevHash, &row.threadID,
			&row.stepUUID, &row.stepName, &row.status, &row.actor, &row.actorService,
			&row.contentHash, &row.contextJSON, &row.payloadJSON, &row.recordedAt,
		); err != nil {
			return nil, false, fmt.Errorf("failed to scan row: %w", err)
		}
		snap.foundThread = true
		if !hasActivity {
			continue
		}
		snap.totalRows++

		if !ledger.IsValidStepHashFormat(row.hash) {
			total := snap.totalRows
			failHashChain(status, "Invalid or unsupported activity hash format", &row.recordedAt, &total)
			return snap, true, nil
		}
		if _, exists := snap.byPrevHash[row.prevHash]; !exists {
			snap.byPrevHash[row.prevHash] = row
		}
	}

	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("rows error: %w", err)
	}
	return snap, false, nil
}

func verifyEmptyActivityChain(snap *activityChainSnapshot, status *domain.HashChainStatus) *domain.HashChainStatus {
	status.TotalEvents = 0
	if snap.threadEventCount > 0 || snap.threadLastHash != "" || len(snap.sealRaw) > 0 {
		msg := fmt.Sprintf("Activity records missing: thread recorded %d events, activity log has 0", snap.threadEventCount)
		return failHashChain(status, msg, nil, nil)
	}
	return status
}

func walkActivityChain(byPrevHash map[string]*activityRow, totalRows int, status *domain.HashChainStatus) (string, int, bool) {
	// Walk the chain starting from the genesis event (prevHash == "").
	prevHash := ""
	eventCount := 0
	visited := make(map[string]bool, totalRows)

	for {
		row, ok := byPrevHash[prevHash]
		if !ok || visited[row.hash] {
			break
		}
		visited[row.hash] = true
		eventCount++

		if errMsg := verifyActivityRow(prevHash, row); errMsg != "" {
			failHashChain(status, errMsg, &row.recordedAt, &eventCount)
			return "", eventCount, false
		}
		prevHash = row.hash
	}
	return prevHash, eventCount, true
}

func verifyChainEndpoints(snap *activityChainSnapshot, prevHash string, eventCount int) string {
	// If we traversed fewer events than exist in the DB the chain has gaps or forks.
	if eventCount != snap.totalRows {
		return fmt.Sprintf("Chain incomplete: traversed %d of %d events (disconnected or duplicate prev_hash)", eventCount, snap.totalRows)
	}
	if snap.threadLastHash != prevHash {
		return "Chain tip mismatch with thread last_hash (possible tail truncation)"
	}
	if snap.threadEventCount != eventCount {
		return fmt.Sprintf("Event count mismatch: thread recorded %d events, activity log has %d", snap.threadEventCount, eventCount)
	}
	return ""
}

func (r *ActivityRepository) verifyThreadIntegritySeal(
	ctx context.Context,
	threadID string,
	snap *activityChainSnapshot,
	prevHash string,
	eventCount int,
	status *domain.HashChainStatus,
) error {
	if len(snap.sealRaw) == 0 {
		failHashChain(status, "Thread integrity seal is missing", nil, nil)
		return nil
	}

	var seal ledger.Seal
	if err := json.Unmarshal(snap.sealRaw, &seal); err != nil {
		failHashChain(status, fmt.Sprintf("Invalid thread integrity seal: %v", err), nil, nil)
		return nil
	}
	status.KeyID = seal.KeyID
	status.Seal = seal
	if parsed, err := time.Parse(time.RFC3339Nano, seal.Payload.SealedAt); err == nil {
		t := parsed.UTC()
		status.SealedAt = &t
	}

	if r.signingKeys == nil {
		failHashChain(status, "Signing key repository is not configured", nil, nil)
		return nil
	}

	pub, err := r.signingKeys.GetPublicKey(ctx, seal.KeyID)
	if err != nil {
		return fmt.Errorf("failed to load signing public key %q: %w", seal.KeyID, err)
	}
	if err := ledger.VerifySeal(pub, &seal); err != nil {
		failHashChain(status, fmt.Sprintf("Thread integrity seal verification failed: %v", err), nil, nil)
		return nil
	}

	if !sealPayloadMatchesChain(seal, threadID, snap, prevHash, eventCount) {
		failHashChain(status, "Thread integrity seal payload does not match verified chain state", nil, nil)
		return nil
	}

	status.Verified = true
	status.SignatureVerified = true
	return nil
}

func sealPayloadMatchesChain(seal ledger.Seal, threadID string, snap *activityChainSnapshot, prevHash string, eventCount int) bool {
	return seal.Payload.ThreadID == threadID &&
		seal.Payload.LastHash == prevHash &&
		seal.Payload.EventCount == eventCount &&
		seal.Payload.Status == snap.threadStatus
}

// InspectStepHash fetches a step's hash, prevHash, and SHA3-256 verification status in one SQL query.
func (r *ActivityRepository) InspectStepHash(ctx context.Context, threadID, stepName, idempotencyKey string) (hash, prevHash string, verified bool, errMsg string, err error) {
	query := `
		SELECT 
			hash, 
			prev_hash, 
			payload->>'step_uuid' as step_uuid,
			payload->>'step_name' as step_name,
			COALESCE(status, '') as status,
			COALESCE(actor, '') as actor,
			COALESCE(actor_service, '') as actor_service,
			content_hash,
			COALESCE(payload->>'context', '') as context_json,
			recorded_at
		FROM thread_activities 
		WHERE thread_id = $1 
		AND activity_type = 'step_recorded'
		AND payload->>'step_name' = $2
		AND payload->>'idempotency_key' = $3
		ORDER BY recorded_at DESC
		LIMIT 1
	`

	var storedHash, storedPrevHash, stepUUID, storedStepName, stepStatus, actor, actorService, contentHash, contextJSON sql.NullString
	var recordedAt time.Time

	scanErr := r.pool.QueryRow(ctx, query, threadID, stepName, idempotencyKey).Scan(
		&storedHash, &storedPrevHash, &stepUUID, &storedStepName, &stepStatus, &actor, &actorService, &contentHash, &contextJSON, &recordedAt,
	)
	if scanErr != nil {
		if errors.Is(scanErr, pgx.ErrNoRows) {
			return "", "", false, "Step not found in activity log", nil
		}
		return "", "", false, "", fmt.Errorf("failed to inspect step hash: %w", scanErr)
	}

	if storedHash.Valid {
		hash = storedHash.String
	}
	if storedPrevHash.Valid {
		prevHash = storedPrevHash.String
	}
	verified, errMsg = evaluateStepRowVerification(threadID, hash, prevHash, stepUUID.String, storedStepName.String, stepStatus.String, actor.String, actorService.String, contentHash.String, contextJSON.String, recordedAt)
	return hash, prevHash, verified, errMsg, nil
}

// BatchPopulateStepHashes loads hash, prevHash, and (when verify is true) SHA3-256 verification
// results for every step in steps using a single SQL query against thread_activities.
func (r *ActivityRepository) BatchPopulateStepHashes(ctx context.Context, threadID string, steps []*domain.StepStateInfo, verify bool) error {
	if len(steps) == 0 {
		return nil
	}
	stepNames, idempKeys, byKey := indexStepsByKey(steps)
	if len(byKey) == 0 {
		return nil
	}

	rows, err := r.queryBatchStepHashes(ctx, threadID, stepNames, idempKeys, verify)
	if err != nil {
		return fmt.Errorf("batch query step hashes: %w", err)
	}
	defer rows.Close()

	matchedKeys, err := scanBatchStepHashRows(rows, threadID, byKey, verify)
	if err != nil {
		return err
	}
	markUnmatchedStepHashes(byKey, matchedKeys, verify)
	return nil
}

func indexStepsByKey(steps []*domain.StepStateInfo) ([]string, []string, map[string][]*domain.StepStateInfo) {
	stepNames := make([]string, 0, len(steps))
	idempKeys := make([]string, 0, len(steps))
	byKey := make(map[string][]*domain.StepStateInfo, len(steps))
	for _, st := range steps {
		if st == nil {
			continue
		}
		k := st.StepName + "\x00" + st.IdempotencyKey
		if _, seen := byKey[k]; !seen {
			stepNames = append(stepNames, st.StepName)
			idempKeys = append(idempKeys, st.IdempotencyKey)
		}
		byKey[k] = append(byKey[k], st)
	}
	return stepNames, idempKeys, byKey
}

func (r *ActivityRepository) queryBatchStepHashes(ctx context.Context, threadID string, stepNames, idempKeys []string, verify bool) (pgx.Rows, error) {
	if verify {
		return r.pool.Query(ctx, `
			SELECT DISTINCT ON (ta.payload->>'step_name', ta.payload->>'idempotency_key')
				COALESCE(ta.payload->>'step_name', '') AS key_step_name,
				COALESCE(ta.payload->>'idempotency_key', '') AS key_idemp,
				COALESCE(ta.hash, '') AS hash,
				COALESCE(ta.prev_hash, '') AS prev_hash,
				COALESCE(ta.payload->>'step_uuid', '') AS step_uuid,
				COALESCE(ta.status, '') AS status,
				COALESCE(ta.actor, '') AS actor,
				COALESCE(ta.actor_service, '') AS actor_service,
				COALESCE(ta.content_hash, '') AS content_hash,
				COALESCE(ta.payload->>'context', '') AS context_json,
				ta.recorded_at
			FROM UNNEST($2::text[], $3::text[]) AS k(step_name, idemp_key)
			JOIN thread_activities ta
				ON ta.thread_id = $1
				AND ta.activity_type = 'step_recorded'
				AND ta.payload->>'step_name' = k.step_name
				AND ta.payload->>'idempotency_key' = k.idemp_key
			ORDER BY ta.payload->>'step_name', ta.payload->>'idempotency_key', ta.recorded_at DESC
		`, threadID, stepNames, idempKeys)
	}
	return r.pool.Query(ctx, `
		SELECT DISTINCT ON (ta.payload->>'step_name', ta.payload->>'idempotency_key')
			COALESCE(ta.payload->>'step_name', '') AS key_step_name,
			COALESCE(ta.payload->>'idempotency_key', '') AS key_idemp,
			COALESCE(ta.hash, '') AS hash,
			COALESCE(ta.prev_hash, '') AS prev_hash
		FROM UNNEST($2::text[], $3::text[]) AS k(step_name, idemp_key)
		JOIN thread_activities ta
			ON ta.thread_id = $1
			AND ta.activity_type = 'step_recorded'
			AND ta.payload->>'step_name' = k.step_name
			AND ta.payload->>'idempotency_key' = k.idemp_key
		ORDER BY ta.payload->>'step_name', ta.payload->>'idempotency_key', ta.recorded_at DESC
	`, threadID, stepNames, idempKeys)
}

func scanBatchStepHashRows(rows pgx.Rows, threadID string, byKey map[string][]*domain.StepStateInfo, verify bool) (map[string]struct{}, error) {
	matchedKeys := make(map[string]struct{}, len(byKey))
	for rows.Next() {
		var key string
		var err error
		if verify {
			key, err = scanVerifiedStepHashRow(rows, threadID, byKey)
		} else {
			key, err = scanPlainStepHashRow(rows, byKey)
		}
		if err != nil {
			return nil, err
		}
		matchedKeys[key] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate batch step hashes: %w", err)
	}
	return matchedKeys, nil
}

func scanVerifiedStepHashRow(rows pgx.Rows, threadID string, byKey map[string][]*domain.StepStateInfo) (string, error) {
	var keyStep, keyIdemp, hash, prevHash, stepUUID, stepStatus, actor, actorService, contentHash, contextJSON string
	var recordedAt time.Time
	if err := rows.Scan(&keyStep, &keyIdemp, &hash, &prevHash, &stepUUID, &stepStatus, &actor, &actorService, &contentHash, &contextJSON, &recordedAt); err != nil {
		return "", fmt.Errorf("scan batch step verification: %w", err)
	}
	vOK, vErr := evaluateStepRowVerification(threadID, hash, prevHash, stepUUID, keyStep, stepStatus, actor, actorService, contentHash, contextJSON, recordedAt)
	k := keyStep + "\x00" + keyIdemp
	for _, st := range byKey[k] {
		st.StepHashLoaded = true
		st.CachedHash = hash
		st.CachedPrevHash = prevHash
		st.StepVerifiedLoaded = true
		st.CachedVerified = vOK
		st.CachedVerifyErrMsg = vErr
	}
	return k, nil
}

func scanPlainStepHashRow(rows pgx.Rows, byKey map[string][]*domain.StepStateInfo) (string, error) {
	var keyStep, keyIdemp, hash, prevHash string
	if err := rows.Scan(&keyStep, &keyIdemp, &hash, &prevHash); err != nil {
		return "", fmt.Errorf("scan batch step hashes: %w", err)
	}
	k := keyStep + "\x00" + keyIdemp
	for _, st := range byKey[k] {
		st.StepHashLoaded = true
		st.CachedHash = hash
		st.CachedPrevHash = prevHash
	}
	return k, nil
}

func markUnmatchedStepHashes(byKey map[string][]*domain.StepStateInfo, matchedKeys map[string]struct{}, verify bool) {
	for k, list := range byKey {
		if _, found := matchedKeys[k]; found {
			continue
		}
		for _, st := range list {
			st.StepHashLoaded = true
			st.CachedHash = ""
			st.CachedPrevHash = ""
			if verify {
				st.StepVerifiedLoaded = true
				st.CachedVerified = false
				st.CachedVerifyErrMsg = "Step not found in activity log"
			}
		}
	}
}

func verifyActivityRow(prevHash string, row *activityRow) string {
	if row.activityType == "step_recorded" {
		if row.contentHash != ledger.ContentHash(row.contextJSON) {
			return "Step context tampering detected"
		}
		expectedHash := ledger.StepHash(ledger.StepHashInput{
			PrevHash:     prevHash,
			ThreadID:     row.threadID,
			StepUUID:     row.stepUUID,
			StepName:     row.stepName,
			Status:       row.status,
			Actor:        row.actor,
			ActorService: row.actorService,
			ContentHash:  row.contentHash,
			RecordedAt:   row.recordedAt,
		})
		if row.hash != expectedHash {
			return "Hash tampering detected"
		}
		return ""
	}

	if row.contentHash != ledger.ContentHash(row.payloadJSON) {
		return fmt.Sprintf("%s payload tampering detected", row.activityType)
	}
	expectedHash := ledger.ActivityHash(ledger.ActivityHashInput{
		PrevHash:     prevHash,
		ThreadID:     row.threadID,
		ActivityType: row.activityType,
		StepID:       row.stepID,
		Status:       row.status,
		Actor:        row.actor,
		ActorService: row.actorService,
		ContentHash:  row.contentHash,
		RecordedAt:   row.recordedAt,
	})
	if row.hash != expectedHash {
		return fmt.Sprintf("%s hash tampering detected", row.activityType)
	}
	return ""
}

func evaluateStepRowVerification(threadID, hash, prevHash, stepUUID, stepName, stepStatus, actor, actorService, contentHash, contextJSON string, recordedAt time.Time) (bool, string) {
	if hash == "" {
		return false, "Hash not found"
	}
	if !ledger.IsValidStepHashFormat(hash) {
		return false, "Invalid or unsupported step hash format"
	}
	if contentHash != ledger.ContentHash(contextJSON) {
		return false, "Context hash mismatch - data tampering detected"
	}
	expectedHash := ledger.StepHash(ledger.StepHashInput{
		PrevHash:     prevHash,
		ThreadID:     threadID,
		StepUUID:     stepUUID,
		StepName:     stepName,
		Status:       stepStatus,
		Actor:        actor,
		ActorService: actorService,
		ContentHash:  contentHash,
		RecordedAt:   recordedAt,
	})
	if hash != expectedHash {
		return false, "Hash mismatch - data tampering detected"
	}
	return true, ""
}

// VerifyStepHash verifies the cryptographic integrity of a single step using
// the secret-free SHA3-256 step hash chain.
// Returns true if the step's hash is valid, false otherwise.
func (r *ActivityRepository) VerifyStepHash(ctx context.Context, threadID, stepName, idempotencyKey string) (bool, string, error) {
	_, _, verified, errMsg, err := r.InspectStepHash(ctx, threadID, stepName, idempotencyKey)
	if err != nil {
		return false, "Step not found in activity log", nil
	}
	return verified, errMsg, nil
}

// GetStepHashes retrieves the hash and prevHash for a specific step
// Returns hash, prevHash, and any error
func (r *ActivityRepository) GetStepHashes(ctx context.Context, threadID, stepName, idempotencyKey string) (hash, prevHash string, err error) {
	query := `
		SELECT 
			hash, 
			prev_hash
		FROM thread_activities 
		WHERE thread_id = $1 
		AND activity_type = 'step_recorded'
		AND payload->>'step_name' = $2
		AND payload->>'idempotency_key' = $3
		ORDER BY recorded_at DESC
		LIMIT 1
	`

	var storedHash, storedPrevHash sql.NullString

	err = r.pool.QueryRow(ctx, query, threadID, stepName, idempotencyKey).Scan(
		&storedHash, &storedPrevHash,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", nil // Step not found, return empty hashes
		}
		return "", "", fmt.Errorf("failed to query step hashes: %w", err)
	}

	hash = ""
	if storedHash.Valid {
		hash = storedHash.String
	}

	prevHash = ""
	if storedPrevHash.Valid {
		prevHash = storedPrevHash.String
	}

	return hash, prevHash, nil
}

// GetStepHashesByID retrieves the hash and prevHash for a step by its step ID
// Returns hash, prevHash, and any error
func (r *ActivityRepository) GetStepHashesByID(ctx context.Context, threadID, stepID string) (hash, prevHash string, err error) {
	query := `
		SELECT 
			hash, 
			prev_hash
		FROM thread_activities 
		WHERE thread_id = $1 
		AND activity_type = 'step_recorded'
		AND payload->>'step_uuid' = $2
		ORDER BY recorded_at DESC
		LIMIT 1
	`

	var storedHash, storedPrevHash sql.NullString

	err = r.pool.QueryRow(ctx, query, threadID, stepID).Scan(
		&storedHash, &storedPrevHash,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", nil // Step not found, return empty hashes
		}
		return "", "", fmt.Errorf("failed to query step hashes by ID: %w", err)
	}

	hash = ""
	if storedHash.Valid {
		hash = storedHash.String
	}

	prevHash = ""
	if storedPrevHash.Valid {
		prevHash = storedPrevHash.String
	}

	return hash, prevHash, nil
}
