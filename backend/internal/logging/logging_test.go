package logging

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"strings"
	"testing"
)

const requestID = "7f3a1b2c-1111-4222-8333-123456789012"

func capture(t *testing.T, write func()) map[string]any {
	t.Helper()
	previous, flags, output := slog.Default(), log.Flags(), log.Writer()
	var buf bytes.Buffer
	Setup(&buf)
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetFlags(flags)
		log.SetOutput(output)
	})
	write()
	if n := strings.Count(buf.String(), "\n"); n != 1 {
		t.Fatalf("want one line, got %d: %s", n, buf.String())
	}
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatalf("not JSON: %v: %s", err, buf.String())
	}
	return line
}

func TestRedact(t *testing.T) {
	for in, want := range map[string]string{
		"upgrade for ali.khan+1@giki.edu.pk: timeout":                          "upgrade for [email]: timeout",
		`Get "https://x.pk/verify?token=abc&u=1": EOF`:                         `Get "https://x.pk/verify?[query]": EOF`,
		"postgres://giki:pa55@db:5432/giki":                                    "postgres://[hidden]@db:5432/giki",
		"Authorization: Bearer abc.def":                                        "Authorization: Bearer [token]",
		"jwt eyJhbGciOi.eyJzdWIi.c2ln expired":                                 "jwt [token] expired",
		"password=hunter2 next":                                                "password=[hidden] next",
		`{"pp_SecureHash":"ABCD12","pp_Password":"x1","code":"000"}`:           `{"pp_SecureHash":"[hidden]","pp_Password":"[hidden]","code":"000"}`,
		"phone 03001234567, +923001234567, 0300-1234567, cnic 35202-1234567-1": "phone [number], [number], [number], cnic [cnic]",
		"cnic 3520212345671 rrn 123456789012":                                  "cnic [number] rrn [number]",
		"polling-T20260102030405":                                              "polling-T..0405",
		"credit failed for T20260102030405: timeout":                           "credit failed for T..0405: timeout",
	} {
		if got := Redact(in); got != want {
			t.Errorf("Redact(%q)\n got %q\nwant %q", in, got, want)
		}
	}
	for _, s := range []string{
		"failed to get graph token: context deadline exceeded",
		"trip " + requestID + " not found",
		"/transport/trips/{id}?",
		"ERROR: duplicate key value violates unique constraint \"uq_users_email\" (SQLSTATE 23505)",
	} {
		if got := Redact(s); got != s {
			t.Errorf("Redact changed %q to %q", s, got)
		}
	}
}

func TestStandardLogLines(t *testing.T) {
	tests := []struct{ in, level, key, id, msg string }{
		{"ERROR: requestID=" + requestID + ", code=X", "ERROR", "request_id", requestID, "ERROR: code=X"},
		{"UNKNOWN ERROR: requestID=payment-integrity, error=x", "ERROR", "source", "payment-integrity", "UNKNOWN ERROR: error=x"},
		{"PANIC RECOVERED: requestID=" + requestID + ", path=/a\nstack\nlines", "ERROR", "request_id", requestID, "PANIC RECOVERED: path=/a\nstack\nlines"},
		{"JOB METRICS: refresh failed: timeout", "WARN", "", "", "JOB METRICS: refresh failed: timeout"},
		{"Server starting on port 8080\n", "INFO", "", "", "Server starting on port 8080"},
	}
	for _, tt := range tests {
		line := capture(t, func() { log.Print(tt.in) })
		if line["level"] != tt.level || line["msg"] != tt.msg || (tt.key != "" && line[tt.key] != tt.id) {
			t.Errorf("%q became %v", tt.in, line)
		}
	}
}

func TestEveryAttributeIsMasked(t *testing.T) {
	line := capture(t, func() {
		slog.Error("for a@b.pk", "text", "a@b.pk", "error", errors.New("a@b.pk"), "list", []string{"a@b.pk"},
			slog.Group("group", "inner", "a@b.pk"), "status", 500)
	})
	out, _ := json.Marshal(line)
	if strings.Contains(string(out), "a@b.pk") {
		t.Errorf("leaked: %s", out)
	}
	if line["status"] != float64(500) || line["level"] != "ERROR" {
		t.Errorf("changed other fields: %s", out)
	}
}

func TestValidRequestID(t *testing.T) {
	for id, want := range map[string]bool{
		requestID: true, "0123456789abcdef0123456789abcdef": true,
		"": false, "short": false, "a@b.pk": false, requestID + "\n{}": false, strings.Repeat("a", 5000): false,
	} {
		if ValidRequestID(id) != want {
			t.Errorf("ValidRequestID(%.40q) != %v", id, want)
		}
	}
}
