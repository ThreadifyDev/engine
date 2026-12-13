package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/pkg/ledger"
)

const signingKeyAdvisoryLockSQL = `SELECT pg_advisory_xact_lock(hashtextextended('threadify:signing_keys', 0))`

// SigningKeyRepository manages Engine-wide hybrid Ed25519 + ML-DSA-65 signing
// keys stored in PostgreSQL. Private seeds are optionally encrypted at rest
// with AES-256-GCM when a master secret (THREADIFY_SIGNING_MASTER_KEY) is
// provided. Public keys are retained forever so historical thread seals remain
// verifiable even after key rotation.
type SigningKeyRepository struct {
	pool      *pgxpool.Pool
	masterKey []byte

	mu       sync.RWMutex
	active   *ledger.KeyPair
	pubCache map[string]*ledger.PublicKey
}

// NewSigningKeyRepository creates a SigningKeyRepository. When secret is
// non-empty, a 32-byte AES-256-GCM wrapping key is derived via
// ledger.DeriveMasterKey(secret).
func NewSigningKeyRepository(pool *pgxpool.Pool, secret string) *SigningKeyRepository {
	var masterKey []byte
	if trimmed := strings.TrimSpace(secret); trimmed != "" {
		masterKey = ledger.DeriveMasterKey(trimmed)
	}
	return &SigningKeyRepository{
		pool:      pool,
		masterKey: masterKey,
		pubCache:  make(map[string]*ledger.PublicKey),
	}
}

// EnsureActiveKey returns the active hybrid signing keypair, loading it from
// PostgreSQL or generating and persisting a fresh keypair under an advisory
// transaction lock if none exists yet.
func (r *SigningKeyRepository) EnsureActiveKey(ctx context.Context) (*ledger.KeyPair, error) {
	r.mu.RLock()
	if r.active != nil {
		kp := r.active
		r.mu.RUnlock()
		return kp, nil
	}
	r.mu.RUnlock()

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active != nil {
		return r.active, nil
	}
	if r.pool == nil {
		return nil, errors.New("signing key repository pool is nil")
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin signing key tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, signingKeyAdvisoryLockSQL); err != nil {
		return nil, fmt.Errorf("acquire signing key lock: %w", err)
	}

	kp, err := r.loadOrCreateActiveKeyTx(ctx, tx)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit signing key tx: %w", err)
	}

	pub := kp.Public("active", nil)
	r.active = kp
	r.pubCache[kp.KeyID] = &pub
	return kp, nil
}

func (r *SigningKeyRepository) loadOrCreateActiveKeyTx(ctx context.Context, tx pgx.Tx) (*ledger.KeyPair, error) {
	var (
		keyID       string
		algorithm   string
		privateSeed []byte
		encrypted   bool
		createdAt   time.Time
	)
	err := tx.QueryRow(ctx, `
		SELECT key_id, algorithm, private_seed, encrypted, created_at
		FROM signing_keys
		WHERE status = 'active'
		ORDER BY created_at DESC
		LIMIT 1`,
	).Scan(&keyID, &algorithm, &privateSeed, &encrypted, &createdAt)

	switch {
	case err == nil:
		return r.unwrapKeyPair(keyID, algorithm, privateSeed, encrypted, createdAt)
	case errors.Is(err, pgx.ErrNoRows):
		return r.insertFreshActiveKeyTx(ctx, tx)
	default:
		return nil, fmt.Errorf("query active signing key: %w", err)
	}
}

// GetPublicKey loads the public half of a signing key by its key ID. It checks
// the in-memory cache first and never reads private_seed from the database.
// Returns (nil, nil) if the key ID does not exist.
func (r *SigningKeyRepository) GetPublicKey(ctx context.Context, keyID string) (*ledger.PublicKey, error) {
	if keyID == "" {
		return nil, nil
	}

	r.mu.RLock()
	if cached, ok := r.pubCache[keyID]; ok && cached != nil {
		cp := clonePublicKey(cached)
		r.mu.RUnlock()
		return cp, nil
	}
	r.mu.RUnlock()

	if r.pool == nil {
		return nil, nil
	}

	var (
		pubRaw    []byte
		status    string
		createdAt time.Time
		retiredAt *time.Time
	)
	err := r.pool.QueryRow(ctx, `
		SELECT public_key, status, created_at, retired_at
		FROM signing_keys
		WHERE key_id = $1`,
		keyID,
	).Scan(&pubRaw, &status, &createdAt, &retiredAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query signing public key %q: %w", keyID, err)
	}

	pub, err := parsePublicKeyRow(pubRaw, status, createdAt, retiredAt)
	if err != nil {
		return nil, fmt.Errorf("decode signing public key %q: %w", keyID, err)
	}

	r.mu.Lock()
	r.pubCache[keyID] = clonePublicKey(pub)
	r.mu.Unlock()

	return pub, nil
}

