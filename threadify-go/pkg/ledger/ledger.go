// Package ledger implements Threadify's tamper-evident thread integrity chain:
//
//  1. Unkeyed SHA3-256 step hash chain binding every step/action inside a thread
//     without requiring any shared secret for verification.
//  2. Hybrid post-quantum asymmetric seals (Ed25519 + NIST FIPS 204 ML-DSA-65)
//     over each thread's chain tip, event count, and status.
//
// Whole threads can still be deleted per retention/deletion policy, while the
// content of any surviving thread is cryptographically immutable and externally
// verifiable using only the Engine's published public keys.
package ledger

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha3"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

const (
	// HashPrefix identifies unkeyed SHA3-256 step hashes.
	HashPrefix = "sha3-256:"
	// HashVersion is stored in threads.hash_version.
	HashVersion = "sha3-256"
	// SealVersion is the schema version for Threadify hybrid PQ thread seals.
	SealVersion = 1
	// SealAlgorithm identifies the hybrid classical + post-quantum signature suite.
	SealAlgorithm = "ed25519+mldsa65"
	// CombinedAlgorithm is reported in verification status for chain + seal.
	CombinedAlgorithm = "sha3-256+ed25519+mldsa65"
	// StepDomain separates step hash chain inputs from any other hashed value.
	StepDomain = "threadify.ledger.step.v1"
	// ActivityDomain separates non-step ledger activity hashes (violations, denials)
	// from step_recorded hashes.
	ActivityDomain = "threadify.ledger.activity.v1"
	// SealDomain separates thread ledger seals from any other signed message.
	SealDomain = "threadify.ledger.seal.v1"
	// ContentDomain separates step context content hashes from other SHA3-256 digests.
	ContentDomain = "threadify.ledger.content.v1"

	seedBundleSize = ed25519.SeedSize + mldsa.PrivateKeySize // 32 + 32 = 64 bytes
)

// PublicKey holds the public half of a hybrid Ed25519 + ML-DSA-65 signing key.
type PublicKey struct {
	KeyID       string    `json:"kid"`
	Algorithm   string    `json:"alg"`
	Ed25519Pub  string    `json:"ed25519"`  // base64url (no padding)
	MLDSA65Pub  string    `json:"mldsa65"`  // base64url (no padding)
	Status      string    `json:"status"`   // "active" or "retired"
	CreatedAt   time.Time `json:"createdAt"`
	RetiredAt   *time.Time `json:"retiredAt,omitempty"`
}

// KeyPair holds an in-memory active hybrid signing key.
type KeyPair struct {
	KeyID      string
	Algorithm  string
	Ed25519    ed25519.PrivateKey
	MLDSA65    *mldsa.PrivateKey
	CreatedAt  time.Time
}

// SealPayload is the canonical thread state bound by the hybrid signature.
type SealPayload struct {
	ThreadID   string `json:"threadId"`
	LastHash   string `json:"lastHash"`
	EventCount int    `json:"eventCount"`
	Status     string `json:"status"`
	SealedAt   string `json:"sealedAt"` // RFC3339Nano UTC
	KeyID      string `json:"keyId"`
}

// Seal is a self-contained hybrid Ed25519 + ML-DSA-65 signature over a thread tip.
type Seal struct {
	Version    int         `json:"version"`
	Algorithm  string      `json:"algorithm"`
	KeyID      string      `json:"keyId"`
	Payload    SealPayload `json:"payload"`
	Ed25519Sig string      `json:"ed25519Sig"` // base64url (no padding)
	MLDSA65Sig string      `json:"mldsa65Sig"` // base64url (no padding)
}

// StepHashInput holds all immutable fields bound by a step_recorded SHA3-256 hash.
type StepHashInput struct {
	PrevHash     string
	ThreadID     string
	StepUUID     string
	StepName     string
	Status       string
	Actor        string
	ActorService string
	ContentHash  string
	RecordedAt   time.Time
}

// ActivityHashInput holds all immutable fields bound by a non-step ledger event
// (such as validation_result or step_denied) in the thread SHA3-256 hash chain.
type ActivityHashInput struct {
	PrevHash     string
	ThreadID     string
	ActivityType string
	StepID       string
	Status       string
	Actor        string
	ActorService string
	ContentHash  string
	RecordedAt   time.Time
}

