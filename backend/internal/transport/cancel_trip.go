package transport

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/common"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/middleware"
	"github.com/hash-walker/giki-wallet/internal/transport/transport_db"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/hash-walker/giki-wallet/internal/worker"
	"github.com/jackc/pgx/v5"
)

const cancelTripMaxAttempts = 5

// ErrCancelTripRetriesExhausted is returned when cancellation cannot complete within bounded retries.
var ErrCancelTripRetriesExhausted = errors.New("cancel trip retries exhausted")

// CancelTrip cancels a trip, releases holds, refunds confirmed tickets, and marks the trip cancelled.
func (s *Service) CancelTrip(ctx context.Context, tripID uuid.UUID) error {
	if _, err := s.wallet.EnsureSystemWallet(ctx, wallet.TransportSystemWallet, wallet.SystemWalletRevenue); err != nil {
		return err
	}

	var notifications []worker.TicketCancelledPayload

	for attempt := 1; attempt <= cancelTripMaxAttempts; attempt++ {
		notifications = nil
		err := s.cancelTripOnce(ctx, tripID, &notifications)
		if err == nil {
			if s.worker != nil {
				for _, notification := range notifications {
					if enqueueErr := s.worker.Enqueue(ctx, "SEND_TICKET_CANCELLED", notification); enqueueErr != nil {
						middleware.LogAppError(enqueueErr, "admin-trip-cancellation-email")
					}
				}
			}
			return nil
		}

		var missing *wallet.PersonalWalletsMissingError
		if errors.As(err, &missing) {
			for _, userID := range missing.UserIDs {
				if provisionErr := s.wallet.EnsurePersonalWallet(ctx, userID); provisionErr != nil {
					return provisionErr
				}
			}
			continue
		}
		if wallet.IsPostgreSQLDeadlock(err) {
			continue
		}
		return err
	}

	return ErrCancelTripRetriesExhausted
}

func (s *Service) cancelTripOnce(ctx context.Context, tripID uuid.UUID, notifications *[]worker.TicketCancelledPayload) error {
	return common.WithTransaction(ctx, s.dbPool, func(tx pgx.Tx) error {
		qtx := s.q.WithTx(tx)

		if err := lockTripAdvisories(ctx, tx, []uuid.UUID{tripID}); err != nil {
			return err
		}
		if TestHookAfterTripAdvisories != nil {
			TestHookAfterTripAdvisories([]uuid.UUID{tripID})
		}

		if _, err := qtx.GetTripForUpdate(ctx, tripID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrTripNotFound
			}
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}
		invokeAfterTripRowForUpdate(tripID)

		activeHolds, err := qtx.ListActiveHoldsForTripForUpdate(ctx, tripID)
		if err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}
		for _, hold := range activeHolds {
			if err := qtx.IncrementTripSeat(ctx, tripID); err != nil {
				return commonerrors.Wrap(commonerrors.ErrDatabase, err)
			}
			if err := qtx.DeleteHold(ctx, hold.ID); err != nil {
				return commonerrors.Wrap(commonerrors.ErrDatabase, err)
			}
		}

		cancelledTickets, err := qtx.CancelConfirmedTicketsByTripReturning(ctx, tripID)
		if err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}

		sort.Slice(cancelledTickets, func(i, j int) bool {
			return cancelledTickets[i].TicketID.String() < cancelledTickets[j].TicketID.String()
		})

		for range cancelledTickets {
			if err := qtx.IncrementTripSeat(ctx, tripID); err != nil {
				return commonerrors.Wrap(commonerrors.ErrDatabase, err)
			}
		}

		revenueWalletID, err := s.wallet.RequireSystemWalletInTx(ctx, tx, wallet.TransportSystemWallet, wallet.SystemWalletRevenue)
		if err != nil {
			return err
		}

		refundees := make([]uuid.UUID, 0, len(cancelledTickets))
		for _, ticket := range cancelledTickets {
			refundees = append(refundees, ticket.UserID)
		}

		walletByUser, err := s.wallet.ResolvePersonalWalletIDsOrMissing(ctx, tx, refundees)
		if err != nil {
			return err
		}

		walletLockSet := make([]uuid.UUID, 0, 1+len(walletByUser))
		walletLockSet = append(walletLockSet, revenueWalletID)
		for _, walletID := range walletByUser {
			walletLockSet = append(walletLockSet, walletID)
		}

		if TestHookBeforeCancelTripWalletPhase != nil {
			TestHookBeforeCancelTripWalletPhase()
		}

		if len(cancelledTickets) > 0 {
			if err := s.wallet.LockWalletsForUpdate(ctx, tx, walletLockSet); err != nil {
				return err
			}
		}

		for _, ticket := range cancelledTickets {
			if ticket.BasePrice <= 0 {
				continue
			}
			debitExists, verifyErr := s.wallet.VerifyBookingDebitExistsInTx(ctx, tx, ticket.TicketID.String())
			if verifyErr != nil {
				return commonerrors.Wrap(commonerrors.ErrDatabase, verifyErr)
			}
			if !debitExists {
				return ErrMissingBookingDebit
			}
			alreadyRefunded, verifyErr := s.wallet.VerifyRefundExistsInTx(ctx, tx, ticket.TicketID.String())
			if verifyErr != nil {
				return commonerrors.Wrap(commonerrors.ErrDatabase, verifyErr)
			}
			if alreadyRefunded {
				continue
			}

			if TestHookBeforeCancelTripRefundApply != nil {
				if hookErr := TestHookBeforeCancelTripRefundApply(ticket.TicketID); hookErr != nil {
					return hookErr
				}
			}

			userWalletID := walletByUser[ticket.UserID]
			applyErr := s.wallet.ApplyDoubleEntryTransaction(
				ctx,
				tx,
				revenueWalletID,
				userWalletID,
				int64(ticket.BasePrice),
				"REFUND",
				ticket.TicketID.String(),
				fmt.Sprintf("Refund for cancelled trip %s", ticket.RouteName),
			)
			if applyErr != nil {
				return commonerrors.Wrap(ErrRefundFailed, applyErr)
			}

			userEmailInfo, emailErr := qtx.GetUserEmailAndName(ctx, ticket.UserID)
			if emailErr == nil {
				*notifications = append(*notifications, worker.TicketCancelledPayload{
					Email:        userEmailInfo.Email,
					UserName:     userEmailInfo.Name,
					TicketCode:   ticket.TicketCode,
					RouteName:    ticket.RouteName,
					RefundAmount: int(ticket.BasePrice / 100),
					Reason:       "Administrative Cancellation",
				})
			}
		}

		if err := qtx.UpdateTripManualStatus(ctx, transport_db.UpdateTripManualStatusParams{
			ID:           tripID,
			ManualStatus: common.StringToText("CANCELLED"),
		}); err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}

		return nil
	})
}