// ListPublicKeys returns all signing public keys (active and retired), ordered
// newest first. It never reads private_seed.
func (r *SigningKeyRepository) ListPublicKeys(ctx context.Context) ([]ledger.PublicKey, error) {
	keys := make([]ledger.PublicKey, 0)
	if r.pool == nil {
		return keys, nil
	}

	rows, err := r.pool.Query(ctx, `
		SELECT public_key, status, created_at, retired_at
		FROM signing_keys
		ORDER BY created_at DESC`,
	)
	if err != nil {
		return nil, fmt.Errorf("list signing public keys: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			pubRaw    []byte
			status    string
			createdAt time.Time
			retiredAt *time.Time
		)
		if err := rows.Scan(&pubRaw, &status, &createdAt, &retiredAt); err != nil {
			return nil, fmt.Errorf("scan signing public key: %w", err)
		}
		pub, err := parsePublicKeyRow(pubRaw, status, createdAt, retiredAt)
		if err != nil {
			return nil, fmt.Errorf("decode signing public key: %w", err)
		}
		keys = append(keys, *pub)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate signing public keys: %w", err)
	}
	return keys, nil
}

// RotateKey retires the current active signing key (clearing its private_seed
// while retaining its public_key forever) and generates a new active keypair
// atomically under an advisory lock in a single pipelined round-trip.
func (r *SigningKeyRepository) RotateKey(ctx context.Context) (*ledger.KeyPair, error) {
	// Pre-generate hybrid PQ keypair (Ed25519 + ML-DSA-65) before acquiring mutex or DB lock.
	kp, err := ledger.GenerateKeyPair()
	if err != nil {
		return nil, fmt.Errorf("generate signing keypair: %w", err)
	}
	pub := kp.Public("active", nil)
	pubJSON, err := pub.PublicJSON()
	if err != nil {
		return nil, fmt.Errorf("marshal signing public key: %w", err)
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.pool == nil {
		return nil, errors.New("signing key repository pool is nil")
	}

	storedSeed, encrypted, err := r.wrapSeeds(kp.SeedBundle())
	if err != nil {
		return nil, err
	}

	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire rotate signing key conn: %w", err)
	}
	defer releaseSigningKeyConn(conn)

	retired, err := execRotateKeyBatch(ctx, conn, kp, pubJSON, storedSeed, encrypted)
	if err != nil {
		return nil, err
	}

	r.markRetiredKeysInCache(retired)
	r.active = kp
	r.pubCache[kp.KeyID] = &pub
	return kp, nil
}

type retiredSigningKey struct {
	keyID     string
	retiredAt time.Time
}

func releaseSigningKeyConn(conn *pgxpool.Conn) {
	if conn.Conn().PgConn().TxStatus() != 'I' {
		rbCtx, rbCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, _ = conn.Exec(rbCtx, "ROLLBACK")
		rbCancel()
	}
	conn.Release()
}

func execRotateKeyBatch(
	ctx context.Context,
	conn *pgxpool.Conn,
	kp *ledger.KeyPair,
	pubJSON, storedSeed []byte,
	encrypted bool,
) ([]retiredSigningKey, error) {
	batch := &pgx.Batch{}
	batch.Queue("BEGIN")
	batch.Queue(signingKeyAdvisoryLockSQL)
	batch.Queue(`
		WITH retired AS (
			UPDATE signing_keys
			SET status = 'retired', retired_at = NOW(), private_seed = NULL
			WHERE status = 'active'
			RETURNING key_id, retired_at
		),
		ins AS (
			INSERT INTO signing_keys (key_id, algorithm, public_key, private_seed, encrypted, status, created_at)
			VALUES ($1, $2, $3::jsonb, $4, $5, 'active', $6)
		)
		SELECT key_id, retired_at FROM retired`,
		kp.KeyID, kp.Algorithm, pubJSON, storedSeed, encrypted, kp.CreatedAt.UTC(),
	)
	batch.Queue("COMMIT")

	br := conn.SendBatch(ctx, batch)
	_, errBegin := br.Exec()
	_, errLock := br.Exec()
	rows, errRotate := br.Query()
	var (
		retired []retiredSigningKey
		errScan error
	)
	if errRotate == nil {
		retired, errScan = scanRetiredSigningKeys(rows)
	}
	_, errCommit := br.Exec()
	errClose := br.Close()

	if err := firstRotateKeyError(errBegin, errLock, errRotate, errScan, errCommit, errClose); err != nil {
		return nil, err
	}
	return retired, nil
}

func scanRetiredSigningKeys(rows pgx.Rows) ([]retiredSigningKey, error) {
	defer rows.Close()
	var retired []retiredSigningKey
	for rows.Next() {
		var rr retiredSigningKey
		if err := rows.Scan(&rr.keyID, &rr.retiredAt); err != nil {
			return nil, err
		}
		retired = append(retired, rr)
	}
	return retired, rows.Err()
}