func writeLengthPrefixed(dst io.Writer, field string) {
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(field)))
	_, _ = dst.Write(lenBuf[:])
	_, _ = dst.Write([]byte(field))
}

// ContentHash computes a deterministic SHA3-256 digest of a step's JSON context.
// Empty inputs or empty JSON objects ("{}") return "".
// Valid JSON is canonicalized (recursive sorted map keys via encoding/json) so
// whitespace or key-order differences produce identical digests.
func ContentHash(contextJSON string) string {
	trimmed := strings.TrimSpace(contextJSON)
	if trimmed == "" || trimmed == "{}" || trimmed == "null" {
		return ""
	}
	canonical := []byte(trimmed)
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
		if m, ok := parsed.(map[string]any); ok && len(m) == 0 {
			return ""
		}
		if b, err := json.Marshal(parsed); err == nil {
			canonical = b
		}
	}
	h := sha3.New256()
	writeLengthPrefixed(h, ContentDomain)
	writeLengthPrefixed(h, string(canonical))
	var sum [32]byte
	h.Sum(sum[:0])
	return HashPrefix + hex.EncodeToString(sum[:])
}

// ContentHashFromMap computes ContentHash directly from a context map.
func ContentHashFromMap(ctx map[string]any) string {
	if len(ctx) == 0 {
		return ""
	}
	b, err := json.Marshal(ctx)
	if err != nil {
		return ""
	}
	return ContentHash(string(b))
}

// StepHash computes the deterministic, secret-free SHA3-256 hash linking a
// step_recorded event to its predecessor in the thread chain using unambiguous
// length-prefixed framing.
func StepHash(in StepHashInput) string {
	ts := in.RecordedAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	h := sha3.New256()
	writeLengthPrefixed(h, StepDomain)
	writeLengthPrefixed(h, in.PrevHash)
	writeLengthPrefixed(h, in.ThreadID)
	writeLengthPrefixed(h, in.StepUUID)
	writeLengthPrefixed(h, in.StepName)
	writeLengthPrefixed(h, in.Status)
	writeLengthPrefixed(h, in.Actor)
	writeLengthPrefixed(h, in.ActorService)
	writeLengthPrefixed(h, in.ContentHash)
	writeLengthPrefixed(h, ts)
	var sum [32]byte
	h.Sum(sum[:0])
	return HashPrefix + hex.EncodeToString(sum[:])
}

// ActivityHash computes the deterministic, secret-free SHA3-256 hash linking a
// non-step ledger event (e.g. validation_result, step_denied) to its predecessor
// in the thread chain using unambiguous length-prefixed framing.
func ActivityHash(in ActivityHashInput) string {
	ts := in.RecordedAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	h := sha3.New256()
	writeLengthPrefixed(h, ActivityDomain)
	writeLengthPrefixed(h, in.PrevHash)
	writeLengthPrefixed(h, in.ThreadID)
	writeLengthPrefixed(h, in.ActivityType)
	writeLengthPrefixed(h, in.StepID)
	writeLengthPrefixed(h, in.Status)
	writeLengthPrefixed(h, in.Actor)
	writeLengthPrefixed(h, in.ActorService)
	writeLengthPrefixed(h, in.ContentHash)
	writeLengthPrefixed(h, ts)
	var sum [32]byte
	h.Sum(sum[:0])
	return HashPrefix + hex.EncodeToString(sum[:])
}

// IsValidStepHashFormat reports whether a hash uses the SHA3-256 ledger format.
func IsValidStepHashFormat(h string) bool {
	if !strings.HasPrefix(h, HashPrefix) {
		return false
	}
	hexPart := strings.TrimPrefix(h, HashPrefix)
	if len(hexPart) != 64 {
		return false
	}
	_, err := hex.DecodeString(hexPart)
	return err == nil
}

// GenerateKeyPair creates a fresh hybrid Ed25519 + ML-DSA-65 keypair.
func GenerateKeyPair() (*KeyPair, error) {
	_, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate ed25519 key: %w", err)
	}
	mlPriv, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		return nil, fmt.Errorf("generate mldsa65 key: %w", err)
	}
	kp := &KeyPair{
		Algorithm: SealAlgorithm,
		Ed25519:   edPriv,
		MLDSA65:   mlPriv,
		CreatedAt: time.Now().UTC(),
	}
	kp.KeyID = deriveKeyID(edPriv.Public().(ed25519.PublicKey), mlPriv.PublicKey().Bytes())
	return kp, nil
}

