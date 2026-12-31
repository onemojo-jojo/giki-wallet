package transport

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/middleware"
	"github.com/hash-walker/giki-wallet/internal/turnstile"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/prometheus/client_golang/prometheus"
)

type bookingOperation string

const (
	bookingHold    bookingOperation = "hold"
	bookingConfirm bookingOperation = "confirm"
	bookingCancel  bookingOperation = "cancel"
	bookingRelease bookingOperation = "release"
)

type bookingResult string

const (
	bookingSuccess bookingResult = "success"

	// The student or the trip is the reason. These never mean that the system is broken.
	bookingValidation        bookingResult = "validation"
	bookingRejected          bookingResult = "rejected"
	bookingQuota             bookingResult = "quota"
	bookingSeatUnavailable   bookingResult = "seat_unavailable"
	bookingHoldExpired       bookingResult = "hold_expired"
	bookingInsufficientFunds bookingResult = "insufficient_funds"
	bookingCaptcha           bookingResult = "captcha"
	bookingCanceled          bookingResult = "canceled"

	// The system is the reason.
	bookingGaveUp          bookingResult = "gave_up"
	bookingDependencyError bookingResult = "dependency_error"
	bookingPoolTimeout     bookingResult = "pool_timeout"
	bookingRequestTimeout  bookingResult = "request_timeout"
	bookingDBError         bookingResult = "db_error"
	bookingInternal        bookingResult = "internal"
)

// slowBooking is longer than the 10 second limit on the Turnstile check.
const slowBooking = 15 * time.Second

var (
	bookingOperations = []bookingOperation{bookingHold, bookingConfirm, bookingCancel, bookingRelease}
	bookingResults    = []bookingResult{bookingSuccess, bookingValidation, bookingRejected, bookingQuota,
		bookingSeatUnavailable, bookingHoldExpired, bookingInsufficientFunds, bookingCaptcha, bookingCanceled,
		bookingGaveUp, bookingDependencyError, bookingPoolTimeout, bookingRequestTimeout, bookingDBError, bookingInternal}

	bookingRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "giki_booking_operations_total",
		Help: "Finished booking operations by result.",
	}, []string{"operation", "result"})
	bookingDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "giki_booking_operation_duration_seconds",
		Help:    "Time to answer a booking request, including the Turnstile check.",
		Buckets: []float64{.05, .1, .25, .5, 1, 2.5, 5, 10, 15, 30, 60, 120},
	}, []string{"operation"})
	bookingsRunning = &runningBookings{started: map[*time.Time]struct{}{}}
)

// Every series starts at zero, so the first failure counts as an increase.
func init() {
	for _, operation := range bookingOperations {
		bookingDuration.WithLabelValues(string(operation))
		for _, result := range bookingResults {
			bookingRequests.WithLabelValues(string(operation), string(result))
		}
	}
}

// bookingResultByCode lists every expected error code. A code that is not here counts as
// an internal error, so a new failure is never mistaken for an ordinary rejection.
var bookingResultByCode = map[string]bookingResult{
	commonerrors.ErrInvalidInput.Code:  bookingValidation,
	commonerrors.ErrInvalidJSON.Code:   bookingValidation,
	ErrInvalidPassengerName.Code:       bookingValidation,
	ErrInvalidPassengerRelation.Code:   bookingValidation,
	ErrDependentBookingNotAllowed.Code: bookingValidation,
	ErrInvalidTripStop.Code:            bookingValidation,
	ErrInvalidHoldCount.Code:           bookingValidation,

	commonerrors.ErrUnauthorized.Code: bookingRejected,
	ErrTripNotFound.Code:              bookingRejected,
	ErrTripNotOpen.Code:               bookingRejected,
	ErrBusTypeMismatch.Code:           bookingRejected,
	ErrCancellationClosed.Code:        bookingRejected,

	ErrQuotaExceeded.Code:            bookingQuota,
	ErrTripFull.Code:                 bookingSeatUnavailable,
	ErrNoSeatsAvailable.Code:         bookingSeatUnavailable,
	ErrHoldExpired.Code:              bookingHoldExpired,
	wallet.ErrInsufficientFunds.Code: bookingInsufficientFunds,

	turnstile.ErrCaptchaRequired.Code: bookingCaptcha,
	turnstile.ErrCaptchaFailed.Code:   bookingCaptcha,
	turnstile.ErrCaptchaInvalid.Code:  bookingCaptcha,

	// Only the Turnstile check returns these two here.
	commonerrors.ErrExternalService.Code: bookingDependencyError,
	commonerrors.ErrTimeout.Code:         bookingDependencyError,

	commonerrors.ErrDatabase.Code:          bookingDBError,
	commonerrors.ErrTransactionBegin.Code:  bookingDBError,
	commonerrors.ErrTransactionCommit.Code: bookingDBError,
	wallet.ErrDatabase.Code:                bookingDBError,
	commonerrors.ErrDBPoolTimeout.Code:     bookingPoolTimeout,
	commonerrors.ErrRequestTimeout.Code:    bookingRequestTimeout,
}

