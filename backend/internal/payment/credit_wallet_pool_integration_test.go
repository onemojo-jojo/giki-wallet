package payment

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/common"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

const creditPoolTimeout = 5 * time.Second

// TestCreditWalletFromPaymentUsesOnePoolConnection fails if the liability
// wallet lookup checks out a second connection while the credit transaction
// is open. MaxConns is 1, so that checkout blocks until the context deadline.
func TestCreditWalletFromPaymentUsesOnePoolConnection(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}

	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	databaseURL = provisionIsolatedCreditDatabase(t, databaseURL)
	adminPool := openCreditPool(t, databaseURL, 2, "credit-admin-"+runID[:12])
	testPool := openCreditPool(t, databaseURL, 1, "credit-pool-"+runID[:12])
	require.Equal(t, int32(1), testPool.Stat().MaxConns())
	requireIsolatedCreditDatabase(t, testPool)

	svc := NewService(testPool, nil, wallet.NewService(testPool, "credit-pool-test-secret"), nil, nil, "", nil)
	userID := seedCreditUser(t, adminPool, runID)

	t.Run("rollback removes wallet and ledger created by the failed credit", func(t *testing.T) {
		ref := "rollback-" + runID[:12]
		err := creditPayment(t, testPool, svc, userID, 10_000, ref, errForceCreditRollback)
		require.ErrorIs(t, err, errForceCreditRollback)
		require.Equal(t, int32(0), testPool.Stat().AcquiredConns())

		ctx, cancel := context.WithTimeout(context.Background(), creditPoolTimeout)
		defer cancel()
		require.Equal(t, uuid.Nil, liabilityWalletID(t, ctx, adminPool))
		require.Equal(t, 0, countDeposits(t, ctx, adminPool, ref))
		require.Equal(t, int64(0), personalBalance(t, ctx, adminPool, userID))
	})

	var liabilityID uuid.UUID
	t.Run("missing liability wallet is created inside the credit", func(t *testing.T) {
		ref := "create-" + runID[:12]
		require.NoError(t, creditPayment(t, testPool, svc, userID, 25_000, ref, nil))
		require.Equal(t, int32(0), testPool.Stat().AcquiredConns())

		ctx, cancel := context.WithTimeout(context.Background(), creditPoolTimeout)
		defer cancel()
		liabilityID = liabilityWalletID(t, ctx, adminPool)
		require.NotEqual(t, uuid.Nil, liabilityID)
		assertLiabilityWallet(t, ctx, adminPool, liabilityID)
		assertDeposit(t, ctx, adminPool, ref, liabilityID, userID, 25_000)
		require.Equal(t, int64(25_000), personalBalance(t, ctx, adminPool, userID))
		require.Equal(t, int64(-25_000), walletBalance(t, ctx, adminPool, liabilityID))
	})

	t.Run("existing liability wallet is reused", func(t *testing.T) {
		require.NotEqual(t, uuid.Nil, liabilityID)
		ref := "existing-" + runID[:12]
		require.NoError(t, creditPayment(t, testPool, svc, userID, 4_000, ref, nil))
		require.Equal(t, int32(0), testPool.Stat().AcquiredConns())

		ctx, cancel := context.WithTimeout(context.Background(), creditPoolTimeout)
		defer cancel()
		require.Equal(t, liabilityID, liabilityWalletID(t, ctx, adminPool))
		assertDeposit(t, ctx, adminPool, ref, liabilityID, userID, 4_000)
		require.Equal(t, int64(29_000), personalBalance(t, ctx, adminPool, userID))
		require.Equal(t, int64(-29_000), walletBalance(t, ctx, adminPool, liabilityID))
	})

	t.Run("same payment reference does not create a second deposit", func(t *testing.T) {
		ref := "create-" + runID[:12]
		err := creditPayment(t, testPool, svc, userID, 25_000, ref, nil)
		require.ErrorIs(t, err, pgx.ErrTxCommitRollback)
		require.Equal(t, int32(0), testPool.Stat().AcquiredConns())

		ctx, cancel := context.WithTimeout(context.Background(), creditPoolTimeout)
		defer cancel()
		require.Equal(t, 1, countDeposits(t, ctx, adminPool, ref))
		require.Equal(t, liabilityID, liabilityWalletID(t, ctx, adminPool))
		require.Equal(t, int64(29_000), personalBalance(t, ctx, adminPool, userID))
		require.Equal(t, int64(-29_000), walletBalance(t, ctx, adminPool, liabilityID))
	})
}

