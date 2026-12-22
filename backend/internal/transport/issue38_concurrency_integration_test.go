package transport

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/hash-walker/giki-wallet/internal/worker"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func openIssue38Pool(t *testing.T) *pgxpool.Pool {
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

type issue38TripFixture struct {
	role          string
	tripID        uuid.UUID
	routeID       uuid.UUID
	pickupStopID  uuid.UUID
	dropoffStopID uuid.UUID
	payerUserID   uuid.UUID
	refundeeID    uuid.UUID
	ticketID      uuid.UUID
}

func seedIssue38CancelFixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool, runID string) issue38TripFixture {
	t.Helper()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()

	fix := issue38TripFixture{role: "STUDENT"}
	var err2 error
	err2 = tx.QueryRow(ctx, `INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id`, "i38-pick "+runID).Scan(&fix.pickupStopID)
	require.NoError(t, err2)
	err2 = tx.QueryRow(ctx, `INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id`, "i38-drop "+runID).Scan(&fix.dropoffStopID)
	require.NoError(t, err2)
	err2 = tx.QueryRow(ctx, `
		INSERT INTO giki_transport.routes (name, origin_stop_id, destination_stop_id)
		VALUES ($1, $2, $3) RETURNING id
	`, "i38-route "+runID, fix.pickupStopID, fix.dropoffStopID).Scan(&fix.routeID)
	require.NoError(t, err2)
	err2 = tx.QueryRow(ctx, `
		INSERT INTO giki_transport.trip (
			route_id, departure_time, booking_open_offset_minutes, booking_close_offset_minutes,
			direction, bus_type, total_capacity, available_seats, manual_status, base_price
		) VALUES ($1, now() + interval '3 days', 0, 0, 'OUTBOUND', 'STUDENT', 50, 48, 'OPEN', 50000)
		RETURNING id
	`, fix.routeID).Scan(&fix.tripID)
	require.NoError(t, err2)
	_, err2 = tx.Exec(ctx, `
		INSERT INTO giki_transport.quota_rules (user_role, direction, weekly_limit, allow_dependent_booking)
		VALUES ('STUDENT', 'OUTBOUND', 10, false)
		ON CONFLICT DO NOTHING
	`)
	require.NoError(t, err2)

	fix.payerUserID = insertTestUser(t, ctx, tx, "payer", "payer-"+runID+"@test.local", runID[:18]+"01")
	fix.refundeeID = insertTestUser(t, ctx, tx, "refundee", "refundee-"+runID+"@test.local", runID[:18]+"02")

	require.NoError(t, tx.Commit(ctx))
	return fix
}

func cleanupIssue38Fixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fix issue38TripFixture) {
	t.Helper()
	exec := func(sql string, args ...any) {
		_, err := pool.Exec(ctx, sql, args...)
		if err != nil {
			t.Logf("cleanup: %v", err)
		}
	}
	if fix.ticketID != uuid.Nil {
		exec(`DELETE FROM giki_wallet.ledger WHERE transaction_id IN (
			SELECT id FROM giki_wallet.transactions WHERE reference_id = $1::text
		)`, fix.ticketID)
		exec(`DELETE FROM giki_wallet.transactions WHERE reference_id = $1::text`, fix.ticketID)
	}
	exec(`DELETE FROM giki_transport.tickets WHERE trip_id = $1`, fix.tripID)
	exec(`DELETE FROM giki_transport.trip_holds WHERE trip_id = $1`, fix.tripID)
	exec(`DELETE FROM giki_transport.trip WHERE id = $1`, fix.tripID)
	exec(`DELETE FROM giki_transport.routes WHERE id = $1`, fix.routeID)
	exec(`DELETE FROM giki_transport.stops WHERE id = ANY($1::uuid[])`, []uuid.UUID{fix.pickupStopID, fix.dropoffStopID})
	for _, uid := range []uuid.UUID{fix.payerUserID, fix.refundeeID} {
		exec(`DELETE FROM giki_wallet.ledger WHERE wallet_id IN (SELECT id FROM giki_wallet.wallets WHERE user_id = $1)`, uid)
		exec(`DELETE FROM giki_wallet.wallets WHERE user_id = $1`, uid)
		exec(`DELETE FROM giki_wallet.users WHERE id = $1`, uid)
	}
}

