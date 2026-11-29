package wallet

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
)

func TestCheckBalance(t *testing.T) {
	tests := []struct {
		name    string
		balance int64
		amount  int64
		want    bool
	}{
		{name: "sufficient", balance: 1000, amount: 500, want: true},
		{name: "exact", balance: 500, amount: 500, want: true},
		{name: "insufficient", balance: 100, amount: 101, want: false},
		{name: "zero amount", balance: 0, amount: 0, want: true},
		{name: "negative balance", balance: -10, amount: 1, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, checkBalance(tt.balance, tt.amount))
		})
	}
}

func TestCalculateRowHashDeterministic(t *testing.T) {
	svc := NewService(nil, "ledger-secret-unit-test")
	walletID := uuid.MustParse("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa")
	txnID := uuid.MustParse("bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb")
	created := time.Date(2024, 6, 15, 12, 30, 0, 123456789, time.UTC)

	hash1 := svc.CalculateRowHash(walletID, -500, txnID, 4500, created)
	hash2 := svc.CalculateRowHash(walletID, -500, txnID, 4500, created)
	require.Equal(t, hash1, hash2)
	require.Len(t, hash1, 64)
	require.Equal(t, hash1, hash1)
	require.Regexp(t, `^[0-9A-F]{64}$`, hash1)

	otherSecret := NewService(nil, "different-secret")
	hashOther := otherSecret.CalculateRowHash(walletID, -500, txnID, 4500, created)
	require.NotEqual(t, hash1, hashOther)

	hashDifferentAmount := svc.CalculateRowHash(walletID, -501, txnID, 4500, created)
	require.NotEqual(t, hash1, hashDifferentAmount)
}

func TestCheckUniqueConstraintViolation_wallet(t *testing.T) {
	pgErr := &pgconn.PgError{Code: "23505"}
	require.True(t, CheckUniqueConstraintViolation(pgErr))
	require.True(t, CheckUniqueConstraintViolation(fmt.Errorf("wrapped: %w", pgErr)))
	require.False(t, CheckUniqueConstraintViolation(fmt.Errorf("other")))
	require.False(t, CheckUniqueConstraintViolation(nil))
}