func firstRotateKeyError(errBegin, errLock, errRotate, errScan, errCommit, errClose error) error {
	stages := []struct {
		err error
		msg string
	}{
		{errBegin, "begin rotate signing key tx"},
		{errLock, "acquire signing key lock"},
		{errRotate, "rotate signing key"},
		{errScan, "scan retired signing key"},
		{errCommit, "commit rotate signing key tx"},
		{errClose, "close rotate signing key batch"},
	}
	for _, s := range stages {
		if s.err != nil {
			return fmt.Errorf("%s: %w", s.msg, s.err)
		}
	}
	return nil
}

func (r *SigningKeyRepository) markRetiredKeysInCache(retired []retiredSigningKey) {
	for _, rr := range retired {
		if cached, ok := r.pubCache[rr.keyID]; ok && cached != nil {
			t := rr.retiredAt.UTC()
			cached.Status = "retired"
			cached.RetiredAt = &t
		}
	}
}

func (r *SigningKeyRepository) wrapSeeds(seeds []byte) ([]byte, bool, error) {
	if len(r.masterKey) == 0 {
		out := make([]byte, len(seeds))
		copy(out, seeds)
		return out, false, nil
	}
	enc, err := ledger.EncryptSeeds(r.masterKey, seeds)
	if err != nil {
		return nil, false, fmt.Errorf("encrypt signing key seeds: %w", err)
	}
	return enc, true, nil
}

func (r *SigningKeyRepository) unwrapKeyPair(keyID, algorithm string, privateSeed []byte, encrypted bool, createdAt time.Time) (*ledger.KeyPair, error) {
	if len(privateSeed) == 0 {
		return nil, fmt.Errorf("active signing key %q has no private seed", keyID)
	}
	seeds := privateSeed
	if encrypted {
		if len(r.masterKey) == 0 {
			return nil, fmt.Errorf("active signing key %q is encrypted; set THREADIFY_SIGNING_MASTER_KEY to decrypt", keyID)
		}
		var err error
		seeds, err = ledger.DecryptSeeds(r.masterKey, privateSeed)
		if err != nil {
			return nil, fmt.Errorf("decrypt signing key %q: %w", keyID, err)
		}
	}
	kp, err := ledger.KeyPairFromSeeds(seeds, createdAt)
	if err != nil {
		return nil, fmt.Errorf("reconstruct signing key %q: %w", keyID, err)
	}
	if kp.KeyID != keyID {
		return nil, fmt.Errorf("signing key ID mismatch: stored %q, derived %q", keyID, kp.KeyID)
	}
	if algorithm != "" && kp.Algorithm != algorithm {
		return nil, fmt.Errorf("signing key algorithm mismatch: stored %q, expected %q", algorithm, kp.Algorithm)
	}
	return kp, nil
}

func (r *SigningKeyRepository) insertFreshActiveKeyTx(ctx context.Context, tx pgx.Tx) (*ledger.KeyPair, error) {
	kp, err := ledger.GenerateKeyPair()
	if err != nil {
		return nil, fmt.Errorf("generate signing keypair: %w", err)
	}
	pub := kp.Public("active", nil)
	pubJSON, err := pub.PublicJSON()
	if err != nil {
		return nil, fmt.Errorf("marshal signing public key: %w", err)
	}
	storedSeed, encrypted, err := r.wrapSeeds(kp.SeedBundle())
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO signing_keys (key_id, algorithm, public_key, private_seed, encrypted, status, created_at)
		VALUES ($1, $2, $3::jsonb, $4, $5, 'active', $6)`,
		kp.KeyID, kp.Algorithm, pubJSON, storedSeed, encrypted, kp.CreatedAt.UTC(),
	); err != nil {
		return nil, fmt.Errorf("insert active signing key: %w", err)
	}
	return kp, nil
}

func parsePublicKeyRow(pubRaw []byte, status string, createdAt time.Time, retiredAt *time.Time) (*ledger.PublicKey, error) {
	var pub ledger.PublicKey
	if err := json.Unmarshal(pubRaw, &pub); err != nil {
		return nil, err
	}
	pub.Status = status
	pub.CreatedAt = createdAt.UTC()
	if retiredAt != nil {
		t := retiredAt.UTC()
		pub.RetiredAt = &t
	} else {
		pub.RetiredAt = nil
	}
	return &pub, nil
}

func clonePublicKey(src *ledger.PublicKey) *ledger.PublicKey {
	if src == nil {
		return nil
	}
	cp := *src
	if src.RetiredAt != nil {
		t := *src.RetiredAt
		cp.RetiredAt = &t
	}
	return &cp
}
