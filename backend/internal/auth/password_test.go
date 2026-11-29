package auth

import (
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

func TestHashPasswordProducesDistinctSalts(t *testing.T) {
	const password = "phase1-test-password"
	h1, err := HashPassword(password)
	require.NoError(t, err)
	h2, err := HashPassword(password)
	require.NoError(t, err)
	require.NotEqual(t, h1, h2, "bcrypt salts should differ between independent hashes")
}

func TestHashPasswordValidatesCorrectAndRejectsWrongPassword(t *testing.T) {
	const password = "correct-horse-battery"
	hash, err := HashPassword(password)
	require.NoError(t, err)

	require.NoError(t, bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)))
	require.Error(t, bcrypt.CompareHashAndPassword([]byte(hash), []byte("wrong-password")))
}