// KeyPairFromSeeds reconstructs a KeyPair from its 64-byte concatenated seeds
// (32-byte Ed25519 seed || 32-byte ML-DSA-65 seed).
func KeyPairFromSeeds(seeds []byte, createdAt time.Time) (*KeyPair, error) {
	if len(seeds) != seedBundleSize {
		return nil, fmt.Errorf("invalid signing seed length: got %d, want %d", len(seeds), seedBundleSize)
	}
	edPriv := ed25519.NewKeyFromSeed(seeds[:ed25519.SeedSize])
	mlPriv, err := mldsa.NewPrivateKey(mldsa.MLDSA65(), seeds[ed25519.SeedSize:])
	if err != nil {
		return nil, fmt.Errorf("reconstruct mldsa65 key: %w", err)
	}
	kp := &KeyPair{
		Algorithm: SealAlgorithm,
		Ed25519:   edPriv,
		MLDSA65:   mlPriv,
		CreatedAt: createdAt.UTC(),
	}
	kp.KeyID = deriveKeyID(edPriv.Public().(ed25519.PublicKey), mlPriv.PublicKey().Bytes())
	return kp, nil
}

// SeedBundle returns the 64-byte seed pair (Ed25519 seed || ML-DSA-65 seed).
func (kp *KeyPair) SeedBundle() []byte {
	out := make([]byte, 0, seedBundleSize)
	out = append(out, kp.Ed25519.Seed()...)
	out = append(out, kp.MLDSA65.Bytes()...)
	return out
}

// Public returns the serializable public half of the keypair.
func (kp *KeyPair) Public(status string, retiredAt *time.Time) PublicKey {
	if status == "" {
		status = "active"
	}
	edPub := kp.Ed25519.Public().(ed25519.PublicKey)
	mlPub := kp.MLDSA65.PublicKey().Bytes()
	return PublicKey{
		KeyID:      kp.KeyID,
		Algorithm:  kp.Algorithm,
		Ed25519Pub: base64.RawURLEncoding.EncodeToString(edPub),
		MLDSA65Pub: base64.RawURLEncoding.EncodeToString(mlPub),
		Status:     status,
		CreatedAt:  kp.CreatedAt.UTC(),
		RetiredAt:  retiredAt,
	}
}

// PublicJSON marshals the public key fields for database storage.
func (p PublicKey) PublicJSON() ([]byte, error) {
	return json.Marshal(p)
}

func deriveKeyID(edPub, mlPub []byte) string {
	h := sha3.New256()
	_, _ = h.Write([]byte("threadify.keyid.v1\n"))
	_, _ = h.Write(edPub)
	_, _ = h.Write(mlPub)
	var sum [32]byte
	h.Sum(sum[:0])
	return "tk_" + hex.EncodeToString(sum[:8])
}

func canonicalSealBytes(p SealPayload) []byte {
	var buf strings.Builder
	write := func(s string) {
		var lenBuf [4]byte
		binary.BigEndian.PutUint32(lenBuf[:], uint32(len(s)))
		buf.Write(lenBuf[:])
		buf.WriteString(s)
	}
	write(SealDomain)
	write(p.ThreadID)
	write(p.LastHash)
	write(strconv.Itoa(p.EventCount))
	write(p.Status)
	write(p.SealedAt)
	write(p.KeyID)
	return []byte(buf.String())
}

// SignSeal produces a hybrid Ed25519 + ML-DSA-65 seal over the given thread payload.
func (kp *KeyPair) SignSeal(payload SealPayload) (*Seal, error) {
	if kp == nil || kp.Ed25519 == nil || kp.MLDSA65 == nil {
		return nil, errors.New("signing keypair is not initialized")
	}
	if payload.ThreadID == "" || payload.LastHash == "" {
		return nil, errors.New("seal payload requires threadId and lastHash")
	}
	if payload.SealedAt == "" {
		payload.SealedAt = time.Now().UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	}
	payload.KeyID = kp.KeyID

	msg := canonicalSealBytes(payload)
	edSig := ed25519.Sign(kp.Ed25519, msg)
	mlSig, err := kp.MLDSA65.Sign(rand.Reader, msg, nil)
	if err != nil {
		return nil, fmt.Errorf("sign mldsa65 seal: %w", err)
	}
	return &Seal{
		Version:    SealVersion,
		Algorithm:  SealAlgorithm,
		KeyID:      kp.KeyID,
		Payload:    payload,
		Ed25519Sig: base64.RawURLEncoding.EncodeToString(edSig),
		MLDSA65Sig: base64.RawURLEncoding.EncodeToString(mlSig),
	}, nil
}

