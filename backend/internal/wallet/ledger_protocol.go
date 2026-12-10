package wallet

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/common"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	walletdb "github.com/hash-walker/giki-wallet/internal/wallet/wallet_db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PersonalWalletsMissingError is returned from ledger transactions when a required
// personal wallet does not exist. Callers should provision wallets outside the tx and retry.
type PersonalWalletsMissingError struct {
	UserIDs []uuid.UUID
}

func (e *PersonalWalletsMissingError) Error() string {
	return fmt.Sprintf("personal wallets missing for %d user(s)", len(e.UserIDs))
}

// EnsurePersonalWallet creates a personal wallet in its own committed transaction.
func (s *Service) EnsurePersonalWallet(ctx context.Context, userID uuid.UUID) error {
	return common.WithTransaction(ctx, s.dbPool, func(tx pgx.Tx) error {
		_, err := s.q.WithTx(tx).GetOrCreateWalletAtomic(ctx, walletdb.GetOrCreateWalletAtomicParams{
			UserID:  common.GoogleUUIDtoPgUUID(userID, true),
			Column2: "Personal Wallet",
			Type:    common.StringToText("PERSONAL"),
			Status:  "ACTIVE",
		})
		if err != nil {
			return commonerrors.Wrap(ErrDatabase, err)
		}
		return nil
	})
}

// EnsureSystemWallet provisions a system wallet outside ledger transactions using the existing atomic upsert.
func (s *Service) EnsureSystemWallet(ctx context.Context, walletName SystemWalletName, walletType SystemWalletType) (uuid.UUID, error) {
	return s.GetSystemWalletByName(ctx, walletName, walletType)
}

func (s *Service) queriesWithTx(tx pgx.Tx) *walletdb.Queries {
	if tx == nil {
		return s.q
	}
	return s.q.WithTx(tx)
}

// GetWalletIDByUserIDInTx resolves a personal wallet ID without creating one.
func (s *Service) GetWalletIDByUserIDInTx(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (uuid.UUID, error) {
	id, err := s.queriesWithTx(tx).GetWalletIDByUserID(ctx, common.GoogleUUIDtoPgUUID(userID, true))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, pgx.ErrNoRows
		}
		return uuid.Nil, commonerrors.Wrap(ErrDatabase, err)
	}
	return id, nil
}

// ResolvePersonalWalletIDsOrMissing resolves wallet IDs for all users, or returns missing user IDs.
func (s *Service) ResolvePersonalWalletIDsOrMissing(ctx context.Context, tx pgx.Tx, userIDs []uuid.UUID) (map[uuid.UUID]uuid.UUID, error) {
	unique := uniqueUserIDs(userIDs)
	resolved := make(map[uuid.UUID]uuid.UUID, len(unique))
	var missing []uuid.UUID
	for _, userID := range unique {
		walletID, err := s.GetWalletIDByUserIDInTx(ctx, tx, userID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				missing = append(missing, userID)
				continue
			}
			return nil, err
		}
		resolved[userID] = walletID
	}
	if len(missing) > 0 {
		return nil, &PersonalWalletsMissingError{UserIDs: missing}
	}
	return resolved, nil
}

// RequireSystemWalletInTx loads a system wallet ID or fails clearly.
func (s *Service) RequireSystemWalletInTx(ctx context.Context, tx pgx.Tx, walletName SystemWalletName, walletType SystemWalletType) (uuid.UUID, error) {
	id, err := s.GetSystemWalletByNameInTx(ctx, tx, walletName, walletType)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, ErrSystemWalletNotFound
		}
		return uuid.Nil, err
	}
	return id, nil
}

// LockWalletsForUpdate is the only entry point for wallet row locks in ledger transactions.
func (s *Service) LockWalletsForUpdate(ctx context.Context, tx pgx.Tx, walletIDs []uuid.UUID) error {
	if tx == nil {
		return commonerrors.Wrap(ErrDatabase, fmt.Errorf("transaction is required"))
	}
	ids := dedupeAndSortUUIDs(walletIDs)
	if TestHookOnWalletLockBatch != nil {
		TestHookOnWalletLockBatch(ids)
	}
	walletQ := s.q.WithTx(tx)
	for _, id := range ids {
		if TestWalletRowLockDeniedWhenSet != nil && TestWalletRowLockDeniedWhenSet() {
			return commonerrors.Wrap(ErrDatabase, fmt.Errorf("unexpected wallet row lock for %s during apply phase", id))
		}
		if TestHookOnWalletRowLock != nil {
			TestHookOnWalletRowLock(id)
		}
		if _, err := walletQ.GetWalletForUpdate(ctx, id); err != nil {
			return commonerrors.Wrap(ErrDatabase, err)
		}
	}
	return nil
}

// ApplyDoubleEntryTransaction writes ledger entries assuming wallet rows are already locked.
func (s *Service) ApplyDoubleEntryTransaction(
	ctx context.Context,
	tx pgx.Tx,
	senderWalletID uuid.UUID,
	receiverWalletID uuid.UUID,
	amount int64,
	txnType string,
	referenceID string,
	description string,
) error {
	if tx == nil {
		return commonerrors.Wrap(ErrDatabase, fmt.Errorf("transaction is required"))
	}
	return s.applyDoubleEntryTransaction(ctx, s.q.WithTx(tx), senderWalletID, receiverWalletID, amount, txnType, referenceID, description)
}

