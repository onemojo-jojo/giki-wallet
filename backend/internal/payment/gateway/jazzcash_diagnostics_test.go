package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const (
	diagMerchantID = "MERCHANT-SENTINEL"
	diagPassword   = "PASSWORD-SENTINEL"
	diagSalt       = "SALT-SENTINEL"
	diagMPIN       = "MPIN-SENTINEL"
	diagTxnRef     = "T20260102030405"
	diagMobile     = "03001234567"
	diagCNIC       = "345678"
	diagBillRef    = "BILLREF-SENTINEL"
	diagCustomer   = "CUSTOMER-SENTINEL"
	diagBadHash    = "NOT-HEX-HASH-SENTINEL"
	diagCode       = "CODE-SENTINEL"

	// An identifier-shaped name, so only an allowlist keeps it out of the log.
	diagUnexpectedField = "customer_Ayesha_Khan"
	diagUnexpectedValue = "UNEXPECTED-VALUE-SENTINEL"
)

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })
	return &output
}

func diagnosticClient(t *testing.T, handler http.HandlerFunc) *JazzCashClient {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := NewJazzCashClient(diagMerchantID, diagPassword, diagSalt, diagMPIN, "", server.URL, "wallet", "", "inquiry")
	client.httpClient = server.Client()
	return client
}

func callOperation(t *testing.T, client *JazzCashClient, operation string) error {
	t.Helper()
	if operation == "Inquiry" {
		_, err := client.Inquiry(t.Context(), InquiryRequest{TxnRefNo: diagTxnRef})
		return err
	}
	_, err := client.SubmitMWallet(t.Context(), MWalletInitiateRequest{
		AmountPaisa:  "80000",
		BillRefID:    diagBillRef,
		TxnRefNo:     diagTxnRef,
		Description:  diagCustomer,
		MobileNumber: diagMobile,
		CNICLast6:    diagCNIC,
	})
	return err
}

func requireNoSensitiveValues(t *testing.T, output string) {
	t.Helper()
	for _, value := range []string{
		diagMerchantID, diagPassword, diagSalt, diagMPIN, diagTxnRef, diagMobile,
		diagCNIC, diagBillRef, diagCustomer, diagBadHash, diagCode, "SENTINEL", "80000",
		diagUnexpectedField, diagUnexpectedValue, "Ayesha",
	} {
		require.NotContains(t, output, value)
	}
}

func signedResponse(t *testing.T) map[string]any {
	t.Helper()
	client := NewJazzCashClient(diagMerchantID, diagPassword, diagSalt, diagMPIN, "", "", "", "", "")
	fields := JazzCashFields{
		FieldMerchantID:          diagMerchantID,
		FieldTxnRefNo:            diagTxnRef,
		"pp_ResponseCode":        "000",
		"pp_PaymentResponseCode": "121",
	}
	hash, err := client.JazzcashSecureHash(fields)
	require.NoError(t, err)

	response := map[string]any{FieldSecureHash: hash}
	for name, value := range fields {
		response[name] = value
	}
	return response
}

