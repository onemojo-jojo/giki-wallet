package payment

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/auth"
	"github.com/hash-walker/giki-wallet/internal/common"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/config"
	"github.com/hash-walker/giki-wallet/internal/config_management"
	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	payment "github.com/hash-walker/giki-wallet/internal/payment/payment_db"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hash-walker/giki-wallet/internal/middleware"
)

// =============================================================================
// TYPES
// =============================================================================

// Service handles payment business logic
type Service struct {
	q             *payment.Queries
	walletS       *wallet.Service
	dbPool        *pgxpool.Pool
	gatewayClient gateway.Gateway
	rateLimiter   *RateLimiter
	configS       *config_management.Service
	AppURL        string
	workerS       workerEnqueuer

	finalizationTimeout time.Duration

	// creditWalletHook is set only by tests to simulate credit failures.
	creditWalletHook func(ctx context.Context, tx pgx.Tx, userID uuid.UUID, amount int64, paymentTxnRefNo string) error
}

const (
	auditUpdateTimeout  = 5 * time.Second
	storedResultTimeout = 5 * time.Second
	pollingQueryTimeout = 30 * time.Second
	// finalizationTimeout bounds runFinalizationTx. Added to pollingDuration it must stay
	// below the polling lease, because the last poll may start just before polling ends.
	finalizationTimeout = 25 * time.Second
)

// workerEnqueuer is the minimal interface the payment service needs from the worker.
type workerEnqueuer interface {
	EnqueueIn(ctx context.Context, jobType string, payload interface{}, delay time.Duration) error
}

// RateLimiter limits concurrent API calls to external services
type RateLimiter struct {
	tokens chan struct{}
}

// =============================================================================
// CONSTRUCTORS
// =============================================================================

// NewService creates a new payment service
func NewService(dbPool *pgxpool.Pool, gatewayClient gateway.Gateway, walletS *wallet.Service, rateLimiter *RateLimiter, configS *config_management.Service, appURL string, workerS workerEnqueuer) *Service {
	return &Service{
		q:             payment.New(dbPool),
		dbPool:        dbPool,
		walletS:       walletS,
		gatewayClient: gatewayClient,
		rateLimiter:   rateLimiter,
		configS:       configS,
		AppURL:        appURL,
		workerS:       workerS,

		finalizationTimeout: finalizationTimeout,
	}
}

// NewRateLimiter creates a new rate limiter with maxConcurrent tokens
func NewRateLimiter(maxConcurrent int) *RateLimiter {
	rl := &RateLimiter{
		tokens: make(chan struct{}, maxConcurrent),
	}
	for i := 0; i < maxConcurrent; i++ {
		rl.tokens <- struct{}{}
	}
	return rl
}

// =============================================================================
// RATE LIMITER METHODS
// =============================================================================

// Acquire blocks until a token is available or context is cancelled
func (rl *RateLimiter) Acquire(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-rl.tokens:
		return nil
	}
}

// Release returns a token to the pool
func (rl *RateLimiter) Release() {
	select {
	case rl.tokens <- struct{}{}:
	default:
		// Channel full - shouldn't happen if Acquire/Release are balanced
	}
}

// =============================================================================
// PUBLIC SERVICE METHODS
// =============================================================================

func (s *Service) InitiatePayment(ctx context.Context, payload TopUpRequest) (*TopUpResult, error) {
	idempotencyKey := payload.IdempotencyKey

	userID, ok := auth.GetUserIDFromContext(ctx)
	if !ok {
		return nil, ErrUserIDNotFound
	}

	existingPayment, err := s.q.GetByIdempotencyKey(ctx, idempotencyKey)
	if err == nil {
		return s.handleExistingTransaction(ctx, existingPayment, userID, payload)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, commonerrors.Wrap(ErrDatabaseQuery, err)
	}

	// Only new top-ups are stopped: a retry of a submitted payment has already been resolved above.
	// If the setting cannot be read, refuse too. Nothing has been recorded or charged yet.
	jazzCashDown, err := s.configS.IsJazzCashDownBannerEnabled(ctx)
	if err != nil {
		return nil, commonerrors.Wrap(ErrDatabaseQuery, err)
	}
	if jazzCashDown {
		topUpsPaused.Inc()
		return nil, ErrTopUpsUnavailable
	}

	transaction, err := s.q.GetPendingTransaction(ctx, userID)
	if err == nil {
		response, err := s.checkTransactionStatus(ctx, transaction)

		if err != nil {
			if response != nil && response.Status != PaymentStatusFailed {
				return response, nil
			}
			return nil, err
		}
		if response.CreditPending {
			return nil, commonerrors.Wrap(ErrTransactionUpdate, fmt.Errorf("%s is paid but not credited yet", response.TxnRefNo))
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, commonerrors.Wrap(ErrDatabaseQuery, err)
	}

	amountPaisa := common.AmountToLowestUnit(payload.Amount)

	if amountPaisa <= 0 {
		return nil, commonerrors.Wrap(commonerrors.ErrInvalidInput, fmt.Errorf("amount must be greater than 0"))
	}

	maxLimit, err := s.configS.GetMaxTopUpAmount(ctx)
	if err == nil {
		balanceResp, balanceErr := s.walletS.GetUserBalance(ctx, userID)
		if balanceErr == nil {
			currentBalancePaisa := common.AmountToLowestUnit(balanceResp.Balance)
			if int64(amountPaisa)+int64(currentBalancePaisa) > maxLimit {
				limitRs := maxLimit / 100
				return nil, commonerrors.Wrap(commonerrors.ErrInvalidInput, fmt.Errorf("top-up would exceed maximum allowed wallet balance of Rs. %d", limitRs))
			}
		}
	}

	billRefNo, err := GenerateBillRefNo()
	if err != nil {
		return nil, commonerrors.Wrap(ErrInternal, err)
	}

	txnRefNo, err := GenerateTxnRefNo()
	if err != nil {
		return nil, commonerrors.Wrap(ErrInternal, err)
	}

	gatewayTxn, err := s.q.CreateGatewayTransaction(ctx, payment.CreateGatewayTransactionParams{
		UserID:         userID,
		IdempotencyKey: payload.IdempotencyKey,
		BillRefID:      billRefNo,
		TxnRefNo:       txnRefNo,
		PaymentMethod:  string(payload.Method),
		Status:         payment.CurrentStatus(PaymentStatusPending),
		Amount:         int64(amountPaisa),
	})

	if err != nil {

		check := CheckUniqueConstraintViolation(err)

		if check {
			existing, fetchErr := s.q.GetByIdempotencyKey(ctx, idempotencyKey)
			if fetchErr != nil {
				return nil, commonerrors.Wrap(ErrDatabaseQuery, fetchErr)
			}
			return s.handleExistingTransaction(ctx, existing, userID, payload)
		}

		return nil, commonerrors.Wrap(ErrTransactionCreation, err)

	}

	// ═══════════════════════════════════════════════════════════════════════════
	// route to payment method handler
	// ═══════════════════════════════════════════════════════════════════════════

	switch payload.Method {
	case PaymentMethodMWallet:
		return s.initiateMWalletPayment(ctx, gatewayTxn, payload, billRefNo, txnRefNo)
	case PaymentMethodCard:
		return &TopUpResult{
			ID:             gatewayTxn.ID,
			TxnRefNo:       txnRefNo,
			Status:         PaymentStatus(gatewayTxn.Status),
			PaymentMethod:  PaymentMethodCard,
			PaymentPageURL: cardPaymentPageURL(txnRefNo),
		}, nil
	default:
		return nil, commonerrors.Wrap(ErrInvalidPaymentMethod, fmt.Errorf("method: %s", payload.Method))
	}
}

// =============================================================================
// AUDIT LOG METHODS
// =============================================================================

// LogCardCallbackAudit logs the raw callback data before processing
func (s *Service) LogCardCallbackAudit(ctx context.Context, formData url.Values) (uuid.UUID, error) {

	rawPayload, err := json.Marshal(formData)
	if err != nil {
		return uuid.Nil, commonerrors.Wrap(commonerrors.ErrInvalidJSON, err)
	}

	gatewayRef := formData.Get("pp_BillReference")
	txnRefNo := formData.Get("pp_TxnRefNo")

	auditLog, err := s.q.CreateAuditLog(ctx, payment.CreateAuditLogParams{
		EventType:  payment.GikiWalletAuditEventTypeCARDCALLBACK,
		RawPayload: rawPayload,
		TxnRefNo:   pgtype.Text{String: txnRefNo, Valid: txnRefNo != ""},
		GatewayRef: pgtype.Text{String: gatewayRef, Valid: gatewayRef != ""},
		UserID:     pgtype.UUID{},
	})

	if err != nil {
		return uuid.Nil, commonerrors.Wrap(commonerrors.ErrDatabase, fmt.Errorf("failed to create audit log: %w", err))
	}

	return auditLog.ID, nil
}

func (s *Service) MarkAuditFailed(ctx context.Context, auditID uuid.UUID, errorMsg string) {
	// The audit outcome must still be recorded when the request's deadline is what failed.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditUpdateTimeout)
	defer cancel()

	err := s.q.MarkAuditFailed(ctx, payment.MarkAuditFailedParams{
		ID:           auditID,
		ProcessError: pgtype.Text{String: errorMsg, Valid: true},
	})
	if err != nil {
		middleware.LogAppError(commonerrors.Wrap(commonerrors.ErrDatabase, fmt.Errorf("failed to mark audit as failed: %w", err)), "audit-background")
	}

}

func (s *Service) MarkAuditProcessed(ctx context.Context, auditID uuid.UUID) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditUpdateTimeout)
	defer cancel()

	err := s.q.MarkAuditProcessed(ctx, auditID)
	if err != nil {
		middleware.LogAppError(commonerrors.Wrap(commonerrors.ErrDatabase, fmt.Errorf("failed to mark audit as processed: %w", err)), "audit-background")
	}
}

