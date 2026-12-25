package transport

import (
	"context"
	"errors"
	"fmt"
	"go/build"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/hash-walker/giki-wallet/internal/worker"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

const confirmBatchTimeout = 5 * time.Second

// TestConfirmBatchUsesOnePoolConnection fails if a student or employee
// confirmation checks out a second pool connection for the revenue wallet.
// MaxConns is 1, so that checkout would block until the context deadline.
func TestConfirmBatchUsesOnePoolConnection(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}

	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	// The revenue wallet name is global. Run against a private database so this
	// test can create and remove that row without touching the shared database.
	databaseURL = provisionIsolatedDatabase(t, databaseURL)
	adminPool := openConfiguredPool(t, databaseURL, 4, "confirm-admin-"+runID[:12])
	testPool := openConfiguredPool(t, databaseURL, 1, "confirm-pool-"+runID[:12])
	require.Equal(t, int32(1), testPool.Stat().MaxConns())
	requireIsolatedDatabase(t, adminPool)

	loc := mustKarachi(t)
	svc := NewService(testPool, wallet.NewService(testPool, "confirm-batch-test-secret"), worker.NewWorker(testPool, nil), loc)

	var createdRevenueID uuid.UUID

	t.Run("failed confirmation rolls back wallet ticket and ledger", func(t *testing.T) {
		fixture := seedConfirmFixture(t, adminPool, runID, "rollback", "STUDENT", false)
		t.Cleanup(func() {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), confirmBatchTimeout)
			defer cancel()
			cleanupConfirmFixture(t, cleanupCtx, adminPool, fixture)
		})

		_, err := callConfirmBatch(t, svc, fixture.userID, "STUDENT", []ConfirmItem{
			{HoldID: fixture.validHoldID, PassengerName: "Rollback Rider", PassengerRelation: "SELF"},
			{HoldID: fixture.expiredHoldID, PassengerName: "Expired Rider", PassengerRelation: "SELF"},
		})
		require.ErrorIs(t, err, ErrHoldExpired)
		require.Equal(t, int32(0), testPool.Stat().AcquiredConns(), "ConfirmBatch left a pool connection checked out")

		assertCtx, assertCancel := context.WithTimeout(context.Background(), confirmBatchTimeout)
		defer assertCancel()
		require.Equal(t, 0, countTickets(t, assertCtx, adminPool, fixture.tripID))
		require.Equal(t, 2, countTripHolds(t, assertCtx, adminPool, fixture.tripID))
		require.Equal(t, 0, countBookings(t, assertCtx, adminPool, fixture.userID))
		require.Equal(t, uuid.Nil, revenueWalletID(t, assertCtx, adminPool), "rolled-back confirmation left a revenue wallet")
		require.Equal(t, int64(100000), walletBalanceByID(t, assertCtx, adminPool, fixture.personalWalletID), "seed balance changed")
	})

	t.Run("student creates missing revenue wallet", func(t *testing.T) {
		fixture := seedConfirmFixture(t, adminPool, runID, "student-new", "STUDENT", true)
		t.Cleanup(func() {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), confirmBatchTimeout)
			defer cancel()
			cleanupConfirmFixture(t, cleanupCtx, adminPool, fixture)
		})

		beforeCtx, beforeCancel := context.WithTimeout(context.Background(), confirmBatchTimeout)
		defer beforeCancel()
		require.Equal(t, uuid.Nil, revenueWalletID(t, beforeCtx, adminPool))

		resp := confirmOne(t, svc, testPool, fixture, "STUDENT", "New Wallet Rider")

		afterCtx, afterCancel := context.WithTimeout(context.Background(), confirmBatchTimeout)
		defer afterCancel()
		createdRevenueID = revenueWalletID(t, afterCtx, adminPool)
		require.NotEqual(t, uuid.Nil, createdRevenueID)
		assertBooking(t, afterCtx, adminPool, fixture, resp.Tickets[0].TicketID, createdRevenueID)
	})

	t.Run("employee uses existing revenue wallet", func(t *testing.T) {
		require.NotEqual(t, uuid.Nil, createdRevenueID, "student subtest did not create the revenue wallet")
		fixture := seedConfirmFixture(t, adminPool, runID, "employee", "EMPLOYEE", true)
		t.Cleanup(func() {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), confirmBatchTimeout)
			defer cancel()
			cleanupConfirmFixture(t, cleanupCtx, adminPool, fixture)
		})

		resp := confirmOne(t, svc, testPool, fixture, "EMPLOYEE", "Employee Rider")

		afterCtx, afterCancel := context.WithTimeout(context.Background(), confirmBatchTimeout)
		defer afterCancel()
		require.Equal(t, createdRevenueID, revenueWalletID(t, afterCtx, adminPool))
		assertBooking(t, afterCtx, adminPool, fixture, resp.Tickets[0].TicketID, createdRevenueID)
	})

	t.Run("student uses existing revenue wallet", func(t *testing.T) {
		require.NotEqual(t, uuid.Nil, createdRevenueID, "student subtest did not create the revenue wallet")
		fixture := seedConfirmFixture(t, adminPool, runID, "student-existing", "STUDENT", true)
		t.Cleanup(func() {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), confirmBatchTimeout)
			defer cancel()
			cleanupConfirmFixture(t, cleanupCtx, adminPool, fixture)
		})

		resp := confirmOne(t, svc, testPool, fixture, "STUDENT", "Existing Wallet Rider")

		afterCtx, afterCancel := context.WithTimeout(context.Background(), confirmBatchTimeout)
		defer afterCancel()
		require.Equal(t, createdRevenueID, revenueWalletID(t, afterCtx, adminPool))
		assertBooking(t, afterCtx, adminPool, fixture, resp.Tickets[0].TicketID, createdRevenueID)
	})
}