func fundAndConfirmTicket(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fix *issue38TripFixture) {
	t.Helper()
	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	loc := mustKarachi(t)
	jobWorker := worker.NewWorker(pool, nil)
	transportSvc := NewService(pool, walletSvc, jobWorker, loc)

	require.NoError(t, walletSvc.EnsurePersonalWallet(ctx, fix.payerUserID))
	personalID, err := walletSvc.GetWalletIDByUserIDInTx(ctx, nil, fix.payerUserID)
	require.NoError(t, err)
	ensureTransportIntegrationSystemWallets(t, ctx, walletSvc)
	liabilityID, err := walletSvc.GetSystemWalletByName(ctx, wallet.GikiWallet, wallet.SystemWalletLiability)
	require.NoError(t, err)

	require.NoError(t, commonWithWalletFunding(t, ctx, pool, liabilityID, personalID, 100000))

	holdResp, err := transportSvc.HoldSeats(ctx, fix.payerUserID, "STUDENT", HoldSeatsRequest{
		TripID: fix.tripID, Count: 1, PickupStopID: fix.pickupStopID, DropoffStopID: fix.dropoffStopID,
	})
	require.NoError(t, err)
	require.Len(t, holdResp.Holds, 1)

	confirmResp, err := transportSvc.ConfirmBatch(ctx, fix.payerUserID, "STUDENT", []ConfirmItem{{
		HoldID: holdResp.Holds[0].HoldID, PassengerName: "Payer", PassengerRelation: "SELF",
	}})
	require.NoError(t, err)
	require.Len(t, confirmResp.Tickets, 1)
	fix.ticketID = confirmResp.Tickets[0].TicketID

	// Reassign ticket to refundee without a personal wallet to exercise cancel retry provisioning.
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `UPDATE giki_transport.tickets SET user_id = $1 WHERE id = $2`, fix.refundeeID, fix.ticketID)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
}

func commonWithWalletFunding(t *testing.T, ctx context.Context, pool *pgxpool.Pool, liabilityID, personalID uuid.UUID, amount int64) error {
	t.Helper()
	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := walletSvc.LockWalletsForUpdate(ctx, tx, []uuid.UUID{liabilityID, personalID}); err != nil {
			return err
		}
		return walletSvc.ApplyDoubleEntryTransaction(ctx, tx, liabilityID, personalID, amount, "TEST_FUND", uuid.New().String(), "test fund")
	})
}

func TestCancelTripProvisionsMissingWalletAndRefunds(t *testing.T) {
	pool := openIssue38Pool(t)
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	ctx := context.Background()
	fix := seedIssue38CancelFixture(t, ctx, pool, runID)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cleanupIssue38Fixture(t, cctx, pool, fix)
	})

	fundAndConfirmTicket(t, ctx, pool, &fix)

	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	transportSvc := NewService(pool, walletSvc, nil, mustKarachi(t))

	require.NoError(t, transportSvc.CancelTrip(ctx, fix.tripID))

	var status string
	err := pool.QueryRow(ctx, `SELECT status FROM giki_transport.tickets WHERE id = $1`, fix.ticketID).Scan(&status)
	require.NoError(t, err)
	require.Equal(t, "CANCELLED_BY_ADMIN", status)

	refundeeWallet, err := walletSvc.GetWalletIDByUserIDInTx(ctx, nil, fix.refundeeID)
	require.NoError(t, err)
	var refundCount int
	err = pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM giki_wallet.transactions t
		JOIN giki_wallet.ledger l ON l.transaction_id = t.id
		WHERE t.type = 'REFUND' AND t.reference_id = $1 AND l.wallet_id = $2 AND l.amount > 0
	`, fix.ticketID, refundeeWallet).Scan(&refundCount)
	require.NoError(t, err)
	require.Equal(t, 1, refundCount)
}

func TestCancelTripIdempotent(t *testing.T) {
	pool := openIssue38Pool(t)
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	ctx := context.Background()
	fix := seedIssue38CancelFixture(t, ctx, pool, runID)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cleanupIssue38Fixture(t, cctx, pool, fix)
	})
	fundAndConfirmTicket(t, ctx, pool, &fix)

	// Ensure refundee has wallet so first cancel succeeds in one attempt.
	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	require.NoError(t, walletSvc.EnsurePersonalWallet(ctx, fix.refundeeID))
	_, err := pool.Exec(ctx, `UPDATE giki_transport.tickets SET user_id = $1 WHERE id = $2`, fix.refundeeID, fix.ticketID)
	require.NoError(t, err)

	transportSvc := NewService(pool, walletSvc, nil, mustKarachi(t))
	require.NoError(t, transportSvc.CancelTrip(ctx, fix.tripID))
	require.NoError(t, transportSvc.CancelTrip(ctx, fix.tripID))

	var refunds int
	err = pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM giki_wallet.transactions WHERE type = 'REFUND' AND reference_id = $1
	`, fix.ticketID).Scan(&refunds)
	require.NoError(t, err)
	require.Equal(t, 1, refunds)
}

