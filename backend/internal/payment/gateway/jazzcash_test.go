package gateway

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMapResponseCodeToStatus(t *testing.T) {
	tests := []struct {
		name string
		code string
		want Status
	}{
		{name: "success", code: "000", want: StatusSuccess},
		{name: "completed", code: "121", want: StatusSuccess},
		{name: "pending", code: "157", want: StatusPending},
		{name: "wrong mpin", code: "024", want: StatusFailed},
		{name: "insufficient balance", code: "004", want: StatusFailed},
		{name: "expired", code: "116", want: StatusFailed},
		{name: "timeout", code: "134", want: StatusFailed},
		{name: "cancelled", code: "410", want: StatusFailed},
		{name: "card not enrolled", code: "419", want: StatusFailed},
		{name: "3D Secure failed", code: "415", want: StatusFailed},
		{name: "temporary gateway issue", code: "407", want: StatusUnknown},
		{name: "unlisted card code", code: "499", want: StatusUnknown},
		{name: "malformed code", code: "4XX", want: StatusUnknown},
		{name: "code with spaces", code: "4  ", want: StatusUnknown},
		{name: "technical issue", code: "999", want: StatusFailed},
		{name: "unknown", code: "777", want: StatusUnknown},
		{name: "empty", code: "", want: StatusUnknown},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, mapResponseCodeToStatus(tt.code))
		})
	}
}

func TestInquiryWithoutPaymentCodeKeepsItsEvidence(t *testing.T) {
	for ppStatus, want := range map[string]struct {
		status Status
		code   string
	}{
		"Completed": {StatusSuccess, "121"},
		"Pending":   {StatusPending, "157"},
		"Failed":    {StatusFailed, "999"},
		"Other":     {StatusUnknown, ""},
	} {
		t.Run(ppStatus, func(t *testing.T) {
			resp := (&JazzCashClient{}).mapInquiryResponse(map[string]any{"pp_ResponseCode": "000", "pp_Status": ppStatus})
			require.Equal(t, want.status, resp.Status)
			require.Equal(t, want.code, resp.PaymentResponseCode)
		})
	}
}

func TestUnmappedResponseCodeIsNotLogged(t *testing.T) {
	const code = "CODE-SENTINEL"
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })

	require.Equal(t, StatusUnknown, mapResponseCodeToStatus(code))
	require.Contains(t, output.String(), "[jazzcash] received an unmapped response code")
	require.NotContains(t, output.String(), code)
}

func TestVerifyResponseHash(t *testing.T) {
	client := NewJazzCashClient("merchant", "password", "salt", "", "", "", "", "", "")

	fields := JazzCashFields{
		FieldMerchantID:   "merchant",
		FieldPassword:     "password",
		FieldTxnRefNo:     "T123",
		"pp_ResponseCode": "000",
	}

	hash, err := client.JazzcashSecureHash(fields)
	require.NoError(t, err)

	response := map[string]any{
		FieldMerchantID:   "merchant",
		FieldPassword:     "password",
		FieldTxnRefNo:     "T123",
		"pp_ResponseCode": "000",
		FieldSecureHash:   hash,
	}

	require.NoError(t, client.verifyResponseHash(response))

	response[FieldSecureHash] = "BADHASH"
	require.Error(t, client.verifyResponseHash(response))
}

func TestVerifyResponseHashAllowsMissingHashForCompatibility(t *testing.T) {
	client := NewJazzCashClient("merchant", "password", "salt", "", "", "", "", "", "")

	require.NoError(t, client.verifyResponseHash(map[string]any{
		FieldTxnRefNo:     "T123",
		"pp_ResponseCode": "000",
	}))
}

func TestParseAndVerifyCardCallbackAllowsHashMismatchForInquiry(t *testing.T) {
	client := NewJazzCashClient("merchant", "password", "salt", "", "", "", "", "", "")

	callback, err := client.ParseAndVerifyCardCallback(t.Context(), map[string]string{
		FieldTxnRefNo:     "T123",
		"pp_ResponseCode": "000",
		FieldSecureHash:   "BADHASH",
	})

	require.NoError(t, err)
	require.Equal(t, StatusSuccess, callback.Status)
}

func TestInquiryRequiresMatchingSignedSuccess(t *testing.T) {
	client := NewJazzCashClient("merchant", "password", "salt", "", "", "", "", "", "")
	fields := JazzCashFields{
		FieldMerchantID:          "merchant",
		FieldTxnRefNo:            "T123",
		FieldAmount:              "80000",
		"pp_ResponseCode":        "000",
		"pp_PaymentResponseCode": "000",
	}
	hash, err := client.JazzcashSecureHash(fields)
	require.NoError(t, err)
	fields[FieldSecureHash] = hash

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(fields)
	}))
	defer server.Close()
	client.baseURL = server.URL
	client.statusInquiryURL = "inquiry"
	client.httpClient = server.Client()

	inquiry, err := client.Inquiry(t.Context(), InquiryRequest{TxnRefNo: "T123"})
	require.NoError(t, err)
	require.Equal(t, StatusSuccess, inquiry.Status)
	require.Equal(t, "T123", inquiry.Raw[FieldTxnRefNo])

	fields[FieldSecureHash] = "BADHASH"
	_, err = client.Inquiry(t.Context(), InquiryRequest{TxnRefNo: "T123"})
	require.Error(t, err)

	delete(fields, FieldSecureHash)
	_, err = client.Inquiry(t.Context(), InquiryRequest{TxnRefNo: "T123"})
	require.Error(t, err)
}

func TestInquiryRejectsMismatchedTransactionReference(t *testing.T) {
	client := NewJazzCashClient("merchant", "password", "salt", "", "", "", "", "", "")
	fields := JazzCashFields{
		FieldMerchantID:          "merchant",
		FieldTxnRefNo:            "OTHER",
		"pp_ResponseCode":        "000",
		"pp_PaymentResponseCode": "000",
	}
	hash, err := client.JazzcashSecureHash(fields)
	require.NoError(t, err)
	fields[FieldSecureHash] = hash

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(fields)
	}))
	defer server.Close()
	client.baseURL = server.URL
	client.statusInquiryURL = "inquiry"
	client.httpClient = server.Client()

	_, err = client.Inquiry(t.Context(), InquiryRequest{TxnRefNo: "T123"})
	require.Error(t, err)
}