func (s *Service) VerifyCardPayment(ctx context.Context, rForm url.Values) (*gateway.CardCallback, error) {

	callbackData := make(map[string]string)
	for k := range rForm {
		callbackData[k] = rForm.Get(k)
	}

	callback, err := s.gatewayClient.ParseAndVerifyCardCallback(ctx, callbackData)
	if err != nil {
		return nil, commonerrors.Wrap(ErrGatewayUnavailable, err)
	}

	if callback.TxnRefNo == "" {
		return nil, commonerrors.Wrap(ErrGatewayUnavailable, fmt.Errorf("callback is missing transaction reference"))
	}

	gatewayTxn, err := s.q.GetTransactionByTxnRefNo(ctx, callback.TxnRefNo)
	if err != nil {
		return nil, commonerrors.Wrap(ErrDatabaseQuery, err)
	}
	if gatewayTxn.PaymentMethod != string(PaymentMethodCard) {
		return nil, commonerrors.Wrap(ErrGatewayUnavailable, fmt.Errorf("transaction is not a card payment"))
	}

	inquiry, err := s.gatewayClient.Inquiry(ctx, gateway.InquiryRequest{TxnRefNo: gatewayTxn.TxnRefNo})
	if err != nil {
		return nil, commonerrors.Wrap(ErrGatewayUnavailable, err)
	}
	if responseTxnRef, ok := inquiry.Raw[gateway.FieldTxnRefNo].(string); ok && responseTxnRef != gatewayTxn.TxnRefNo {
		return nil, commonerrors.Wrap(ErrGatewayUnavailable, fmt.Errorf("inquiry transaction reference mismatch"))
	}
	if responseAmount, ok := inquiry.Raw[gateway.FieldAmount]; ok {
		amount, parseErr := strconv.ParseInt(strings.TrimSpace(fmt.Sprint(responseAmount)), 10, 64)
		if parseErr != nil || amount != gatewayTxn.Amount {
			return nil, commonerrors.Wrap(ErrGatewayUnavailable, fmt.Errorf("inquiry amount does not match transaction"))
		}
	}

	callback.Status = inquiry.Status
	callback.ResponseCode = inquiry.PaymentResponseCode
	if callback.ResponseCode == "" {
		callback.ResponseCode = inquiry.ResponseCode
	}
	callback.Message = inquiry.Message
	callback.RRN = inquiry.RRN
	callback.Raw = inquiry.Raw
	return callback, nil
}

