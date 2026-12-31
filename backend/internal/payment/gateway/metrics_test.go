package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

// signed answers with a body that carries a valid hash for the test client.
func signed(t *testing.T, fields map[string]string) string {
	t.Helper()
	hash, err := metricsClient("").JazzcashSecureHash(fields)
	require.NoError(t, err)
	body := map[string]string{FieldSecureHash: hash}
	for k, v := range fields {
		body[k] = v
	}
	out, err := json.Marshal(body)
	require.NoError(t, err)
	return string(out)
}

func metricsClient(url string) *JazzCashClient {
	return NewJazzCashClient("merchant", "password", "salt", "", "", url, "/pay", "", "/inquiry")
}

// gathered returns the request counts by "operation/result", and every label value.
func gathered(t *testing.T) (map[string]float64, []string) {
	t.Helper()
	registry := prometheus.NewRegistry()
	registry.MustRegister(Collectors()...)
	families, err := registry.Gather()
	require.NoError(t, err)
	counts, values := map[string]float64{}, []string{}
	for _, family := range families {
		for _, metric := range family.GetMetric() {
			var labels []string
			for _, label := range metric.GetLabel() {
				labels = append(labels, label.GetValue())
			}
			values = append(values, labels...)
			if family.GetName() == "giki_payment_gateway_requests_total" {
				counts[strings.Join(labels, "/")] = metric.GetCounter().GetValue()
			}
		}
	}
	return counts, values
}

// requireOnlyResult checks that call adds exactly one count, to the given result.
func requireOnlyResult(t *testing.T, operation, want string, call func()) {
	t.Helper()
	counts, _ := gathered(t)
	call()
	counts[operation+"/"+want]++
	after, _ := gathered(t)
	require.Equal(t, counts, after)
}

func TestGatewayResults(t *testing.T) {
	const ref = "TXN-SENTINEL"
	sign := func(fields map[string]string) string { return signed(t, fields) }
	tests := []struct {
		name             string
		status           int
		body             string
		mwallet, inquiry string // expected results of a submission and of an inquiry
	}{
		{"server error", 500, "oops", resultHTTPError, resultHTTPError},
		{"HTML page", 200, "<html>maintenance</html>", resultBadResponse, resultBadResponse},
		{"malformed JSON", 200, `{"pp_ResponseCode":`, resultBadResponse, resultBadResponse},
		{"December: no hash, no code", 200, `{"message":"SECRET"}`, resultUnknown, resultMissingHash},
		{"December: no hash, credentials code", 200, `{"pp_ResponseCode":"101"}`, resultCredentials, resultMissingHash},
		{"invalid hash", 200, `{"pp_ResponseCode":"000","pp_SecureHash":"ABCD"}`, resultInvalidHash, resultInvalidHash},
		{"signed credentials code", 200, sign(map[string]string{"pp_ResponseCode": "115"}), resultCredentials, resultCredentials},
		{"maintenance", 200, sign(map[string]string{"pp_ResponseCode": "127"}), resultMaintenance, resultMaintenance},
		{"technical failure", 200, sign(map[string]string{"pp_ResponseCode": "999"}), resultProviderError, resultProviderError},
		{"pending", 200, sign(map[string]string{"pp_ResponseCode": "157", "pp_PaymentResponseCode": "157"}), resultPending, resultPending},
		{"success", 200, sign(map[string]string{"pp_ResponseCode": "000", "pp_PaymentResponseCode": "121"}), resultSuccess, resultSuccess},
		{"wrong MPIN", 200, sign(map[string]string{"pp_ResponseCode": "024", "pp_PaymentResponseCode": "024"}), resultDeclined, resultDeclined},
		{"unlisted code", 200, sign(map[string]string{"pp_ResponseCode": "SECRET", "pp_PaymentResponseCode": "SECRET"}), resultUnknown, resultUnknown},
		// An answered inquiry about a failed payment is not a gateway fault.
		{"inquiry reports a failed payment", 200, sign(map[string]string{"pp_ResponseCode": "000", "pp_Status": "Failed"}), resultSuccess, resultDeclined},
		{"other payment", 200, sign(map[string]string{"pp_ResponseCode": "000", FieldTxnRefNo: "OTHER"}), resultSuccess, resultMismatch},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			}))
			defer server.Close()
			client := metricsClient(server.URL)
			requireOnlyResult(t, operationMWallet, tt.mwallet, func() {
				_, _ = client.SubmitMWallet(t.Context(), MWalletInitiateRequest{TxnRefNo: ref})
			})
			requireOnlyResult(t, operationInquiry, tt.inquiry, func() {
				_, _ = client.Inquiry(t.Context(), InquiryRequest{TxnRefNo: ref})
			})
		})
	}
	counts, values := gathered(t)
	require.Len(t, counts, 3*len(results), "every series exists from the start and none is added")
	allowed := append([]string{operationMWallet, operationInquiry, operationCallback}, results...)
	require.Subset(t, allowed, values)
}

