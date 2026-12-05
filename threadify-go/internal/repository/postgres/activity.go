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
		var id, activityType, threadIDVal string
		var stepID, userID, actor, actorService, role, permissions, grantedBy, grantedAt, method sql.NullString
		var payload sql.NullString
		var recordedAt sql.NullTime

		err := rows.Scan(
			&id,
			&activityType,
			&threadIDVal,
			&stepID,
			&userID,
			&actor,
			&actorService,
			&role,
			&permissions,
			&grantedBy,
			&grantedAt,
			&method,
			&payload,
			&recordedAt,
		)

		if err != nil {
			continue // Skip invalid entries
		}

		// Build activity map
		activity := map[string]interface{}{
			"id":        id,
			"type":      activityType,
			"thread_id": threadIDVal,
		}

		// Add optional fields
		if stepID.Valid {
			activity["step_id"] = stepID.String
		}
		if userID.Valid {
			activity["user_id"] = userID.String
		}
		if actor.Valid {
			activity["actor"] = actor.String
		}
		if actorService.Valid {
			activity["actor_service"] = actorService.String
		}
		if role.Valid {
			activity["role"] = role.String
		}
		if permissions.Valid {
			activity["permissions"] = permissions.String
		}
		if grantedBy.Valid {
			activity["granted_by"] = grantedBy.String
		}
		if grantedAt.Valid {
			activity["granted_at"] = grantedAt.String
		}
		if method.Valid {
			activity["method"] = method.String
		}
		if recordedAt.Valid {
			activity["timestamp"] = recordedAt.Time.Format("2006-01-02T15:04:05Z07:00")
		}

		// Parse payload if present
		if payload.Valid && payload.String != "" {
			var payloadData map[string]interface{}
			if err := json.Unmarshal([]byte(payload.String), &payloadData); err == nil {
				// Merge payload fields into activity
				for k, v := range payloadData {
					if _, exists := activity[k]; !exists {
						activity[k] = v
					}
				}
			}
		}

		activities = append(activities, activity)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows error: %w", err)
	}

	return activities, nil
}

// activityRow holds the fields of a single step_recorded activity needed for chain verification.
type activityRow struct {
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
	recordedAt   time.Time
}