type confirmFixture struct {
	userID           uuid.UUID
	personalWalletID uuid.UUID
	tripID           uuid.UUID
	routeID          uuid.UUID
	pickupStopID     uuid.UUID
	dropoffStopID    uuid.UUID
	validHoldID      uuid.UUID
	expiredHoldID    uuid.UUID
	email            string
	seedRef          string
}

func callConfirmBatch(t *testing.T, svc *Service, userID uuid.UUID, role string, items []ConfirmItem) (*ConfirmBatchResponse, error) {
	t.Helper()
	type outcome struct {
		resp *ConfirmBatchResponse
		err  error
	}
	done := make(chan outcome, 1)
	go func() {
		reqCtx, cancel := context.WithTimeout(context.Background(), confirmBatchTimeout)
		defer cancel()
		resp, err := svc.ConfirmBatch(reqCtx, userID, role, items)
		done <- outcome{resp: resp, err: err}
	}()
	select {
	case result := <-done:
		return result.resp, result.err
	case <-time.After(confirmBatchTimeout + time.Second):
		t.Fatal("ConfirmBatch did not return before the deadline")
		return nil, context.DeadlineExceeded
	}
}

func confirmOne(t *testing.T, svc *Service, testPool *pgxpool.Pool, fixture confirmFixture, role, passenger string) *ConfirmBatchResponse {
	t.Helper()
	resp, err := callConfirmBatch(t, svc, fixture.userID, role, []ConfirmItem{{
		HoldID:            fixture.validHoldID,
		PassengerName:     passenger,
		PassengerRelation: "SELF",
	}})
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.Len(t, resp.Tickets, 1)
	require.NotEqual(t, uuid.Nil, resp.Tickets[0].TicketID)
	require.Equal(t, "CONFIRMED", resp.Tickets[0].Status)
	require.Equal(t, int32(0), testPool.Stat().AcquiredConns(), "ConfirmBatch left a pool connection checked out")
	return resp
}

