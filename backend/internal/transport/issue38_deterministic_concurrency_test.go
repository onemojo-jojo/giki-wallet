// Integration tests in this file use package-level hooks; do not run with t.Parallel().
package transport

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/transport/transport_db"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

const raceWait = 30 * time.Second

// sharedRevenueDualTripFixture: one refund recipient with confirmed tickets on two trips (shared revenue wallet in refunds).
type sharedRevenueDualTripFixture struct {
	tripA, tripB      uuid.UUID
	routeA, routeB    uuid.UUID
	pickupA, dropoffA uuid.UUID
	pickupB, dropoffB uuid.UUID
	userID            uuid.UUID
	personalWalletID  uuid.UUID
	ticketA, ticketB  uuid.UUID
}

func seedSharedRevenueDualTrip(t *testing.T, ctx context.Context, pool *pgxpool.Pool, runID, orderMode string, walletSvc *wallet.Service) sharedRevenueDualTripFixture {
	t.Helper()
	ensureTransportIntegrationSystemWallets(t, ctx, walletSvc)
	revenueID, err := walletSvc.GetSystemWalletByName(ctx, wallet.TransportSystemWallet, wallet.SystemWalletRevenue)
	require.NoError(t, err)
	personalID := pickPersonalWalletIDForOrder(t, revenueID, orderMode == "users_before_revenue")

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()

	fix := sharedRevenueDualTripFixture{userID: uuid.New(), personalWalletID: personalID}
	insertTestUserWithID(t, ctx, tx, fix.userID, "shared", "shared-"+runID+"@t.local", runID[:16])
	insertPersonalWalletWithID(t, ctx, tx, personalID, fix.userID)

	for i, routeID := range []*uuid.UUID{&fix.routeA, &fix.routeB} {
		var pickup, dropoff uuid.UUID
		require.NoError(t, tx.QueryRow(ctx, `INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id`, fmt.Sprintf("sp-%s-%d", runID, i)).Scan(&pickup))
		require.NoError(t, tx.QueryRow(ctx, `INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id`, fmt.Sprintf("sd-%s-%d", runID, i)).Scan(&dropoff))
		require.NoError(t, tx.QueryRow(ctx, `
			INSERT INTO giki_transport.routes (name, origin_stop_id, destination_stop_id) VALUES ($1,$2,$3) RETURNING id
		`, fmt.Sprintf("sr-%s-%d", runID, i), pickup, dropoff).Scan(routeID))
		if i == 0 {
			fix.pickupA, fix.dropoffA = pickup, dropoff
		} else {
			fix.pickupB, fix.dropoffB = pickup, dropoff
		}
	}
	_, _ = tx.Exec(ctx, `INSERT INTO giki_transport.quota_rules (user_role, direction, weekly_limit, allow_dependent_booking)
		VALUES ('STUDENT','OUTBOUND',30,false) ON CONFLICT DO NOTHING`)
	routes := []uuid.UUID{fix.routeA, fix.routeB}
	tripIDs := []*uuid.UUID{&fix.tripA, &fix.tripB}
	for i := 0; i < 2; i++ {
		require.NoError(t, tx.QueryRow(ctx, `
			INSERT INTO giki_transport.trip (route_id, departure_time, booking_open_offset_minutes, booking_close_offset_minutes,
				direction, bus_type, total_capacity, available_seats, manual_status, base_price)
			VALUES ($1, now() + interval '4 days', 0, 0, 'OUTBOUND', 'STUDENT', 40, 38, 'OPEN', 50000) RETURNING id
		`, routes[i]).Scan(tripIDs[i]))
	}
	require.NoError(t, tx.Commit(ctx))

	loc := mustKarachi(t)
	svc := NewService(pool, walletSvc, nil, loc)
	liabilityID, _ := walletSvc.GetSystemWalletByName(ctx, wallet.GikiWallet, wallet.SystemWalletLiability)
	require.NoError(t, commonWithWalletFunding(t, ctx, pool, liabilityID, personalID, 300000))

	pickups := []uuid.UUID{fix.pickupA, fix.pickupB}
	drops := []uuid.UUID{fix.dropoffA, fix.dropoffB}
	trips := []uuid.UUID{fix.tripA, fix.tripB}
	tickets := []*uuid.UUID{&fix.ticketA, &fix.ticketB}
	for i := 0; i < 2; i++ {
		holdResp, herr := svc.HoldSeats(ctx, fix.userID, "STUDENT", HoldSeatsRequest{TripID: trips[i], Count: 1, PickupStopID: pickups[i], DropoffStopID: drops[i]})
		require.NoError(t, herr)
		confirmResp, cerr := svc.ConfirmBatch(ctx, fix.userID, "STUDENT", []ConfirmItem{{HoldID: holdResp.Holds[0].HoldID, PassengerName: "P", PassengerRelation: "SELF"}})
		require.NoError(t, cerr)
		*tickets[i] = confirmResp.Tickets[0].TicketID
	}
	return fix
}

