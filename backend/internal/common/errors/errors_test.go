package errors

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHasCodeFindsNestedAppErrors(t *testing.T) {
	poolTimeout := Wrap(ErrDBPoolTimeout, fmt.Errorf("acquire"))
	nested := Wrap(ErrDatabase, fmt.Errorf("saving: %w", Wrap(ErrTransactionBegin, poolTimeout)))

	require.True(t, HasCode(nested, ErrDatabase.Code))
	require.True(t, HasCode(nested, ErrDBPoolTimeout.Code))
	require.False(t, HasCode(nested, ErrRequestTimeout.Code))
	require.False(t, HasCode(fmt.Errorf("plain"), ErrDBPoolTimeout.Code))
	require.False(t, HasCode(nil, ErrDBPoolTimeout.Code))
}
