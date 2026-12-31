package user

import (
	"errors"
	"log/slog"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/jackc/pgx/v5/pgconn"
)

// translateDBError converts PostgreSQL errors to user-friendly error messages
func translateDBError(err error) error {
	// Check if it's a PostgreSQL error
	var pgErr *pgconn.PgError
	ok := errors.As(err, &pgErr)

	if !ok {
		// Timeouts keep their own 503/504 instead of reading as a failed creation.
		if commonerrors.HasCode(err, commonerrors.ErrDBPoolTimeout.Code) ||
			commonerrors.HasCode(err, commonerrors.ErrRequestTimeout.Code) {
			return err
		}
		return commonerrors.Wrap(ErrUserCreationFailed, err)
	}

	if pgErr.Code == "23505" {
		switch pgErr.ConstraintName {
		case "uq_users_email":
			return ErrDuplicateEmail
		case "uq_users_phone":
			return ErrDuplicatePhone
		case "uq_users_reg_number":
			return ErrDuplicateRegID
		default:
			slog.Error("unknown unique constraint violation", "constraint", pgErr.ConstraintName)
			return commonerrors.Wrap(ErrUserCreationFailed, err)
		}
	}

	// Default to generic error
	slog.Error("unknown database error", "error", pgErr.Message, "sqlstate", pgErr.Code)
	return commonerrors.Wrap(ErrUserCreationFailed, err)
}