// VerifySeal verifies both the Ed25519 and ML-DSA-65 signatures on a thread seal.
// Both signatures must be valid; if either fails, VerifySeal returns an error.
func VerifySeal(pub *PublicKey, seal *Seal) error {
	if err := validateSealHeader(pub, seal); err != nil {
		return err
	}
	edPub, mlPub, err := decodeSealPublicKeys(pub)
	if err != nil {
		return err
	}
	edSig, mlSig, err := decodeSealSignatures(seal)
	if err != nil {
		return err
	}

	msg := canonicalSealBytes(seal.Payload)
	if !ed25519.Verify(edPub, msg, edSig) {
		return errors.New("ed25519 seal signature verification failed")
	}
	if err := mldsa.Verify(mlPub, msg, mlSig, nil); err != nil {
		return fmt.Errorf("mldsa65 seal signature verification failed: %w", err)
	}
	return nil
}

func validateSealHeader(pub *PublicKey, seal *Seal) error {
	if pub == nil {
		return errors.New("public key not found for seal")
	}
	if seal == nil {
		return errors.New("thread seal is missing")
	}
	if seal.Version != SealVersion {
		return fmt.Errorf("unsupported seal version %d", seal.Version)
	}
	if seal.Algorithm != SealAlgorithm {
		return fmt.Errorf("unsupported seal algorithm %q", seal.Algorithm)
	}
	if seal.KeyID == "" || seal.KeyID != pub.KeyID || seal.Payload.KeyID != pub.KeyID {
		return errors.New("seal keyId mismatch")
	}
	return nil
}

func decodeSealPublicKeys(pub *PublicKey) (ed25519.PublicKey, *mldsa.PublicKey, error) {
	edPubBytes, err := base64.RawURLEncoding.DecodeString(pub.Ed25519Pub)
	if err != nil || len(edPubBytes) != ed25519.PublicKeySize {
		return nil, nil, errors.New("invalid ed25519 public key")
	}
	mlPubBytes, err := base64.RawURLEncoding.DecodeString(pub.MLDSA65Pub)
	if err != nil {
		return nil, nil, errors.New("invalid mldsa65 public key encoding")
	}
	mlPub, err := mldsa.NewPublicKey(mldsa.MLDSA65(), mlPubBytes)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid mldsa65 public key: %w", err)
	}
	return ed25519.PublicKey(edPubBytes), mlPub, nil
}

func decodeSealSignatures(seal *Seal) ([]byte, []byte, error) {
	edSig, err := base64.RawURLEncoding.DecodeString(seal.Ed25519Sig)
	if err != nil || len(edSig) != ed25519.SignatureSize {
		return nil, nil, errors.New("invalid ed25519 signature encoding")
	}
	mlSig, err := base64.RawURLEncoding.DecodeString(seal.MLDSA65Sig)
	if err != nil {
		return nil, nil, errors.New("invalid mldsa65 signature encoding")
	}
	return edSig, mlSig, nil
}

// DeriveMasterKey derives a 32-byte AES-256-GCM wrapping key from a passphrase
// or hex/base64 secret string (e.g. THREADIFY_SIGNING_MASTER_KEY).
func DeriveMasterKey(secret string) []byte {
	sum := sha3.Sum256([]byte("threadify.signing.kek.v1\n" + secret))
	return sum[:]
}

// EncryptSeeds wraps a 64-byte seed bundle with AES-256-GCM using a 32-byte KEK.
func EncryptSeeds(kek, seeds []byte) ([]byte, error) {
	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, seeds, []byte(SealAlgorithm)), nil
}

// DecryptSeeds unwraps an AES-256-GCM encrypted seed bundle.
func DecryptSeeds(kek, ciphertext []byte) ([]byte, error) {
	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	ns := gcm.NonceSize()
	if len(ciphertext) < ns+gcm.Overhead() {
		return nil, errors.New("encrypted signing seed is truncated")
	}
	return gcm.Open(nil, ciphertext[:ns], ciphertext[ns:], []byte(SealAlgorithm))
}