var errForceCreditRollback = errors.New("force credit rollback")

// creditPayment runs the credit the way phase 2 does: ErrIdempotentSuccess is
// not treated as a credit failure. afterCredit, when set, fails the same
// transaction after the credit statements so the caller can observe rollback.
func creditPayment(t *testing.T, pool *pgxpool.Pool, svc *Service, userID uuid.UUID, amount int64, ref string, afterCredit error) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), creditPoolTimeout)
	defer cancel()
	return common.WithTransaction(ctx, pool, func(tx pgx.Tx) error {
		creditErr := svc.creditWalletFromPayment(ctx, tx, userID, amount, ref)
		if errors.Is(creditErr, ErrIdempotentSuccess) {
			return nil
		}
		if creditErr != nil {
			return creditErr
		}
		return afterCredit
	})
}

func seedCreditUser(t *testing.T, pool *pgxpool.Pool, runID string) uuid.UUID {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), creditPoolTimeout)
	defer cancel()
	var userID uuid.UUID
	err := pool.QueryRow(ctx, `
		INSERT INTO giki_wallet.users (name, email, phone_number, password_hash, user_type)
		VALUES ($1, $2, $3, 'test-hash', 'STUDENT')
		RETURNING id
	`, "Credit "+runID[:12], runID[:12]+"@credit.test", "03"+runID[:10]).Scan(&userID)
	require.NoError(t, err)
	return userID
}

func liabilityWalletID(t *testing.T, ctx context.Context, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := pool.QueryRow(ctx, `
		SELECT id FROM giki_wallet.wallets
		WHERE name = 'GIKI Wallet' AND type = 'SYS_LIABILITY'
	`).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil
	}
	require.NoError(t, err)
	return id
}

func assertLiabilityWallet(t *testing.T, ctx context.Context, pool *pgxpool.Pool, walletID uuid.UUID) {
	t.Helper()
	var name, walletType, status string
	var userID *uuid.UUID
	err := pool.QueryRow(ctx, `
		SELECT name, type, status, user_id
		FROM giki_wallet.wallets
		WHERE id = $1
	`, walletID).Scan(&name, &walletType, &status, &userID)
	require.NoError(t, err)
	require.Equal(t, "GIKI Wallet", name)
	require.Equal(t, "SYS_LIABILITY", walletType)
	require.Equal(t, "ACTIVE", status)
	require.Nil(t, userID)
}

func assertDeposit(t *testing.T, ctx context.Context, pool *pgxpool.Pool, ref string, liabilityID, userID uuid.UUID, amount int64) {
	t.Helper()
	require.Equal(t, 1, countDeposits(t, ctx, pool, ref))
	var debit, credit int64
	err := pool.QueryRow(ctx, `
		SELECT
			COALESCE(SUM(CASE WHEN l.wallet_id = $2 THEN l.amount ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN w.user_id = $3 THEN l.amount ELSE 0 END), 0)
		FROM giki_wallet.transactions t
		JOIN giki_wallet.ledger l ON l.transaction_id = t.id
		JOIN giki_wallet.wallets w ON w.id = l.wallet_id
		WHERE t.type = 'JAZZCASH_DEPOSIT' AND t.reference_id = $1
	`, ref, liabilityID, userID).Scan(&debit, &credit)
	require.NoError(t, err)
	require.Equal(t, -amount, debit)
	require.Equal(t, amount, credit)
}

