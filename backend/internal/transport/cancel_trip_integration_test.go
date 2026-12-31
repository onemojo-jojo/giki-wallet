package transport

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/transport/transport_db"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/hash-walker/giki-wallet/internal/worker"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

const cancelTestBalance = int64(100000)

type cancelTripEnv struct {
	runID string
	pool  *pgxpool.Pool
	svc   *Service
	// single has one pool connection, so any second checkout inside a transaction times out.
	single *Service
}

func TestCancelTripPostgreSQL(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	databaseURL = provisionIsolatedDatabase(t, databaseURL)
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	pool := openConfiguredPool(t, databaseURL, 16, "cancel-"+runID[:12])
	requireIsolatedDatabase(t, pool)
	singlePool := openConfiguredPool(t, databaseURL, 1, "cancel-one-"+runID[:12])

	newService := func(p *pgxpool.Pool) *Service {
		return NewService(p, wallet.NewService(p, "cancel-trip-test-secret"), worker.NewWorker(p, nil), mustKarachi(t))
	}
	env := cancelTripEnv{runID: runID, pool: pool, svc: newService(pool), single: newService(singlePool)}

	t.Run("holder of the last seat can confirm", env.testLastSeat)
	t.Run("full trip still closes for confirmation", env.testFullTripCloses)
	t.Run("refunds once and stays cancelled", env.testRefundsOnce)
	t.Run("ticket cancellation uses one connection", env.testTicketCancelOneConnection)
	t.Run("ticket without a debit does not block cancellation", env.testMissingDebit)
	t.Run("failed refund rolls everything back", env.testRefundFailure)
	t.Run("cancelled trip rejects admin holds", env.testAdminHoldOnCancelledTrip)
	t.Run("confirm waiting behind cancel", func(t *testing.T) { env.testConfirmRace(t, true) })
	t.Run("cancel waiting behind confirm", func(t *testing.T) { env.testConfirmRace(t, false) })
	t.Run("hold waiting behind cancel", env.testHoldRace)
	t.Run("two cancellations of one ticket", env.testDoubleTicketCancel)
	t.Run("mixed traffic does not deadlock", env.testMixedTraffic)
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// seed returns a funded student holding one of the trip's ten seats.
func (e cancelTripEnv) seed(t *testing.T, label string) confirmFixture {
	t.Helper()
	f := seedConfirmFixture(t, e.pool, strings.ReplaceAll(uuid.New().String(), "-", ""), label, "STUDENT", true)
	e.exec(t, `UPDATE giki_transport.trip SET total_capacity = 10, available_seats = 9 WHERE id = $1`, f.tripID)
	return f
}

func (e cancelTripEnv) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	_, err := e.pool.Exec(testContext(t), sql, args...)
	require.NoError(t, err)
}

func (e cancelTripEnv) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, e.pool.QueryRow(testContext(t), sql, args...).Scan(&n))
	return n
}

func confirmItems(f confirmFixture) []ConfirmItem {
	return []ConfirmItem{{HoldID: f.validHoldID, PassengerName: "Test Rider", PassengerRelation: "SELF"}}
}

func (e cancelTripEnv) book(t *testing.T, f confirmFixture, role string) uuid.UUID {
	t.Helper()
	resp, err := e.svc.ConfirmBatch(testContext(t), f.userID, role, confirmItems(f))
	require.NoError(t, err)
	return resp.Tickets[0].TicketID
}

func (e cancelTripEnv) requireCancelled(t *testing.T, tripID uuid.UUID) {
	t.Helper()
	var status string
	var seats, capacity int
	require.NoError(t, e.pool.QueryRow(testContext(t),
		`SELECT manual_status, available_seats, total_capacity FROM giki_transport.trip WHERE id = $1`, tripID).Scan(&status, &seats, &capacity))
	require.Equal(t, "CANCELLED", status)
	require.Equal(t, capacity, seats, "every seat should be back")
	require.Zero(t, e.count(t, `SELECT COUNT(*) FROM giki_transport.trip_holds WHERE trip_id = $1`, tripID), "holds left on a cancelled trip")
	require.Zero(t, e.count(t, `SELECT COUNT(*) FROM giki_transport.tickets WHERE trip_id = $1 AND status = 'CONFIRMED'`, tripID), "confirmed tickets left on a cancelled trip")
}

func (e cancelTripEnv) requireBalance(t *testing.T, f confirmFixture, want int64) {
	t.Helper()
	require.Equal(t, want, walletBalanceByID(t, testContext(t), e.pool, f.personalWalletID))
	var ledger int64
	require.NoError(t, e.pool.QueryRow(testContext(t), `SELECT SUM(amount) FROM giki_wallet.ledger WHERE wallet_id = $1`, f.personalWalletID).Scan(&ledger))
	require.Equal(t, want, ledger, "ledger disagrees with the balance")
}