// CompleteCardPayment stores the callback's result and credits a paid top-up in tx.
// auditErr is why the payment was not credited. The caller records it on the audit log once tx
// has ended: that write uses the pool, and a failure in it must not undo a credit.
func (s *Service) CompleteCardPayment(ctx context.Context, tx pgx.Tx, callback *gateway.CardCallback) (result *TopUpResult, auditErr error, err error) {
	var lockedID uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT id FROM giki_wallet.gateway_transactions WHERE txn_ref_no = $1 FOR UPDATE`, callback.TxnRefNo).Scan(&lockedID); err != nil {
		return nil, nil, commonerrors.Wrap(ErrDatabaseQuery, err)
	}

	paymentQ := s.q.WithTx(tx)

	gatewayTxn, err := paymentQ.GetTransactionByTxnRefNo(ctx, callback.TxnRefNo)

	if err != nil {
		return nil, nil, commonerrors.Wrap(ErrDatabaseQuery, err)
	}

	callback.Status = confirmedStatus(callback.Status, callback.ResponseCode)
	paymentStatus := GatewayStatusToPaymentStatus(callback.Status)
	alreadySuccessful := gatewayTxn.Status == payment.CurrentStatusSUCCESS
	if alreadySuccessful && paymentStatus != PaymentStatusSuccess {
		paymentStatus = PaymentStatusSuccess
		callback.Status = gateway.StatusSuccess
		callback.Message = "Transaction has already completed"
	}

	update := payment.UpdateGatewayTransactionStatusParams{
		Status:            payment.CurrentStatus(paymentStatus),
		TxnRefNo:          callback.TxnRefNo,
		GatewayMessage:    pgtype.Text{String: callback.Message, Valid: callback.Message != ""},
		GatewayStatusCode: pgtype.Text{String: callback.ResponseCode, Valid: callback.ResponseCode != ""},
		GatewayRrn:        pgtype.Text{String: callback.RRN, Valid: callback.RRN != ""},
		RawResponse:       marshalGatewayResponse(callback.Raw),
	}
	if isPaidCreditPending(gatewayTxn) && paymentStatus != PaymentStatusSuccess {
		// The gateway confirmed this payment earlier, so a late response cannot undo it.
		paymentStatus = PaymentStatusSuccess
		callback.Status = gateway.StatusSuccess
		callback.Message = "Transaction has already completed"
		update = recoveredPaymentUpdate(gatewayTxn)
	}

	if !alreadySuccessful && paymentStatus != PaymentStatusSuccess && !isInconclusive(gatewayTxn, paymentStatus) {
		updated, err := paymentQ.UpdateGatewayTransactionStatus(ctx, update)

		if err != nil {
			return nil, nil, commonerrors.Wrap(ErrTransactionUpdate, err)
		}
		if updated != 1 {
			return nil, nil, commonerrors.Wrap(ErrTransactionUpdate, fmt.Errorf("status write refused for %s", callback.TxnRefNo))
		}
	}

	switch paymentStatus {
	case PaymentStatusFailed:
		auditErr = fmt.Errorf("Gateway logic: %s (%s)", callback.Message, callback.ResponseCode)
	case PaymentStatusSuccess:
		creditErr, err := s.settlePaidTransaction(ctx, tx, gatewayTxn, update)
		if err != nil {
			return nil, nil, err
		}
		if creditErr != nil {
			middleware.LogAppError(fmt.Errorf("wallet credit failed for paid card transaction %s: %w", gatewayTxn.TxnRefNo, creditErr), "payment-integrity")
			return markCreditPending(MapCardCallbackToTopUpResult(gatewayTxn, callback)), creditErr, nil
		}
	}
	return MapCardCallbackToTopUpResult(gatewayTxn, callback), auditErr, nil
}

// =============================================================================
// PRIVATE SERVICE METHODS - Payment Initiation
// =============================================================================

func (s *Service) initiateMWalletPayment(
	ctx context.Context,
	gatewayTxn payment.GikiWalletGatewayTransaction,
	payload TopUpRequest,
	billRefNo, txnRefNo string,
) (*TopUpResult, error) {

	phoneNumber, err := NormalizePhoneNumber(payload.PhoneNumber)
	if err != nil {
		return nil, commonerrors.Wrap(ErrInvalidPhoneNumber, err)
	}

	cnic, err := NormalizeCNICLast6(payload.CNICLast6)
	if err != nil {
		return nil, commonerrors.Wrap(ErrInvalidCNIC, err)
	}

	now := NowPKT()
	txnDateTime := now.Format("20060102150405")
	txnExpiryDateTime := now.Add(24 * time.Hour).Format("20060102150405")

	mwRequest := gateway.MWalletInitiateRequest{
		AmountPaisa:       AmountToPaisa(gatewayTxn.Amount),
		BillRefID:         billRefNo,
		TxnRefNo:          txnRefNo,
		Description:       "GIKI Wallet Top Up",
		MobileNumber:      phoneNumber,
		CNICLast6:         cnic,
		TxnDateTime:       txnDateTime,
		TxnExpiryDateTime: txnExpiryDateTime,
	}

	mwResponse, err := s.gatewayClient.SubmitMWallet(ctx, mwRequest)
	if err != nil {
		return nil, commonerrors.Wrap(ErrGatewayUnavailable, err)
	}

	mwResponse.Status = confirmedStatus(mwResponse.Status, mwResponse.ResponseCode)
	mwStatus := GatewayStatusToPaymentStatus(mwResponse.Status)
	if mwStatus == PaymentStatusSuccess {
		return s.checkTransactionStatus(ctx, gatewayTxn)
	}
	if mwStatus == PaymentStatusFailed {
		_, finalizeErr := s.finalizeGatewayStatus(ctx, gatewayTxn.TxnRefNo, mwResponse.Status, mwResponse.Message, mwResponse.ResponseCode, mwResponse.RRN, mwResponse.Raw)
		if finalizeErr != nil {
			return nil, commonerrors.Wrap(ErrTransactionUpdate, finalizeErr)
		}
		return s.withStoredSuccess(ctx, MapMWalletToTopUpResult(gatewayTxn, mwResponse))
	}

	if _, persistErr := s.finalizeGatewayStatus(ctx, gatewayTxn.TxnRefNo, mwResponse.Status, mwResponse.Message, mwResponse.ResponseCode, mwResponse.RRN, mwResponse.Raw); persistErr != nil {
		middleware.LogAppError(fmt.Errorf("failed to persist MWallet submit response for %s: %w", gatewayTxn.TxnRefNo, persistErr), "wallet-submit")
	}

	return s.checkTransactionStatus(ctx, gatewayTxn)
}

func (s *Service) initiateCardPayment(
	ctx context.Context,
	txnRefNo string,
) (string, error) {

	txn, err := s.q.GetTransactionByTxnRefNo(ctx, txnRefNo)
	if err != nil {
		return "", commonerrors.Wrap(ErrDatabaseQuery, err)
	}

	if txn.Status != "PENDING" {
		return "", fmt.Errorf("transaction is not pending")
	}
	if isPaidCreditPending(txn) {
		return "", fmt.Errorf("transaction is already paid")
	}

	now := NowPKT()
	txnDateTime := now.Format("20060102150405")
	txnExpiryDateTime := now.Add(24 * time.Hour).Format("20060102150405")
	returnURL := config.LoadConfig().Jazzcash.CardCallbackURL

	cardRequest := gateway.CardInitiateRequest{
		AmountPaisa:       AmountToPaisa(txn.Amount),
		BillRefID:         txn.BillRefID,
		TxnRefNo:          txn.TxnRefNo,
		Description:       "GIKI-Wallet-TopUp",
		ReturnURL:         returnURL,
		TxnDateTime:       txnDateTime,
		TxnExpiryDateTime: txnExpiryDateTime,
	}

	cardInitiateResponse, err := s.gatewayClient.InitiateCard(ctx, cardRequest)

	if err != nil {
		return "", commonerrors.Wrap(ErrGatewayUnavailable, err)
	}

	html := s.buildAutoSubmitForm(cardInitiateResponse.Fields, cardInitiateResponse.PostURL)

	return html, nil
}

// GetTransactionStatusByKey checks the caller's own top-up by its idempotency key. It never
// submits a payment, so it is safe to call when it is unclear whether the top-up arrived.
func (s *Service) GetTransactionStatusByKey(ctx context.Context, key uuid.UUID) (*TopUpResult, error) {
	userID, ok := auth.GetUserIDFromContext(ctx)
	if !ok {
		return nil, ErrUserIDNotFound
	}

	txn, err := s.q.GetByIdempotencyKey(ctx, key)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && txn.UserID != userID) {
		return nil, ErrTransactionNotFound
	}
	if err != nil {
		return nil, commonerrors.Wrap(ErrDatabaseQuery, err)
	}

	return s.checkTransactionStatus(ctx, txn)
}

func (s *Service) GetTransactionStatus(ctx context.Context, txnRefNo string) (*TopUpResult, error) {
	txn, err := s.q.GetTransactionByTxnRefNo(ctx, txnRefNo)
	if err != nil {
		return nil, commonerrors.Wrap(ErrDatabaseQuery, err)
	}

	return s.checkTransactionStatus(ctx, txn)
}

func (s *Service) creditWalletFromPayment(ctx context.Context, tx pgx.Tx, userID uuid.UUID, amount int64, paymentTxnRefNo string) error {
	if s.creditWalletHook != nil {
		return s.creditWalletHook(ctx, tx, userID, amount, paymentTxnRefNo)
	}

	// Every caller holds the gateway row lock, so this check cannot race another credit.
	// Relying on the unique index instead would abort the caller's whole transaction.
	credited, err := s.walletS.HasJazzCashDepositInTx(ctx, tx, paymentTxnRefNo)
	if err != nil {
		return fmt.Errorf("failed to check for an existing deposit: %w", err)
	}
	if credited {
		return nil
	}

	// get user's wallet
	userWallet, err := s.walletS.GetOrCreateWallet(ctx, tx, userID)
	if err != nil {
		return fmt.Errorf("failed to get user wallet: %w", err)
	}

	// get system liability wallet (where top-up money comes from)
	systemLiabilityWalletID, err := s.walletS.GetOrCreateSystemWalletInTx(ctx, tx, wallet.GikiWallet, wallet.SystemWalletLiability)
	if err != nil {
		return fmt.Errorf("failed to get system liability wallet: %w", err)
	}

	// prepare transaction details
	txnType := "JAZZCASH_DEPOSIT"
	description := fmt.Sprintf("Wallet top-up via payment %s", paymentTxnRefNo)

	err = s.walletS.ExecuteTransaction(
		ctx, tx,
		systemLiabilityWalletID,
		userWallet.ID,
		amount,
		txnType,
		paymentTxnRefNo,
		description,
	)

	if err != nil {

		if errors.Is(err, wallet.ErrDuplicateLedgerEntry) {
			// wallet already credited for transaction (idempotent)
			return nil
		}

		// Also check for raw database constraint violation (race condition)
		if CheckUniqueConstraintViolation(err) {
			return ErrIdempotentSuccess
		}

		return commonerrors.Wrap(commonerrors.ErrTransactionBegin, fmt.Errorf("wallet credit failed: %w", err))
	}
	return nil
}

// =============================================================================
// PRIVATE SERVICE METHODS - Transaction Status
// =============================================================================

// handleExistingTransaction checks and returns status of an existing transaction.
// A reused key counts as a retry only when the owner, amount and method all match.
func (s *Service) handleExistingTransaction(
	ctx context.Context,
	existing payment.GikiWalletGatewayTransaction,
	userID uuid.UUID,
	payload TopUpRequest,
) (*TopUpResult, error) {
	if existing.UserID != userID ||
		existing.Amount != int64(common.AmountToLowestUnit(payload.Amount)) ||
		existing.PaymentMethod != string(payload.Method) {
		return nil, ErrDuplicateIdempotencyKey
	}

	switch existing.Status {
	case payment.CurrentStatus(PaymentStatusSuccess):
		credited, depositErr := s.walletS.HasJazzCashDeposit(ctx, existing.TxnRefNo)
		if depositErr != nil {
			return nil, commonerrors.Wrap(ErrDatabaseQuery, depositErr)
		}
		if !credited {
			middleware.LogAppError(fmt.Errorf("ORPHANED_SUCCESS_PAYMENT: %s marked SUCCESS without JAZZCASH_DEPOSIT", existing.TxnRefNo), "payment-integrity")
			if recoverErr := s.recoverMissingWalletCredit(ctx, existing.TxnRefNo, 1); recoverErr != nil {
				return nil, recoverErr
			}
		}
		// A nil recovery error can also mean the credit failed again and a retry was queued.
		return s.withStoredSuccess(ctx, &TopUpResult{
			ID:            existing.ID,
			TxnRefNo:      existing.TxnRefNo,
			Status:        PaymentStatusSuccess,
			Message:       "Transaction has already completed",
			PaymentMethod: PaymentMethod(existing.PaymentMethod),
			Amount:        float64(existing.Amount),
		})

	case payment.CurrentStatus(PaymentStatusPending),
		payment.CurrentStatus(PaymentStatusUnknown),
		payment.CurrentStatus(PaymentStatusFailed):
		// For all non-success statuses, check the REAL status at JazzCash
		return s.checkTransactionStatus(ctx, existing)

	default:
		return &TopUpResult{
			ID:            existing.ID,
			TxnRefNo:      existing.TxnRefNo,
			Status:        PaymentStatusFailed,
			Message:       "Transaction has failed. Please create a new payment.",
			PaymentMethod: PaymentMethod(existing.PaymentMethod),
			Amount:        float64(existing.Amount) / 100.0,
		}, nil
	}
}

// checkTransactionStatus queries gateway for current status
func (s *Service) checkTransactionStatus(
	ctx context.Context,
	existing payment.GikiWalletGatewayTransaction,
) (*TopUpResult, error) {
	if isPaidCreditPending(existing) {
		// Already confirmed by the gateway: only the wallet credit is left. A failure is
		// logged and the stored state below decides what the user sees.
		if creditErr := s.creditPaidTransaction(ctx, existing.TxnRefNo); creditErr != nil {
			middleware.LogAppError(fmt.Errorf("wallet credit retry failed for %s: %w", existing.TxnRefNo, creditErr), "payment-integrity")
		}
		return s.withStoredSuccess(ctx, &TopUpResult{
			ID:            existing.ID,
			TxnRefNo:      existing.TxnRefNo,
			Status:        PaymentStatusPending,
			PaymentMethod: PaymentMethod(existing.PaymentMethod),
			Amount:        float64(existing.Amount),
		})
	}

	// External API call - no transaction held
	inquiryResult, err := s.gatewayClient.Inquiry(ctx, gateway.InquiryRequest{TxnRefNo: existing.TxnRefNo})

	if err != nil {
		return nil, commonerrors.Wrap(ErrGatewayUnavailable, err)
	}

	inquiryResult.Status = confirmedStatus(inquiryResult.Status, inquiryStatusCode(inquiryResult))
	paymentStatus := GatewayStatusToPaymentStatus(inquiryResult.Status)

	switch paymentStatus {
	case PaymentStatusSuccess, PaymentStatusFailed:
		if _, finalizeErr := s.finalizeTransaction(ctx, existing.TxnRefNo, inquiryResult); finalizeErr != nil {
			// A timeout rolled back the status and the credit together. The payment is still
			// confirmed, so report it as pending: the next check or the reconciler completes it.
			timedOut := paymentStatus == PaymentStatusSuccess && isTimeout(finalizeErr)
			if timedOut || errors.Is(finalizeErr, errCreditPending) {
				return markCreditPending(MapInquiryToTopUpResult(existing, *inquiryResult)), nil
			}
			err := commonerrors.Wrap(ErrTransactionUpdate, fmt.Errorf("failed to finalize transaction: %w", finalizeErr))
			err = err.WithDetails("internal_error", finalizeErr.Error())
			return nil, err
		}

		return s.withStoredSuccess(ctx, MapInquiryToTopUpResult(existing, *inquiryResult))

	case PaymentStatusPending, PaymentStatusUnknown:
		result := MapInquiryToTopUpResult(existing, *inquiryResult)
		overdue := time.Since(existing.CreatedAt) > 180*time.Second
		if overdue {
			// JazzCash has not confirmed a failure, so do not invite a second payment.
			// The background reconciler keeps checking and stores the final status.
			result.Status = PaymentStatusPending
		}
		if overdue || paymentStatus == PaymentStatusUnknown {
			result.Message = "Payment is still being processed. Please check again shortly."
		}
		result, err = s.withStoredSuccess(ctx, result)
		if err != nil {
			return nil, err
		}
		// The first response may have been lost, so give the page of a card payment again. It has
		// the same reference, so it is no second payment. UNKNOWN is no proof that it is unpaid.
		if existing.PaymentMethod == string(PaymentMethodCard) &&
			existing.Status == payment.CurrentStatusPENDING &&
			paymentStatus == PaymentStatusPending &&
			result.Status == PaymentStatusPending && !result.CreditPending {
			result.PaymentPageURL = cardPaymentPageURL(existing.TxnRefNo)
		}
		return result, nil

	default:
		return MapInquiryToTopUpResult(existing, *inquiryResult), nil
	}
}

func cardPaymentPageURL(txnRefNo string) string {
	return fmt.Sprintf("/api/payment/page/%s", txnRefNo)
}

// markCreditPending reports a top-up the gateway confirmed but the wallet has not received.
func markCreditPending(result *TopUpResult) *TopUpResult {
	result.Status = PaymentStatusPending
	result.Message = "Payment received. Your wallet will be credited shortly. Please do not pay again."
	result.CreditPending = true
	return result
}

// withStoredSuccess applies a committed SUCCESS to the result, so a late or ambiguous
// gateway response never prompts the user to pay a second time. It reports SUCCESS only
// once the deposit exists; until then the paid top-up stays PENDING and recoverable.
func (s *Service) withStoredSuccess(ctx context.Context, result *TopUpResult) (*TopUpResult, error) {
	// The credit can outlive the request's deadline (see runFinalizationTx), so this read must too.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storedResultTimeout)
	defer cancel()

	stored, err := s.q.GetTransactionByTxnRefNo(ctx, result.TxnRefNo)
	if err != nil {
		return nil, commonerrors.Wrap(ErrDatabaseQuery, err)
	}
	if isPaidCreditPending(stored) {
		return markCreditPending(result), nil
	}
	if stored.Status != payment.CurrentStatusSUCCESS {
		return result, nil
	}

	credited, err := s.walletS.HasJazzCashDeposit(ctx, result.TxnRefNo)
	if err != nil {
		return nil, commonerrors.Wrap(ErrDatabaseQuery, err)
	}
	if !credited {
		return markCreditPending(result), nil
	}
	if result.Status != PaymentStatusSuccess {
		result.Status = PaymentStatusSuccess
		result.Message = "Transaction has already completed"
	}
	return result, nil
}

// =============================================================================
// PRIVATE SERVICE METHODS - Background Polling
// =============================================================================

const (
	pollingDuration = 120 * time.Second
	// pollingLeaseSeconds must exceed pollingDuration: a lock untouched for this long
	// belongs to a poller that died, so the sweep or a new poller may take over.
	pollingLeaseSeconds = 150
)

// startPollingForTransaction polls gateway for transaction status updates. Each query borrows
// a pool connection only while it runs, so waiting on the gateway never holds one.
func (s *Service) startPollingForTransaction(txRefNo string) {
	// Acquire polling lock. If no connection frees up in time, the row stays PENDING for the
	// reconciliation sweep.
	lockCtx, cancelLock := context.WithTimeout(context.Background(), pollingQueryTimeout)
	locked, err := s.q.UpdatePollingStatus(lockCtx, payment.UpdatePollingStatusParams{
		TxnRefNo:     txRefNo,
		LeaseSeconds: pollingLeaseSeconds,
	})
	cancelLock()
	if err != nil {
		// polling already started or transaction not found
		middleware.LogAppError(commonerrors.Wrap(commonerrors.ErrDatabase, fmt.Errorf("polling already started or transaction not found: %w", err)), "polling-"+txRefNo)
		return
	}

	defer s.releasePollingLock(txRefNo, locked.UpdatedAt)

	pollCtx, cancel := context.WithTimeout(context.Background(), pollingDuration)
	defer cancel()

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-pollCtx.Done():
			return

		case <-ticker.C:
			if done := s.pollTransactionOnce(pollCtx, txRefNo); done {
				return
			}
		}
	}
}

// releasePollingLock releases the lock taken at acquiredAt. It does nothing once the lease
// has ended, because a newer poller may hold the lock by then.
func (s *Service) releasePollingLock(txRefNo string, acquiredAt time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), pollingQueryTimeout)
	defer cancel()

	err := s.q.ReleasePollingLock(ctx, payment.ReleasePollingLockParams{
		TxnRefNo:     txRefNo,
		AcquiredAt:   acquiredAt,
		LeaseSeconds: pollingLeaseSeconds,
	})
	if err != nil {
		middleware.LogAppError(commonerrors.Wrap(commonerrors.ErrDatabase, fmt.Errorf("failed to release polling lock: %w", err)), "polling-"+txRefNo)
	}
}

func (s *Service) pollTransactionOnce(ctx context.Context, txRefNo string) bool {
	// 1. Acquire Rate Limiter
	if err := s.rateLimiter.Acquire(ctx); err != nil {
		middleware.LogAppError(commonerrors.Wrap(commonerrors.ErrInternal, fmt.Errorf("rate limiter acquire failed: %w", err)), "polling-"+txRefNo)
		return false
	}
	// Guaranteed release on exit
	defer s.rateLimiter.Release()

	// 2. Inquiry API Call
	inquiryResult, err := s.gatewayClient.Inquiry(ctx, gateway.InquiryRequest{TxnRefNo: txRefNo})
	if err != nil {
		middleware.LogAppError(commonerrors.Wrap(commonerrors.ErrExternalService, fmt.Errorf("inquiry API failed (will retry): %w", err)), "polling-"+txRefNo)
		return false
	}

	// 3. Database Transaction Block
	done, err := s.finalizeTransaction(ctx, txRefNo, inquiryResult)
	if err != nil {
		// Rolled back and already logged; the next tick or the reconciler retries it.
		return false
	}
	return done
}

func (s *Service) finalizeTransaction(ctx context.Context, txRefNo string, inquiry *gateway.InquiryResponse) (bool, error) {
	return s.finalizeGatewayStatus(ctx, txRefNo, inquiry.Status, inquiry.Message, inquiryStatusCode(inquiry), inquiry.RRN, inquiry.Raw)
}

// paidCreditPendingCode in gateway_status_code marks a PENDING row whose payment the gateway
// confirmed but whose wallet credit rolled back. The SQL guards use the same literal.
const paidCreditPendingCode = "PAID_CREDIT_PENDING"

// errCreditPending means the payment is recorded as paid and its credit is left to recovery.
var errCreditPending = errors.New("payment confirmed but wallet credit pending")

func isPaidCreditPending(txn payment.GikiWalletGatewayTransaction) bool {
	return txn.Status != payment.CurrentStatusSUCCESS && txn.GatewayStatusCode.String == paidCreditPendingCode
}

// recoveredPaymentUpdate completes a paid row while keeping the confirmed gateway response.
func recoveredPaymentUpdate(txn payment.GikiWalletGatewayTransaction) payment.UpdateGatewayTransactionStatusParams {
	return payment.UpdateGatewayTransactionStatusParams{
		Status:            payment.CurrentStatusSUCCESS,
		TxnRefNo:          txn.TxnRefNo,
		GatewayMessage:    pgtype.Text{String: "Wallet credited after a delayed retry", Valid: true},
		GatewayStatusCode: pgtype.Text{String: "CREDIT_RECOVERED", Valid: true},
		GatewayRrn:        txn.GatewayRrn,
		RawResponse:       txn.RawResponse,
	}
}

// completePaidTransaction stores SUCCESS and the deposit. Both commit or roll back with tx.
func (s *Service) completePaidTransaction(ctx context.Context, tx pgx.Tx, existing payment.GikiWalletGatewayTransaction, update payment.UpdateGatewayTransactionStatusParams) error {
	paymentQ := s.q.WithTx(tx)
	if existing.Status != payment.CurrentStatusSUCCESS {
		updated, err := paymentQ.UpdateGatewayTransactionStatus(ctx, update)
		if err != nil {
			return err
		}
		if updated != 1 {
			return fmt.Errorf("status write refused for %s", existing.TxnRefNo)
		}
	}
	if err := paymentQ.ClearPollingStatus(ctx, existing.TxnRefNo); err != nil {
		return err
	}
	return s.creditWalletFromPayment(ctx, tx, existing.UserID, existing.Amount, existing.TxnRefNo)
}

// settlePaidTransaction completes a payment the gateway confirmed. If the credit fails, only
// the savepoint rolls back and the row is recorded as paid in the same transaction, so there
// is no gap in which a crash or a late failure could lose the payment. The caller must hold
// the row lock and commit tx when err is nil, even if creditErr is set.
func (s *Service) settlePaidTransaction(ctx context.Context, tx pgx.Tx, existing payment.GikiWalletGatewayTransaction, update payment.UpdateGatewayTransactionStatusParams) (creditErr, err error) {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	creditErr = s.completePaidTransaction(ctx, savepoint, existing, update)
	if creditErr == nil {
		return nil, savepoint.Commit(ctx)
	}
	if err := savepoint.Rollback(ctx); err != nil {
		// A timed out credit also closes the connection, so keep the cause beside this error.
		return creditErr, errors.Join(creditErr, err)
	}
	if existing.Status == payment.CurrentStatusSUCCESS {
		// The orphan sweep already recovers SUCCESS rows without a deposit.
		return creditErr, nil
	}
	marked, err := s.q.WithTx(tx).MarkGatewayPaidCreditPending(ctx, payment.MarkGatewayPaidCreditPendingParams{
		TxnRefNo:    existing.TxnRefNo,
		GatewayRrn:  update.GatewayRrn,
		RawResponse: update.RawResponse,
	})
	if err != nil {
		return creditErr, err
	}
	if marked != 1 {
		return creditErr, fmt.Errorf("could not record %s as paid", existing.TxnRefNo)
	}
	return creditErr, nil
}

// staleReviewCode in gateway_status_code flags a payment unresolved for 24 hours for an admin.
const staleReviewCode = "STALE_REVIEW"

// confirmedStatus accepts FAILED only with a known failure code. Anything else is UNKNOWN,
// which keeps the payment recoverable.
func confirmedStatus(status gateway.Status, code string) gateway.Status {
	if status == gateway.StatusFailed && !gateway.IsDefinitiveFailureResponseCode(code) {
		return gateway.StatusUnknown
	}
	return status
}

// isInconclusive reports a gateway result that must not change the stored row: UNKNOWN says
// nothing about the payment, and PENDING cannot undo a confirmed failure.
func isInconclusive(existing payment.GikiWalletGatewayTransaction, status PaymentStatus) bool {
	return status == PaymentStatusUnknown ||
		(status == PaymentStatusPending && existing.Status == payment.CurrentStatusFAILED)
}

// finalizeGatewayStatus stores the gateway result and, for SUCCESS, credits the wallet in
// the same transaction. It reports whether the payment is resolved, or errCreditPending if
// the payment was recorded as paid without its credit.
func (s *Service) finalizeGatewayStatus(ctx context.Context, txRefNo string, gwStatus gateway.Status, message, statusCode, rrn string, raw map[string]any) (bool, error) {
	status := GatewayStatusToPaymentStatus(confirmedStatus(gwStatus, statusCode))
	isTerminal := status == PaymentStatusSuccess || status == PaymentStatusFailed
	var creditErr error

	runTx := s.runFinalizationTx
	if !isTerminal {
		runTx = func(ctx context.Context, fn func(context.Context, pgx.Tx) error) error {
			return common.WithTransaction(ctx, s.dbPool, func(tx pgx.Tx) error { return fn(ctx, tx) })
		}
	}

	err := runTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		paymentQ := s.q.WithTx(tx)

		existing, err := paymentQ.GetTransactionByTxnRefNoForUpdate(ctx, txRefNo)
		if err != nil {
			return err
		}

		if existing.Status == payment.CurrentStatusSUCCESS && status != PaymentStatusSuccess {
			middleware.LogAppError(fmt.Errorf("ignored late %s (code %s) for %s: already SUCCESS", status, statusCode, txRefNo), "payment-integrity")
			isTerminal = true
			return paymentQ.ClearPollingStatus(ctx, txRefNo)
		}

		update := payment.UpdateGatewayTransactionStatusParams{
			Status:            payment.CurrentStatus(status),
			TxnRefNo:          txRefNo,
			GatewayMessage:    pgtype.Text{String: message, Valid: message != ""},
			GatewayStatusCode: pgtype.Text{String: statusCode, Valid: statusCode != ""},
			GatewayRrn:        pgtype.Text{String: rrn, Valid: rrn != ""},
			RawResponse:       marshalGatewayResponse(raw),
		}
		if isPaidCreditPending(existing) && status != PaymentStatusSuccess {
			// The gateway confirmed this payment earlier: finish its credit instead.
			middleware.LogAppError(fmt.Errorf("ignored late %s (code %s) for %s: already paid", status, statusCode, txRefNo), "payment-integrity")
			status, isTerminal = PaymentStatusSuccess, true
			update = recoveredPaymentUpdate(existing)
		}

		if status == PaymentStatusSuccess {
			if existing.Status != payment.CurrentStatusSUCCESS {
				middleware.LogAppError(fmt.Errorf("RECONCILIATION RECOVERY: Transaction %s recovered to SUCCESS from %s", txRefNo, existing.Status), "reconciliation-recovery")
			}
			creditErr, err = s.settlePaidTransaction(ctx, tx, existing, update)
			return err
		}

		if isInconclusive(existing, status) {
			log.Printf("[payment] %s keeps %s: gateway result %s is inconclusive", txRefNo, existing.Status, status)
			return nil
		}
		if status == PaymentStatusPending && existing.GatewayStatusCode.String == staleReviewCode {
			// Still unresolved, so keep the review flag for the admin.
			update.GatewayStatusCode, update.GatewayMessage = existing.GatewayStatusCode, existing.GatewayMessage
		}

		updated, updateErr := paymentQ.UpdateGatewayTransactionStatus(ctx, update)
		if updateErr != nil {
			return updateErr
		}
		if updated != 1 {
			return fmt.Errorf("status write refused for %s", txRefNo)
		}

		return nil
	})

	if err == nil && creditErr != nil {
		err = fmt.Errorf("%w: %w", errCreditPending, creditErr)
	}
	if err != nil {
		middleware.LogAppError(fmt.Errorf("gateway finalization failed for %s: %w", txRefNo, err), "payment-finalizer")
		return false, err
	}

	return isTerminal, nil
}

// runFinalizationTx records a payment the gateway has settled. The transaction gets its own
// budget, so neither the request's deadline nor one 5s pool wait discards a confirmed result.
// A pool timeout is retried within the budget, which is safe because nothing ran. If the
// budget ends first, everything rolls back and the row stays recoverable.
func (s *Service) runFinalizationTx(ctx context.Context, fn func(context.Context, pgx.Tx) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.finalizationTimeout)
	defer cancel()

	for {
		err := common.WithTransaction(ctx, s.dbPool, func(tx pgx.Tx) error { return fn(ctx, tx) })
		var appErr *commonerrors.AppError
		if errors.As(err, &appErr) && appErr.Code == commonerrors.ErrDBPoolTimeout.Code && ctx.Err() == nil {
			continue
		}
		return err
	}
}

func isTimeout(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) ||
		commonerrors.HasCode(err, commonerrors.ErrDBPoolTimeout.Code) ||
		commonerrors.HasCode(err, commonerrors.ErrRequestTimeout.Code)
}

func inquiryStatusCode(inquiry *gateway.InquiryResponse) string {
	if inquiry.PaymentResponseCode != "" {
		return inquiry.PaymentResponseCode
	}
	return inquiry.ResponseCode
}

func marshalGatewayResponse(raw map[string]any) []byte {
	if len(raw) == 0 {
		return nil
	}

	payload, err := json.Marshal(raw)
	if err != nil {
		middleware.LogAppError(fmt.Errorf("failed to marshal gateway response: %w", err), "gateway-response")
		return nil
	}

	return payload
}

// =============================================================================
// HELPERS - Form Builder
// =============================================================================

func (s *Service) buildAutoSubmitForm(fields gateway.JazzCashFields, jazzcashPostURL string) string {
	var hiddenInputs strings.Builder
	for k, v := range fields {
		hiddenInputs.WriteString(fmt.Sprintf("\t\t\t\t\t<input type=\"hidden\" name=\"%s\" value=\"%s\">\n", k, v))
	}

	html := fmt.Sprintf(`
		<!DOCTYPE html>
		<html lang="en">
		<head>
			<meta charset="UTF-8">
			<meta name="viewport" content="width=device-width, initial-scale=1.0, maximum-scale=1.0, user-scalable=no">
			<title>Secure Payment Redirect | GIKI Wallet</title>
			<script src="https://cdn.tailwindcss.com"></script>
			<link href="https://fonts.googleapis.com/css2?family=Inter:wght@400;500;600;700&display=swap" rel="stylesheet">
			<style>
				* {
					margin: 0;
					padding: 0;
					box-sizing: border-box;
				}
				html, body {
					width: 100%%;
					height: 100%%;
					font-family: 'Inter', -apple-system, BlinkMacSystemFont, 'Segoe UI', sans-serif;
				}
				body {
					display: flex;
					align-items: center;
					justify-content: center;
					background: linear-gradient(135deg, #f5f7fa 0%%, #c3cfe2 100%%);
					padding: 16px;
					min-height: 100vh;
				}
				.payment-card {
					animation: slideUp 0.6s ease-out;
				}
				@keyframes slideUp {
					from {
						opacity: 0;
						transform: translateY(20px);
					}
					to {
						opacity: 1;
						transform: translateY(0);
					}
				}
				.spinner {
					animation: spin 2s linear infinite;
				}
				@keyframes spin {
					from { transform: rotate(0deg); }
					to { transform: rotate(360deg); }
				}
			</style>
		</head>
		<body onload="document.getElementById('payForm').submit()">
			<div class="payment-card max-w-sm mx-auto bg-white rounded-3xl shadow-lg p-8 border border-gray-100 w-full">
				<div class="flex justify-center mb-6">
					<div class="relative w-16 h-16 bg-gradient-to-br from-blue-50 to-blue-100 rounded-full flex items-center justify-center">
						<svg class="spinner w-8 h-8 text-blue-600" xmlns="http://www.w3.org/2000/svg" fill="none" viewBox="0 0 24 24" stroke-width="2" stroke="currentColor">
							<circle class="opacity-20" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="2"></circle>
							<path class="opacity-100" fill="currentColor" d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4zm2 5.291A7.962 7.962 0 014 12H0c0 3.042 1.135 5.824 3 7.938l3-2.647z"></path>
						</svg>
					</div>
				</div>

				<div class="text-center mb-6">
					<h1 class="text-2xl font-bold text-gray-900 mb-2">Redirecting to Payment</h1>
					<p class="text-gray-600 text-sm leading-relaxed">
						Securely transferring you to JazzCash Payment Gateway...
					</p>
				</div>

				<div class="flex items-center justify-center gap-2 mb-6 px-3 py-2 bg-green-50 rounded-lg border border-green-100">
					<svg class="w-4 h-4 text-green-600 flex-shrink-0" fill="none" stroke="currentColor" viewBox="0 0 24 24">
						<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M12 15v2m-6 4h12a2 2 0 002-2v-6a2 2 0 00-2-2H6a2 2 0 00-2 2v6a2 2 0 002 2zm10-10V7a4 4 0 00-8 0v4h8z"></path>
					</svg>
					<span class="text-xs font-semibold text-green-800">256-bit SSL Encrypted</span>
				</div>

				<form id="payForm" method="POST" action="%s" style="display: none;">
%s
				</form>

				<noscript>
					<div class="p-3 bg-yellow-50 border border-yellow-200 rounded-lg text-center">
						<p class="text-yellow-900 font-semibold text-sm mb-3">JavaScript is disabled in your browser</p>
						<button type="submit" form="payForm" class="w-full bg-blue-600 hover:bg-blue-700 text-white font-semibold py-2 px-3 rounded-lg transition-colors text-sm">
							Continue to Payment
						</button>
					</div>
				</noscript>

				<div class="mt-4 text-center">
					<p class="text-xs text-gray-500 font-medium">Please wait...</p>
					<p class="text-xs text-gray-400 mt-1">Do not close this window</p>
				</div>
			</div>
		</body>
		</html>
	`, jazzcashPostURL, hiddenInputs.String(),
	)

	return html
}

// =============================================================================
// ADMIN SERVICE METHODS
// =============================================================================

func (s *Service) GetGatewayTransactions(ctx context.Context, params common.GatewayTransactionListParams) ([]payment.GetGatewayTransactionsRow, int64, int64, error) {
	arg := payment.GetGatewayTransactionsParams{
		Status:        pgtype.Text{String: params.Status, Valid: params.Status != ""},
		PaymentMethod: pgtype.Text{String: params.PaymentMethod, Valid: params.PaymentMethod != ""},
		StartDate:     params.StartDate,
		EndDate:       params.EndDate,
		Search:        params.Search,
		Limit:         int32(params.PageSize),
		Offset:        int32((params.Page - 1) * params.PageSize),
	}

	txns, err := s.q.GetGatewayTransactions(ctx, arg)
	if err != nil {
		middleware.LogAppError(fmt.Errorf("GetGatewayTransactions failed: %w; params: %+v", err, params), "payment-get-gateway-transactions")
		return nil, 0, 0, commonerrors.Wrap(ErrDatabaseQuery, err)
	}

	var total int64
	var totalAmount int64
	if len(txns) > 0 {
		total = txns[0].TotalCount
		totalAmount = txns[0].TotalAmount
	}

	return txns, total, totalAmount, nil
}

func (s *Service) VerifyTransaction(ctx context.Context, txnRefNo string) (*AdminGatewayTransaction, error) {
	// 1. Get status from gateway & update DB (Phase 1 & 2 logic inside)
	statusResult, err := s.GetTransactionStatus(ctx, txnRefNo)
	if err != nil {
		return nil, err
	}

	// 2. Fetch the DETAILED transaction (with user info) for the frontend
	txn, err := s.q.GetGatewayTransactionByRefDetailed(ctx, txnRefNo)
	if err != nil {
		middleware.LogAppError(fmt.Errorf("VerifyTransaction failed to fetch detailed txn %s: %w", txnRefNo, err), "verify-detailed")
		return nil, commonerrors.Wrap(ErrDatabaseQuery, err)
	}

	return &AdminGatewayTransaction{
		TxnRefNo:          txn.TxnRefNo,
		UserID:            txn.UserID,
		UserName:          txn.UserName,
		UserEmail:         txn.UserEmail,
		Amount:            fmt.Sprintf("%d", txn.Amount),
		Status:            statusResult.Status,
		PaymentMethod:     PaymentMethod(txn.PaymentMethod),
		CreatedAt:         txn.CreatedAt.Format(time.RFC3339),
		UpdatedAt:         txn.UpdatedAt.Format(time.RFC3339),
		BillRefID:         txn.BillRefID,
		GatewayMessage:    txn.GatewayMessage.String,
		GatewayStatusCode: txn.GatewayStatusCode.String,
	}, nil
}

func (s *Service) GetLiabilityWalletBalance(ctx context.Context) (float64, error) {
	return s.walletS.GetSystemWalletBalance(ctx, wallet.GikiWallet, wallet.SystemWalletLiability)
}

func (s *Service) GetTransportRevenueWalletBalance(ctx context.Context) (float64, error) {
	return s.walletS.GetSystemWalletBalance(ctx, wallet.TransportSystemWallet, wallet.SystemWalletRevenue)
}

func (s *Service) GetTransportRevenuePeriodVolume(ctx context.Context, startDate, endDate time.Time) (float64, error) {
	stats, err := s.walletS.GetWeeklyStats(ctx, startDate, endDate)
	if err != nil {
		return 0, err
	}

	netRevenue := float64(stats.TotalIncome+stats.TotalRefunds) / 100.0
	return netRevenue, nil
}

func (s *Service) ExportGatewayTransactions(ctx context.Context, params common.GatewayTransactionListParams) ([]byte, error) {
	arg := payment.GetGatewayTransactionsForExportParams{
		Status:        pgtype.Text{String: params.Status, Valid: params.Status != ""},
		PaymentMethod: pgtype.Text{String: params.PaymentMethod, Valid: params.PaymentMethod != ""},
		StartDate:     params.StartDate,
		EndDate:       params.EndDate,
		Search:        params.Search,
	}

	rows, err := s.q.GetGatewayTransactionsForExport(ctx, arg)
	if err != nil {
		return nil, commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}

	buf := new(bytes.Buffer)
	w := csv.NewWriter(buf)

	// Header
	if err := w.Write([]string{
		"Transaction Ref",
		"Bill Ref",
		"User Name",
		"User Email",
		"Amount",
		"Status",
		"Method",
		"Date",
	}); err != nil {
		return nil, commonerrors.Wrap(commonerrors.ErrInternal, err)
	}

	// Rows
	for _, row := range rows {
		amount := float64(row.Amount) / 100.0

		if err := w.Write([]string{
			row.TxnRefNo,
			row.BillRefID,
			row.UserName,
			row.UserEmail,
			fmt.Sprintf("%.2f", amount),
			string(row.Status),
			string(row.PaymentMethod),
			row.CreatedAt.Format(time.RFC3339),
		}); err != nil {
			return nil, commonerrors.Wrap(commonerrors.ErrInternal, err)
		}
	}

	w.Flush()
	if err := w.Error(); err != nil {
		return nil, commonerrors.Wrap(commonerrors.ErrInternal, err)
	}

	return buf.Bytes(), nil
}

func (s *Service) GetTransactionAuditLogs(ctx context.Context, txnRefNo string) ([]payment.GikiWalletPaymentAuditLog, error) {
	logs, err := s.q.GetAuditLogsByTxn(ctx, pgtype.Text{String: txnRefNo, Valid: true})
	if err != nil {
		return nil, commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}
	if logs == nil {
		return []payment.GikiWalletPaymentAuditLog{}, nil
	}
	return logs, nil
}

// =============================================================================
// RECONCILIATION METHODS
// =============================================================================

// StalePendingRefNos returns gateway txn refs needing reconciliation:
// stale PENDING/UNKNOWN rows and SUCCESS rows missing a JAZZCASH_DEPOSIT header.
func (s *Service) StalePendingRefNos(ctx context.Context) []string {
	if err := s.q.MarkStalePendingGatewayReview(ctx); err != nil {
		middleware.LogAppError(fmt.Errorf("[reconciliation] MarkStalePendingGatewayReview failed: %w", err), "reconciliation-review")
	}

	txns, err := s.q.GetStalePendingTransactions(ctx, pollingLeaseSeconds)
	if err != nil {
		middleware.LogAppError(fmt.Errorf("[reconciliation] GetStalePendingTransactions failed: %w", err), "reconciliation-sweep")
		return nil
	}

	refs := make([]string, 0, len(txns))
	seen := make(map[string]struct{}, len(txns))
	for _, t := range txns {
		refs = append(refs, t.TxnRefNo)
		seen[t.TxnRefNo] = struct{}{}
	}

	orphanRefs, orphanErr := s.q.GetSuccessfulGatewayMissingDepositRefNos(ctx)
	if orphanErr != nil {
		middleware.LogAppError(fmt.Errorf("[reconciliation] GetSuccessfulGatewayMissingDepositRefNos failed: %w", orphanErr), "reconciliation-orphan-sweep")
	} else if len(orphanRefs) > 0 {
		middleware.LogAppError(fmt.Errorf("ORPHANED_SUCCESS_PAYMENTS: found %d gateway SUCCESS row(s) without JAZZCASH_DEPOSIT", len(orphanRefs)), "payment-integrity")
		for _, ref := range orphanRefs {
			if _, ok := seen[ref]; ok {
				continue
			}
			refs = append(refs, ref)
			seen[ref] = struct{}{}
		}
	}

	return refs
}

// ReconcileTransaction is called by the worker for each RECONCILE_PAYMENT job.
// It performs the same status check as the admin "Verify" button.
// If still PENDING/UNKNOWN, it re-enqueues with exponential backoff (up to 3 attempts).
// After max attempts it leaves the status unchanged for a later sweep: only a definitive
// gateway result may mark a payment FAILED.
func (s *Service) ReconcileTransaction(ctx context.Context, txnRefNo string, attempt int) error {
	const maxAttempts = 3

	txn, err := s.q.GetTransactionByTxnRefNo(ctx, txnRefNo)
	if err != nil {
		return fmt.Errorf("[reconciliation] GetTransactionByTxnRefNo failed for %s: %w", txnRefNo, err)
	}

	if txn.Status == payment.CurrentStatusSUCCESS {
		credited, depositErr := s.walletS.HasJazzCashDeposit(ctx, txnRefNo)
		if depositErr != nil {
			return fmt.Errorf("[reconciliation] HasJazzCashDeposit failed for %s: %w", txnRefNo, depositErr)
		}
		if credited {
			log.Printf("[reconciliation] %s SUCCESS with wallet credit, skipping", txnRefNo)
			return nil
		}
		middleware.LogAppError(fmt.Errorf("ORPHANED_SUCCESS_PAYMENT: recovering wallet credit for %s", txnRefNo), "payment-integrity")
		return s.recoverMissingWalletCredit(ctx, txnRefNo, attempt)
	}

	if isPaidCreditPending(txn) {
		// Do not ask the gateway again: a late negative answer cannot undo a confirmed payment.
		return s.recoverMissingWalletCredit(ctx, txnRefNo, attempt)
	}

	if txn.Status == payment.CurrentStatusFAILED {
		log.Printf("[reconciliation] %s is already FAILED, skipping", txnRefNo)
		return nil
	}

	// Query JazzCash directly — do NOT use checkTransactionStatus which has
	// a user-facing 120s timeout that would force-fail on the first attempt.
	inquiryResult, inquiryErr := s.gatewayClient.Inquiry(ctx, gateway.InquiryRequest{TxnRefNo: txnRefNo})
	if inquiryErr != nil {
		rechecks.WithLabelValues(recheckGatewayError).Inc()
		if attempt < maxAttempts && s.workerS != nil {
			delay := reconcileBackoff(attempt)
			log.Printf("[reconciliation] %s gateway error (attempt %d/%d), retrying in %s: %v", txnRefNo, attempt, maxAttempts, delay, inquiryErr)
			return s.workerS.EnqueueIn(ctx, "RECONCILE_PAYMENT", ReconcilePaymentRef{
				TxnRefNo: txnRefNo,
				Attempt:  attempt + 1,
			}, delay)
		}
		middleware.LogAppError(fmt.Errorf("[reconciliation] %s gateway unreachable after %d attempts, leaving %s for a later sweep: %w", txnRefNo, maxAttempts, txn.Status, inquiryErr), "reconciliation-unresolved")
		return nil
	}

	// Let finalizeTransaction handle SUCCESS/FAILED (credits wallet if needed)
	isTerminal, finalizeErr := s.finalizeTransaction(ctx, txnRefNo, inquiryResult)
	if finalizeErr != nil {
		rechecks.WithLabelValues(recheckError).Inc()
		log.Printf("[reconciliation] %s finalize error: %v", txnRefNo, finalizeErr)
		gwSuccess := GatewayStatusToPaymentStatus(inquiryResult.Status) == PaymentStatusSuccess
		if gwSuccess && attempt < maxAttempts && s.workerS != nil {
			delay := reconcileBackoff(attempt)
			log.Printf("[reconciliation] %s gateway SUCCESS but finalize failed — retrying in %s", txnRefNo, delay)
			return s.workerS.EnqueueIn(ctx, "RECONCILE_PAYMENT", ReconcilePaymentRef{
				TxnRefNo: txnRefNo,
				Attempt:  attempt + 1,
			}, delay)
		}
		if gwSuccess {
			middleware.LogAppError(fmt.Errorf("ORPHANED_SUCCESS_PAYMENT: gateway SUCCESS but finalize failed for %s: %v", txnRefNo, finalizeErr), "payment-integrity")
			return nil
		}
		return finalizeErr
	}

	if isTerminal {
		result := recheckSuccess
		if inquiryResult.Status == gateway.StatusFailed {
			result = recheckFailed
		}
		rechecks.WithLabelValues(result).Inc()
		log.Printf("[reconciliation] %s resolved to %s", txnRefNo, GatewayStatusToPaymentStatus(inquiryResult.Status))
		return nil
	}

	rechecks.WithLabelValues(recheckUndecided).Inc()

	// Still PENDING/UNKNOWN — retry with exponential backoff or leave it for a later sweep
	if attempt < maxAttempts && s.workerS != nil {
		delay := reconcileBackoff(attempt)
		log.Printf("[reconciliation] %s still %s (attempt %d/%d), retrying in %s", txnRefNo, GatewayStatusToPaymentStatus(inquiryResult.Status), attempt, maxAttempts, delay)
		return s.workerS.EnqueueIn(ctx, "RECONCILE_PAYMENT", ReconcilePaymentRef{
			TxnRefNo: txnRefNo,
			Attempt:  attempt + 1,
		}, delay)
	}

	log.Printf("[reconciliation] %s still %s after %d attempts, leaving it for a later sweep", txnRefNo, GatewayStatusToPaymentStatus(inquiryResult.Status), maxAttempts)
	return nil
}

const orphanCreditMaxAttempts = 5

// creditPaidTransaction credits a payment the gateway confirmed: a SUCCESS row without its
// deposit, or a PENDING row recorded as paid, which becomes SUCCESS in the same transaction.
func (s *Service) creditPaidTransaction(ctx context.Context, txnRefNo string) error {
	return s.runFinalizationTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		existing, err := s.q.WithTx(tx).GetTransactionByTxnRefNoForUpdate(ctx, txnRefNo)
		if err != nil {
			return err
		}
		if existing.Status != payment.CurrentStatusSUCCESS && !isPaidCreditPending(existing) {
			return nil
		}
		return s.completePaidTransaction(ctx, tx, existing, recoveredPaymentUpdate(existing))
	})
}

// recoverMissingWalletCredit credits a confirmed payment and queues a retry if that fails.
// A nil error means credited or retry queued; check for the deposit before reporting SUCCESS.
func (s *Service) recoverMissingWalletCredit(ctx context.Context, txnRefNo string, attempt int) error {
	err := s.creditPaidTransaction(ctx, txnRefNo)
	if err == nil {
		log.Printf("[reconciliation] Wallet credit is complete for paid transaction %s", txnRefNo)
		return nil
	}

	middleware.LogAppError(fmt.Errorf("wallet credit recovery failed for %s (attempt %d): %w", txnRefNo, attempt, err), "payment-integrity")

	if attempt < orphanCreditMaxAttempts && s.workerS != nil {
		delay := reconcileBackoff(attempt)
		log.Printf("[reconciliation] scheduling orphan credit retry for %s in %s", txnRefNo, delay)
		return s.workerS.EnqueueIn(ctx, "RECONCILE_PAYMENT", ReconcilePaymentRef{
			TxnRefNo: txnRefNo,
			Attempt:  attempt + 1,
		}, delay)
	}

	middleware.LogAppError(fmt.Errorf("ORPHANED_SUCCESS_PAYMENT_ALERT: exhausted orphan credit retries for %s", txnRefNo), "payment-integrity")
	return fmt.Errorf("[reconciliation] orphan credit recovery exhausted for %s: %w", txnRefNo, err)
}

// reconcileBackoff returns exponential delay: attempt 1→3m, 2→6m, 3→12m.
func reconcileBackoff(attempt int) time.Duration {
	base := 3 * time.Minute
	for i := 1; i < attempt; i++ {
		base *= 2
	}
	return base
}

// ReconcilePaymentRef is the minimal payload for re-enqueuing a reconciliation job.
type ReconcilePaymentRef struct {
	TxnRefNo string `json:"txn_ref_no"`
	Attempt  int    `json:"attempt"`
}