// VerifyActivityChain verifies the cryptographic integrity of a thread's
// secret-free SHA3-256 step hash chain and its hybrid Ed25519 + ML-DSA-65 seal.
//
// IMPORTANT: it must NOT rely on recorded_at ordering to reconstruct chain sequence.
// With concurrent writers, multiple rows can be committed within microseconds of each
// other, meaning recorded_at order can differ from hash-chain order. Instead we load
// all rows into a map keyed by prev_hash and walk the chain from the genesis event —
// exactly mirroring how the chain was originally built.
func (r *ActivityRepository) VerifyActivityChain(ctx context.Context, threadID string) (*domain.HashChainStatus, error) {
	status := &domain.HashChainStatus{
		Verified:          true,
		LastVerifiedAt:    time.Now().UTC(),
		Algorithm:         ledger.CombinedAlgorithm,
		SignatureVerified: false,
	}

	// Load thread tip, count, status, and hybrid PQ seal first so total-deletion
	// tampering (DELETE FROM thread_activities) is always caught.
	var (
		threadLastHash   string
		threadEventCount int
		threadStatus     string
		sealRaw          []byte
	)
	err := r.pool.QueryRow(ctx, `
		SELECT COALESCE(last_hash, ''), hash_event_count, COALESCE(status, 'active'), integrity_seal
		FROM threads
		WHERE id = $1`,
		threadID,
	).Scan(&threadLastHash, &threadEventCount, &threadStatus, &sealRaw)
	if errors.Is(err, pgx.ErrNoRows) {
		status.Verified = false
		errMsg := "Thread record not found for activity chain"
		status.Error = &errMsg
		return status, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to query thread integrity seal: %w", err)
	}

	// Load every step_recorded row for this thread.
	query := `
		SELECT 
			COALESCE(hash, '') as hash,
			COALESCE(prev_hash, '') as prev_hash,
			thread_id,
			COALESCE(payload->>'step_uuid', '') as step_uuid,
			COALESCE(payload->>'step_name', '') as step_name,
			COALESCE(status, '') as status,
			COALESCE(actor, '') as actor,
			COALESCE(actor_service, '') as actor_service,
			COALESCE(content_hash, '') as content_hash,
			COALESCE(payload->>'context', '') as context_json,
			recorded_at
		FROM thread_activities 
		WHERE thread_id = $1 
		AND activity_type = 'step_recorded'
	`

	rows, err := r.pool.Query(ctx, query, threadID)
	if err != nil {
		return nil, fmt.Errorf("failed to query activity chain: %w", err)
	}
	defer rows.Close()

	// Build a map keyed by prevHash so we can walk forward from "".
	byPrevHash := make(map[string]*activityRow)
	totalRows := 0

	for rows.Next() {
		var storedHash, storedPrevHash, tid, stepUUID, stepName, stepStatus, actor, actorService, contentHash, contextJSON string
		var recordedAt time.Time

		if err := rows.Scan(&storedHash, &storedPrevHash, &tid, &stepUUID, &stepName, &stepStatus, &actor, &actorService, &contentHash, &contextJSON, &recordedAt); err != nil {
			return nil, fmt.Errorf("failed to scan row: %w", err)
		}
		totalRows++

		if !ledger.IsValidStepHashFormat(storedHash) {
			t := recordedAt
			errMsg := "Invalid or unsupported step hash format"
			status.Verified = false
			status.BrokenAt = &t
			status.Error = &errMsg
			status.TotalEvents = totalRows
			return status, nil
		}

		row := &activityRow{
			hash:         storedHash,
			prevHash:     storedPrevHash,
			threadID:     tid,
			stepUUID:     stepUUID,
			stepName:     stepName,
			status:       stepStatus,
			actor:        actor,
			actorService: actorService,
			contentHash:  contentHash,
			contextJSON:  contextJSON,
			recordedAt:   recordedAt,
		}
		if _, exists := byPrevHash[storedPrevHash]; !exists {
			byPrevHash[storedPrevHash] = row
		}
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows error: %w", err)
	}

	if totalRows == 0 {
		status.TotalEvents = 0
		if threadEventCount > 0 || threadLastHash != "" || len(sealRaw) > 0 {
			status.Verified = false
			errMsg := fmt.Sprintf("Activity records missing: thread recorded %d events, activity log has 0", threadEventCount)
			status.Error = &errMsg
		}
		return status, nil
	}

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

		expectedContentHash := ledger.ContentHash(row.contextJSON)
		if row.contentHash != expectedContentHash {
			t := row.recordedAt
			status.Verified = false
			status.BrokenAt = &t
			errMsg := "Step context tampering detected"
			status.Error = &errMsg
			status.TotalEvents = eventCount
			return status, nil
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
			t := row.recordedAt
			status.Verified = false
			status.BrokenAt = &t
			errMsg := "Hash tampering detected"
			status.Error = &errMsg
			status.TotalEvents = eventCount
			return status, nil
		}

		prevHash = row.hash
	}

	status.TotalEvents = totalRows

	// If we traversed fewer events than exist in the DB the chain has gaps or forks.
	if eventCount != totalRows {
		status.Verified = false
		errMsg := fmt.Sprintf("Chain incomplete: traversed %d of %d events (disconnected or duplicate prev_hash)", eventCount, totalRows)
		status.Error = &errMsg
		return status, nil
	}

	if threadLastHash != prevHash {
		status.Verified = false
		errMsg := "Chain tip mismatch with thread last_hash (possible tail truncation)"
		status.Error = &errMsg
		return status, nil
	}
	if threadEventCount != eventCount {
		status.Verified = false
		errMsg := fmt.Sprintf("Event count mismatch: thread recorded %d events, activity log has %d", threadEventCount, eventCount)
		status.Error = &errMsg
		return status, nil
	}

	if len(sealRaw) == 0 {
		status.Verified = false
		status.SignatureVerified = false
		errMsg := "Thread integrity seal is missing"
		status.Error = &errMsg
		return status, nil
	}

	var seal ledger.Seal
	if err := json.Unmarshal(sealRaw, &seal); err != nil {
		status.Verified = false
		status.SignatureVerified = false
		errMsg := fmt.Sprintf("Invalid thread integrity seal: %v", err)
		status.Error = &errMsg
		return status, nil
	}
	status.KeyID = seal.KeyID
	status.Seal = seal
	if parsed, err := time.Parse(time.RFC3339Nano, seal.Payload.SealedAt); err == nil {
		t := parsed.UTC()
		status.SealedAt = &t
	}

	if r.signingKeys == nil {
		status.Verified = false
		status.SignatureVerified = false
		errMsg := "Signing key repository is not configured"
		status.Error = &errMsg
		return status, nil
	}

	pub, err := r.signingKeys.GetPublicKey(ctx, seal.KeyID)
	if err != nil {
		return nil, fmt.Errorf("failed to load signing public key %q: %w", seal.KeyID, err)
	}
	if err := ledger.VerifySeal(pub, &seal); err != nil {
		status.Verified = false
		status.SignatureVerified = false
		errMsg := fmt.Sprintf("Thread integrity seal verification failed: %v", err)
		status.Error = &errMsg
		return status, nil
	}

	if seal.Payload.ThreadID != threadID ||
		seal.Payload.LastHash != prevHash ||
		seal.Payload.EventCount != eventCount ||
		seal.Payload.Status != threadStatus {
		status.Verified = false
		status.SignatureVerified = false
		errMsg := "Thread integrity seal payload does not match verified chain state"
		status.Error = &errMsg
		return status, nil
	}

	status.Verified = true
	status.SignatureVerified = true
	return status, nil
}

