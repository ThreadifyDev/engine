package ledger

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestStepHashDeterministicAndSecretFree(t *testing.T) {
	ts := time.Date(2026, 12, 5, 18, 30, 0, 123456789, time.UTC)
	cHash := ContentHash(`{"b":2,"a":1}`)
	require.Equal(t, cHash, ContentHash(`{"a": 1, "b": 2}`))
	require.Equal(t, "", ContentHash(""))
	require.Equal(t, "", ContentHash("{}"))

	base := StepHashInput{
		PrevHash:     "",
		ThreadID:     "thread-1",
		StepUUID:     "step-1",
		StepName:     "take_payment",
		Status:       "success",
		Actor:        "user-1",
		ActorService: "billing",
		ContentHash:  cHash,
		RecordedAt:   ts,
	}
	h1 := StepHash(base)
	baseTrunc := base
	baseTrunc.RecordedAt = ts.Truncate(time.Microsecond)
	h2 := StepHash(baseTrunc)
	require.Equal(t, h1, h2)
	require.True(t, IsValidStepHashFormat(h1))
	require.False(t, IsValidStepHashFormat("hmac-sha256-v1:deadbeef"))

	// Any mutation (content, status, actor, actorService, delimiter shift) changes the hash.
	mutContent := base
	mutContent.ContentHash = ContentHash(`{"a":1,"b":3}`)
	require.NotEqual(t, h1, StepHash(mutContent))

	mutStatus := base
	mutStatus.Status = "failed"
	require.NotEqual(t, h1, StepHash(mutStatus))

	mutActor := base
	mutActor.Actor = "user-2"
	require.NotEqual(t, h1, StepHash(mutActor))

	// Length-prefixed framing prevents delimiter-shifting collisions.
	s1 := StepHash(StepHashInput{ThreadID: "a:b", StepUUID: "c", StepName: "d", RecordedAt: ts})
	s2 := StepHash(StepHashInput{ThreadID: "a", StepUUID: "b:c", StepName: "d", RecordedAt: ts})
	require.NotEqual(t, s1, s2)
}

func TestActivityHashDomainSeparationAndTamperDetection(t *testing.T) {
	ts := time.Date(2026, 12, 9, 19, 20, 0, 654321987, time.UTC)
	cHash := ContentHash(`{"rule":"max_amount","message":"exceeds limit"}`)
	require.Equal(t, cHash, ContentHash(`{"message": "exceeds limit", "rule": "max_amount"}`))

	base := ActivityHashInput{
		PrevHash:     "sha3-256:0000000000000000000000000000000000000000000000000000000000000001",
		ThreadID:     "thread-1",
		ActivityType: "step_denied",
		StepID:       "charge",
		Status:       "denied",
		Actor:        "user-1",
		ActorService: "rule_engine",
		ContentHash:  cHash,
		RecordedAt:   ts,
	}
	h1 := ActivityHash(base)
	require.True(t, IsValidStepHashFormat(h1))

	// Microsecond truncation parity with Postgres timestamps.
	trunc := base
	trunc.RecordedAt = ts.Truncate(time.Microsecond)
	require.Equal(t, h1, ActivityHash(trunc))

	// Strict domain separation from StepHash even with identical field strings.
	stepEquivalent := StepHash(StepHashInput{
		PrevHash:     base.PrevHash,
		ThreadID:     base.ThreadID,
		StepUUID:     base.ActivityType,
		StepName:     base.StepID,
		Status:       base.Status,
		Actor:        base.Actor,
		ActorService: base.ActorService,
		ContentHash:  base.ContentHash,
		RecordedAt:   base.RecordedAt,
	})
	require.NotEqual(t, h1, stepEquivalent)

	// Mutating any bound field changes the hash.
	mutType := base
	mutType.ActivityType = "validation_result"
	require.NotEqual(t, h1, ActivityHash(mutType))

	mutContent := base
	mutContent.ContentHash = ContentHash(`{"rule":"max_amount","message":"edited"}`)
	require.NotEqual(t, h1, ActivityHash(mutContent))

	mutStatus := base
	mutStatus.Status = "passed"
	require.NotEqual(t, h1, ActivityHash(mutStatus))
}