func countDeposits(t *testing.T, ctx context.Context, pool *pgxpool.Pool, ref string) int {
	t.Helper()
	var n int
	err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM giki_wallet.transactions
		WHERE type = 'JAZZCASH_DEPOSIT' AND reference_id = $1
	`, ref).Scan(&n)
	require.NoError(t, err)
	return n
}

func personalBalance(t *testing.T, ctx context.Context, pool *pgxpool.Pool, userID uuid.UUID) int64 {
	t.Helper()
	var walletID uuid.UUID
	err := pool.QueryRow(ctx, `
		SELECT id FROM giki_wallet.wallets
		WHERE user_id = $1 AND type = 'PERSONAL'
	`, userID).Scan(&walletID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0
	}
	require.NoError(t, err)
	return walletBalance(t, ctx, pool, walletID)
}

func walletBalance(t *testing.T, ctx context.Context, pool *pgxpool.Pool, walletID uuid.UUID) int64 {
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

func openCreditPool(t *testing.T, databaseURL string, maxConns int32, applicationName string) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(databaseURL)
	require.NoError(t, err)
	cfg.MaxConns = maxConns
	cfg.MinConns = 0
	cfg.HealthCheckPeriod = time.Hour
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	cfg.ConnConfig.RuntimeParams["application_name"] = applicationName

	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	ctx, cancel := context.WithTimeout(context.Background(), creditPoolTimeout)
	defer cancel()
	require.NoError(t, pool.Ping(ctx))

	var connectedName string
	err = pool.QueryRow(ctx, `SHOW application_name`).Scan(&connectedName)
	require.NoError(t, err)
	require.Equal(t, applicationName, connectedName)
	return pool
}

const isolatedCreditDatabasePrefix = "giki_credit_"

var (
	creditGooseUpDirective   = regexp.MustCompile(`(?i)^--\s+\+goose\s+up\b`)
	creditGooseDownDirective = regexp.MustCompile(`(?i)^--\s+\+goose\s+down\b`)
	creditGooseDirective     = regexp.MustCompile(`(?i)^--\s+\+goose\b`)
)

func provisionIsolatedCreditDatabase(t *testing.T, databaseURL string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cfg, err := pgx.ParseConfig(databaseURL)
	require.NoError(t, err)

	maintCfg := cfg.Copy()
	maint, err := connectCreditMaintenance(ctx, maintCfg)
	require.NoError(t, err)
	defer maint.Close(ctx)

	dbName := isolatedCreditDatabasePrefix + strings.ReplaceAll(uuid.New().String(), "-", "")[:16]
	ident := pgx.Identifier{dbName}.Sanitize()
	_, err = maint.Exec(ctx, "CREATE DATABASE "+ident)
	require.NoErrorf(t, err, "create isolated database %s", dbName)

	t.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer dropCancel()
		dropConn, dropErr := connectCreditMaintenance(dropCtx, maintCfg)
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

	appCfg := cfg.Copy()
	appCfg.Database = dbName
	app, err := pgx.ConnectConfig(ctx, appCfg)
	require.NoError(t, err)
	defer app.Close(ctx)
	applyCreditSchema(t, ctx, app)

	parsed, err := url.Parse(databaseURL)
	require.NoError(t, err)
	require.Contains(t, []string{"postgres", "postgresql"}, parsed.Scheme)
	parsed.Path = "/" + dbName
	return parsed.String()
}

func connectCreditMaintenance(ctx context.Context, cfg *pgx.ConnConfig) (*pgx.Conn, error) {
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

func requireIsolatedCreditDatabase(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), creditPoolTimeout)
	defer cancel()
	var name string
	require.NoError(t, pool.QueryRow(ctx, `SELECT current_database()`).Scan(&name))
	require.Truef(t, strings.HasPrefix(name, isolatedCreditDatabasePrefix), "credit test is connected to %s", name)
}

func applyCreditSchema(t *testing.T, ctx context.Context, conn *pgx.Conn) {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	require.True(t, ok)
	schemaDir := filepath.Join(filepath.Dir(file), "..", "..", "sql", "schema")
	entries, err := os.ReadDir(schemaDir)
	require.NoError(t, err)

	applied := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(schemaDir, entry.Name()))
		require.NoError(t, err)
		script := creditGooseUpSQL(string(body))
		require.NotEmptyf(t, strings.TrimSpace(script), "%s has no goose Up section", entry.Name())
		require.NoErrorf(t, execCreditScript(ctx, conn, script), "apply %s", entry.Name())
		applied++
	}
	require.NotZero(t, applied)
}

func creditGooseUpSQL(file string) string {
	var b strings.Builder
	inUp := false
	for _, line := range strings.Split(file, "\n") {
		trim := strings.TrimSpace(line)
		if creditGooseDownDirective.MatchString(trim) {
			break
		}
		if creditGooseUpDirective.MatchString(trim) {
			inUp = true
			continue
		}
		if creditGooseDirective.MatchString(trim) {
			continue
		}
		if inUp {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func execCreditScript(ctx context.Context, conn *pgx.Conn, script string) error {
	mrr := conn.PgConn().Exec(ctx, script)
	for mrr.NextResult() {
		if _, err := mrr.ResultReader().Close(); err != nil {
			mrr.Close()
			return err
		}
	}
	return mrr.Close()
}
