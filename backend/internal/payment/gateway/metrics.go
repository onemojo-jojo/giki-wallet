package gateway

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

const (
	operationMWallet  = "mwallet"
	operationInquiry  = "inquiry"
	operationCallback = "card_callback"
)

// Results of a gateway operation. They are the only values of the "result" label:
// response codes, messages and references must never become labels.
const (
	resultSuccess       = "success"
	resultPending       = "pending"
	resultDeclined      = "declined"       // the customer or their bank refused, or the payment failed
	resultCredentials   = "credentials"    // JazzCash rejected our merchant details or request
	resultMaintenance   = "maintenance"    // JazzCash says it is temporarily unavailable
	resultProviderError = "provider_error" // JazzCash reports a technical failure
	resultUnknown       = "unknown"        // no code, or one we do not recognise
	resultTimeout       = "timeout"
	resultNetwork       = "network"
	resultHTTPError     = "http_error"
	resultBadResponse   = "bad_response"
	resultMissingHash   = "missing_hash"
	resultInvalidHash   = "invalid_hash"
	resultMismatch      = "mismatch"
	resultCanceled      = "canceled" // our own caller gave up
	resultInternal      = "internal"
)

var results = []string{
	resultSuccess, resultPending, resultDeclined, resultCredentials, resultMaintenance, resultProviderError,
	resultUnknown, resultTimeout, resultNetwork, resultHTTPError, resultBadResponse, resultMissingHash,
	resultInvalidHash, resultMismatch, resultCanceled, resultInternal,
}

var (
	requestsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "giki_payment_gateway_requests_total",
		Help: "JazzCash operations by result.",
	}, []string{"operation", "result"})
	requestDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "giki_payment_gateway_request_duration_seconds",
		Help:    "Time JazzCash took to answer.",
		Buckets: []float64{.25, .5, 1, 2.5, 5, 10, 20, 45},
	}, []string{"operation"})
)

func init() {
	// Start at zero, so that the first failure counts as an increase.
	for _, operation := range []string{operationMWallet, operationInquiry, operationCallback} {
		for _, result := range results {
			requestsTotal.WithLabelValues(operation, result)
		}
	}
}

// Collectors returns the gateway metrics for registration.
func Collectors() []prometheus.Collector {
	return []prometheus.Collector{requestsTotal, requestDuration}
}

// failure tags an error with its result. It does not change the message.
type failure struct {
	error
	result string
}

func (f failure) Unwrap() error { return f.error }

func recordRequest(operation string, start time.Time, result string) {
	requestDuration.WithLabelValues(operation).Observe(time.Since(start).Seconds())
	requestsTotal.WithLabelValues(operation, result).Inc()
}

func errorResult(err error) string {
	// A read can also be canceled or time out while the body is decoded, so these come first.
	if errors.Is(err, context.Canceled) {
		return resultCanceled
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return resultTimeout
	}
	var tagged failure
	if errors.As(err, &tagged) {
		return tagged.result
	}
	return resultInternal
}

// codeResult classifies a JazzCash response code and the status it was mapped to.
func codeResult(code string, status Status) string {
	switch code {
	case "101", "110", "111", "115":
		return resultCredentials
	case "118", "127", "407":
		return resultMaintenance
	case "199", "999":
		return resultProviderError
	}
	switch status {
	case StatusSuccess:
		return resultSuccess
	case StatusPending:
		return resultPending
	case StatusFailed:
		return resultDeclined
	}
	return resultUnknown
}

// inquiryResult classifies an answered inquiry. The payment code describes the payment.
// Without one, the response code can still say that the inquiry itself was refused.
func inquiryResult(resp *InquiryResponse) string {
	if resp.PaymentResponseCode == "" {
		return codeResult(resp.ResponseCode, StatusUnknown)
	}
	result := codeResult(resp.PaymentResponseCode, resp.Status)
	if result == resultProviderError {
		// The payment failed, but the inquiry worked. pp_Status "Failed" also arrives here as 999.
		return resultDeclined
	}
	return result
}

// FailureUnverified is the reason for a failure that no JazzCash code confirms, such as the
// payments that were failed automatically before December 2026.
const FailureUnverified = "unverified"

// FailureReasons lists every value of FailureReason.
func FailureReasons() []string {
	return []string{resultDeclined, resultCredentials, resultMaintenance, resultProviderError, FailureUnverified}
}

// FailureReason explains a stored failure by its code. 999 also stands for a payment that
// JazzCash reported as failed without saying why.
func FailureReason(code string) string {
	if !IsDefinitiveFailureResponseCode(code) {
		return FailureUnverified
	}
	return codeResult(code, StatusFailed)
}

// CustomerDeclineCodes lists the failure codes that say nothing about JazzCash's health.
func CustomerDeclineCodes() []string {
	var codes []string
	for _, code := range definitiveFailureCodes {
		if codeResult(code, StatusFailed) == resultDeclined {
			codes = append(codes, code)
		}
	}
	return codes
}