func TestDiagnosticsSecureHashStates(t *testing.T) {
	tests := []struct {
		name      string
		hash      any
		absent    bool
		wantState string
		wantField string
		// SubmitMWallet accepts a response without a hash; that must not change.
		mwalletAccepts bool
		mwalletError   string
		inquiryError   string
	}{
		{name: "missing", absent: true, wantState: "absent", mwalletAccepts: true, inquiryError: "missing secure hash"},
		{name: "null", hash: nil, wantState: "null", wantField: "pp_SecureHash:null", mwalletError: "invalid format", inquiryError: "missing secure hash"},
		{name: "numeric", hash: 918273645, wantState: "non-string", wantField: "pp_SecureHash:number", mwalletError: "invalid format", inquiryError: "missing secure hash"},
		{name: "empty string", hash: "", wantState: "empty", wantField: "pp_SecureHash:string", mwalletError: "invalid format", inquiryError: "missing secure hash"},
		{name: "malformed string", hash: diagBadHash, wantState: "non-empty-string", wantField: "pp_SecureHash:string", mwalletError: "invalid format", inquiryError: "invalid format"},
		{name: "wrong hash", hash: strings.Repeat("ab", 32), wantState: "non-empty-string", wantField: "pp_SecureHash:string", mwalletError: "mismatch", inquiryError: "mismatch"},
	}

	for _, operation := range []string{"MWallet", "Inquiry"} {
		for _, tt := range tests {
			t.Run(operation+"/"+tt.name, func(t *testing.T) {
				response := map[string]any{
					"pp_ResponseCode":        diagCode,
					"pp_PaymentResponseCode": 7712345,
					"pp_ResponseMessage":     diagCustomer,
					FieldTxnRefNo:            diagTxnRef,
					FieldMobileNumber:        diagMobile,
					FieldCNIC:                diagCNIC,
					diagUnexpectedField:      diagUnexpectedValue,
					"details":                map[string]any{"name": diagCustomer},
				}
				if !tt.absent {
					response[FieldSecureHash] = tt.hash
				}
				body, err := json.Marshal(response)
				require.NoError(t, err)

				output := captureLog(t)
				client := diagnosticClient(t, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json; note="+diagCustomer)
					_, _ = w.Write(body)
				})
				err = callOperation(t, client, operation)

				wantError := tt.inquiryError
				if operation == "MWallet" {
					wantError = tt.mwalletError
				}
				if operation == "MWallet" && tt.mwalletAccepts {
					require.NoError(t, err)
				} else {
					require.ErrorContains(t, err, wantError)
				}

				got := output.String()
				require.Equal(t, 1, strings.Count(got, "response diagnostic:"), got)
				require.Contains(t, got, "operation="+operation+" status=200 ")
				require.Contains(t, got, `content_type="application/json" `)
				require.Contains(t, got, fmt.Sprintf("body_length=%d body_format=json ", len(body)))
				require.Contains(t, got, "secure_hash="+tt.wantState+" ")
				require.Contains(t, got, "response_code_type=string payment_response_code_type=number")
				require.Contains(t, got, "json_fields=[pp_CNIC:string pp_MobileNumber:string pp_PaymentResponseCode:number pp_ResponseCode:string pp_ResponseMessage:string ")
				require.Contains(t, got, " <unknown>:object <unknown>:string] ")
				require.NotContains(t, got, "details")
				require.NotContains(t, got, "7712345")
				if tt.absent {
					require.NotContains(t, got, "pp_SecureHash:")
				} else {
					require.Contains(t, got, tt.wantField)
				}
				require.NotContains(t, got, "918273645")
				require.NotContains(t, got, strings.Repeat("ab", 32))
				requireNoSensitiveValues(t, got)
			})
		}
	}
}

func TestDiagnosticsNonOKAndUndecodableResponses(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		contentType string
		body        string
		want        []string
	}{
		{"html error page", 502, "text/html; charset=utf-8", "<html><body>" + diagCustomer + "</body></html>", []string{"status=502", `content_type="text/html"`, "body_format=html", "json_fields=n/a", "secure_hash=n/a"}},
		{"json error", 500, "application/json", `{"pp_ResponseCode":null,"message":"` + diagCustomer + `"}`, []string{"status=500", "body_format=json", "json_fields=[pp_ResponseCode:null <unknown>:string]", "secure_hash=absent", "response_code_type=null payment_response_code_type=absent"}},
		{"html with 200", 200, "text/html", "<!DOCTYPE html><p>" + diagMobile, []string{"status=200", "body_format=html"}},
		{"xml", 200, "text/xml", "<soap:Envelope>" + diagTxnRef + "</soap:Envelope>", []string{"body_format=xml"}},
		{"plain text", 200, "text/plain", diagPassword, []string{"body_format=other"}},
		{"empty body", 200, "application/json", "", []string{"body_length=0 ", "body_format=empty"}},
		{"truncated json", 200, "application/json", `{"pp_SecureHash":"` + diagBadHash, []string{"body_format=json", "json_fields=unparseable", "secure_hash=n/a"}},
		{"encoded json string", 200, "application/json", `"{\"pp_TxnRefNo\":\"` + diagTxnRef + `\"}"`, []string{"body_format=json", "json_fields=none(top-level string)"}},
		{"json array", 200, "application/json", `["` + diagMobile + `"]`, []string{"json_fields=none(top-level array)"}},
	}

	for _, operation := range []string{"MWallet", "Inquiry"} {
		for _, tt := range tests {
			t.Run(operation+"/"+tt.name, func(t *testing.T) {
				output := captureLog(t)
				client := diagnosticClient(t, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", tt.contentType)
					w.WriteHeader(tt.status)
					_, _ = io.WriteString(w, tt.body)
				})
				require.Error(t, callOperation(t, client, operation))

				got := output.String()
				require.Equal(t, 1, strings.Count(got, "response diagnostic:"), got)
				require.Contains(t, got, "operation="+operation+" ")
				require.Contains(t, got, fmt.Sprintf("body_length=%d ", len(tt.body)))
				for _, want := range tt.want {
					require.Contains(t, got, want)
				}
				requireNoSensitiveValues(t, got)
			})
		}
	}
}

