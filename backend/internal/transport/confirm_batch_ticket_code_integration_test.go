package transport

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/common"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/hash-walker/giki-wallet/internal/worker"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

type confirmBatchFixture struct {
	runID          string
	tripID         uuid.UUID
	pickupStopID   uuid.UUID
	dropoffStopID  uuid.UUID
	routeID        uuid.UUID
	bookingUserID  uuid.UUID
	occupantUserID uuid.UUID
	holdIDs        []uuid.UUID
	basePrice      int32
}

func TestConfirmBatchRetriesAfterTicketCodeCollision(t *testing.T) {
	pool := openQuotaTestPool(t)
	loc := mustKarachi(t)
	ctx := context.Background()
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")[:16]

	fixture := seedConfirmBatchFixture(t, ctx, pool, runID, 2)
	t.Cleanup(func() { cleanupConfirmBatchFixture(t, pool, fixture) })

	insertOccupiedTicketCode(t, ctx, pool, fixture, fixture.occupantUserID, 1, "11111")

	setConfirmTicketCodes(t, "11111", "22222", "33333")

	walletSvc := wallet.NewService(pool, "integration-test-ledger-secret")
	const fundAmount int64 = 500_000
	fundStudentWallet(t, ctx, pool, walletSvc, fixture.bookingUserID, fundAmount)
	balanceBefore := walletBalance(t, ctx, pool, fixture.bookingUserID)

	transportSvc := NewService(pool, walletSvc, worker.NewWorker(pool, nil), loc)
	resp, err := transportSvc.ConfirmBatch(ctx, fixture.bookingUserID, "STUDENT", []ConfirmItem{
		{
			HoldID:            fixture.holdIDs[0],
			PassengerName:     "Collision Retry A",
			PassengerRelation: "SELF",
		},
		{
			HoldID:            fixture.holdIDs[1],
			PassengerName:     "Collision Retry B",
			PassengerRelation: "SELF",
		},
	})
	require.NoError(t, err)
	require.Len(t, resp.Tickets, 2)

	codes := ticketCodesForUserOnTrip(t, ctx, pool, fixture.tripID, fixture.bookingUserID)
	require.ElementsMatch(t, []string{"22222", "33333"}, codes)
	require.Equal(t, 0, holdCount(t, ctx, pool, fixture.holdIDs))

	expectedDebit := int64(fixture.basePrice) * 2
	require.Equal(t, balanceBefore-expectedDebit, walletBalance(t, ctx, pool, fixture.bookingUserID))

	for _, ticket := range resp.Tickets {
		require.Equal(t, 1, transportBookingTxnCount(t, ctx, pool, ticket.TicketID.String()))
	}
}

func TestConfirmBatchRollsBackAfterExhaustedCodeRetries(t *testing.T) {
	pool := openQuotaTestPool(t)
	loc := mustKarachi(t)
	ctx := context.Background()
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")[:16]

	fixture := seedConfirmBatchFixture(t, ctx, pool, runID, 1)
	t.Cleanup(func() { cleanupConfirmBatchFixture(t, pool, fixture) })

	insertOccupiedTicketCode(t, ctx, pool, fixture, fixture.occupantUserID, 1, "11111")
	attempts := setConfirmTicketCodes(t, "11111", "11111", "11111", "11111", "11111")

	walletSvc := wallet.NewService(pool, "integration-test-ledger-secret")
	fundStudentWallet(t, ctx, pool, walletSvc, fixture.bookingUserID, 500_000)
	balanceBefore := walletBalance(t, ctx, pool, fixture.bookingUserID)
	ticketsBefore := ticketCountForUserOnTrip(t, ctx, pool, fixture.tripID, fixture.bookingUserID)
	bookingTxnsBefore := transportBookingTxnCountForUser(t, ctx, pool, fixture.bookingUserID)

	transportSvc := NewService(pool, walletSvc, worker.NewWorker(pool, nil), loc)
	_, err := transportSvc.ConfirmBatch(ctx, fixture.bookingUserID, "STUDENT", []ConfirmItem{
		{
			HoldID:            fixture.holdIDs[0],
			PassengerName:     "Exhausted Retries",
			PassengerRelation: "SELF",
		},
	})
	require.ErrorIs(t, err, pgx.ErrNoRows)
	var appErr *commonerrors.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, commonerrors.ErrDatabase.Code, appErr.Code)
	require.Equal(t, 5, *attempts)

	require.Equal(t, 1, holdCount(t, ctx, pool, fixture.holdIDs))
	require.Equal(t, ticketsBefore, ticketCountForUserOnTrip(t, ctx, pool, fixture.tripID, fixture.bookingUserID))
	require.Equal(t, balanceBefore, walletBalance(t, ctx, pool, fixture.bookingUserID))
	require.Equal(t, bookingTxnsBefore, transportBookingTxnCountForUser(t, ctx, pool, fixture.bookingUserID))
}