func (e cancelTripEnv) refunds(t *testing.T, ticketID uuid.UUID) int {
	t.Helper()
	return e.count(t, `SELECT COUNT(*) FROM giki_wallet.transactions WHERE type = 'REFUND' AND reference_id = $1`, ticketID.String())
}

func (e cancelTripEnv) testLastSeat(t *testing.T) {
	f := e.seed(t, "last")
	e.exec(t, `DELETE FROM giki_transport.trip_holds WHERE trip_id = $1`, f.tripID)
	e.exec(t, `UPDATE giki_transport.trip SET available_seats = 1 WHERE id = $1`, f.tripID)
	ctx := testContext(t)

	held, err := e.svc.HoldSeats(ctx, f.userID, "STUDENT", HoldSeatsRequest{
		TripID: f.tripID, Count: 1, PickupStopID: f.pickupStopID, DropoffStopID: f.dropoffStopID,
	})
	require.NoError(t, err)
	trip, err := transport_db.New(e.pool).GetTrip(ctx, f.tripID)
	require.NoError(t, err)
	require.Equal(t, "FULL", trip.ComputedStatus)

	f.validHoldID = held.Holds[0].HoldID
	e.book(t, f, "STUDENT")
}

func (e cancelTripEnv) testFullTripCloses(t *testing.T) {
	for label, change := range map[string]string{
		"manual": `UPDATE giki_transport.trip SET available_seats = 0, manual_status = 'CLOSED' WHERE id = $1`,
		"cutoff": `UPDATE giki_transport.trip SET available_seats = 0, departure_time = now() + interval '5 minutes', booking_close_offset_minutes = 10 WHERE id = $1`,
	} {
		f := e.seed(t, label)
		e.exec(t, change, f.tripID)
		_, err := e.svc.ConfirmBatch(testContext(t), f.userID, "STUDENT", confirmItems(f))
		require.ErrorIs(t, err, ErrTripNotOpen, label)
		e.requireBalance(t, f, cancelTestBalance)
	}
}

func (e cancelTripEnv) testRefundsOnce(t *testing.T) {
	f := e.seed(t, "once")
	ticketID := e.book(t, f, "STUDENT")
	e.requireBalance(t, f, cancelTestBalance-2500)
	e.exec(t, `INSERT INTO giki_transport.trip_holds (trip_id, user_id, pickup_stop_id, dropoff_stop_id, expires_at)
		VALUES ($1, $2, $3, $4, now() + interval '5 minutes')`, f.tripID, f.userID, f.pickupStopID, f.dropoffStopID)
	e.exec(t, `UPDATE giki_transport.trip SET available_seats = 8 WHERE id = $1`, f.tripID)

	for range 2 {
		ctx, cancel := context.WithTimeout(context.Background(), confirmBatchTimeout)
		require.NoError(t, e.single.CancelTrip(ctx, f.tripID))
		cancel()
		e.requireCancelled(t, f.tripID)
		e.requireBalance(t, f, cancelTestBalance)
		require.Equal(t, 1, e.refunds(t, ticketID))
	}

	changed, err := e.svc.BatchUpdateTripManualStatus(testContext(t), []uuid.UUID{f.tripID}, "OPEN")
	require.NoError(t, err)
	require.Zero(t, changed)
	e.requireCancelled(t, f.tripID)
	require.ErrorIs(t, e.svc.CancelTrip(testContext(t), uuid.New()), ErrTripNotFound)
}

func (e cancelTripEnv) testTicketCancelOneConnection(t *testing.T) {
	f := e.seed(t, "one-conn")
	ticketID := e.book(t, f, "STUDENT")
	ctx, cancel := context.WithTimeout(context.Background(), confirmBatchTimeout)
	defer cancel()
	require.NoError(t, e.single.CancelTicketWithRole(ctx, f.userID, ticketID, "STUDENT"))
	e.requireBalance(t, f, cancelTestBalance)
}

func (e cancelTripEnv) testMissingDebit(t *testing.T) {
	f := e.seed(t, "no-debit")
	// Admin bookings store the price but are not charged.
	e.exec(t, `INSERT INTO giki_transport.quota_rules (user_role, direction, weekly_limit, allow_dependent_booking)
		VALUES ('TRANSPORT_ADMIN', 'OUTBOUND', 10, true) ON CONFLICT DO NOTHING`)
	ticketID := e.book(t, f, "TRANSPORT_ADMIN")

	require.NoError(t, e.svc.CancelTrip(testContext(t), f.tripID))
	e.requireCancelled(t, f.tripID)
	e.requireBalance(t, f, cancelTestBalance)
	require.Zero(t, e.refunds(t, ticketID))
}