func assertBooking(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fixture confirmFixture, ticketID, revenueID uuid.UUID) {
	t.Helper()
	var (
		status    string
		pricePaid int
		userID    uuid.UUID
	)
	err := pool.QueryRow(ctx, `
		SELECT status, price_paid, user_id
		FROM giki_transport.tickets
		WHERE id = $1 AND trip_id = $2
	`, ticketID, fixture.tripID).Scan(&status, &pricePaid, &userID)
	require.NoError(t, err)
	require.Equal(t, "CONFIRMED", status)
	require.Equal(t, 2500, pricePaid)
	require.Equal(t, fixture.userID, userID)
	require.Equal(t, 0, countTripHolds(t, ctx, pool, fixture.tripID))

	var ledgerRows int
	err = pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM giki_wallet.ledger l
		JOIN giki_wallet.transactions t ON t.id = l.transaction_id
		WHERE t.type = 'TRANSPORT_BOOKING' AND t.reference_id = $1
	`, ticketID.String()).Scan(&ledgerRows)
	require.NoError(t, err)
	require.Equal(t, 2, ledgerRows, "booking debit and revenue credit")

	var creditWallet uuid.UUID
	err = pool.QueryRow(ctx, `
		SELECT l.wallet_id
		FROM giki_wallet.ledger l
		JOIN giki_wallet.transactions t ON t.id = l.transaction_id
		WHERE t.type = 'TRANSPORT_BOOKING' AND t.reference_id = $1 AND l.amount > 0
	`, ticketID.String()).Scan(&creditWallet)
	require.NoError(t, err)
	require.Equal(t, revenueID, creditWallet)
	require.Equal(t, int64(97500), walletBalanceByID(t, ctx, pool, fixture.personalWalletID))
}

func seedConfirmFixture(t *testing.T, pool *pgxpool.Pool, runID, label, userType string, validOnly bool) confirmFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), confirmBatchTimeout)
	defer cancel()

	fixture := confirmFixture{
		email:   fmt.Sprintf("confirm-%s-%s@example.test", runID[:8], label),
		seedRef: "confirm-seed-" + runID + "-" + label,
	}
	phone := fmt.Sprintf("c%s%s", runID[:8], label)
	if len(phone) > 20 {
		phone = phone[:20]
	}

	err := pool.QueryRow(ctx, `
		INSERT INTO giki_wallet.users (name, email, phone_number, password_hash, user_type)
		VALUES ($1, $2, $3, 'test-hash', $4)
		RETURNING id
	`, "Confirm "+label, fixture.email, phone, userType).Scan(&fixture.userID)
	require.NoError(t, err)

	err = pool.QueryRow(ctx, `
		INSERT INTO giki_wallet.wallets (user_id, name, type, status)
		VALUES ($1, 'Personal Wallet', 'PERSONAL', 'ACTIVE')
		RETURNING id
	`, fixture.userID).Scan(&fixture.personalWalletID)
	require.NoError(t, err)

	var seedTxn uuid.UUID
	err = pool.QueryRow(ctx, `
		INSERT INTO giki_wallet.transactions (type, reference_id, description)
		VALUES ('TEST_SEED', $1, 'confirm batch test balance')
		RETURNING id
	`, fixture.seedRef).Scan(&seedTxn)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO giki_wallet.ledger (wallet_id, amount, transaction_id, balance_after, row_hash)
		VALUES ($1, 100000, $2, 100000, 'confirm-batch-test-seed')
	`, fixture.personalWalletID, seedTxn)
	require.NoError(t, err)

	err = pool.QueryRow(ctx, `
		INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id
	`, "Confirm pickup "+label+" "+runID).Scan(&fixture.pickupStopID)
	require.NoError(t, err)
	err = pool.QueryRow(ctx, `
		INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id
	`, "Confirm dropoff "+label+" "+runID).Scan(&fixture.dropoffStopID)
	require.NoError(t, err)
	err = pool.QueryRow(ctx, `
		INSERT INTO giki_transport.routes (name, origin_stop_id, destination_stop_id)
		VALUES ($1, $2, $3)
		RETURNING id
	`, "Confirm "+label+" "+runID, fixture.pickupStopID, fixture.dropoffStopID).Scan(&fixture.routeID)
	require.NoError(t, err)
	err = pool.QueryRow(ctx, `
		INSERT INTO giki_transport.trip (
			route_id, departure_time,
			booking_open_offset_minutes, booking_close_offset_minutes,
			direction, bus_type, total_capacity, available_seats, manual_status, base_price
		) VALUES (
			$1, now() + interval '2 days',
			0, 0,
			'OUTBOUND', 'STUDENT', 100, 100, 'OPEN', 2500
		)
		RETURNING id
	`, fixture.routeID).Scan(&fixture.tripID)
	require.NoError(t, err)
	for i, stopID := range []uuid.UUID{fixture.pickupStopID, fixture.dropoffStopID} {
		_, err = pool.Exec(ctx, `
			INSERT INTO giki_transport.trip_stops (trip_id, stop_id, sequence_order) VALUES ($1, $2, $3)
		`, fixture.tripID, stopID, i+1)
		require.NoError(t, err)
	}
	// Fixtures share one rule per role. It goes away with the isolated database.
	_, err = pool.Exec(ctx, `
		INSERT INTO giki_transport.quota_rules (user_role, direction, weekly_limit, allow_dependent_booking)
		VALUES ($1, 'OUTBOUND', 10, false)
		ON CONFLICT (user_role, direction) DO NOTHING
	`, userType)
	require.NoError(t, err)

	err = pool.QueryRow(ctx, `
		INSERT INTO giki_transport.trip_holds (
			trip_id, user_id, pickup_stop_id, dropoff_stop_id, expires_at
		) VALUES ($1, $2, $3, $4, now() + interval '10 minutes')
		RETURNING id
	`, fixture.tripID, fixture.userID, fixture.pickupStopID, fixture.dropoffStopID).Scan(&fixture.validHoldID)
	require.NoError(t, err)
	if !validOnly {
		err = pool.QueryRow(ctx, `
			INSERT INTO giki_transport.trip_holds (
				trip_id, user_id, pickup_stop_id, dropoff_stop_id, expires_at
			) VALUES ($1, $2, $3, $4, now() - interval '1 minute')
			RETURNING id
		`, fixture.tripID, fixture.userID, fixture.pickupStopID, fixture.dropoffStopID).Scan(&fixture.expiredHoldID)
		require.NoError(t, err)
	}
	return fixture
}

func cleanupConfirmFixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fixture confirmFixture) {
	t.Helper()
	_, err := pool.Exec(ctx, `DELETE FROM giki_wallet.jobs WHERE payload::text LIKE '%' || $1 || '%'`, fixture.email)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		DELETE FROM giki_wallet.ledger
		WHERE wallet_id = $1
		   OR transaction_id IN (
				SELECT id FROM giki_wallet.transactions
				WHERE reference_id = $2
				   OR reference_id IN (
						SELECT id::text FROM giki_transport.tickets WHERE user_id = $3
				   )
		   )
	`, fixture.personalWalletID, fixture.seedRef, fixture.userID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		DELETE FROM giki_wallet.transactions
		WHERE reference_id = $1
		   OR reference_id IN (
				SELECT id::text FROM giki_transport.tickets WHERE user_id = $2
		   )
	`, fixture.seedRef, fixture.userID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_transport.tickets WHERE user_id = $1`, fixture.userID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_transport.trip_holds WHERE user_id = $1`, fixture.userID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_transport.trip_stops WHERE trip_id = $1`, fixture.tripID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_transport.trip WHERE id = $1`, fixture.tripID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_transport.routes WHERE id = $1`, fixture.routeID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_transport.stops WHERE id = $1 OR id = $2`, fixture.pickupStopID, fixture.dropoffStopID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_wallet.wallets WHERE id = $1`, fixture.personalWalletID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_wallet.users WHERE id = $1`, fixture.userID)
	require.NoError(t, err)
}

func countTickets(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tripID uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_transport.tickets WHERE trip_id = $1`, tripID).Scan(&n))
	return n
}

func countTripHolds(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tripID uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_transport.trip_holds WHERE trip_id = $1`, tripID).Scan(&n))
	return n
}

