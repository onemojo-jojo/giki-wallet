package transport

import (
	"testing"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/stretchr/testify/require"
)

func TestValidateTripManualStatusOverride(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{name: "open", input: "OPEN"},
		{name: "closed", input: "CLOSED"},
		{name: "clear", input: ""},
		{name: "cancelled rejected", input: "CANCELLED", wantErr: true},
		{name: "arbitrary rejected", input: "PAUSED", wantErr: true},
		{name: "lower case rejected", input: "open", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validateTripManualStatusOverride(tt.input)
			if tt.wantErr {
				require.Error(t, err)
				var appErr *commonerrors.AppError
				require.ErrorAs(t, err, &appErr)
				require.Equal(t, commonerrors.ErrInvalidInput.Code, appErr.Code)
				return
			}
			require.NoError(t, err)
		})
	}
}
