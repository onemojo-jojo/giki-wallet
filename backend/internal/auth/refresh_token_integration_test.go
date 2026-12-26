package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	authdb "github.com/hash-walker/giki-wallet/internal/auth/auth_db"
	"github.com/hash-walker/giki-wallet/internal/common"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func openAuthTestPool(t *testing.T) *pgxpool.Pool {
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

func insertAuthTestUser(t *testing.T, ctx context.Context, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")
	var id uuid.UUID
	err := pool.QueryRow(ctx, `
		INSERT INTO giki_wallet.users (name, email, phone_number, password_hash, user_type, is_active, is_verified)
		VALUES ($1, $2, $3, 'test-hash', 'STUDENT', TRUE, TRUE)
		RETURNING id
	`, "Auth Refresh Test", "auth-refresh-"+token+"@example.test", token[:20]).Scan(&id)
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := pool.Exec(cleanupCtx, `DELETE FROM giki_wallet.users WHERE id = $1`, id)
		require.NoError(t, err)
	})
	return id
}

func seedRefreshToken(
	t *testing.T,
	ctx context.Context,
	q *authdb.Queries,
	userID uuid.UUID,
) (plaintext string, hash string) {
	t.Helper()
	plaintext, err := MakeRefreshToken()
	require.NoError(t, err)
	hash = sha256Hex(plaintext)
	expiresAt := time.Now().UTC().Add(24 * time.Hour)
	_, err = q.CreateRefreshToken(ctx, authdb.CreateRefreshTokenParams{
		TokenHash: hash,
		ExpiresAt: common.TimeToPgTime(expiresAt),
		UserID:    userID,
	})
	require.NoError(t, err)
	return plaintext, hash
}

func countActiveRefreshTokens(t *testing.T, ctx context.Context, pool *pgxpool.Pool, userID uuid.UUID) int {
	t.Helper()
	var count int
	err := pool.QueryRow(ctx, `
		SELECT COUNT(*)::int
		FROM giki_wallet.refresh_tokens
		WHERE user_id = $1 AND revoked_at IS NULL
	`, userID).Scan(&count)
	require.NoError(t, err)
	return count
}

func requireAppErrorCode(t *testing.T, err error, code string) {
	t.Helper()
	require.Error(t, err)
	var appErr *commonerrors.AppError
	require.True(t, errors.As(err, &appErr))
	require.Equal(t, code, appErr.Code)
}

func TestRefreshTokenReuseDetection(t *testing.T) {
	pool := openAuthTestPool(t)
	ctx := context.Background()
	authQ := authdb.New(pool)
	userID := insertAuthTestUser(t, ctx, pool)
	svc := NewService(pool, "integration-test-jwt-secret", nil)

	primaryToken, _ := seedRefreshToken(t, ctx, authQ, userID)
	_, _ = seedRefreshToken(t, ctx, authQ, userID)

	firstRotation, err := svc.RefreshToken(ctx, primaryToken)
	require.NoError(t, err)
	require.NotEmpty(t, firstRotation.RefreshToken)
	require.Equal(t, 2, countActiveRefreshTokens(t, ctx, pool, userID))

	replayResult, err := svc.RefreshToken(ctx, primaryToken)
	require.Nil(t, replayResult)
	requireAppErrorCode(t, err, ErrInvalidRefreshToken.Code)

	// Uses the pool directly (outside the service transaction) to verify revocation committed.
	require.Equal(t, 0, countActiveRefreshTokens(t, ctx, pool, userID))
}

// Other tabs learn about a new session from its access token changing. Timestamps have one-second
// precision, so tokens issued together must differ some other way.
func TestAccessTokensIssuedTogetherAreUnique(t *testing.T) {
	pool := openAuthTestPool(t)
	ctx := context.Background()
	userID := insertAuthTestUser(t, ctx, pool)
	svc := NewService(pool, "integration-test-jwt-secret", nil)

	refreshToken, _ := seedRefreshToken(t, ctx, authdb.New(pool), userID)
	seen := make(map[string]bool)
	for range 5 {
		tokens, err := svc.RefreshToken(ctx, refreshToken)
		require.NoError(t, err)
		require.False(t, seen[tokens.AccessToken], "access token was issued twice")
		seen[tokens.AccessToken] = true
		refreshToken = tokens.RefreshToken
	}
}

