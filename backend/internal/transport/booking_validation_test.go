package transport

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateHoldCount(t *testing.T) {
	require.NoError(t, validateHoldCount(1))
	require.ErrorIs(t, validateHoldCount(0), ErrInvalidHoldCount)
	require.ErrorIs(t, validateHoldCount(-1), ErrInvalidHoldCount)
}

func TestNormalizePassengerName(t *testing.T) {
	got, err := normalizePassengerName("  Ada Lovelace  ")
	require.NoError(t, err)
	require.Equal(t, "Ada Lovelace", got)

	_, err = normalizePassengerName("   ")
	require.ErrorIs(t, err, ErrInvalidPassengerName)

	longName := strings.Repeat("a", 101)
	_, err = normalizePassengerName(longName)
	require.Error(t, err)
}

func TestNormalizePassengerRelation(t *testing.T) {
	got, err := normalizePassengerRelation(" spouse ")
	require.NoError(t, err)
	require.Equal(t, "SPOUSE", got)

	_, err = normalizePassengerRelation("COUSIN")
	require.ErrorIs(t, err, ErrInvalidPassengerRelation)

	longRel := strings.Repeat("A", 21)
	_, err = normalizePassengerRelation(longRel)
	require.Error(t, err)
}

func TestValidateDependentBookingAllowed(t *testing.T) {
	require.NoError(t, validateDependentBookingAllowed("SELF", false))
	require.NoError(t, validateDependentBookingAllowed("SPOUSE", true))
	require.ErrorIs(t, validateDependentBookingAllowed("CHILD", false), ErrDependentBookingNotAllowed)
}