func cleanupSharedRevenueDualTrip(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fix sharedRevenueDualTripFixture) {
	t.Helper()
	for _, tid := range []uuid.UUID{fix.ticketA, fix.ticketB} {
		_, _ = pool.Exec(ctx, `DELETE FROM giki_wallet.ledger WHERE transaction_id IN (SELECT id FROM giki_wallet.transactions WHERE reference_id=$1::text)`, tid)
		_, _ = pool.Exec(ctx, `DELETE FROM giki_wallet.transactions WHERE reference_id=$1::text`, tid)
	}
	for _, trip := range []uuid.UUID{fix.tripA, fix.tripB} {
		_, _ = pool.Exec(ctx, `DELETE FROM giki_transport.tickets WHERE trip_id=$1`, trip)
		_, _ = pool.Exec(ctx, `DELETE FROM giki_transport.trip_holds WHERE trip_id=$1`, trip)
		_, _ = pool.Exec(ctx, `DELETE FROM giki_transport.trip WHERE id=$1`, trip)
	}
	for _, r := range []uuid.UUID{fix.routeA, fix.routeB} {
		_, _ = pool.Exec(ctx, `DELETE FROM giki_transport.routes WHERE id=$1`, r)
	}
	for _, s := range []uuid.UUID{fix.pickupA, fix.dropoffA, fix.pickupB, fix.dropoffB} {
		_, _ = pool.Exec(ctx, `DELETE FROM giki_transport.stops WHERE id=$1`, s)
	}
	_, _ = pool.Exec(ctx, `DELETE FROM giki_wallet.ledger WHERE wallet_id=$1`, fix.personalWalletID)
	_, _ = pool.Exec(ctx, `DELETE FROM giki_wallet.wallets WHERE id=$1`, fix.personalWalletID)
	_, _ = pool.Exec(ctx, `DELETE FROM giki_wallet.users WHERE id=$1`, fix.userID)
}

func TestConcurrentCancelTripSharedRevenueWallet_UUIDOrderUsersBeforeRevenue(t *testing.T) {
	runSharedRevenueConcurrentCancel(t, "users_before_revenue")
}

func TestConcurrentCancelTripSharedRevenueWallet_UUIDOrderRevenueBeforeUsers(t *testing.T) {
	runSharedRevenueConcurrentCancel(t, "revenue_before_users")
}