func TestHybridPQSealSignVerifyAndTamperDetection(t *testing.T) {
	kp, err := GenerateKeyPair()
	require.NoError(t, err)
	require.True(t, len(kp.KeyID) > 3)
	require.Equal(t, SealAlgorithm, kp.Algorithm)

	pub := kp.Public("active", nil)

	// Reconstruct keypair from seed bundle and confirm identical KeyID + public key.
	rebuilt, err := KeyPairFromSeeds(kp.SeedBundle(), kp.CreatedAt)
	require.NoError(t, err)
	require.Equal(t, kp.KeyID, rebuilt.KeyID)
	require.Equal(t, pub.Ed25519Pub, rebuilt.Public("active", nil).Ed25519Pub)
	require.Equal(t, pub.MLDSA65Pub, rebuilt.Public("active", nil).MLDSA65Pub)

	// Encrypt/decrypt seeds round-trip.
	kek := DeriveMasterKey("test-master-key")
	enc, err := EncryptSeeds(kek, kp.SeedBundle())
	require.NoError(t, err)
	dec, err := DecryptSeeds(kek, enc)
	require.NoError(t, err)
	require.Equal(t, kp.SeedBundle(), dec)
	_, err = DecryptSeeds(DeriveMasterKey("wrong-key"), enc)
	require.Error(t, err)

	// Sign and verify a thread seal.
	tip := StepHash(StepHashInput{ThreadID: "thread-42", StepUUID: "step-1", StepName: "charge", Status: "success", Actor: "svc", ContentHash: "hash-1", RecordedAt: time.Now()})
	seal, err := kp.SignSeal(SealPayload{
		ThreadID:   "thread-42",
		LastHash:   tip,
		EventCount: 1,
		Status:     "completed",
	})
	require.NoError(t, err)
	require.NoError(t, VerifySeal(&pub, seal))

	// Tampering with payload fails verification.
	tamperedCount := *seal
	tamperedCount.Payload.EventCount = 2
	require.Error(t, VerifySeal(&pub, &tamperedCount))

	tamperedHash := *seal
	tamperedHash.Payload.LastHash = StepHash(StepHashInput{PrevHash: tip, ThreadID: "thread-42", StepUUID: "step-2", StepName: "ship", Status: "success", Actor: "svc", ContentHash: "hash-2", RecordedAt: time.Now()})
	require.Error(t, VerifySeal(&pub, &tamperedHash))

	// Tampering with either Ed25519 or ML-DSA-65 signature individually fails verification.
	tamperedEd := *seal
	tamperedEd.Ed25519Sig = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	require.Error(t, VerifySeal(&pub, &tamperedEd))

	tamperedML := *seal
	tamperedML.MLDSA65Sig = "A" + seal.MLDSA65Sig[1:]
	if tamperedML.MLDSA65Sig == seal.MLDSA65Sig {
		tamperedML.MLDSA65Sig = "B" + seal.MLDSA65Sig[1:]
	}
	require.Error(t, VerifySeal(&pub, &tamperedML))

	// Different public key fails verification.
	other, err := GenerateKeyPair()
	require.NoError(t, err)
	otherPub := other.Public("active", nil)
	require.Error(t, VerifySeal(&otherPub, seal))
}

func BenchmarkHybridPQSignAndVerify(b *testing.B) {
	kp, err := GenerateKeyPair()
	require.NoError(b, err)
	pub := kp.Public("active", nil)
	payload := SealPayload{
		ThreadID:   "thread-bench",
		LastHash:   StepHash(StepHashInput{ThreadID: "thread-bench", StepUUID: "step-1", StepName: "work", Status: "success", Actor: "bench", ContentHash: "c1", RecordedAt: time.Now()}),
		EventCount: 5,
		Status:     "completed",
	}
	b.Run("Sign", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			_, err := kp.SignSeal(payload)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	seal, err := kp.SignSeal(payload)
	require.NoError(b, err)
	b.Run("Verify", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if err := VerifySeal(&pub, seal); err != nil {
				b.Fatal(err)
			}
		}
	})
}