func TestConfirmBatchRollsBackWhenSecondDependentRejected(t *testing.T) {
	pool := openQuotaTestPool(t)
	loc := mustKarachi(t)
	ctx := context.Background()
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")[:16]

	fixture := seedConfirmBatchFixture(t, ctx, pool, runID, 2)
	t.Cleanup(func() { cleanupConfirmBatchFixture(t, pool, fixture) })

	walletSvc := wallet.NewService(pool, "integration-test-ledger-secret")
	fundStudentWallet(t, ctx, pool, walletSvc, fixture.bookingUserID, 500_000)
	balanceBefore := walletBalance(t, ctx, pool, fixture.bookingUserID)

	transportSvc := NewService(pool, walletSvc, worker.NewWorker(pool, nil), loc)
	_, err := transportSvc.ConfirmBatch(ctx, fixture.bookingUserID, "STUDENT", []ConfirmItem{
		{
			HoldID:            fixture.holdIDs[0],
			PassengerName:     "Accepted Self",
			PassengerRelation: "SELF",
		},
		{
			HoldID:            fixture.holdIDs[1],
			PassengerName:     "Rejected Guest",
			PassengerRelation: "GUEST",
		},
	})
	require.ErrorIs(t, err, ErrDependentBookingNotAllowed)

	require.Equal(t, 2, holdCount(t, ctx, pool, fixture.holdIDs))
	require.Equal(t, 0, ticketCountForUserOnTrip(t, ctx, pool, fixture.tripID, fixture.bookingUserID))
	require.Equal(t, balanceBefore, walletBalance(t, ctx, pool, fixture.bookingUserID))
	require.Equal(t, 0, transportBookingTxnCountForUser(t, ctx, pool, fixture.bookingUserID))
}

// setConfirmTicketCodes returns a pointer to the number of codes requested so far.
func setConfirmTicketCodes(t *testing.T, codes ...string) *int {
	t.Helper()
	idx := 0
	prev := confirmTicketCodeGen
	confirmTicketCodeGen = func() string {
		if idx >= len(codes) {
			t.Fatalf("confirm ticket code generator exhausted after %d codes", len(codes))
		}
		code := codes[idx]
		idx++
		return code
	}
	t.Cleanup(func() { confirmTicketCodeGen = prev })
	return &idx
}

func seedConfirmBatchFixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool, runID string, holdCount int) confirmBatchFixture {
	t.Helper()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() {
		rbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(rbCtx)
	}()

	fixture := confirmBatchFixture{runID: runID, basePrice: 35_000}
	require.NoError(t, tx.QueryRow(ctx, `
		INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id
	`, "Confirm pickup "+runID).Scan(&fixture.pickupStopID))
	require.NoError(t, tx.QueryRow(ctx, `
		INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id
	`, "Confirm dropoff "+runID).Scan(&fixture.dropoffStopID))
	require.NoError(t, tx.QueryRow(ctx, `
		INSERT INTO giki_transport.routes (name, origin_stop_id, destination_stop_id)
		VALUES ($1, $2, $3)
		RETURNING id
	`, "Confirm route "+runID, fixture.pickupStopID, fixture.dropoffStopID).Scan(&fixture.routeID))
	require.NoError(t, tx.QueryRow(ctx, `
		INSERT INTO giki_transport.trip (
			route_id, departure_time,
			booking_open_offset_minutes, booking_close_offset_minutes,
			direction, bus_type, total_capacity, available_seats, manual_status, base_price
		) VALUES (
			$1, now() + interval '2 days',
			0, 0,
			'OUTBOUND', 'STUDENT', 100, 100, 'OPEN', $2
		)
		RETURNING id
	`, fixture.routeID, fixture.basePrice).Scan(&fixture.tripID))

	for i, stopID := range []uuid.UUID{fixture.pickupStopID, fixture.dropoffStopID} {
		_, err = tx.Exec(ctx, `
			INSERT INTO giki_transport.trip_stops (trip_id, stop_id, sequence_order) VALUES ($1, $2, $3)
		`, fixture.tripID, stopID, i+1)
		require.NoError(t, err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO giki_transport.quota_rules (user_role, direction, weekly_limit, allow_dependent_booking)
		VALUES ('STUDENT', 'OUTBOUND', 10, false)
		ON CONFLICT DO NOTHING
	`)
	require.NoError(t, err)

	fixture.bookingUserID = insertTestUser(t, ctx, tx,
		"Confirm Booking "+runID,
		fmt.Sprintf("confirm-book-%s@example.test", runID),
		runID+"01",
	)
	fixture.occupantUserID = insertTestUser(t, ctx, tx,
		"Code Occupant "+runID,
		fmt.Sprintf("confirm-occ-%s@example.test", runID),
		runID+"02",
	)

	expiresAt := time.Now().Add(10 * time.Minute)
	for i := 0; i < holdCount; i++ {
		var holdID uuid.UUID
		require.NoError(t, tx.QueryRow(ctx, `
			INSERT INTO giki_transport.trip_holds (
				trip_id, user_id, pickup_stop_id, dropoff_stop_id, expires_at
			) VALUES ($1, $2, $3, $4, $5)
			RETURNING id
		`, fixture.tripID, fixture.bookingUserID, fixture.pickupStopID, fixture.dropoffStopID, expiresAt).Scan(&holdID))
		fixture.holdIDs = append(fixture.holdIDs, holdID)
	}

	require.NoError(t, tx.Commit(ctx))
	return fixture
}

func insertOccupiedTicketCode(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fixture confirmBatchFixture, userID uuid.UUID, serialNo int, code string) {
	t.Helper()
	_, err := pool.Exec(ctx, `
		INSERT INTO giki_transport.tickets (
			trip_id, user_id, serial_no, ticket_code,
			pickup_stop_id, dropoff_stop_id,
			passenger_name, passenger_relation, status, price_paid
		) VALUES ($1, $2, $3, $4, $5, $6, 'Occupied', 'SELF', 'CONFIRMED', $7)
	`, fixture.tripID, userID, serialNo, code, fixture.pickupStopID, fixture.dropoffStopID, fixture.basePrice)
	require.NoError(t, err)
}

func cleanupConfirmBatchFixture(t *testing.T, pool *pgxpool.Pool, fixture confirmBatchFixture) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()

	exec := func(sql string, args ...any) {
		t.Helper()
		_, execErr := tx.Exec(ctx, sql, args...)
		require.NoError(t, execErr)
	}

	exec(`DELETE FROM giki_transport.trip_holds WHERE trip_id = $1`, fixture.tripID)
	exec(`DELETE FROM giki_transport.tickets WHERE trip_id = $1`, fixture.tripID)
	for _, userID := range []uuid.UUID{fixture.bookingUserID, fixture.occupantUserID} {
		exec(`
			WITH user_txns AS (
				SELECT DISTINCT l.transaction_id AS id
				FROM giki_wallet.ledger l
				JOIN giki_wallet.wallets w ON w.id = l.wallet_id
				WHERE w.user_id = $1
			),
			del_ledger AS (
				DELETE FROM giki_wallet.ledger
				WHERE transaction_id IN (SELECT id FROM user_txns)
			)
			DELETE FROM giki_wallet.transactions
			WHERE id IN (SELECT id FROM user_txns)`, userID)
		exec(`DELETE FROM giki_wallet.wallets WHERE user_id = $1`, userID)
		exec(`DELETE FROM giki_wallet.users WHERE id = $1`, userID)
	}
	exec(`DELETE FROM giki_transport.trip WHERE id = $1`, fixture.tripID)
	exec(`DELETE FROM giki_transport.routes WHERE id = $1`, fixture.routeID)
	exec(`DELETE FROM giki_transport.stops WHERE id = ANY($1::uuid[])`, []uuid.UUID{fixture.pickupStopID, fixture.dropoffStopID})
	require.NoError(t, tx.Commit(ctx))
}

func fundStudentWallet(t *testing.T, ctx context.Context, pool *pgxpool.Pool, walletSvc *wallet.Service, userID uuid.UUID, amount int64) {
	t.Helper()
	_, err := walletSvc.GetSystemWalletByName(ctx, wallet.GikiWallet, wallet.SystemWalletLiability)
	require.NoError(t, err)

	err = common.WithTransaction(ctx, pool, func(tx pgx.Tx) error {
		userWallet, err := walletSvc.GetOrCreateWallet(ctx, tx, userID)
		if err != nil {
			return err
		}
		liabilityID, err := walletSvc.GetSystemWalletByNameInTx(ctx, tx, wallet.GikiWallet, wallet.SystemWalletLiability)
		if err != nil {
			return err
		}
		return walletSvc.ExecuteTransaction(ctx, tx, liabilityID, userWallet.ID, amount, "TEST_TOPUP", uuid.New().String(), "confirm batch integration test funding")
	})
	require.NoError(t, err)
}

func walletBalance(t *testing.T, ctx context.Context, pool *pgxpool.Pool, userID uuid.UUID) int64 {
	t.Helper()
	var balance int64
	err := pool.QueryRow(ctx, `
		SELECT COALESCE((
			SELECT l.balance_after
			FROM giki_wallet.ledger l
			JOIN giki_wallet.wallets w ON w.id = l.wallet_id
			WHERE w.user_id = $1
			ORDER BY l.created_at DESC, l.id DESC
			LIMIT 1
		), 0)
	`, userID).Scan(&balance)
	require.NoError(t, err)
	return balance
}

func holdCount(t *testing.T, ctx context.Context, pool *pgxpool.Pool, holdIDs []uuid.UUID) int {
	t.Helper()
	var count int
	err := pool.QueryRow(ctx, `
		SELECT COUNT(*)::int FROM giki_transport.trip_holds WHERE id = ANY($1::uuid[])
	`, holdIDs).Scan(&count)
	require.NoError(t, err)
	return count
}

func ticketCodesForUserOnTrip(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tripID, userID uuid.UUID) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `
		SELECT ticket_code FROM giki_transport.tickets
		WHERE trip_id = $1 AND user_id = $2
		ORDER BY serial_no
	`, tripID, userID)
	require.NoError(t, err)
	defer rows.Close()

	var codes []string
	for rows.Next() {
		var code string
		require.NoError(t, rows.Scan(&code))
		codes = append(codes, strings.TrimSpace(code))
	}
	require.NoError(t, rows.Err())
	return codes
}

func ticketCountForUserOnTrip(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tripID, userID uuid.UUID) int {
	t.Helper()
	var count int
	err := pool.QueryRow(ctx, `
		SELECT COUNT(*)::int FROM giki_transport.tickets WHERE trip_id = $1 AND user_id = $2
	`, tripID, userID).Scan(&count)
	require.NoError(t, err)
	return count
}

func transportBookingTxnCount(t *testing.T, ctx context.Context, pool *pgxpool.Pool, ticketID string) int {
	t.Helper()
	var count int
	err := pool.QueryRow(ctx, `
		SELECT COUNT(*)::int FROM giki_wallet.transactions
		WHERE type = 'TRANSPORT_BOOKING' AND reference_id = $1
	`, ticketID).Scan(&count)
	require.NoError(t, err)
	return count
}

func transportBookingTxnCountForUser(t *testing.T, ctx context.Context, pool *pgxpool.Pool, userID uuid.UUID) int {
	t.Helper()
	var count int
	err := pool.QueryRow(ctx, `
		SELECT COUNT(*)::int
		FROM giki_wallet.transactions t
		JOIN giki_wallet.ledger l ON l.transaction_id = t.id
		JOIN giki_wallet.wallets w ON w.id = l.wallet_id
		WHERE t.type = 'TRANSPORT_BOOKING' AND w.user_id = $1
	`, userID).Scan(&count)
	require.NoError(t, err)
	return count
}
