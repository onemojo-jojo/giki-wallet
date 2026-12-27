package transport

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/middleware"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

func TestErrTripFullAndHoldExpiredAreConflictAppErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    *commonerrors.AppError
		code   string
		status int
	}{
		{"trip full", ErrTripFull, "TRIP_FULL", http.StatusConflict},
		{"hold expired", ErrHoldExpired, "HOLD_EXPIRED", http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var appErr *commonerrors.AppError
			require.ErrorAs(t, tc.err, &appErr)
			require.Equal(t, tc.code, appErr.Code)
			require.Equal(t, tc.status, appErr.StatusCode)
		})
	}
}

func TestMiddlewareMapsTransportBookingErrorsToHTTP(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		code   string
		status int
	}{
		{"trip full", ErrTripFull, "TRIP_FULL", http.StatusConflict},
		{"hold expired", ErrHoldExpired, "HOLD_EXPIRED", http.StatusConflict},
		{"wrapped database hides domain code", commonerrors.Wrap(commonerrors.ErrDatabase, pgx.ErrNoRows), "DATABASE_ERROR", http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			middleware.HandleError(rec, tc.err, "req-test")

			require.Equal(t, tc.status, rec.Code)

			var body struct {
				Success bool `json:"success"`
				Error   struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			require.NoError(t, json.NewDecoder(rec.Body).Decode(&body))
			require.False(t, body.Success)
			require.Equal(t, tc.code, body.Error.Code)
		})
	}
}