// VerifyStepHash verifies the cryptographic integrity of a single step using
// the secret-free SHA3-256 step hash chain.
// Returns true if the step's hash is valid, false otherwise.
func (r *ActivityRepository) VerifyStepHash(ctx context.Context, threadID, stepName, idempotencyKey string) (bool, string, error) {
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

	err := r.pool.QueryRow(ctx, query, threadID, stepName, idempotencyKey).Scan(
		&storedHash, &storedPrevHash, &stepUUID, &storedStepName, &stepStatus, &actor, &actorService, &contentHash, &contextJSON, &recordedAt,
	)
	if err != nil {
		// Step not found in activity log - can't verify
		return false, "Step not found in activity log", nil
	}

	if !storedHash.Valid || storedHash.String == "" {
		return false, "Hash not found", nil
	}

	if !ledger.IsValidStepHashFormat(storedHash.String) {
		return false, "Invalid or unsupported step hash format", nil
	}

	expectedContentHash := ledger.ContentHash(contextJSON.String)
	if contentHash.String != expectedContentHash {
		return false, "Context hash mismatch - data tampering detected", nil
	}

	prevHash := ""
	if storedPrevHash.Valid {
		prevHash = storedPrevHash.String
	}

	expectedHash := ledger.StepHash(ledger.StepHashInput{
		PrevHash:     prevHash,
		ThreadID:     threadID,
		StepUUID:     stepUUID.String,
		StepName:     storedStepName.String,
		Status:       stepStatus.String,
		Actor:        actor.String,
		ActorService: actorService.String,
		ContentHash:  contentHash.String,
		RecordedAt:   recordedAt,
	})
	if storedHash.String != expectedHash {
		return false, "Hash mismatch - data tampering detected", nil
	}

	return true, "", nil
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