func countBookings(t *testing.T, ctx context.Context, pool *pgxpool.Pool, userID uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM giki_wallet.transactions t
		JOIN giki_wallet.ledger l ON l.transaction_id = t.id
		JOIN giki_wallet.wallets w ON w.id = l.wallet_id
		WHERE t.type = 'TRANSPORT_BOOKING' AND w.user_id = $1
	`, userID).Scan(&n))
	return n
}

func revenueWalletID(t *testing.T, ctx context.Context, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := pool.QueryRow(ctx, `
		SELECT id FROM giki_wallet.wallets
		WHERE name = 'Transport Revenue' AND type = 'SYS_REVENUE'
	`).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil
	}
	require.NoError(t, err)
	return id
}

func walletBalanceByID(t *testing.T, ctx context.Context, pool *pgxpool.Pool, walletID uuid.UUID) int64 {
	t.Helper()
	var balance int64
	err := pool.QueryRow(ctx, `
		SELECT balance_after
		FROM giki_wallet.ledger
		WHERE wallet_id = $1
		ORDER BY created_at DESC, id DESC
		LIMIT 1
	`, walletID).Scan(&balance)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0
	}
	require.NoError(t, err)
	return balance
}

const isolatedDatabasePrefix = "giki_confirm_"

// provisionIsolatedDatabase creates an empty database on the same server as
// databaseURL and applies the repo migrations there with Goose. Cleanup drops
// only that database. CREATE DATABASE ... TEMPLATE is not used, because PostgreSQL
// refuses to copy a database that still has other sessions.
func provisionIsolatedDatabase(t *testing.T, databaseURL string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cfg, err := pgx.ParseConfig(databaseURL)
	require.NoError(t, err)

	maintCfg := cfg.Copy()
	maint, err := connectMaintenance(ctx, maintCfg)
	require.NoError(t, err)
	defer maint.Close(ctx)

	dbName := isolatedDatabasePrefix + strings.ReplaceAll(uuid.New().String(), "-", "")[:16]
	ident := pgx.Identifier{dbName}.Sanitize()
	_, err = maint.Exec(ctx, "CREATE DATABASE "+ident)
	require.NoErrorf(t, err, "create isolated database %s", dbName)

	t.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer dropCancel()
		dropConn, dropErr := connectMaintenance(dropCtx, maintCfg)
		if dropErr != nil {
			t.Errorf("connect to drop isolated database %s: %v", dbName, dropErr)
			return
		}
		defer dropConn.Close(dropCtx)
		_, dropErr = dropConn.Exec(dropCtx, "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)")
		if dropErr != nil {
			t.Errorf("drop isolated database %s: %v", dbName, dropErr)
		}
	})

	parsed, err := url.Parse(databaseURL)
	require.NoError(t, err)
	require.Contains(t, []string{"postgres", "postgresql"}, parsed.Scheme)
	parsed.Path = "/" + dbName
	isolatedURL := parsed.String()
	migrateWithGoose(t, ctx, isolatedURL)
	return isolatedURL
}

func connectMaintenance(ctx context.Context, cfg *pgx.ConnConfig) (*pgx.Conn, error) {
	primary := cfg.Copy()
	primary.Database = "postgres"
	conn, err := pgx.ConnectConfig(ctx, primary)
	if err == nil {
		return conn, nil
	}
	fallback := cfg.Copy()
	fallback.Database = "template1"
	conn, fallbackErr := pgx.ConnectConfig(ctx, fallback)
	if fallbackErr != nil {
		return nil, fmt.Errorf("connect to postgres: %w; connect to template1: %v", err, fallbackErr)
	}
	return conn, nil
}

func requireIsolatedDatabase(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), confirmBatchTimeout)
	defer cancel()
	var name string
	require.NoError(t, pool.QueryRow(ctx, `SELECT current_database()`).Scan(&name))
	require.Truef(t, strings.HasPrefix(name, isolatedDatabasePrefix), "ConfirmBatch test is connected to %s", name)
}

// migrateWithGoose runs the same Goose CLI as CI and deployment, so directives
// such as NO TRANSACTION and StatementBegin behave as they do in production.
func migrateWithGoose(t *testing.T, ctx context.Context, databaseURL string) {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	require.True(t, ok)
	schemaDir := filepath.Join(filepath.Dir(file), "..", "..", "sql", "schema")

	cmd := exec.CommandContext(ctx, goosePath(t), "-dir", schemaDir, "up")
	// The URL carries a password, so keep it out of the process arguments.
	cmd.Env = append(os.Environ(), "GOOSE_DRIVER=postgres", "GOOSE_DBSTRING="+databaseURL)
	output, err := cmd.CombinedOutput()
	require.NoErrorf(t, err, "goose up: %s", output)
}

// goosePath also checks GOPATH/bin, where go install puts Goose, because that
// directory is not always on PATH. A missing binary fails the test instead of
// skipping it, since TEST_DATABASE_URL asks for this coverage.
func goosePath(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("goose")
	if err == nil {
		return path
	}
	path, err = exec.LookPath(filepath.Join(build.Default.GOPATH, "bin", "goose"))
	require.NoError(t, err, "goose is required: go install github.com/pressly/goose/v3/cmd/goose@v3.26.0")
	return path
}
