package service

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"

	mgmtcrypto "threadify-go/shared/management/utils"
)

const fusedCipherPrefix = "enc:v1:"

// FusedCipher encrypts and decrypts Fused connector credentials at rest using AES-256-GCM.
type FusedCipher struct {
	key []byte
}

// NewFusedCipher derives a 32-byte AES-256-GCM key from Engine secret material.
func NewFusedCipher(materials ...[]byte) *FusedCipher {
	h := sha256.New()
	h.Write([]byte("threadify:fused-connector:v1:"))
	wrote := false
	for _, m := range materials {
		if len(m) > 0 {
			h.Write(m)
			h.Write([]byte{0})
			wrote = true
		}
	}
	if !wrote {
		h.Write([]byte("threadify-local-dev-fallback-key"))
	}
	sum := h.Sum(nil)
	return &FusedCipher{key: sum[:32]}
}

func (c *FusedCipher) Encrypt(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	if c == nil || len(c.key) != 32 {
		return "", errors.New("fused cipher is not initialized")
	}
	raw, err := mgmtcrypto.Encrypt([]byte(plaintext), c.key)
	if err != nil {
		return "", err
	}
	return fusedCipherPrefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

func (c *FusedCipher) Decrypt(ciphertext string) (string, error) {
	if ciphertext == "" {
		return "", nil
	}
	if c == nil || len(c.key) != 32 {
		return "", errors.New("fused cipher is not initialized")
	}
	if !strings.HasPrefix(ciphertext, fusedCipherPrefix) {
		return "", errors.New("invalid encrypted secret format")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(ciphertext, fusedCipherPrefix))
	if err != nil {
		return "", err
	}
	plain, err := mgmtcrypto.Decrypt(decoded, c.key)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// MaskSecretPreview builds a safe non-reversible preview (e.g. "fsk_••••••••9a2b") for UI display.
func MaskSecretPreview(secret string) string {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return ""
	}
	if len(secret) <= 8 {
		return "••••••••"
	}
	return secret[:4] + "••••••••" + secret[len(secret)-4:]
}

func randomURLSafeToken(byteLen int) (string, error) {
	if byteLen <= 0 {
		byteLen = 32
	}
	b := make([]byte, byteLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
