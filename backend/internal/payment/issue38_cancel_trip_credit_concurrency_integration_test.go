package payment

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/transport"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

type paymentTransportFixture struct {
	tripID           uuid.UUID
	routeID          uuid.UUID
	pickupID         uuid.UUID
	dropoffID        uuid.UUID
	refundeeID       uuid.UUID
	ticketID         uuid.UUID
	personalWalletID uuid.UUID
}

func openPaymentConcurrencyPool(t *testing.T) *pgxpool.Pool {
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

func seedPaymentTransportFixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool, runID string) paymentTransportFixture {
	t.Helper()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()

	fix := paymentTransportFixture{}
	require.NoError(t, tx.QueryRow(ctx, `INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id`, "pc-pick "+runID).Scan(&fix.pickupID))
	require.NoError(t, tx.QueryRow(ctx, `INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id`, "pc-drop "+runID).Scan(&fix.dropoffID))
	require.NoError(t, tx.QueryRow(ctx, `
		INSERT INTO giki_transport.routes (name, origin_stop_id, destination_stop_id) VALUES ($1,$2,$3) RETURNING id
	`, "pc-route "+runID, fix.pickupID, fix.dropoffID).Scan(&fix.routeID))
	require.NoError(t, tx.QueryRow(ctx, `
		INSERT INTO giki_transport.trip (
			route_id, departure_time, booking_open_offset_minutes, booking_close_offset_minutes,
			direction, bus_type, total_capacity, available_seats, manual_status, base_price
		) VALUES ($1, now() + interval '3 days', 0, 0, 'OUTBOUND', 'STUDENT', 50, 48, 'OPEN', 50000)
		RETURNING id
	`, fix.routeID).Scan(&fix.tripID))
	_, err = tx.Exec(ctx, `
		INSERT INTO giki_transport.quota_rules (user_role, direction, weekly_limit, allow_dependent_booking)
		VALUES ('STUDENT','OUTBOUND',10,false) ON CONFLICT DO NOTHING`)
	require.NoError(t, err)
	require.NoError(t, tx.QueryRow(ctx, `
		INSERT INTO giki_wallet.users (name, email, phone_number, password_hash, user_type)
		VALUES ($1,$2,$3,'hash','STUDENT') RETURNING id
	`, "pc-user", "pc-"+runID+"@t.local", runID[:18]).Scan(&fix.refundeeID))
	require.NoError(t, tx.Commit(ctx))
	return fix
}

func cleanupPaymentTransportFixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fix paymentTransportFixture) {
	t.Helper()
	if fix.ticketID != uuid.Nil {
		_, _ = pool.Exec(ctx, `DELETE FROM giki_wallet.ledger WHERE transaction_id IN (SELECT id FROM giki_wallet.transactions WHERE reference_id = $1::text)`, fix.ticketID)
		_, _ = pool.Exec(ctx, `DELETE FROM giki_wallet.transactions WHERE reference_id = $1::text`, fix.ticketID)
	}
	_, _ = pool.Exec(ctx, `DELETE FROM giki_transport.tickets WHERE trip_id = $1`, fix.tripID)
	_, _ = pool.Exec(ctx, `DELETE FROM giki_transport.trip_holds WHERE trip_id = $1`, fix.tripID)
	_, _ = pool.Exec(ctx, `DELETE FROM giki_transport.trip WHERE id = $1`, fix.tripID)
	_, _ = pool.Exec(ctx, `DELETE FROM giki_transport.routes WHERE id = $1`, fix.routeID)
	_, _ = pool.Exec(ctx, `DELETE FROM giki_transport.stops WHERE id = ANY($1::uuid[])`, []uuid.UUID{fix.pickupID, fix.dropoffID})
	_, _ = pool.Exec(ctx, `DELETE FROM giki_wallet.ledger WHERE wallet_id IN (SELECT id FROM giki_wallet.wallets WHERE user_id = $1)`, fix.refundeeID)
	_, _ = pool.Exec(ctx, `DELETE FROM giki_wallet.wallets WHERE user_id = $1`, fix.refundeeID)
	_, _ = pool.Exec(ctx, `DELETE FROM giki_wallet.users WHERE id = $1`, fix.refundeeID)
}

