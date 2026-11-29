package auth

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/pbkdf2"
)

func buildDjangoPBKDF2Hash(t *testing.T, password, salt string, iterations int) string {
	t.Helper()
	digest := pbkdf2.Key([]byte(password), []byte(salt), iterations, sha256.Size, sha256.New)
	encoded := base64.StdEncoding.EncodeToString(digest)
	return fmt.Sprintf("pbkdf2_sha256$%d$%s$%s", iterations, salt, encoded)
}

func TestVerifyDjangoPBKDF2(t *testing.T) {
	const (
		password   = "legacy-user-pass"
		salt       = "randomsalt"
		iterations = 600000
	)
	validHash := buildDjangoPBKDF2Hash(t, password, salt, iterations)

	t.Run("correct password", func(t *testing.T) {
		ok, err := verifyDjangoPBKDF2(password, validHash)
		require.NoError(t, err)
		require.True(t, ok)
	})

	t.Run("wrong password", func(t *testing.T) {
		ok, err := verifyDjangoPBKDF2("wrong", validHash)
		require.NoError(t, err)
		require.False(t, ok)
	})

	t.Run("invalid hash format", func(t *testing.T) {
		_, err := verifyDjangoPBKDF2(password, "not-a-django-hash")
		require.Error(t, err)
	})

	t.Run("unsupported algorithm", func(t *testing.T) {
		_, err := verifyDjangoPBKDF2(password, "bcrypt$x$y$z")
		require.Error(t, err)
		require.Contains(t, err.Error(), "unsupported algorithm")
	})

	t.Run("empty password", func(t *testing.T) {
		ok, err := verifyDjangoPBKDF2("", validHash)
		require.NoError(t, err)
		require.False(t, ok)
	})
}