func runSharedRevenueConcurrentCancel(t *testing.T, orderMode string) {
	pool := openIssue38Pool(t)
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	ctx := context.Background()
	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	ensureTransportIntegrationSystemWallets(t, ctx, walletSvc)
	revenueID, err := walletSvc.GetSystemWalletByName(ctx, wallet.TransportSystemWallet, wallet.SystemWalletRevenue)
	require.NoError(t, err)

	fix := seedSharedRevenueDualTrip(t, ctx, pool, runID, orderMode, walletSvc)
	require.True(t, orderMode == "users_before_revenue" && uuidLess(fix.personalWalletID, revenueID) ||
		orderMode == "revenue_before_users" && uuidLess(revenueID, fix.personalWalletID))
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cleanupSharedRevenueDualTrip(t, cctx, pool, fix)
	})

	clearTransportTestHooks(t)
	clearWalletTestHooks(t)

	var lockMu sync.Mutex
	var lockBatches [][]uuid.UUID
	wallet.TestHookOnWalletLockBatch = func(ids []uuid.UUID) {
		lockMu.Lock()
		defer lockMu.Unlock()
		batch := make([]uuid.UUID, len(ids))
		copy(batch, ids)
		lockBatches = append(lockBatches, batch)
	}
	barrier := newTestPartyBarrier(2)
	TestHookBeforeCancelTripWalletPhase = barrier.Wait

	svc := NewService(pool, walletSvc, nil, mustKarachi(t))
	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() { defer wg.Done(); errs[0] = svc.CancelTrip(ctx, fix.tripA) }()
	go func() { defer wg.Done(); errs[1] = svc.CancelTrip(ctx, fix.tripB) }()
	waitGroupWithTimeout(t, &wg, raceWait)
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])

	for _, tid := range []uuid.UUID{fix.ticketA, fix.ticketB} {
		n, err := countRefundsForTicket(ctx, pool, tid)
		require.NoError(t, err)
		require.Equal(t, 1, n)
	}
	bal, err := walletBalance(ctx, pool, fix.personalWalletID)
	require.NoError(t, err)
	require.Equal(t, int64(300000), bal)

	expectedLocks := sortedWalletUUIDs(revenueID, fix.personalWalletID)
	lockMu.Lock()
	defer lockMu.Unlock()
	require.GreaterOrEqual(t, len(lockBatches), 2, "expected one lock batch per concurrent CancelTrip")
	for _, batch := range lockBatches {
		require.Len(t, batch, 2, "each CancelTrip wallet phase locks revenue + personal wallet once")
		require.Equal(t, expectedLocks, batch, "each batch must be UUID-sorted revenue/personal order")
	}
}

func TestConfirmBatchVersusCancelTrip_CancelAcquiresTripFirst(t *testing.T) {
	pool := openIssue38Pool(t)
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	ctx := context.Background()
	fix := seedIssue38CancelFixture(t, ctx, pool, runID)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cleanupIssue38Fixture(t, cctx, pool, fix)
	})

	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	svc := NewService(pool, walletSvc, nil, mustKarachi(t))
	require.NoError(t, walletSvc.EnsurePersonalWallet(ctx, fix.payerUserID))
	liabilityID, _ := walletSvc.GetSystemWalletByName(ctx, wallet.GikiWallet, wallet.SystemWalletLiability)
	personalID, _ := walletSvc.GetWalletIDByUserIDInTx(ctx, nil, fix.payerUserID)
	require.NoError(t, commonWithWalletFunding(t, ctx, pool, liabilityID, personalID, 200000))
	holdResp, err := svc.HoldSeats(ctx, fix.payerUserID, "STUDENT", HoldSeatsRequest{TripID: fix.tripID, Count: 1, PickupStopID: fix.pickupStopID, DropoffStopID: fix.dropoffStopID})
	require.NoError(t, err)

	clearTransportTestHooks(t)
	gate := newWinnerPauseGate(t)
	TestHookAfterCancelTripRowForUpdate = gate.TripRowHook

	winnerDone := make(chan error, 1)
	go func() { winnerDone <- svc.CancelTrip(ctx, fix.tripID) }()
	gate.WaitReached(t, raceWait)

	contenderStarted, contenderDone := startContender(t, func() error {
		_, err := svc.ConfirmBatch(ctx, fix.payerUserID, "STUDENT", []ConfirmItem{{
			HoldID: holdResp.Holds[0].HoldID, PassengerName: "Late", PassengerRelation: "SELF",
		}})
		return err
	})
	waitContenderStarted(t, contenderStarted, raceWait)
	gate.Release()

	require.Error(t, waitWithTimeout(t, contenderDone, raceWait))
	require.NoError(t, waitWithTimeout(t, winnerDone, raceWait))

	var confirmed int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_transport.tickets WHERE trip_id=$1 AND status='CONFIRMED'`, fix.tripID).Scan(&confirmed))
	require.Equal(t, 0, confirmed)
	var holds int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_transport.trip_holds WHERE trip_id=$1`, fix.tripID).Scan(&holds))
	require.Equal(t, 0, holds)
}

