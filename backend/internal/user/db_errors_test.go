package user

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func TestTranslateDBErrorKeepsTimeouts(t *testing.T) {
	poolTimeout := commonerrors.Wrap(commonerrors.ErrDBPoolTimeout, context.DeadlineExceeded)
	require.Same(t, poolTimeout, translateDBError(poolTimeout))

	cause := errors.New("connection reset")
	err := translateDBError(cause)
	var appErr *commonerrors.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, ErrUserCreationFailed.Code, appErr.Code)
	require.ErrorIs(t, err, cause)

	duplicate := &pgconn.PgError{Code: "23505", ConstraintName: "uq_users_email"}
	require.Same(t, ErrDuplicateEmail, translateDBError(duplicate))
}

func TestAdminCreateUserReportsPoolTimeout(t *testing.T) {
	// Connecting never finishes, so no connection becomes available within the cap.
	release := make(chan struct{})
	cfg, err := pgxpool.ParseConfig("postgres://test:test@127.0.0.1:1/none")
	require.NoError(t, err)
	cfg.BeforeConnect = func(context.Context, *pgx.ConnConfig) error {
		<-release
		return errors.New("no database in this test")
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	t.Cleanup(func() { close(release) })

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err = NewService(pool, nil).AdminCreateUser(ctx, RegisterRequest{
		Name: "Pool Timeout", Email: "pool.timeout@example.test", PhoneNumber: "03001234567", UserType: "EMPLOYEE",
	})

	var appErr *commonerrors.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, "DB_POOL_TIMEOUT", appErr.Code)
	require.Equal(t, http.StatusServiceUnavailable, appErr.StatusCode)
}
