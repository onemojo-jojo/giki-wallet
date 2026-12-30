package middleware

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/logging"
)

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	previous, flags, output := slog.Default(), log.Flags(), log.Writer()
	var buf bytes.Buffer
	logging.Setup(&buf)
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetFlags(flags)
		log.SetOutput(output)
	})
	return &buf
}

func TestRequestLogs(t *testing.T) {
	logs := captureLogs(t)
	r := chi.NewRouter()
	r.Use(RequestID, Logger, ErrorHandler)
	r.Get("/payment/status/{ref}", func(w http.ResponseWriter, r *http.Request) {
		HandleError(w, commonerrors.Wrap(commonerrors.ErrDatabase, errors.New("for ali@giki.edu.pk")), GetRequestID(r.Context()))
	})
	r.Get("/full", func(w http.ResponseWriter, r *http.Request) {
		HandleError(w, commonerrors.ErrConflict, GetRequestID(r.Context()))
	})
	r.Get("/panic", func(http.ResponseWriter, *http.Request) { panic("for ali@giki.edu.pk") })
	r.Get("/ready", func(http.ResponseWriter, *http.Request) {})

	send := func(path, id string) (string, []map[string]any) {
		t.Helper()
		logs.Reset()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Request-ID", id)
		req.Header.Set("Authorization", "Bearer private-value")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		for _, private := range []string{"ali@", "private-value", "T20260102030405", "192.0.2.1"} {
			if strings.Contains(logs.String(), private) {
				t.Errorf("%s: log contains %q: %s", path, private, logs)
			}
		}
		var lines []map[string]any
		for _, text := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
			var line map[string]any
			if text != "" {
				if err := json.Unmarshal([]byte(text), &line); err != nil {
					t.Fatalf("%v: %s", err, text)
				}
				lines = append(lines, line)
			}
		}
		return rec.Header().Get("X-Request-ID"), lines
	}

	const nginxID = "0123456789abcdef0123456789abcdef"
	id, lines := send("/payment/status/T20260102030405ABCD?token=private-value", nginxID)
	if id != nginxID || len(lines) != 2 {
		t.Fatalf("id %q, lines %v", id, lines)
	}
	if lines[0]["code"] != "DATABASE_ERROR" || lines[0]["level"] != "ERROR" || lines[0]["request_id"] != nginxID {
		t.Errorf("error line: %v", lines[0])
	}
	if l := lines[1]; l["route"] != "/payment/status/{ref}" || l["status"] != float64(500) || l["level"] != "ERROR" || l["request_id"] != nginxID {
		t.Errorf("request line: %v", l)
	}

	id, lines = send("/full", "ali@giki.edu.pk")
	if !logging.ValidRequestID(id) || len(lines) != 2 || lines[0]["level"] != "INFO" || lines[1]["level"] != "INFO" {
		t.Errorf("refusal: id %q, %v", id, lines)
	}

	if _, lines = send("/panic", nginxID); len(lines) != 2 || lines[0]["level"] != "ERROR" || lines[0]["request_id"] != nginxID ||
		!strings.Contains(lines[0]["msg"].(string), "logger_test.go") {
		t.Errorf("panic: %v", lines)
	}
	if _, lines = send("/nowhere/T20260102030405", nginxID); len(lines) != 1 || lines[0]["route"] != "unmatched" {
		t.Errorf("unknown path: %v", lines)
	}
	if _, lines = send("/ready", nginxID); len(lines) != 0 {
		t.Errorf("health checks fill the log: %v", lines)
	}
}

func TestBackgroundFaultsAreErrors(t *testing.T) {
	logs := captureLogs(t)
	LogAppError(commonerrors.Wrap(commonerrors.ErrNotFound, errors.New("no debit")), "payment-integrity")
	var line map[string]any
	if err := json.Unmarshal(logs.Bytes(), &line); err != nil {
		t.Fatal(err)
	}
	if line["level"] != "ERROR" || line["source"] != "payment-integrity" || line["error"] != "no debit" {
		t.Errorf("got %v", line)
	}
}