func TestConcurrentEnsurePersonalWalletSameUser(t *testing.T) {
	pool := openIssue38Pool(t)
	ctx := context.Background()
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	userID := insertTestUser(t, ctx, tx, "walletsame", "ws-"+runID+"@test.local", runID[:18])
	require.NoError(t, tx.Commit(ctx))
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = pool.Exec(cctx, `DELETE FROM giki_wallet.wallets WHERE user_id = $1`, userID)
		_, _ = pool.Exec(cctx, `DELETE FROM giki_wallet.users WHERE id = $1`, userID)
	})

	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	const goroutines = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	errCh := make(chan error, goroutines)
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errCh <- walletSvc.EnsurePersonalWallet(ctx, userID)
		}()
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		require.NoError(t, err)
	}

	var walletCount int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.wallets WHERE user_id = $1 AND type = 'PERSONAL'`, userID).Scan(&walletCount))
	require.Equal(t, 1, walletCount)
}


func TestConfirmBatchProvisionsPersonalWallet(t *testing.T) {
	pool := openIssue38Pool(t)
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	ctx := context.Background()
	fix := seedIssue38CancelFixture(t, ctx, pool, runID)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cleanupIssue38Fixture(t, cctx, pool, fix)
	})

	_, err := pool.Exec(ctx, `UPDATE giki_transport.trip SET base_price = 0 WHERE id = $1`, fix.tripID)
	require.NoError(t, err)

	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	svc := NewService(pool, walletSvc, nil, mustKarachi(t))

	holdResp, err := svc.HoldSeats(ctx, fix.payerUserID, "STUDENT", HoldSeatsRequest{
		TripID: fix.tripID, Count: 1, PickupStopID: fix.pickupStopID, DropoffStopID: fix.dropoffStopID,
	})
	require.NoError(t, err)

	_, err = svc.ConfirmBatch(ctx, fix.payerUserID, "STUDENT", []ConfirmItem{{
		HoldID: holdResp.Holds[0].HoldID, PassengerName: "Self", PassengerRelation: "SELF",
	}})
	require.NoError(t, err)

	var walletCount int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.wallets WHERE user_id = $1 AND type = 'PERSONAL'`, fix.payerUserID).Scan(&walletCount))
	require.Equal(t, 1, walletCount)
}

func TestUpdateTripManualStatusRejectsCancelled(t *testing.T) {
	pool := openIssue38Pool(t)
	ctx := context.Background()
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	fix := seedIssue38CancelFixture(t, ctx, pool, runID)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cleanupIssue38Fixture(t, cctx, pool, fix)
	})

	svc := NewService(pool, nil, nil, mustKarachi(t))
	err := svc.UpdateTripManualStatus(ctx, fix.tripID, "CANCELLED")
	require.ErrorIs(t, err, ErrManualCancelNotAllowed)
}