func (s *Service) applyDoubleEntryTransaction(
	ctx context.Context,
	walletQ *walletdb.Queries,
	senderWalletID uuid.UUID,
	receiverWalletID uuid.UUID,
	amount int64,
	txnType string,
	referenceID string,
	description string,
) error {
	if amount <= 0 {
		return commonerrors.Wrap(commonerrors.ErrInvalidInput, fmt.Errorf("transaction amount must be positive"))
	}

	senderWallet, err := walletQ.GetWalletByID(ctx, senderWalletID)
	if err != nil {
		return commonerrors.Wrap(ErrDatabase, err)
	}

	senderBalance, err := s.getWalletBalance(ctx, walletQ, senderWalletID)
	if err != nil {
		return commonerrors.Wrap(ErrDatabase, err)
	}
	receiverBalance, err := s.getWalletBalance(ctx, walletQ, receiverWalletID)
	if err != nil {
		return commonerrors.Wrap(ErrDatabase, err)
	}

	if common.TextToString(senderWallet.Type) != string(SystemWalletLiability) && common.TextToString(senderWallet.Type) != string(SystemWalletRevenue) {
		if !checkBalance(senderBalance, amount) {
			return ErrInsufficientFunds
		}
	}

	txnHeader, err := walletQ.CreateTransactionHeader(ctx, walletdb.CreateTransactionHeaderParams{
		Type:        txnType,
		ReferenceID: referenceID,
		Description: common.StringToText(description),
	})
	if err != nil {
		return commonerrors.Wrap(ErrDatabase, err)
	}

	debitHash := s.CalculateRowHash(senderWalletID, -amount, txnHeader.ID, senderBalance-amount, txnHeader.CreatedAt)
	if _, err = walletQ.CreateLedgerEntry(ctx, walletdb.CreateLedgerEntryParams{
		WalletID:      senderWalletID,
		Amount:        -amount,
		TransactionID: txnHeader.ID,
		BalanceAfter:  senderBalance - amount,
		RowHash:       debitHash,
	}); err != nil {
		return commonerrors.Wrap(ErrDatabase, err)
	}

	creditHash := s.CalculateRowHash(receiverWalletID, amount, txnHeader.ID, receiverBalance+amount, txnHeader.CreatedAt)
	if _, err = walletQ.CreateLedgerEntry(ctx, walletdb.CreateLedgerEntryParams{
		WalletID:      receiverWalletID,
		Amount:        amount,
		TransactionID: txnHeader.ID,
		BalanceAfter:  receiverBalance + amount,
		RowHash:       creditHash,
	}); err != nil {
		return commonerrors.Wrap(ErrDatabase, err)
	}
	return nil
}

// VerifyBookingDebitExistsInTx checks for a TRANSPORT_BOOKING transaction in the same DB transaction.
func (s *Service) VerifyBookingDebitExistsInTx(ctx context.Context, tx pgx.Tx, ticketID string) (bool, error) {
	return s.verifyTransactionExistsInTx(ctx, tx, "TRANSPORT_BOOKING", ticketID)
}

// VerifyRefundExistsInTx checks for an existing REFUND for a ticket reference.
func (s *Service) VerifyRefundExistsInTx(ctx context.Context, tx pgx.Tx, ticketID string) (bool, error) {
	return s.verifyTransactionExistsInTx(ctx, tx, "REFUND", ticketID)
}

func (s *Service) verifyTransactionExistsInTx(ctx context.Context, tx pgx.Tx, txnType, referenceID string) (bool, error) {
	_, err := s.queriesWithTx(tx).GetTransactionHeaderByTypeAndRef(ctx, walletdb.GetTransactionHeaderByTypeAndRefParams{
		Type:        txnType,
		ReferenceID: referenceID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, commonerrors.Wrap(ErrDatabase, err)
	}
	return true, nil
}

// IsPostgreSQLDeadlock reports whether err is a Postgres deadlock (SQLSTATE 40P01).
func IsPostgreSQLDeadlock(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "40P01"
}

func dedupeAndSortUUIDs(ids []uuid.UUID) []uuid.UUID {
	if len(ids) == 0 {
		return ids
	}
	seen := make(map[uuid.UUID]struct{}, len(ids))
	out := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if id == uuid.Nil {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	common.SortUUIDs(out)
	return out
}

func uniqueUserIDs(userIDs []uuid.UUID) []uuid.UUID {
	seen := make(map[uuid.UUID]struct{}, len(userIDs))
	out := make([]uuid.UUID, 0, len(userIDs))
	for _, id := range userIDs {
		if id == uuid.Nil {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	common.SortUUIDs(out)
	return out
}

// DB returns the service pool for provisioning helpers.
func (s *Service) DB() *pgxpool.Pool {
	return s.dbPool
}