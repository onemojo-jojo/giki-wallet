package worker

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	authdb "github.com/hash-walker/giki-wallet/internal/auth/auth_db"
	"github.com/hash-walker/giki-wallet/internal/common"
	workerdb "github.com/hash-walker/giki-wallet/internal/worker/worker_db"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func openWorkerTestPool(t *testing.T) *pgxpool.Pool {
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

func insertRefreshTokenTestUser(t *testing.T, ctx context.Context, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")
	var id uuid.UUID
	err := pool.QueryRow(ctx, `
		INSERT INTO giki_wallet.users (name, email, phone_number, password_hash, user_type, is_active, is_verified)
		VALUES ($1, $2, $3, 'test-hash', 'STUDENT', TRUE, TRUE)
		RETURNING id
	`, "Refresh Prune Test", "refresh-prune-"+token+"@example.test", token[:20]).Scan(&id)
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := pool.Exec(cleanupCtx, `DELETE FROM giki_wallet.users WHERE id = $1`, id)
		require.NoError(t, err)
	})
	return id
}

func insertRefreshTokenRow(
	t *testing.T,
	ctx context.Context,
	q *authdb.Queries,
	userID uuid.UUID,
	tokenHash string,
	expiresAt time.Time,
	revoked bool,
) {
	t.Helper()
	_, err := q.CreateRefreshToken(ctx, authdb.CreateRefreshTokenParams{
		TokenHash: tokenHash,
		ExpiresAt: common.TimeToPgTime(expiresAt),
		UserID:    userID,
	})
	require.NoError(t, err)
	if revoked {
		err = q.ReplaceRefreshToken(ctx, authdb.ReplaceRefreshTokenParams{
			TokenHash: tokenHash,
			ReplacedByToken: pgtype.Text{
				String: "replaced-by-hash",
				Valid:  true,
			},
		})
		require.NoError(t, err)
	}
}

func refreshTokenExists(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tokenHash string) bool {
	t.Helper()
	var exists bool
	err := pool.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM giki_wallet.refresh_tokens WHERE token_hash = $1
		)
	`, tokenHash).Scan(&exists)
	require.NoError(t, err)
	return exists
}

func TestGetRefreshTokenByHash(t *testing.T) {
	pool := openWorkerTestPool(t)
	ctx := context.Background()
	authQ := authdb.New(pool)
	userID := insertRefreshTokenTestUser(t, ctx, pool)

	tokenHash := strings.Repeat("a", 64)
	expiresAt := time.Now().UTC().Add(24 * time.Hour)
	insertRefreshTokenRow(t, ctx, authQ, userID, tokenHash, expiresAt, false)

	got, err := authQ.GetRefreshTokenByHash(ctx, tokenHash)
	require.NoError(t, err)
	require.Equal(t, userID, got.UserID)
	require.Equal(t, tokenHash, got.TokenHash)
	require.False(t, got.RevokedAt.Valid)
}

func TestPruneExpiredRefreshTokens(t *testing.T) {
	pool := openWorkerTestPool(t)
	ctx := context.Background()
	authQ := authdb.New(pool)
	workerQ := workerdb.New(pool)
	userID := insertRefreshTokenTestUser(t, ctx, pool)

	expiredHash := strings.Repeat("1", 64)
	activeHash := strings.Repeat("2", 64)
	revokedActiveHash := strings.Repeat("3", 64)

	past := time.Now().UTC().Add(-48 * time.Hour)
	future := time.Now().UTC().Add(48 * time.Hour)

	insertRefreshTokenRow(t, ctx, authQ, userID, expiredHash, past, false)
	insertRefreshTokenRow(t, ctx, authQ, userID, activeHash, future, false)
	insertRefreshTokenRow(t, ctx, authQ, userID, revokedActiveHash, future, true)

	err := workerQ.PruneExpiredRefreshTokens(ctx)
	require.NoError(t, err)

	require.False(t, refreshTokenExists(t, ctx, pool, expiredHash))
	require.True(t, refreshTokenExists(t, ctx, pool, activeHash))
	require.True(t, refreshTokenExists(t, ctx, pool, revokedActiveHash))
}