func TestGatewayTransportResults(t *testing.T) {
	inquire := func(client *JazzCashClient, ctx context.Context) func() {
		return func() {
			_, err := client.Inquiry(ctx, InquiryRequest{TxnRefNo: "T1"})
			require.Error(t, err)
		}
	}
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Headers first, so that the timeout can also strike while the body is read.
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer slow.Close()
	defer close(release)

	client := metricsClient(slow.URL)
	client.httpClient.Timeout = 100 * time.Millisecond
	requireOnlyResult(t, operationInquiry, resultTimeout, inquire(client, t.Context()))

	deadline, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	requireOnlyResult(t, operationInquiry, resultTimeout, inquire(metricsClient(slow.URL), deadline))

	canceled, stop := context.WithCancel(t.Context())
	time.AfterFunc(100*time.Millisecond, stop)
	requireOnlyResult(t, operationInquiry, resultCanceled, inquire(metricsClient(slow.URL), canceled))

	requireOnlyResult(t, operationInquiry, resultNetwork, inquire(metricsClient("http://127.0.0.1:1"), t.Context()))
}

func TestCardCallbackResults(t *testing.T) {
	client := metricsClient("")
	hash, err := client.JazzcashSecureHash(map[string]string{"pp_ResponseCode": "101"})
	require.NoError(t, err)
	for want, form := range map[string]map[string]string{
		resultCredentials: {"pp_ResponseCode": "101", FieldSecureHash: hash},
		resultInvalidHash: {"pp_ResponseCode": "000", FieldSecureHash: "ABCD"},
		resultMissingHash: {"pp_ResponseCode": "000"},
	} {
		requireOnlyResult(t, operationCallback, want, func() {
			_, err := client.ParseAndVerifyCardCallback(t.Context(), form)
			require.NoError(t, err)
		})
	}
}

func TestCustomerDeclineCodesExcludeOurOwnAndJazzCashFaults(t *testing.T) {
	codes := strings.Join(CustomerDeclineCodes(), " ")
	require.Contains(t, codes, "004")
	require.Contains(t, codes, "024")
	for _, code := range []string{"101", "110", "111", "115", "118", "127", "199", "999"} {
		require.NotContains(t, codes, code)
	}
}

func TestFailureReason(t *testing.T) {
	for code, want := range map[string]string{
		"004": resultDeclined, "410": resultDeclined,
		"101": resultCredentials,
		"118": resultMaintenance,
		"999": resultProviderError,
		// Not proof of a failure: our own codes, a temporary gateway problem, and no code.
		"RECONCILIATION_EXHAUSTED": FailureUnverified, "AUTO_FAILED": FailureUnverified,
		"407": FailureUnverified, "": FailureUnverified,
	} {
		require.Equal(t, want, FailureReason(code), code)
	}
	for _, code := range definitiveFailureCodes {
		require.Contains(t, FailureReasons(), FailureReason(code), code)
		require.NotEqual(t, FailureUnverified, FailureReason(code), code)
	}
}