func TestDiagnosticsQuietOnSuccess(t *testing.T) {
	for _, operation := range []string{"MWallet", "Inquiry"} {
		t.Run(operation, func(t *testing.T) {
			output := captureLog(t)
			response := signedResponse(t)
			client := diagnosticClient(t, func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(response)
				// Data after the first JSON value has always been ignored.
				_, _ = io.WriteString(w, "trailing")
			})
			require.NoError(t, callOperation(t, client, operation))
			require.Empty(t, output.String())
		})
	}
}

func TestDiagnosticsDoNotWaitForStalledBody(t *testing.T) {
	output := captureLog(t)
	client := diagnosticClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGatewayTimeout)
		_, _ = io.WriteString(w, "partial")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})

	started := time.Now()
	require.ErrorContains(t, callOperation(t, client, "Inquiry"), "status 504")
	require.Less(t, time.Since(started), diagnosticDrainTimeout+5*time.Second)
	require.Contains(t, output.String(), "body_length=7+ ")
}

func TestDiagnosticsLimitBodySize(t *testing.T) {
	output := captureLog(t)
	client := diagnosticClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write(bytes.Repeat([]byte("x"), 2*maxDiagnosticBodyBytes))
	})
	require.Error(t, callOperation(t, client, "Inquiry"))
	require.Contains(t, output.String(), fmt.Sprintf("body_length=%d+ ", maxDiagnosticBodyBytes+1))
}