// classifyBooking is the only place that decides what a booking error means. ctx is the
// request's own context.
func classifyBooking(ctx context.Context, err error, elapsed time.Duration) bookingResult {
	if err == nil {
		return bookingSuccess
	}
	// The browser closed the request, which can surface as any error. After a long wait
	// that is our fault.
	if errors.Is(ctx.Err(), context.Canceled) {
		if elapsed >= slowBooking {
			return bookingGaveUp
		}
		return bookingCanceled
	}
	// The same order as middleware.HandleError, so that the metric matches the answer.
	if commonerrors.HasCode(err, commonerrors.ErrDBPoolTimeout.Code) {
		return bookingPoolTimeout
	}
	var appErr *commonerrors.AppError
	known := errors.As(err, &appErr)
	expired := errors.Is(ctx.Err(), context.DeadlineExceeded) && (!known || appErr.StatusCode >= http.StatusInternalServerError)
	if expired || commonerrors.HasCode(err, commonerrors.ErrRequestTimeout.Code) {
		return bookingRequestTimeout
	}
	if !known {
		return bookingInternal
	}
	if appErr.Code == commonerrors.ErrTransactionBegin.Code && errors.Is(err, context.DeadlineExceeded) {
		return bookingPoolTimeout
	}
	if result, known := bookingResultByCode[appErr.Code]; known {
		return result
	}
	return bookingInternal
}

// observeBooking runs a booking handler, records its result and sends its error.
func observeBooking(w http.ResponseWriter, r *http.Request, operation bookingOperation, handle func(http.ResponseWriter, *http.Request) error) {
	start := bookingsRunning.add()
	result := bookingInternal // stays if handle panics
	defer func() {
		bookingsRunning.remove(start)
		bookingRequests.WithLabelValues(string(operation), string(result)).Inc()
		bookingDuration.WithLabelValues(string(operation)).Observe(time.Since(*start).Seconds())
	}()
	err := handle(w, r)
	result = classifyBooking(r.Context(), err, time.Since(*start))
	middleware.HandleError(w, err, middleware.GetRequestID(r.Context()))
}

// runningBookings shows requests that are still waiting. The counters see a stalled
// request only when it ends, which can take a minute.
type runningBookings struct {
	mu      sync.Mutex
	started map[*time.Time]struct{}
}

var (
	bookingsInProgress = prometheus.NewDesc("giki_booking_in_progress", "Booking requests being handled now.", nil, nil)
	bookingsSlow       = prometheus.NewDesc("giki_booking_slow_in_progress", "Booking requests that have been running for over 15 seconds.", nil, nil)
)

func (b *runningBookings) add() *time.Time {
	now := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.started[&now] = struct{}{}
	return &now
}

func (b *runningBookings) remove(start *time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.started, start)
}

func (b *runningBookings) count() (total, slow int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for start := range b.started {
		if time.Since(*start) >= slowBooking {
			slow++
		}
	}
	return len(b.started), slow
}

func (b *runningBookings) Describe(ch chan<- *prometheus.Desc) {
	ch <- bookingsInProgress
	ch <- bookingsSlow
}

func (b *runningBookings) Collect(ch chan<- prometheus.Metric) {
	total, slow := b.count()
	ch <- prometheus.MustNewConstMetric(bookingsInProgress, prometheus.GaugeValue, float64(total))
	ch <- prometheus.MustNewConstMetric(bookingsSlow, prometheus.GaugeValue, float64(slow))
}
