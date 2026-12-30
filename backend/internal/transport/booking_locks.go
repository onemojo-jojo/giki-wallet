package transport

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/common"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/transport/transport_db"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/jackc/pgx/v5"
)

// Transactions that change holds or tickets take locks in this order, so they cannot deadlock
// each other: user advisory lock, trip rows, holds, revenue wallet, personal wallets.

const cancelTripAttempts = 3

// lockTrips locks trip rows in a fixed order.
func lockTrips(ctx context.Context, qtx *transport_db.Queries, tripIDs ...uuid.UUID) error {
	ids := slices.Clone(tripIDs)
	common.SortUUIDs(ids)
	for _, id := range slices.Compact(ids) {
		if _, err := qtx.GetTripForUpdate(ctx, id); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrTripNotFound
			}
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}
	}
	return nil
}

// lockRevenueWallet must run before any personal wallet is touched, because
// GetOrCreateWallet also locks the wallet row it returns.
func (s *Service) lockRevenueWallet(ctx context.Context, tx pgx.Tx) (uuid.UUID, error) {
	id, err := s.wallet.GetOrCreateSystemWalletInTx(ctx, tx, wallet.TransportSystemWallet, wallet.SystemWalletRevenue)
	if err != nil {
		return uuid.Nil, err
	}
	if _, err := s.wallet.GetWalletForUpdate(ctx, tx, id); err != nil {
		return uuid.Nil, commonerrors.Wrap(wallet.ErrDatabase, err)
	}
	return id, nil
}

// validateTripAcceptsConfirmation decides whether an existing hold can still become a ticket.
// It does not use ComputedStatus: that reports FULL once the last seat is held, and FULL also
// hides that booking has closed.
func validateTripAcceptsConfirmation(trip transport_db.GetTripRow, userRole string, now time.Time) error {
	if trip.ManualStatus.String == "CANCELLED" {
		return ErrTripNotOpen
	}
	if userRole == "TRANSPORT_ADMIN" || userRole == "SUPER_ADMIN" {
		return nil
	}
	closesAt := trip.DepartureTime.Add(-time.Duration(trip.BookingCloseOffsetMinutes) * time.Minute)
	if trip.ManualStatus.String == "CLOSED" || !now.Before(closesAt) {
		return ErrTripNotOpen
	}
	return nil
}
