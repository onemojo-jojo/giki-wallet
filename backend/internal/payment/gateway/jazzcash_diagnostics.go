package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// TEMPORARY: diagnostics for the production JazzCash response-format failures.
// Delete this file and its call sites once the response format is understood.
//
// Only response metadata may be logged here. Never add the body, field values,
// or anything taken from the request.

const (
	maxDiagnosticBodyBytes = 1 << 20
	maxDiagnosticFields    = 60
	diagnosticDrainTimeout = 2 * time.Second

	unknownFieldLabel = "<unknown>"
)

var utf8BOM = []byte("\xef\xbb\xbf")

// knownResponseFields lists the only field names that may be logged. Any other
// name is chosen by the remote side and could itself carry customer data.
var knownResponseFields = map[string]struct{}{
	FieldVersion:                {},
	FieldTxnType:                {},
	FieldLanguage:               {},
	FieldMerchantID:             {},
	FieldPassword:               {},
	FieldAmount:                 {},
	FieldBankID:                 {},
	FieldBillReference:          {},
	FieldTxnRefNo:               {},
	FieldDescription:            {},
	FieldMobileNumber:           {},
	FieldCNIC:                   {},
	FieldTxnDateTime:            {},
	FieldTxnExpiryDateTime:      {},
	FieldReturnURL:              {},
	FieldSecureHash:             {},
	FieldTxnCurrency:            {},
	FieldProductID:              {},
	FieldSubMerchantID:          {},
	FieldMPF1:                   {},
	FieldMPF2:                   {},
	FieldMPF3:                   {},
	FieldMPF4:                   {},
	FieldMPF5:                   {},
	"pp_AuthCode":               {},
	"pp_DiscountedAmount":       {},
	"pp_PaymentResponseCode":    {},
	"pp_PaymentResponseMessage": {},
	"pp_ResponseCode":           {},
	"pp_ResponseMessage":        {},
	"pp_RetreivalReferenceNo":   {}, // JazzCash's own spelling
	"pp_RetrievalReferenceNo":   {},
	"pp_SettlementDate":         {},
	"pp_SettlementExpiry":       {},
	"pp_Status":                 {},
	"pp_SubMerchantId":          {},
}

// responseCapture passes a response body through unchanged while keeping its
// first maxDiagnosticBodyBytes and counting everything that was read.
type responseCapture struct {
	source io.Reader
	kept   []byte
	total  int64
	ended  bool
}

func (c *responseCapture) Read(p []byte) (int, error) {
	n, err := c.source.Read(p)
	keep := min(n, maxDiagnosticBodyBytes-len(c.kept))
	c.kept = append(c.kept, p[:keep]...)
	c.total += int64(n)
	if err == io.EOF {
		c.ended = true
	}
	return n, err
}

// responseDiagnostics records the response body as the caller decodes it, so a
// failure can be described without changing how the response is parsed.
type responseDiagnostics struct {
	operation    string
	resp         *http.Response
	cancel       context.CancelFunc
	capture      responseCapture
	drainTimeout time.Duration
}

// newResponseDiagnostics takes the request's cancel func so that logFailure can
// stop waiting for a stalled body.
func newResponseDiagnostics(operation string, resp *http.Response, cancel context.CancelFunc) *responseDiagnostics {
	return &responseDiagnostics{
		operation:    operation,
		resp:         resp,
		cancel:       cancel,
		capture:      responseCapture{source: resp.Body},
		drainTimeout: diagnosticDrainTimeout,
	}
}

// body returns the reader the caller must decode from.
func (d *responseDiagnostics) body() io.Reader {
	return &d.capture
}

// logFailure reads what is left of the body, within size and time limits, and
// writes one metadata line. It may cancel the request, so it must only be used
// when the caller is about to return an error.
func (d *responseDiagnostics) logFailure() {
	d.drain()
	d.write()
}

// logAccepted describes a response the caller is going to accept. It uses only
// what was already read: it never blocks on the body or cancels the request.
func (d *responseDiagnostics) logAccepted() {
	d.write()
}