func TestConfirmBatchVersusCancelTrip_ConfirmAcquiresTripFirst(t *testing.T) {
	pool := openIssue38Pool(t)
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	ctx := context.Background()
	fix := seedIssue38CancelFixture(t, ctx, pool, runID)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cleanupIssue38Fixture(t, cctx, pool, fix)
	})

	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	svc := NewService(pool, walletSvc, nil, mustKarachi(t))
	require.NoError(t, walletSvc.EnsurePersonalWallet(ctx, fix.payerUserID))
	liabilityID, _ := walletSvc.GetSystemWalletByName(ctx, wallet.GikiWallet, wallet.SystemWalletLiability)
	personalID, _ := walletSvc.GetWalletIDByUserIDInTx(ctx, nil, fix.payerUserID)
	require.NoError(t, commonWithWalletFunding(t, ctx, pool, liabilityID, personalID, 200000))
	holdResp, err := svc.HoldSeats(ctx, fix.payerUserID, "STUDENT", HoldSeatsRequest{TripID: fix.tripID, Count: 1, PickupStopID: fix.pickupStopID, DropoffStopID: fix.dropoffStopID})
	require.NoError(t, err)

	clearTransportTestHooks(t)
	gate := newWinnerPauseGate(t)
	TestHookAfterTripRowForUpdate = gate.TripRowHook

	confirmDone := make(chan error, 1)
	var confirmedTicketID uuid.UUID
	go func() {
		resp, err := svc.ConfirmBatch(ctx, fix.payerUserID, "STUDENT", []ConfirmItem{{
			HoldID: holdResp.Holds[0].HoldID, PassengerName: "Win", PassengerRelation: "SELF",
		}})
		if err == nil && len(resp.Tickets) == 1 {
			confirmedTicketID = resp.Tickets[0].TicketID
		}
		confirmDone <- err
	}()
	gate.WaitReached(t, raceWait)

	contenderStarted, contenderDone := startContender(t, func() error {
		return svc.CancelTrip(ctx, fix.tripID)
	})
	waitContenderStarted(t, contenderStarted, raceWait)
	gate.Release()

	require.NoError(t, waitWithTimeout(t, confirmDone, raceWait))
	require.NoError(t, waitWithTimeout(t, contenderDone, raceWait))

	var tickets int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_transport.tickets WHERE trip_id=$1 AND status='CONFIRMED'`, fix.tripID).Scan(&tickets))
	require.Equal(t, 0, tickets)
	var manual string
	require.NoError(t, pool.QueryRow(ctx, `SELECT COALESCE(manual_status,'') FROM giki_transport.trip WHERE id=$1`, fix.tripID).Scan(&manual))
	require.Equal(t, "CANCELLED", manual)
	require.NotEqual(t, uuid.Nil, confirmedTicketID)
	refunds, err := countRefundsForTicket(ctx, pool, confirmedTicketID)
	require.NoError(t, err)
	require.Equal(t, 1, refunds)
}

func TestCancelTripVersusCancelTicketWithRole(t *testing.T) {
	pool := openIssue38Pool(t)
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	ctx := context.Background()
	fix := seedIssue38CancelFixture(t, ctx, pool, runID)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cleanupIssue38Fixture(t, cctx, pool, fix)
	})
	fundAndConfirmTicket(t, ctx, pool, &fix)
	require.NoError(t, wallet.NewService(pool, "test-ledger-secret").EnsurePersonalWallet(ctx, fix.refundeeID))
	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	svc := NewService(pool, walletSvc, nil, mustKarachi(t))

	clearTransportTestHooks(t)
	gate := newWinnerPauseGate(t)
	TestHookAfterCancelTripRowForUpdate = gate.TripRowHook

	winnerDone := make(chan error, 1)
	go func() { winnerDone <- svc.CancelTrip(ctx, fix.tripID) }()
	gate.WaitReached(t, raceWait)

	contenderStarted, contenderDone := startContender(t, func() error {
		return svc.CancelTicketWithRole(ctx, fix.refundeeID, fix.ticketID, "STUDENT")
	})
	waitContenderStarted(t, contenderStarted, raceWait)
	gate.Release()

	require.NoError(t, waitWithTimeout(t, winnerDone, raceWait))
	_ = waitWithTimeout(t, contenderDone, raceWait)

	refunds, err := countRefundsForTicket(ctx, pool, fix.ticketID)
	require.NoError(t, err)
	require.Equal(t, 1, refunds)
	var status string
	require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM giki_transport.tickets WHERE id=$1`, fix.ticketID).Scan(&status))
	require.Equal(t, "CANCELLED_BY_ADMIN", status)
}

