package transport

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/audit"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/transport/transport_db"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func TestTripManualStatusPostgreSQL(t *testing.T) {
	pool := openManualStatusTestPool(t)
	ctx := context.Background()
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")[:12]
	loc := mustKarachi(t)
	svc := &Service{
		q:      transport_db.New(pool),
		dbPool: pool,
		loc:    loc,
	}

	openTrip := insertManualStatusTrip(t, ctx, pool, runID+"-open", pgtype.Text{String: "OPEN", Valid: true})
	closedTrip := insertManualStatusTrip(t, ctx, pool, runID+"-closed", pgtype.Text{String: "CLOSED", Valid: true})
	cancelledTrip := insertManualStatusTrip(t, ctx, pool, runID+"-cancelled", pgtype.Text{String: "CANCELLED", Valid: true})

	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, id := range []uuid.UUID{openTrip, closedTrip, cancelledTrip} {
			cleanupManualStatusTrip(cleanupCtx, t, pool, id)
		}
	})

	t.Run("single open succeeds", func(t *testing.T) {
		tripID := insertManualStatusTrip(t, ctx, pool, runID+"-single-open", pgtype.Text{})
		t.Cleanup(func() {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cleanupManualStatusTrip(cleanupCtx, t, pool, tripID)
		})

		require.NoError(t, svc.UpdateTripManualStatus(ctx, tripID, "OPEN"))
		require.Equal(t, "OPEN", getTripManualStatus(t, ctx, pool, tripID))
	})

	t.Run("single closed succeeds", func(t *testing.T) {
		tripID := insertManualStatusTrip(t, ctx, pool, runID+"-single-closed", pgtype.Text{})
		t.Cleanup(func() {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cleanupManualStatusTrip(cleanupCtx, t, pool, tripID)
		})

		require.NoError(t, svc.UpdateTripManualStatus(ctx, tripID, "CLOSED"))
		require.Equal(t, "CLOSED", getTripManualStatus(t, ctx, pool, tripID))
	})

	t.Run("clearing override succeeds", func(t *testing.T) {
		tripID := insertManualStatusTrip(t, ctx, pool, runID+"-single-clear", pgtype.Text{String: "OPEN", Valid: true})
		t.Cleanup(func() {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cleanupManualStatusTrip(cleanupCtx, t, pool, tripID)
		})

		require.NoError(t, svc.UpdateTripManualStatus(ctx, tripID, ""))
		require.Equal(t, "", getTripManualStatus(t, ctx, pool, tripID))
	})

	t.Run("single cancelled rejected", func(t *testing.T) {
		err := svc.UpdateTripManualStatus(ctx, openTrip, "CANCELLED")
		require.Error(t, err)
		var appErr *commonerrors.AppError
		require.ErrorAs(t, err, &appErr)
		require.Equal(t, commonerrors.ErrInvalidInput.Code, appErr.Code)
	})

	t.Run("arbitrary values rejected", func(t *testing.T) {
		err := svc.UpdateTripManualStatus(ctx, openTrip, "PAUSED")
		require.Error(t, err)
		var appErr *commonerrors.AppError
		require.ErrorAs(t, err, &appErr)
		require.Equal(t, commonerrors.ErrInvalidInput.Code, appErr.Code)
	})

	t.Run("batch cancelled rejected", func(t *testing.T) {
		_, err := svc.BatchUpdateTripManualStatus(ctx, []uuid.UUID{openTrip}, "CANCELLED")
		require.Error(t, err)
		var appErr *commonerrors.AppError
		require.ErrorAs(t, err, &appErr)
		require.Equal(t, commonerrors.ErrInvalidInput.Code, appErr.Code)
	})

	t.Run("batch open does not overwrite cancelled", func(t *testing.T) {
		before := getTripManualStatus(t, ctx, pool, cancelledTrip)
		updated, err := svc.BatchUpdateTripManualStatus(ctx, []uuid.UUID{cancelledTrip}, "OPEN")
		require.NoError(t, err)
		require.Equal(t, int64(0), updated)
		require.Equal(t, before, getTripManualStatus(t, ctx, pool, cancelledTrip))
	})

	t.Run("mixed batch with eligible cancelled and missing id", func(t *testing.T) {
		eligible := insertManualStatusTrip(t, ctx, pool, runID+"-mix-ghost-eligible", pgtype.Text{})
		missingID := uuid.New()
		t.Cleanup(func() {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cleanupManualStatusTrip(cleanupCtx, t, pool, eligible)
		})

		updated, err := svc.BatchUpdateTripManualStatus(
			ctx,
			[]uuid.UUID{eligible, cancelledTrip, missingID},
			"OPEN",
		)
		require.NoError(t, err)
		require.Equal(t, int64(1), updated)
		require.Equal(t, "OPEN", getTripManualStatus(t, ctx, pool, eligible))
		require.Equal(t, "CANCELLED", getTripManualStatus(t, ctx, pool, cancelledTrip))
	})

	t.Run("mixed batch updates eligible only", func(t *testing.T) {
		targetOpen := insertManualStatusTrip(t, ctx, pool, runID+"-mix-open", pgtype.Text{})
		targetClosed := insertManualStatusTrip(t, ctx, pool, runID+"-mix-closed", pgtype.Text{String: "CLOSED", Valid: true})
		t.Cleanup(func() {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cleanupManualStatusTrip(cleanupCtx, t, pool, targetOpen)
			cleanupManualStatusTrip(cleanupCtx, t, pool, targetClosed)
		})

		updated, err := svc.BatchUpdateTripManualStatus(ctx, []uuid.UUID{targetOpen, cancelledTrip, targetClosed}, "OPEN")
		require.NoError(t, err)
		require.Equal(t, int64(2), updated)
		require.Equal(t, "OPEN", getTripManualStatus(t, ctx, pool, targetOpen))
		require.Equal(t, "OPEN", getTripManualStatus(t, ctx, pool, targetClosed))
		require.Equal(t, "CANCELLED", getTripManualStatus(t, ctx, pool, cancelledTrip))
	})

	t.Run("batch endpoint reports the real count", func(t *testing.T) {
		eligible := insertManualStatusTrip(t, ctx, pool, runID+"-http", pgtype.Text{})
		t.Cleanup(func() {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cleanupManualStatusTrip(cleanupCtx, t, pool, eligible)
		})
		handler := NewHandler(svc, audit.NewService(pool), nil)

		for _, tt := range []struct {
			name    string
			ids     []uuid.UUID
			updated int64
		}{
			{"partial", []uuid.UUID{eligible, cancelledTrip}, 1},
			{"zero", []uuid.UUID{cancelledTrip}, 0},
		} {
			t.Run(tt.name, func(t *testing.T) {
				payload, err := json.Marshal(map[string]any{"trip_ids": tt.ids, "manual_status": "CLOSED"})
				require.NoError(t, err)
				recorder := httptest.NewRecorder()
				handler.BatchUpdateTripManualStatus(recorder, httptest.NewRequest(http.MethodPatch, "/admin/trips/batch-status", strings.NewReader(string(payload))))
				require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

				var body struct {
					Data struct {
						Updated *int64 `json:"updated"`
					} `json:"data"`
				}
				require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
				require.NotNil(t, body.Data.Updated)
				require.Equal(t, tt.updated, *body.Data.Updated)
			})
		}
		require.Equal(t, "CANCELLED", getTripManualStatus(t, ctx, pool, cancelledTrip))
	})

	t.Run("cancel trip writes cancelled", func(t *testing.T) {
		tripID := insertManualStatusTrip(t, ctx, pool, runID+"-admin-cancel", pgtype.Text{String: "OPEN", Valid: true})
		t.Cleanup(func() {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cleanupManualStatusTrip(cleanupCtx, t, pool, tripID)
		})

		require.NoError(t, svc.CancelTrip(ctx, tripID))
		require.Equal(t, "CANCELLED", getTripManualStatus(t, ctx, pool, tripID))
	})

	t.Run("cannot reopen cancelled via single open", func(t *testing.T) {
		err := svc.UpdateTripManualStatus(ctx, cancelledTrip, "OPEN")
		require.Error(t, err)
		var appErr *commonerrors.AppError
		require.ErrorAs(t, err, &appErr)
		require.Equal(t, commonerrors.ErrInvalidInput.Code, appErr.Code)
	})
}

func openManualStatusTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}

	pool, err := pgxpool.New(context.Background(), databaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, pool.Ping(ctx))
	return pool
}

func insertManualStatusTrip(t *testing.T, ctx context.Context, pool *pgxpool.Pool, label string, manualStatus pgtype.Text) uuid.UUID {
	t.Helper()
	var pickupID, dropoffID, routeID, tripID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id
	`, "manual-status pickup "+label).Scan(&pickupID))
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id
	`, "manual-status dropoff "+label).Scan(&dropoffID))
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO giki_transport.routes (name, origin_stop_id, destination_stop_id)
		VALUES ($1, $2, $3) RETURNING id
	`, "manual-status route "+label, pickupID, dropoffID).Scan(&routeID))
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO giki_transport.trip (
			route_id, departure_time,
			booking_open_offset_minutes, booking_close_offset_minutes,
			direction, bus_type, total_capacity, available_seats, manual_status
		) VALUES (
			$1, now() + interval '3 days', 1440, 30,
			'OUTBOUND', 'STUDENT', 40, 40, $2
		) RETURNING id
	`, routeID, manualStatus).Scan(&tripID))
	return tripID
}

func cleanupManualStatusTrip(ctx context.Context, t *testing.T, pool *pgxpool.Pool, tripID uuid.UUID) {
	t.Helper()
	var routeID uuid.UUID
	err := pool.QueryRow(ctx, `SELECT route_id FROM giki_transport.trip WHERE id = $1`, tripID).Scan(&routeID)
	if err != nil {
		return
	}
	_, _ = pool.Exec(ctx, `DELETE FROM giki_transport.tickets WHERE trip_id = $1`, tripID)
	_, _ = pool.Exec(ctx, `DELETE FROM giki_transport.trip WHERE id = $1`, tripID)
	_, _ = pool.Exec(ctx, `DELETE FROM giki_transport.routes WHERE id = $1`, routeID)
}

func getTripManualStatus(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tripID uuid.UUID) string {
	t.Helper()
	var manualStatus pgtype.Text
	require.NoError(t, pool.QueryRow(ctx, `SELECT manual_status FROM giki_transport.trip WHERE id = $1`, tripID).Scan(&manualStatus))
	if !manualStatus.Valid {
		return ""
	}
	return manualStatus.String
}
