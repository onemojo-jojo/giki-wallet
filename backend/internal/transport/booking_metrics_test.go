package transport

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/turnstile"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

func TestClassifyBooking(t *testing.T) {
	wrap := commonerrors.Wrap
	cases := map[bookingResult][]error{
		bookingSuccess: {nil},
		bookingValidation: {commonerrors.ErrInvalidInput, wrap(commonerrors.ErrInvalidJSON, errors.New("eof")),
			ErrInvalidPassengerName, ErrInvalidPassengerRelation, ErrDependentBookingNotAllowed, ErrInvalidTripStop, ErrInvalidHoldCount},
		bookingRejected:          {commonerrors.ErrUnauthorized, ErrTripNotFound, ErrTripNotOpen, ErrBusTypeMismatch, ErrCancellationClosed},
		bookingQuota:             {ErrQuotaExceeded},
		bookingSeatUnavailable:   {ErrTripFull, ErrNoSeatsAvailable},
		bookingHoldExpired:       {ErrHoldExpired},
		bookingInsufficientFunds: {wallet.ErrInsufficientFunds},
		bookingCaptcha:           {turnstile.ErrCaptchaRequired, turnstile.ErrCaptchaFailed, turnstile.ErrCaptchaInvalid},
		bookingDependencyError:   {commonerrors.ErrExternalService, commonerrors.ErrTimeout},
		bookingPoolTimeout: {
			wrap(commonerrors.ErrTransactionBegin, context.DeadlineExceeded),
			commonerrors.ErrDBPoolTimeout,
			wrap(commonerrors.ErrDatabase, commonerrors.ErrDBPoolTimeout),
		},
		bookingRequestTimeout: {
			commonerrors.ErrRequestTimeout,
			wrap(commonerrors.ErrDatabase, commonerrors.ErrRequestTimeout),
		},
		bookingDBError: {
			wrap(commonerrors.ErrTransactionBegin, errors.New("connection refused")),
			wrap(commonerrors.ErrDatabase, context.DeadlineExceeded),
			commonerrors.ErrTransactionCommit, wallet.ErrDatabase,
		},
		// Includes codes that nobody has classified, even if they look like a rejection.
		bookingInternal: {commonerrors.ErrInternal, ErrNoQuotaPolicy, ErrRefundFailed, errors.New("plain"),
			commonerrors.New("NEW_CODE", http.StatusConflict, "new")},
	}
	tested := map[string]bool{}
	for want, errs := range cases {
		for _, err := range errs {
			require.Equal(t, want, classifyBooking(context.Background(), err, time.Second), "%v", err)
			var appErr *commonerrors.AppError
			if errors.As(err, &appErr) {
				tested[appErr.Code] = true
			}
		}
	}
	for code := range bookingResultByCode {
		require.True(t, tested[code], "%s has no test", code)
	}

	closed, cancel := context.WithCancel(context.Background())
	cancel()
	err := wrap(commonerrors.ErrTransactionBegin, context.Canceled)
	require.Equal(t, bookingCanceled, classifyBooking(closed, err, time.Second))
	require.Equal(t, bookingGaveUp, classifyBooking(closed, err, time.Minute))
	require.Equal(t, bookingSuccess, classifyBooking(closed, nil, time.Minute))

	// Any fault after the request's own deadline is answered as a timeout. A refusal is not.
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	require.Equal(t, bookingRequestTimeout, classifyBooking(expired, wrap(commonerrors.ErrDatabase, context.DeadlineExceeded), time.Minute))
	require.Equal(t, bookingRequestTimeout, classifyBooking(expired, errors.New("plain"), time.Minute))
	require.Equal(t, bookingPoolTimeout, classifyBooking(expired, commonerrors.ErrDBPoolTimeout, time.Minute))
	require.Equal(t, bookingHoldExpired, classifyBooking(expired, ErrHoldExpired, time.Minute))
	require.Equal(t, bookingSuccess, classifyBooking(expired, nil, time.Minute))
}

// bookingCount reads one counter through a registry, as Prometheus does.
func bookingCount(t *testing.T, operation bookingOperation, result bookingResult) float64 {
	t.Helper()
	registry := prometheus.NewRegistry()
	registry.MustRegister(bookingRequests)
	families, err := registry.Gather()
	require.NoError(t, err)
	for _, metric := range families[0].GetMetric() {
		labels := map[string]string{}
		for _, label := range metric.GetLabel() {
			labels[label.GetName()] = label.GetValue()
		}
		if labels["operation"] == string(operation) && labels["result"] == string(result) {
			return metric.GetCounter().GetValue()
		}
	}
	t.Fatalf("no series for %s/%s", operation, result)
	return 0
}

type stubConfirm struct{ call func() error }

func (s stubConfirm) ConfirmBatch(context.Context, uuid.UUID, string, []ConfirmItem) (*ConfirmBatchResponse, error) {
	return &ConfirmBatchResponse{}, s.call()
}

func TestBookingHandlerCountsItsResult(t *testing.T) {
	confirm := func(verifyErr error, call func() error) int {
		h := NewHandler(nil, nil, mockTurnstileVerifier{err: verifyErr})
		h.confirmSvc = stubConfirm{call}
		rec := httptest.NewRecorder()
		h.ConfirmBatch(rec, confirmRequest(t, ConfirmBatchRequest{}))
		return rec.Code
	}
	for _, tc := range []struct {
		name      string
		verifyErr error
		err       error
		status    int
		result    bookingResult
	}{
		{"success", nil, nil, http.StatusOK, bookingSuccess},
		{"hold expired", nil, ErrHoldExpired, http.StatusConflict, bookingHoldExpired},
		{"database", nil, commonerrors.ErrDatabase, http.StatusInternalServerError, bookingDBError},
		{"no free connection", nil, commonerrors.ErrDBPoolTimeout, http.StatusServiceUnavailable, bookingPoolTimeout},
		{"request deadline", nil, commonerrors.ErrRequestTimeout, http.StatusGatewayTimeout, bookingRequestTimeout},
		{"captcha", turnstile.ErrCaptchaFailed, nil, http.StatusForbidden, bookingCaptcha},
		{"Cloudflare timeout", commonerrors.ErrTimeout, nil, http.StatusRequestTimeout, bookingDependencyError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := bookingCount(t, bookingConfirm, tc.result)
			require.Equal(t, tc.status, confirm(tc.verifyErr, func() error { return tc.err }))
			require.Equal(t, before+1, bookingCount(t, bookingConfirm, tc.result))
		})
	}

	before := bookingCount(t, bookingConfirm, bookingInternal)
	require.Panics(t, func() { confirm(nil, func() error { panic("bug") }) })
	require.Equal(t, before+1, bookingCount(t, bookingConfirm, bookingInternal))
	total, _ := bookingsRunning.count()
	require.Zero(t, total)
}

func TestRunningBookingsShowsStalledRequests(t *testing.T) {
	running := &runningBookings{started: map[*time.Time]struct{}{}}
	running.add()
	stalled := running.add()
	*stalled = time.Now().Add(-slowBooking)
	total, slow := running.count()
	require.Equal(t, []int{2, 1}, []int{total, slow})
	running.remove(stalled)
	total, slow = running.count()
	require.Equal(t, []int{1, 0}, []int{total, slow})
}