func fundConfirmAssignTicket(t *testing.T, ctx context.Context, pool *pgxpool.Pool, loc *time.Location, fix *paymentTransportFixture) {
	t.Helper()
	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	svc := transport.NewService(pool, walletSvc, nil, loc)
	require.NoError(t, walletSvc.EnsurePersonalWallet(ctx, fix.refundeeID))
	var err error
	fix.personalWalletID, err = walletSvc.GetWalletIDByUserIDInTx(ctx, nil, fix.refundeeID)
	require.NoError(t, err)
	_, err = walletSvc.EnsureSystemWallet(ctx, wallet.GikiWallet, wallet.SystemWalletLiability)
	require.NoError(t, err)
	liabilityID, err := walletSvc.GetSystemWalletByName(ctx, wallet.GikiWallet, wallet.SystemWalletLiability)
	require.NoError(t, err)
	require.NoError(t, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := walletSvc.LockWalletsForUpdate(ctx, tx, []uuid.UUID{liabilityID, fix.personalWalletID}); err != nil {
			return err
		}
		return walletSvc.ApplyDoubleEntryTransaction(ctx, tx, liabilityID, fix.personalWalletID, 100000, "TEST_FUND", uuid.New().String(), "fund")
	}))
	holdResp, err := svc.HoldSeats(ctx, fix.refundeeID, "STUDENT", transport.HoldSeatsRequest{
		TripID: fix.tripID, Count: 1, PickupStopID: fix.pickupID, DropoffStopID: fix.dropoffID,
	})
	require.NoError(t, err)
	confirmResp, err := svc.ConfirmBatch(ctx, fix.refundeeID, "STUDENT", []transport.ConfirmItem{{
		HoldID: holdResp.Holds[0].HoldID, PassengerName: "P", PassengerRelation: "SELF",
	}})
	require.NoError(t, err)
	fix.ticketID = confirmResp.Tickets[0].TicketID
}

func walletLedgerBalance(ctx context.Context, pool *pgxpool.Pool, walletID uuid.UUID) (int64, error) {
	var bal int64
	err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(amount),0) FROM giki_wallet.ledger WHERE wallet_id = $1`, walletID).Scan(&bal)
	return bal, err
}

func countRefundRows(ctx context.Context, pool *pgxpool.Pool, ticketID uuid.UUID) (int, error) {
	var n int
	err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.transactions WHERE type='REFUND' AND reference_id=$1`, ticketID.String()).Scan(&n)
	return n, err
}

func clearPaymentTestHooks(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { ClearTestHooks() })
}

type paymentBarrier struct {
	mu      sync.Mutex
	cond    *sync.Cond
	arrived int
	parties int
	gen     int
}

func newPaymentBarrier(parties int) *paymentBarrier {
	b := &paymentBarrier{parties: parties}
	b.cond = sync.NewCond(&b.mu)
	return b
}

func (b *paymentBarrier) Wait() {
	b.mu.Lock()
	defer b.mu.Unlock()
	gen := b.gen
	b.arrived++
	if b.arrived >= b.parties {
		b.arrived = 0
		b.gen++
		b.cond.Broadcast()
		return
	}
	for b.gen == gen {
		b.cond.Wait()
	}
}

func waitPaymentWG(t *testing.T, wg *sync.WaitGroup, d time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		require.FailNow(t, "timed out waiting for goroutines")
	}
}

func TestCancelTripVersusPaymentCredit(t *testing.T) {
	pool := openPaymentConcurrencyPool(t)
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	ctx := context.Background()
	loc, err := time.LoadLocation("Asia/Karachi")
	require.NoError(t, err)

	fix := seedPaymentTransportFixture(t, ctx, pool, runID)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cleanupPaymentTransportFixture(t, cctx, pool, fix)
	})
	fundConfirmAssignTicket(t, ctx, pool, loc, &fix)

	const creditAmount int64 = 10000
	txnRef := "conc-" + runID
	personalBefore, err := walletLedgerBalance(ctx, pool, fix.personalWalletID)
	require.NoError(t, err)

	clearPaymentTestHooks(t)
	transport.TestHookBeforeCancelTripWalletPhase = nil
	t.Cleanup(func() { transport.TestHookBeforeCancelTripWalletPhase = nil })

	barrier := newPaymentBarrier(2)
	transport.TestHookBeforeCancelTripWalletPhase = barrier.Wait
	TestHookBeforeCreditWalletLock = barrier.Wait

	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	transportSvc := transport.NewService(pool, walletSvc, nil, loc)
	paySvc := NewService(pool, nil, walletSvc, nil, nil, "", nil)

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		errs[0] = transportSvc.CancelTrip(ctx, fix.tripID)
	}()
	go func() {
		defer wg.Done()
		errs[1] = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			return paySvc.creditWalletFromPayment(ctx, tx, fix.refundeeID, creditAmount, txnRef)
		})
	}()
	waitPaymentWG(t, &wg, 30*time.Second)
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])

	refunds, err := countRefundRows(ctx, pool, fix.ticketID)
	require.NoError(t, err)
	require.Equal(t, 1, refunds)
	const ticketPrice int64 = 50000
	personalAfter, err := walletLedgerBalance(ctx, pool, fix.personalWalletID)
	require.NoError(t, err)
	require.Equal(t, personalBefore+ticketPrice+int64(creditAmount), personalAfter)
}