func (e cancelTripEnv) testRefundFailure(t *testing.T) {
	f := e.seed(t, "rollback")
	ticketID := e.book(t, f, "STUDENT")
	// An existing REFUND header makes the real one break the unique constraint.
	e.exec(t, `INSERT INTO giki_wallet.transactions (type, reference_id, description) VALUES ('REFUND', $1, 'conflict')`, ticketID.String())

	var appErr *commonerrors.AppError
	require.ErrorAs(t, e.svc.CancelTrip(testContext(t), f.tripID), &appErr)
	require.Equal(t, ErrRefundFailed.Code, appErr.Code)
	require.Equal(t, 1, e.count(t, `SELECT COUNT(*) FROM giki_transport.tickets WHERE id = $1 AND status = 'CONFIRMED'`, ticketID))
	require.Equal(t, 1, e.count(t, `SELECT COUNT(*) FROM giki_transport.trip WHERE id = $1 AND manual_status = 'OPEN' AND available_seats = 9`, f.tripID))
	e.requireBalance(t, f, cancelTestBalance-2500)
}

func (e cancelTripEnv) testAdminHoldOnCancelledTrip(t *testing.T) {
	f := e.seed(t, "admin")
	require.NoError(t, e.svc.CancelTrip(testContext(t), f.tripID))
	_, err := e.svc.HoldSeats(testContext(t), f.userID, "TRANSPORT_ADMIN", HoldSeatsRequest{
		TripID: f.tripID, Count: 1, PickupStopID: f.pickupStopID, DropoffStopID: f.dropoffStopID,
	})
	require.ErrorIs(t, err, ErrTripNotOpen)
	e.requireCancelled(t, f.tripID)
}

// queueOnTrip holds the trip row while it starts each call, waiting for one to block before
// starting the next. PostgreSQL then grants the row in that order.
func (e cancelTripEnv) queueOnTrip(t *testing.T, tripID uuid.UUID, calls ...func(context.Context) error) []error {
	t.Helper()
	ctx := testContext(t)
	blocker, err := e.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = blocker.Rollback(context.Background()) }()
	_, err = blocker.Exec(ctx, `SELECT 1 FROM giki_transport.trip WHERE id = $1 FOR UPDATE`, tripID)
	require.NoError(t, err)

	results := make([]error, len(calls))
	var wg sync.WaitGroup
	for i, call := range calls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = call(ctx)
		}()
		require.Eventually(t, func() bool {
			var waiting int
			err := e.pool.QueryRow(ctx, `SELECT COUNT(*) FROM pg_stat_activity
				WHERE datname = current_database() AND cardinality(pg_blocking_pids(pid)) > 0`).Scan(&waiting)
			return err == nil && waiting == i+1
		}, 10*time.Second, 20*time.Millisecond, "call %d never waited for the trip", i)
	}
	require.NoError(t, blocker.Commit(ctx))
	wg.Wait()
	return results
}

func (e cancelTripEnv) testConfirmRace(t *testing.T, cancelFirst bool) {
	f := e.seed(t, fmt.Sprintf("race-%t", cancelFirst))
	cancelTrip := func(ctx context.Context) error { return e.svc.CancelTrip(ctx, f.tripID) }
	confirm := func(ctx context.Context) error {
		_, err := e.svc.ConfirmBatch(ctx, f.userID, "STUDENT", confirmItems(f))
		return err
	}

	if cancelFirst {
		errs := e.queueOnTrip(t, f.tripID, cancelTrip, confirm)
		require.NoError(t, errs[0])
		require.ErrorIs(t, errs[1], ErrTripNotOpen)
	} else {
		errs := e.queueOnTrip(t, f.tripID, confirm, cancelTrip)
		require.NoError(t, errs[0])
		require.NoError(t, errs[1])
	}
	e.requireCancelled(t, f.tripID)
	e.requireBalance(t, f, cancelTestBalance)
}

func (e cancelTripEnv) testHoldRace(t *testing.T) {
	f := e.seed(t, "hold-race")
	errs := e.queueOnTrip(t, f.tripID,
		func(ctx context.Context) error { return e.svc.CancelTrip(ctx, f.tripID) },
		func(ctx context.Context) error {
			_, err := e.svc.HoldSeats(ctx, f.userID, "STUDENT", HoldSeatsRequest{
				TripID: f.tripID, Count: 1, PickupStopID: f.pickupStopID, DropoffStopID: f.dropoffStopID,
			})
			return err
		})
	require.NoError(t, errs[0])
	require.ErrorIs(t, errs[1], ErrTripNotOpen)
	e.requireCancelled(t, f.tripID)
}