func TestReleaseAllHoldsVersusCancelTrip(t *testing.T) {
	pool := openIssue38Pool(t)
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	ctx := context.Background()
	fix := seedIssue38CancelFixture(t, ctx, pool, runID)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cleanupIssue38Fixture(t, cctx, pool, fix)
	})

	svc := NewService(pool, wallet.NewService(pool, "test-ledger-secret"), nil, mustKarachi(t))
	holdResp, err := svc.HoldSeats(ctx, fix.payerUserID, "STUDENT", HoldSeatsRequest{TripID: fix.tripID, Count: 1, PickupStopID: fix.pickupStopID, DropoffStopID: fix.dropoffStopID})
	require.NoError(t, err)

	clearTransportTestHooks(t)
	gate := newWinnerPauseGate(t)
	TestHookAfterReleaseAllHoldsTripRowForUpdate = gate.TripRowHook

	winnerDone := make(chan error, 1)
	go func() { winnerDone <- svc.ReleaseAllHolds(ctx, fix.payerUserID) }()
	gate.WaitReached(t, raceWait)

	contenderStarted, contenderDone := startContender(t, func() error {
		return svc.CancelTrip(ctx, fix.tripID)
	})
	waitContenderStarted(t, contenderStarted, raceWait)
	gate.Release()

	require.NoError(t, waitWithTimeout(t, winnerDone, raceWait))
	require.NoError(t, waitWithTimeout(t, contenderDone, raceWait))

	var holds int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_transport.trip_holds WHERE id=$1`, holdResp.Holds[0].HoldID).Scan(&holds))
	require.Equal(t, 0, holds)
	var avail int
	require.NoError(t, pool.QueryRow(ctx, `SELECT available_seats FROM giki_transport.trip WHERE id=$1`, fix.tripID).Scan(&avail))
	// Fixture starts at 48; hold decrements to 47; ReleaseAllHolds or CancelTrip hold phase restores to 48.
	require.Equal(t, issue38FixtureInitialAvailableSeats, avail, "released hold must restore initial available_seats, not total_capacity")
}

func TestExpiredHoldCleanupVersusCancelTrip(t *testing.T) {
	pool := openIssue38Pool(t)
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	ctx := context.Background()
	fix := seedIssue38CancelFixture(t, ctx, pool, runID)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cleanupIssue38Fixture(t, cctx, pool, fix)
	})

	svc := NewService(pool, wallet.NewService(pool, "test-ledger-secret"), nil, mustKarachi(t))
	holdResp, err := svc.HoldSeats(ctx, fix.payerUserID, "STUDENT", HoldSeatsRequest{TripID: fix.tripID, Count: 1, PickupStopID: fix.pickupStopID, DropoffStopID: fix.dropoffStopID})
	require.NoError(t, err)
	holdID := holdResp.Holds[0].HoldID
	_, err = pool.Exec(ctx, `UPDATE giki_transport.trip_holds SET expires_at = now() - interval '1 minute' WHERE id=$1`, holdID)
	require.NoError(t, err)
	q := transport_db.New(pool)

	clearTransportTestHooks(t)
	gate := newWinnerPauseGate(t)
	TestHookAfterCleanupSingleHoldTripRowForUpdate = gate.TripRowHook

	winnerDone := make(chan error, 1)
	go func() { winnerDone <- cleanupSingleHold(ctx, pool, q, holdID, fix.tripID) }()
	gate.WaitReached(t, raceWait)

	contenderStarted, contenderDone := startContender(t, func() error {
		return svc.CancelTrip(ctx, fix.tripID)
	})
	waitContenderStarted(t, contenderStarted, raceWait)
	gate.Release()

	require.NoError(t, waitWithTimeout(t, winnerDone, raceWait))
	require.NoError(t, waitWithTimeout(t, contenderDone, raceWait))

	var holds int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_transport.trip_holds WHERE trip_id=$1`, fix.tripID).Scan(&holds))
	require.Equal(t, 0, holds)
	var avail int
	require.NoError(t, pool.QueryRow(ctx, `SELECT available_seats FROM giki_transport.trip WHERE id=$1`, fix.tripID).Scan(&avail))
	require.Equal(t, issue38FixtureInitialAvailableSeats, avail, "expired-hold cleanup restores seat to fixture initial count")
}

