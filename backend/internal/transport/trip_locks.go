package transport

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/common"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/jackc/pgx/v5"
)

const (
	tripAdvisoryPrefix = "trip:"
	userAdvisoryPrefix = "user:"
)

func lockTripAdvisories(ctx context.Context, tx pgx.Tx, tripIDs []uuid.UUID) error {
	ids := append([]uuid.UUID(nil), tripIDs...)
	common.SortUUIDs(ids)
	for _, tripID := range ids {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", tripAdvisoryPrefix+tripID.String()); err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}
	}
	return nil
}

func lockUserAdvisory(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", userAdvisoryPrefix+userID.String()); err != nil {
		return commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}
	return nil
}

func tripIsBookableForRole(userRole, computedStatus string) bool {
	if userRole == "TRANSPORT_ADMIN" || userRole == "SUPER_ADMIN" {
		return computedStatus != "CANCELLED" && computedStatus != "CLOSED"
	}
	return computedStatus == "OPEN"
}

func collectSortedTripIDsFromSet(tripSet map[uuid.UUID]struct{}) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(tripSet))
	for id := range tripSet {
		out = append(out, id)
	}
	common.SortUUIDs(out)
	return out
}

func normalizeRole(userRole string) string {
	return strings.ToUpper(strings.TrimSpace(userRole))
}