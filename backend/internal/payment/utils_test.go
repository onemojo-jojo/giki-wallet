package payment

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
)

func TestNormalizePhoneNumber(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{name: "11 digit leading zero", in: "03001234567", want: "03001234567"},
		{name: "10 digit", in: "3001234567", want: "03001234567"},
		{name: "12 digit country code", in: "923001234567", want: "03001234567"},
		{name: "13 digit country code", in: "9230012345678", want: "03001234567"},
		{name: "strips punctuation", in: "+92-300-1234567", want: "03001234567"},
		{name: "no digits", in: "abc", wantErr: true},
		{name: "empty", in: "", wantErr: true},
		{name: "invalid length", in: "12345", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizePhoneNumber(tt.in)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestNormalizeCNICLast6(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{name: "full cnic", in: "3520212345671", want: "345671"},
		{name: "with dashes", in: "35202-1234567-1", want: "345671"},
		{name: "already last six", in: "123456", want: "123456"},
		{name: "too short", in: "12345", wantErr: true},
		{name: "no digits", in: "------", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeCNICLast6(tt.in)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestAmountToPaisa(t *testing.T) {
	tests := []struct {
		name string
		in   int64
		want string
	}{
		{name: "zero", in: 0, want: "0"},
		{name: "positive", in: 15050, want: "15050"},
		{name: "negative", in: -1, want: "-1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, AmountToPaisa(tt.in))
		})
	}
}

func TestGenerateTxnRefNoFormatAndUniqueness(t *testing.T) {
	const samples = 64
	pattern := regexp.MustCompile(`^T\d{14}[ABCDEFGHJKMNPQRSTUVWXYZ23456789]{4}$`)
	seen := make(map[string]struct{}, samples)

	for i := 0; i < samples; i++ {
		ref, err := GenerateTxnRefNo()
		require.NoError(t, err)
		require.Regexp(t, pattern, ref)
		if _, exists := seen[ref]; exists {
			t.Fatalf("duplicate txn ref at iteration %d: %s", i, ref)
		}
		seen[ref] = struct{}{}
	}
}

func TestRandomBase32Alphabet(t *testing.T) {
	const alphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
	out, err := RandomBase32(32)
	require.NoError(t, err)
	require.Len(t, out, 32)
	for _, ch := range out {
		require.Contains(t, alphabet, string(ch))
	}
}

func TestCheckUniqueConstraintViolation_payment(t *testing.T) {
	pgErr := &pgconn.PgError{Code: "23505"}
	require.True(t, CheckUniqueConstraintViolation(pgErr))
	require.False(t, CheckUniqueConstraintViolation(fmt.Errorf("other")))
	require.False(t, CheckUniqueConstraintViolation(&pgconn.PgError{Code: "23503"}))
}