func TestUnknownRefreshTokenDoesNotRevokeFamily(t *testing.T) {
	pool := openAuthTestPool(t)
	ctx := context.Background()
	authQ := authdb.New(pool)
	userID := insertAuthTestUser(t, ctx, pool)
	svc := NewService(pool, "integration-test-jwt-secret", nil)

	_, _ = seedRefreshToken(t, ctx, authQ, userID)
	_, _ = seedRefreshToken(t, ctx, authQ, userID)

	unknown, err := MakeRefreshToken()
	require.NoError(t, err)

	result, err := svc.RefreshToken(ctx, unknown)
	require.Nil(t, result)
	requireAppErrorCode(t, err, ErrInvalidRefreshToken.Code)

	require.Equal(t, 2, countActiveRefreshTokens(t, ctx, pool, userID))
}

func TestRefreshTokenReuseRevokeAllDatabaseError(t *testing.T) {
	pool := openAuthTestPool(t)
	ctx := context.Background()
	authQ := authdb.New(pool)
	userID := insertAuthTestUser(t, ctx, pool)
	svc := NewService(pool, "integration-test-jwt-secret", nil)

	primaryToken, _ := seedRefreshToken(t, ctx, authQ, userID)
	_, _ = seedRefreshToken(t, ctx, authQ, userID)

	_, err := svc.RefreshToken(ctx, primaryToken)
	require.NoError(t, err)
	require.Equal(t, 2, countActiveRefreshTokens(t, ctx, pool, userID))

	svc.testRevokeAllRefreshTokens = func(context.Context, *authdb.Queries, uuid.UUID) error {
		return commonerrors.Wrap(commonerrors.ErrDatabase, errors.New("injected revoke-all failure"))
	}
	t.Cleanup(func() { svc.testRevokeAllRefreshTokens = nil })

	result, err := svc.RefreshToken(ctx, primaryToken)
	require.Nil(t, result)
	requireAppErrorCode(t, err, commonerrors.ErrDatabase.Code)

	require.Equal(t, 2, countActiveRefreshTokens(t, ctx, pool, userID))
}

func TestRevokedRefreshTokenRetainedUntilExpired(t *testing.T) {
	pool := openAuthTestPool(t)
	ctx := context.Background()
	authQ := authdb.New(pool)
	userID := insertAuthTestUser(t, ctx, pool)

	hash := strings.Repeat("c", 64)
	future := time.Now().UTC().Add(48 * time.Hour)
	_, err := authQ.CreateRefreshToken(ctx, authdb.CreateRefreshTokenParams{
		TokenHash: hash,
		ExpiresAt: common.TimeToPgTime(future),
		UserID:    userID,
	})
	require.NoError(t, err)
	err = authQ.ReplaceRefreshToken(ctx, authdb.ReplaceRefreshTokenParams{
		TokenHash: hash,
		ReplacedByToken: pgtype.Text{
			String: strings.Repeat("d", 64),
			Valid:  true,
		},
	})
	require.NoError(t, err)

	var revokedAt pgtype.Timestamp
	err = pool.QueryRow(ctx, `SELECT revoked_at FROM giki_wallet.refresh_tokens WHERE token_hash = $1`, hash).Scan(&revokedAt)
	require.NoError(t, err)
	require.True(t, revokedAt.Valid)
}

func TestRefreshTokenEndpointReturnsOnlyTokens(t *testing.T) {
	pool := openAuthTestPool(t)
	ctx := context.Background()
	userID := insertAuthTestUser(t, ctx, pool)
	svc := NewService(pool, "integration-test-jwt-secret", nil)
	oldToken, _ := seedRefreshToken(t, ctx, authdb.New(pool), userID)

	req := httptest.NewRequest(http.MethodPost, "/auth/refresh", nil)
	req.AddCookie(&http.Cookie{Name: refreshTokenCookieName, Value: oldToken})
	rec := httptest.NewRecorder()
	NewHandler(svc, nil, "/api/auth/refresh", nil).RefreshToken(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	var body struct {
		Success bool                       `json:"success"`
		Data    map[string]json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.True(t, body.Success)
	require.Len(t, body.Data, 1, "only the auth block may be returned")

	var tokens map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(body.Data["auth"], &tokens))
	require.Len(t, tokens, 2)
	require.Contains(t, tokens, "access_token")
	require.Contains(t, tokens, "expires_at")

	var accessToken string
	require.NoError(t, json.Unmarshal(tokens["access_token"], &accessToken))
	require.NotEmpty(t, accessToken)

	// The rotated refresh token is sent only in the HttpOnly cookie.
	cookies := rec.Result().Cookies()
	require.Len(t, cookies, 1)
	require.Equal(t, refreshTokenCookieName, cookies[0].Name)
	require.True(t, cookies[0].HttpOnly)
	require.NotEmpty(t, cookies[0].Value)
	require.NotEqual(t, oldToken, cookies[0].Value)
	require.NotContains(t, rec.Body.String(), cookies[0].Value)
}