// An accepted payment must not wait for, or be cancelled by, the diagnostics.
func TestDiagnosticsDoNotDelayAcceptedMWallet(t *testing.T) {
	output := captureLog(t)
	client := diagnosticClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"pp_ResponseCode":"000"}`)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := time.Now()
	resp, err := client.SubmitMWallet(ctx, MWalletInitiateRequest{TxnRefNo: diagTxnRef})
	require.NoError(t, err)
	require.Less(t, time.Since(started), diagnosticDrainTimeout)
	require.Equal(t, StatusSuccess, resp.Status)
	require.Equal(t, "000", resp.Raw["pp_ResponseCode"])
	require.NoError(t, ctx.Err())
	require.Contains(t, output.String(), "body_length=25+ ")
	require.Contains(t, output.String(), "secure_hash=absent")
}

type countingReader struct {
	io.Reader
	reads int
}

func (r *countingReader) Read(p []byte) (int, error) {
	r.reads++
	return r.Reader.Read(p)
}

func TestDiagnosticsTimerAndCancellation(t *testing.T) {
	const timeout = 20 * time.Millisecond
	setup := func(t *testing.T, body io.Reader) (*responseDiagnostics, *atomic.Int32) {
		captureLog(t)
		var cancels atomic.Int32
		d := newResponseDiagnostics("MWallet", &http.Response{StatusCode: 200, Body: io.NopCloser(body)}, func() { cancels.Add(1) })
		d.drainTimeout = timeout
		return d, &cancels
	}

	t.Run("accepted response is neither read nor cancelled", func(t *testing.T) {
		body := &countingReader{Reader: strings.NewReader("{}")}
		d, cancels := setup(t, body)
		d.logAccepted()
		time.Sleep(5 * timeout)
		require.Zero(t, body.reads)
		require.Zero(t, cancels.Load())
	})

	t.Run("timer is stopped once the body is drained", func(t *testing.T) {
		d, cancels := setup(t, strings.NewReader("{}"))
		// Long enough that a slow machine cannot fire it during the drain.
		d.drainTimeout = 500 * time.Millisecond
		d.logFailure()
		time.Sleep(700 * time.Millisecond)
		require.True(t, d.capture.ended)
		require.Zero(t, cancels.Load())
	})

	t.Run("stalled failure is cancelled once", func(t *testing.T) {
		reader, writer := io.Pipe()
		d, cancels := setup(t, reader)
		d.cancel = func() {
			cancels.Add(1)
			_ = writer.CloseWithError(context.Canceled)
		}
		d.logFailure()
		require.EqualValues(t, 1, cancels.Load())
		require.False(t, d.capture.ended)
	})
}

func TestResponseCaptureIsBoundedAndTransparent(t *testing.T) {
	want := bytes.Repeat([]byte("0123456789"), maxDiagnosticBodyBytes/4)
	capture := &responseCapture{source: bytes.NewReader(want)}
	got, err := io.ReadAll(capture)
	require.NoError(t, err)
	require.True(t, bytes.Equal(want, got))
	require.Len(t, capture.kept, maxDiagnosticBodyBytes)
	require.True(t, bytes.Equal(want[:maxDiagnosticBodyBytes], capture.kept))
	require.EqualValues(t, len(want), capture.total)
	require.True(t, capture.ended)
}

func TestDiagnosticsOversizedJSONStillDecodes(t *testing.T) {
	message := strings.Repeat("m", 2*maxDiagnosticBodyBytes)
	fields := JazzCashFields{"pp_ResponseCode": "000", "pp_PaymentResponseCode": "121", "pp_ResponseMessage": message}
	signer := NewJazzCashClient(diagMerchantID, diagPassword, diagSalt, diagMPIN, "", "", "", "", "")
	hash, err := signer.JazzcashSecureHash(fields)
	require.NoError(t, err)

	fields[FieldSecureHash] = hash
	client := diagnosticClient(t, func(w http.ResponseWriter, _ *http.Request) {
		body, _ := json.Marshal(fields)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = w.Write(body)
	})

	output := captureLog(t)
	resp, err := client.Inquiry(t.Context(), InquiryRequest{TxnRefNo: diagTxnRef})
	require.NoError(t, err)
	require.Equal(t, StatusSuccess, resp.Status)
	require.True(t, resp.Raw["pp_ResponseMessage"] == message)
	require.Empty(t, output.String())

	fields[FieldSecureHash] = diagBadHash
	_, err = client.Inquiry(t.Context(), InquiryRequest{TxnRefNo: diagTxnRef})
	require.ErrorContains(t, err, "invalid format")
	require.Contains(t, output.String(), "json_fields=capture-truncated secure_hash=n/a")
	require.Less(t, output.Len(), 1000)
	requireNoSensitiveValues(t, output.String())
}

func TestDescribeResponseHidesUnknownNames(t *testing.T) {
	hash := strings.Repeat("AB", 32)
	body, err := json.Marshal(map[string]any{
		diagMobile:             1,
		"ref_" + diagTxnRef:    1,
		hash:                   1,
		"line\nbreak injected": 1,
		"pp_securehash":        1,
		diagUnexpectedField:    1,
		"ppmpf_1":              true,
	})
	require.NoError(t, err)

	got := describeResponse("Inquiry", 200, "not a media type "+diagCustomer, &responseCapture{kept: body, total: int64(len(body)), ended: true})
	require.Contains(t, got, "content_type=invalid ")
	require.Contains(t, got, "json_fields=[ppmpf_1:boolean"+strings.Repeat(" <unknown>:number", 6)+"] ")
	require.NotContains(t, got, hash)
	require.NotContains(t, got, "\n")
	requireNoSensitiveValues(t, got)

	require.Contains(t, describeResponse("Inquiry", 200, "", &responseCapture{ended: true}), "content_type=absent body_length=0 body_format=empty")
}

func TestDescribeFieldsLimitsCount(t *testing.T) {
	object := map[string]any{"pp_ResponseCode": "value"}
	for i := range maxDiagnosticFields + 4 {
		object[fmt.Sprintf("field_%d", i)] = "value"
	}
	got := describeFields(object)
	require.True(t, strings.HasPrefix(got, "[pp_ResponseCode:string <unknown>:string "), got)
	require.Equal(t, maxDiagnosticFields, strings.Count(got, ":string"))
	require.Contains(t, got, "<5 more>")
}