func TestCancelTripRefundFailureRollsBack(t *testing.T) {
	pool := openIssue38Pool(t)
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	ctx := context.Background()
	fix := seedIssue38CancelFixture(t, ctx, pool, runID)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cleanupIssue38Fixture(t, cctx, pool, fix)
	})

	fundAndConfirmTicket(t, ctx, pool, &fix)
	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	require.NoError(t, walletSvc.EnsurePersonalWallet(ctx, fix.refundeeID))
	personalID, _ := walletSvc.GetWalletIDByUserIDInTx(ctx, nil, fix.refundeeID)

	clearTransportTestHooks(t)
	TestHookBeforeCancelTripRefundApply = func(uuid.UUID) error {
		return errors.New("injected refund failure")
	}

	svc := NewService(pool, walletSvc, nil, mustKarachi(t))
	require.Error(t, svc.CancelTrip(ctx, fix.tripID))

	var status string
	require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM giki_transport.tickets WHERE id=$1`, fix.ticketID).Scan(&status))
	require.Equal(t, "CONFIRMED", status)
	var manual string
	require.NoError(t, pool.QueryRow(ctx, `SELECT COALESCE(manual_status,'') FROM giki_transport.trip WHERE id=$1`, fix.tripID).Scan(&manual))
	require.NotEqual(t, "CANCELLED", manual)

	refunds, err := countRefundsForTicket(ctx, pool, fix.ticketID)
	require.NoError(t, err)
	require.Equal(t, 0, refunds)
	var holds int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_transport.trip_holds WHERE trip_id=$1`, fix.tripID).Scan(&holds))
	require.Equal(t, 0, holds)
	var avail int
	require.NoError(t, pool.QueryRow(ctx, `SELECT available_seats FROM giki_transport.trip WHERE id=$1`, fix.tripID).Scan(&avail))
	// fundAndConfirmTicket: 48 -> 47 hold+confirm; failed CancelTrip rolls back so seat stays consumed.
	require.Equal(t, issue38FixtureInitialAvailableSeats-1, avail, "rolled-back cancellation must not release confirmed ticket seat")
	bal, err := walletBalance(ctx, pool, personalID)
	require.NoError(t, err)
	require.Equal(t, int64(0), bal)
}