func (e cancelTripEnv) testDoubleTicketCancel(t *testing.T) {
	f := e.seed(t, "double")
	ticketID := e.book(t, f, "STUDENT")
	cancelTicket := func(ctx context.Context) error {
		return e.svc.CancelTicketWithRole(ctx, f.userID, ticketID, "STUDENT")
	}
	errs := e.queueOnTrip(t, f.tripID, cancelTicket, cancelTicket)
	require.NoError(t, errs[0])
	require.ErrorIs(t, errs[1], ErrCancellationClosed)
	require.Equal(t, 1, e.refunds(t, ticketID))
	e.requireBalance(t, f, cancelTestBalance)
	require.Equal(t, 1, e.count(t, `SELECT available_seats FROM giki_transport.trip WHERE id = $1`, f.tripID)-9)
}

// testMixedTraffic runs every path that locks trips, holds or wallets at the same time.
func (e cancelTripEnv) testMixedTraffic(t *testing.T) {
	const rounds, riders = 8, 6
	for round := range rounds {
		first, second := e.seed(t, fmt.Sprintf("mix-a%d", round)), e.seed(t, fmt.Sprintf("mix-b%d", round))
		e.exec(t, `UPDATE giki_transport.trip SET total_capacity = 20, available_seats = 20 WHERE id = ANY($1)`, []uuid.UUID{first.tripID, second.tripID})
		e.exec(t, `DELETE FROM giki_transport.trip_holds WHERE trip_id = ANY($1)`, []uuid.UUID{first.tripID, second.tripID})

		fixtures := []confirmFixture{first, second}
		for i := len(fixtures); i < riders; i++ {
			fixtures = append(fixtures, e.seed(t, fmt.Sprintf("mix-%d-%d", round, i)))
		}

		var calls []func(context.Context) error
		for i, f := range fixtures {
			var items []ConfirmItem
			trips := []confirmFixture{first, second}
			if i%2 == 1 {
				trips = []confirmFixture{second, first}
			}
			for _, trip := range trips {
				held, err := e.svc.HoldSeats(testContext(t), f.userID, "STUDENT", HoldSeatsRequest{
					TripID: trip.tripID, Count: 1, PickupStopID: trip.pickupStopID, DropoffStopID: trip.dropoffStopID,
				})
				require.NoError(t, err)
				items = append(items, ConfirmItem{HoldID: held.Holds[0].HoldID, PassengerName: "Mixed Rider", PassengerRelation: "SELF"})
			}
			calls = append(calls, func(ctx context.Context) error {
				resp, err := e.svc.ConfirmBatch(ctx, f.userID, "STUDENT", items)
				if err != nil {
					return err
				}
				return e.svc.CancelTicketWithRole(ctx, f.userID, resp.Tickets[0].TicketID, "STUDENT")
			})
			if i == 0 {
				calls = append(calls, func(ctx context.Context) error { return e.svc.ReleaseAllHolds(ctx, f.userID) })
				calls = append(calls, func(ctx context.Context) error {
					return cleanupSingleHold(ctx, e.pool, transport_db.New(e.pool), items[1].HoldID, second.tripID)
				})
			}
		}
		for _, trip := range []confirmFixture{first, second} {
			calls = append(calls, func(ctx context.Context) error { return e.svc.CancelTrip(ctx, trip.tripID) })
		}

		ctx := testContext(t)
		start := make(chan struct{})
		errs := make([]error, len(calls))
		var wg sync.WaitGroup
		for i, call := range calls {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs[i] = call(ctx)
			}()
		}
		close(start)
		wg.Wait()

		for _, err := range errs {
			var pgErr *pgconn.PgError
			require.False(t, errors.As(err, &pgErr), "unexpected database error: %v", err)
			if err != nil {
				require.True(t, errors.Is(err, ErrTripNotOpen) || errors.Is(err, ErrHoldExpired) || errors.Is(err, ErrCancellationClosed), "unexpected error: %v", err)
			}
		}
		e.requireCancelled(t, first.tripID)
		e.requireCancelled(t, second.tripID)
		for _, f := range fixtures {
			e.requireBalance(t, f, cancelTestBalance)
		}
	}
	// CancelTrip retries deadlocks, so check the server's own count too.
	require.Eventually(t, func() bool { return e.pool.Stat().AcquiredConns() == 0 }, 5*time.Second, 10*time.Millisecond)
	time.Sleep(1200 * time.Millisecond)
	require.Zero(t, e.count(t, `SELECT deadlocks FROM pg_stat_database WHERE datname = current_database()`))
}
