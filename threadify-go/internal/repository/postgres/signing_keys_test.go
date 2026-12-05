package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/pkg/ledger"
)

func TestSigningKeyRepository_WrapUnwrapPlaintextAndEncrypted(t *testing.T) {
	kp, err := ledger.GenerateKeyPair()
	require.NoError(t, err)

	t.Run("plaintext without master key", func(t *testing.T) {
		repo := NewSigningKeyRepository(nil, "")
		stored, encrypted, err := repo.wrapSeeds(kp.SeedBundle())
		require.NoError(t, err)
		require.False(t, encrypted)
		require.Equal(t, kp.SeedBundle(), stored)

		restored, err := repo.unwrapKeyPair(kp.KeyID, kp.Algorithm, stored, encrypted, kp.CreatedAt)
		require.NoError(t, err)
		require.Equal(t, kp.KeyID, restored.KeyID)
		require.Equal(t, kp.SeedBundle(), restored.SeedBundle())
	})

	t.Run("encrypted with master key", func(t *testing.T) {
		repo := NewSigningKeyRepository(nil, "super-secret-master-key")
		stored, encrypted, err := repo.wrapSeeds(kp.SeedBundle())
		require.NoError(t, err)
		require.True(t, encrypted)
		require.NotEqual(t, kp.SeedBundle(), stored)

		restored, err := repo.unwrapKeyPair(kp.KeyID, kp.Algorithm, stored, encrypted, kp.CreatedAt)
		require.NoError(t, err)
		require.Equal(t, kp.KeyID, restored.KeyID)
		require.Equal(t, kp.SeedBundle(), restored.SeedBundle())

		// Missing master key cannot decrypt.
		noKeyRepo := NewSigningKeyRepository(nil, "")
		_, err = noKeyRepo.unwrapKeyPair(kp.KeyID, kp.Algorithm, stored, encrypted, kp.CreatedAt)
		require.ErrorContains(t, err, "THREADIFY_SIGNING_MASTER_KEY")

		// Wrong master key cannot decrypt.
		wrongKeyRepo := NewSigningKeyRepository(nil, "wrong-master-key")
		_, err = wrongKeyRepo.unwrapKeyPair(kp.KeyID, kp.Algorithm, stored, encrypted, kp.CreatedAt)
		require.Error(t, err)
	})

	t.Run("key ID mismatch rejected", func(t *testing.T) {
		repo := NewSigningKeyRepository(nil, "")
		_, err := repo.unwrapKeyPair("tk_wrongkeyid0000", kp.Algorithm, kp.SeedBundle(), false, kp.CreatedAt)
		require.ErrorContains(t, err, "key ID mismatch")
	})
}

func TestSigningKeyRepository_CacheFastPathAndPublicKeyClone(t *testing.T) {
	kp, err := ledger.GenerateKeyPair()
	require.NoError(t, err)
	pub := kp.Public("active", nil)

	repo := NewSigningKeyRepository(nil, "")
	repo.active = kp
	repo.pubCache[kp.KeyID] = &pub

	gotKP, err := repo.EnsureActiveKey(context.Background())
	require.NoError(t, err)
	require.Equal(t, kp.KeyID, gotKP.KeyID)

	gotPub, err := repo.GetPublicKey(context.Background(), kp.KeyID)
	require.NoError(t, err)
	require.NotNil(t, gotPub)
	require.Equal(t, kp.KeyID, gotPub.KeyID)

	// Mutating returned PublicKey must not mutate the cache.
	gotPub.Status = "tampered"
	gotPub2, err := repo.GetPublicKey(context.Background(), kp.KeyID)
	require.NoError(t, err)
	require.Equal(t, "active", gotPub2.Status)

	// Empty keyID returns nil, nil.
	emptyPub, err := repo.GetPublicKey(context.Background(), "")
	require.NoError(t, err)
	require.Nil(t, emptyPub)
}

func TestParsePublicKeyRow_OverridesStatusAndTimestamps(t *testing.T) {
	kp, err := ledger.GenerateKeyPair()
	require.NoError(t, err)
	raw, err := kp.Public("active", nil).PublicJSON()
	require.NoError(t, err)

	created := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	retired := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	parsed, err := parsePublicKeyRow(raw, "retired", created, &retired)
	require.NoError(t, err)
	require.Equal(t, kp.KeyID, parsed.KeyID)
	require.Equal(t, "retired", parsed.Status)
	require.Equal(t, created, parsed.CreatedAt)
	require.NotNil(t, parsed.RetiredAt)
	require.Equal(t, retired, *parsed.RetiredAt)
}