func TestConfirmBatchMultiTripInputOrderPermutations(t *testing.T) {
	pool := openIssue38Pool(t)
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	ctx := context.Background()
	walletSvc := wallet.NewService(pool, "test-ledger-secret")

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	var pickup, dropoff, routeID uuid.UUID
	require.NoError(t, tx.QueryRow(ctx, `INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id`, "mt-p "+runID).Scan(&pickup))
	require.NoError(t, tx.QueryRow(ctx, `INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id`, "mt-d "+runID).Scan(&dropoff))
	require.NoError(t, tx.QueryRow(ctx, `INSERT INTO giki_transport.routes (name, origin_stop_id, destination_stop_id) VALUES ($1,$2,$3) RETURNING id`, "mt-r "+runID, pickup, dropoff).Scan(&routeID))
	var trip1, trip2 uuid.UUID
	require.NoError(t, tx.QueryRow(ctx, `INSERT INTO giki_transport.trip (route_id, departure_time, booking_open_offset_minutes, booking_close_offset_minutes, direction, bus_type, total_capacity, available_seats, manual_status, base_price)
		VALUES ($1, now()+interval '5 days',0,0,'OUTBOUND','STUDENT',30,30,'OPEN',0) RETURNING id`, routeID).Scan(&trip1))
	require.NoError(t, tx.QueryRow(ctx, `INSERT INTO giki_transport.trip (route_id, departure_time, booking_open_offset_minutes, booking_close_offset_minutes, direction, bus_type, total_capacity, available_seats, manual_status, base_price)
		VALUES ($1, now()+interval '6 days',0,0,'OUTBOUND','STUDENT',30,30,'OPEN',0) RETURNING id`, routeID).Scan(&trip2))
	_, _ = tx.Exec(ctx, `INSERT INTO giki_transport.quota_rules (user_role, direction, weekly_limit, allow_dependent_booking) VALUES ('STUDENT','OUTBOUND',50,false) ON CONFLICT DO NOTHING`)
	payer := insertTestUser(t, ctx, tx, "mt-payer", "mt-"+runID+"@t.local", runID[:18])
	require.NoError(t, tx.Commit(ctx))
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = pool.Exec(cctx, `DELETE FROM giki_transport.tickets WHERE trip_id = ANY($1::uuid[])`, []uuid.UUID{trip1, trip2})
		_, _ = pool.Exec(cctx, `DELETE FROM giki_transport.trip_holds WHERE trip_id = ANY($1::uuid[])`, []uuid.UUID{trip1, trip2})
		_, _ = pool.Exec(cctx, `DELETE FROM giki_transport.trip WHERE id = ANY($1::uuid[])`, []uuid.UUID{trip1, trip2})
		_, _ = pool.Exec(cctx, `DELETE FROM giki_transport.routes WHERE id = $1`, routeID)
		_, _ = pool.Exec(cctx, `DELETE FROM giki_transport.stops WHERE id = ANY($1::uuid[])`, []uuid.UUID{pickup, dropoff})
		_, _ = pool.Exec(cctx, `DELETE FROM giki_wallet.users WHERE id = $1`, payer)
	})

	require.NoError(t, walletSvc.EnsurePersonalWallet(ctx, payer))
	svc := NewService(pool, walletSvc, nil, mustKarachi(t))
	expectedAdvisoryOrder := sortedWalletUUIDs(trip1, trip2)
	// sorted trip UUID advisory acquisition order is independent of confirm item order.
	require.Len(t, expectedAdvisoryOrder, 2)

	for _, perm := range []string{"AB", "BA"} {
		_, _ = pool.Exec(ctx, `DELETE FROM giki_transport.tickets WHERE trip_id = ANY($1::uuid[])`, []uuid.UUID{trip1, trip2})
		_, _ = pool.Exec(ctx, `DELETE FROM giki_transport.trip_holds WHERE trip_id = ANY($1::uuid[])`, []uuid.UUID{trip1, trip2})
		_, _ = pool.Exec(ctx, `UPDATE giki_transport.trip SET available_seats = 30 WHERE id = ANY($1::uuid[])`, []uuid.UUID{trip1, trip2})

		var advisoryOrder []uuid.UUID
		clearTransportTestHooks(t)
		TestHookAfterTripAdvisories = func(ids []uuid.UUID) {
			advisoryOrder = append([]uuid.UUID(nil), ids...)
		}
		hold1, _ := svc.HoldSeats(ctx, payer, "STUDENT", HoldSeatsRequest{TripID: trip1, Count: 1, PickupStopID: pickup, DropoffStopID: dropoff})
		hold2, _ := svc.HoldSeats(ctx, payer, "STUDENT", HoldSeatsRequest{TripID: trip2, Count: 1, PickupStopID: pickup, DropoffStopID: dropoff})
		items := []ConfirmItem{
			{HoldID: hold1.Holds[0].HoldID, PassengerName: "p1", PassengerRelation: "SELF"},
			{HoldID: hold2.Holds[0].HoldID, PassengerName: "p2", PassengerRelation: "SELF"},
		}
		if perm == "BA" {
			items[0], items[1] = items[1], items[0]
		}
		resp, cerr := svc.ConfirmBatch(ctx, payer, "STUDENT", items)
		require.NoError(t, cerr, perm)
		require.Len(t, resp.Tickets, 2)
		require.Equal(t, expectedAdvisoryOrder, advisoryOrder, "perm %s: advisory order is sorted by trip UUID, not hold input order", perm)
	}
	t.Log("AB and BA intentionally share the same expected advisory order because lockTripAdvisories sorts trip IDs before acquisition")
}