func TestCancelTripRepairsOrphanedManualCancelledState(t *testing.T) {
	pool := openIssue38Pool(t)
	ctx := context.Background()
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	fix := seedIssue38CancelFixture(t, ctx, pool, runID)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cleanupIssue38Fixture(t, cctx, pool, fix)
	})

	fundAndConfirmTicket(t, ctx, pool, &fix)
	_, err := pool.Exec(ctx, `UPDATE giki_transport.trip SET manual_status = 'CANCELLED' WHERE id = $1`, fix.tripID)
	require.NoError(t, err)

	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	require.NoError(t, walletSvc.EnsurePersonalWallet(ctx, fix.refundeeID))
	svc := NewService(pool, walletSvc, nil, mustKarachi(t))
	require.NoError(t, svc.CancelTrip(ctx, fix.tripID))

	var status string
	require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM giki_transport.tickets WHERE id = $1`, fix.ticketID).Scan(&status))
	require.Equal(t, "CANCELLED_BY_ADMIN", status)
}

func TestCancelTripMissingDebitRollsBack(t *testing.T) {
	pool := openIssue38Pool(t)
	ctx := context.Background()
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	fix := seedIssue38CancelFixture(t, ctx, pool, runID)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cleanupIssue38Fixture(t, cctx, pool, fix)
	})

	fundAndConfirmTicket(t, ctx, pool, &fix)
	require.NoError(t, wallet.NewService(pool, "test-ledger-secret").EnsurePersonalWallet(ctx, fix.refundeeID))

	_, err := pool.Exec(ctx, `DELETE FROM giki_wallet.ledger WHERE transaction_id IN (
		SELECT id FROM giki_wallet.transactions WHERE reference_id = $1::text
	)`, fix.ticketID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_wallet.transactions WHERE reference_id = $1::text`, fix.ticketID)
	require.NoError(t, err)

	svc := NewService(pool, wallet.NewService(pool, "test-ledger-secret"), nil, mustKarachi(t))
	err = svc.CancelTrip(ctx, fix.tripID)
	require.ErrorIs(t, err, ErrMissingBookingDebit)

	var status string
	require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM giki_transport.tickets WHERE id = $1`, fix.ticketID).Scan(&status))
	require.Equal(t, "CONFIRMED", status)

	var refundCount int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.transactions WHERE type = 'REFUND' AND reference_id = $1`, fix.ticketID).Scan(&refundCount))
	require.Equal(t, 0, refundCount)
}

func TestCancelTicketWithRoleMissingDebitRollsBack(t *testing.T) {
	pool := openIssue38Pool(t)
	ctx := context.Background()
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	fix := seedIssue38CancelFixture(t, ctx, pool, runID)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cleanupIssue38Fixture(t, cctx, pool, fix)
	})

	fundAndConfirmTicket(t, ctx, pool, &fix)
	require.NoError(t, wallet.NewService(pool, "test-ledger-secret").EnsurePersonalWallet(ctx, fix.refundeeID))

	_, err := pool.Exec(ctx, `DELETE FROM giki_wallet.ledger WHERE transaction_id IN (
		SELECT id FROM giki_wallet.transactions WHERE reference_id = $1::text
	)`, fix.ticketID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_wallet.transactions WHERE reference_id = $1::text`, fix.ticketID)
	require.NoError(t, err)

	var seatsBefore int
	require.NoError(t, pool.QueryRow(ctx, `SELECT available_seats FROM giki_transport.trip WHERE id = $1`, fix.tripID).Scan(&seatsBefore))

	svc := NewService(pool, wallet.NewService(pool, "test-ledger-secret"), nil, mustKarachi(t))
	err = svc.CancelTicketWithRole(ctx, fix.refundeeID, fix.ticketID, "STUDENT")
	require.ErrorIs(t, err, ErrMissingBookingDebit)

	var status string
	require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM giki_transport.tickets WHERE id = $1`, fix.ticketID).Scan(&status))
	require.Equal(t, "CONFIRMED", status)

	var seatsAfter int
	require.NoError(t, pool.QueryRow(ctx, `SELECT available_seats FROM giki_transport.trip WHERE id = $1`, fix.tripID).Scan(&seatsAfter))
	require.Equal(t, seatsBefore, seatsAfter)

	var refundCount int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.transactions WHERE type = 'REFUND' AND reference_id = $1`, fix.ticketID).Scan(&refundCount))
	require.Equal(t, 0, refundCount)
}

func TestCancelTicketWithRoleProvisionsWallet(t *testing.T) {
	pool := openIssue38Pool(t)
	ctx := context.Background()
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	fix := seedIssue38CancelFixture(t, ctx, pool, runID)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cleanupIssue38Fixture(t, cctx, pool, fix)
	})

	fundAndConfirmTicket(t, ctx, pool, &fix)

	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	svc := NewService(pool, walletSvc, nil, mustKarachi(t))
	require.NoError(t, svc.CancelTicketWithRole(ctx, fix.refundeeID, fix.ticketID, "STUDENT"))

	var walletCount int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.wallets WHERE user_id = $1`, fix.refundeeID).Scan(&walletCount))
	require.Equal(t, 1, walletCount)
}