func (d *responseDiagnostics) drain() {
	remaining := maxDiagnosticBodyBytes - d.capture.total
	if d.capture.ended || remaining < 0 {
		return
	}
	// If Stop loses the race with the timer, cancel only ends a request that has
	// already failed and that the caller cancels on return anyway.
	timer := time.AfterFunc(d.drainTimeout, d.cancel)
	defer timer.Stop()
	_, _ = io.Copy(io.Discard, io.LimitReader(&d.capture, remaining+1))
}

func (d *responseDiagnostics) write() {
	log.Print(describeResponse(d.operation, d.resp.StatusCode, d.resp.Header.Get("Content-Type"), &d.capture))
}

// describeResponse builds the diagnostic line. The length counts every byte
// read; a "+" after it means the end of the body was not seen.
func describeResponse(operation string, status int, contentType string, capture *responseCapture) string {
	body := capture.kept
	length := strconv.FormatInt(capture.total, 10)
	if !capture.ended {
		length += "+"
	}

	fields, secureHash, responseCode, paymentResponseCode := "n/a", "n/a", "n/a", "n/a"
	format := detectBodyFormat(body)
	if format == "json" {
		// Like the caller, decode the first JSON value and ignore trailing data.
		var value any
		if err := json.NewDecoder(bytes.NewReader(body)).Decode(&value); err != nil {
			fields = "unparseable"
			if capture.total > int64(len(body)) {
				// The caller may have parsed it; only the kept part is cut off.
				fields = "capture-truncated"
			}
		} else if object, ok := value.(map[string]any); ok {
			fields = describeFields(object)
			secureHash = describeSecureHash(object)
			responseCode = fieldType(object, "pp_ResponseCode")
			paymentResponseCode = fieldType(object, "pp_PaymentResponseCode")
		} else {
			fields = "none(top-level " + jsonType(value) + ")"
		}
	}

	return fmt.Sprintf(
		"[jazzcash] response diagnostic: operation=%s status=%d content_type=%s body_length=%s body_format=%s json_fields=%s secure_hash=%s response_code_type=%s payment_response_code_type=%s",
		operation, status, describeContentType(contentType), length, format, fields, secureHash, responseCode, paymentResponseCode,
	)
}

// describeContentType keeps only the media type, since header parameters are
// free-form text.
func describeContentType(contentType string) string {
	if contentType == "" {
		return "absent"
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil || len(mediaType) > 100 {
		return "invalid"
	}
	return strconv.Quote(mediaType)
}

func detectBodyFormat(body []byte) string {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(body, utf8BOM))
	if len(trimmed) == 0 {
		return "empty"
	}
	if trimmed[0] == '{' || trimmed[0] == '[' || json.Valid(trimmed) {
		return "json"
	}
	if strings.HasPrefix(http.DetectContentType(trimmed), "text/html") {
		return "html"
	}
	if trimmed[0] == '<' {
		return "xml"
	}
	return "other"
}

// describeFields lists known fields by name, then unknown ones by type only.
func describeFields(object map[string]any) string {
	var known, unknown []string
	for name, value := range object {
		if _, ok := knownResponseFields[name]; ok {
			known = append(known, name+":"+jsonType(value))
		} else {
			unknown = append(unknown, unknownFieldLabel+":"+jsonType(value))
		}
	}
	sort.Strings(known)
	sort.Strings(unknown)

	parts := append(known, unknown...)
	if omitted := len(parts) - maxDiagnosticFields; omitted > 0 {
		parts = append(parts[:maxDiagnosticFields], fmt.Sprintf("<%d more>", omitted))
	}
	return "[" + strings.Join(parts, " ") + "]"
}

// describeSecureHash treats a whitespace-only hash as empty, as Inquiry does.
func describeSecureHash(object map[string]any) string {
	value, exists := object[FieldSecureHash]
	if !exists {
		return "absent"
	}
	if value == nil {
		return "null"
	}
	hash, ok := value.(string)
	if !ok {
		return "non-string"
	}
	if strings.TrimSpace(hash) == "" {
		return "empty"
	}
	return "non-empty-string"
}

func fieldType(object map[string]any, name string) string {
	value, exists := object[name]
	if !exists {
		return "absent"
	}
	return jsonType(value)
}

func jsonType(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "boolean"
	case []any:
		return "array"
	default:
		return "object"
	}
}