func TestApplyDoubleEntryDoesNotAcquireWalletRowLocksAfterLockPhase(t *testing.T) {
	pool := openIssue38Pool(t)
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	ctx := context.Background()
	fix := seedIssue38CancelFixture(t, ctx, pool, runID)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cleanupIssue38Fixture(t, cctx, pool, fix)
	})
	_, err := pool.Exec(ctx, `UPDATE giki_transport.trip SET base_price = 0 WHERE id = $1`, fix.tripID)
	require.NoError(t, err)

	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	svc := NewService(pool, walletSvc, nil, mustKarachi(t))
	holdResp, err := svc.HoldSeats(ctx, fix.payerUserID, "STUDENT", HoldSeatsRequest{TripID: fix.tripID, Count: 1, PickupStopID: fix.pickupStopID, DropoffStopID: fix.dropoffStopID})
	require.NoError(t, err)

	clearTransportTestHooks(t)
	clearWalletTestHooks(t)

	var rowLockCount atomic.Int32
	var locksAtApplyPhase atomic.Int32
	wallet.TestHookOnWalletRowLock = func(uuid.UUID) { rowLockCount.Add(1) }
	applyPhase := atomic.Bool{}
	wallet.TestWalletRowLockDeniedWhenSet = func() bool { return applyPhase.Load() }

	TestHookAfterConfirmBatchWalletLock = func() {
		locksAtApplyPhase.Store(rowLockCount.Load())
		applyPhase.Store(true)
	}

	_, err = svc.ConfirmBatch(ctx, fix.payerUserID, "STUDENT", []ConfirmItem{{
		HoldID: holdResp.Holds[0].HoldID, PassengerName: "Free", PassengerRelation: "SELF",
	}})
	require.NoError(t, err)
	require.Greater(t, locksAtApplyPhase.Load(), int32(0))
	require.Equal(t, locksAtApplyPhase.Load(), rowLockCount.Load(), "ConfirmBatch path must not row-lock wallets after the composed lock phase")
}

func TestCancelTripDoesNotNeedSecondPoolConnection(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	testPool := openConfiguredPool(t, databaseURL, 2, "canceltrip-pool-"+runID[:10])
	ctx := context.Background()
	walletSvc := wallet.NewService(testPool, "test-ledger-secret")
	loc := mustKarachi(t)

	seedCtx, seedCancel := context.WithTimeout(ctx, 15*time.Second)
	fix := seedIssue38CancelFixture(t, seedCtx, testPool, runID)
	seedCancel()
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cleanupIssue38Fixture(t, cctx, testPool, fix)
	})

	fundAndConfirmTicket(t, ctx, testPool, &fix)
	require.NoError(t, walletSvc.EnsurePersonalWallet(ctx, fix.refundeeID))

	clearTransportTestHooks(t)
	gate := newWinnerPauseGate(t)
	TestHookBeforeCancelTripWalletPhase = gate.Pause

	done := make(chan error, 1)
	go func() { done <- NewService(testPool, walletSvc, nil, loc).CancelTrip(ctx, fix.tripID) }()
	gate.WaitReached(t, raceWait)

	acquireCtx, acquireCancel := context.WithTimeout(ctx, 5*time.Second)
	secondTx, err := testPool.Begin(acquireCtx)
	acquireCancel()
	require.NoError(t, err, "second connection on same pool while CancelTrip tx is open")
	_ = secondTx.Rollback(ctx)

	gate.Release()
	require.NoError(t, waitWithTimeout(t, done, raceWait))
}
