// Package logging writes the backend's logs as JSON lines and masks personal data,
// credentials and payment references in every line.
package logging

import (
	"context"
	"fmt"
	"io"
	"log"
	"log/slog"
	"regexp"
	"strings"
)

// Setup sends slog and the standard log package to w. Call it before anything logs.
func Setup(w io.Writer) {
	slog.SetDefault(slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{ReplaceAttr: mask})))
	log.SetFlags(0)
	log.SetOutput(printfLines{})
}

func mask(_ []string, a slog.Attr) slog.Attr {
	switch a.Value.Kind() {
	case slog.KindString:
		a.Value = slog.StringValue(Redact(a.Value.String()))
	case slog.KindAny:
		if _, ok := a.Value.Any().(slog.Level); !ok {
			a.Value = slog.StringValue(Redact(fmt.Sprint(a.Value.Any())))
		}
	}
	return a
}

var (
	requestIDField = regexp.MustCompile(`requestID=([^,\s]+),? ?`)
	webRequestID   = regexp.MustCompile(`^[0-9a-fA-F-]{32,36}$`)
	errorLine      = regexp.MustCompile(`^(UNKNOWN )?ERROR\b|^PANIC|^(?i:critical|required|unable to|listen)\b`)
	warningLine    = regexp.MustCompile(`(?i)^(warning|timeout)\b|\bfailed\b|\berror\b`)
)

// ValidRequestID says whether a caller's request ID can be used as it is: nginx sends 32
// hex digits, and the backend creates UUIDs.
func ValidRequestID(id string) bool { return webRequestID.MatchString(id) }

// Source names what a line belongs to: a web request, or a background task that passes
// its own name in the request ID's place.
func Source(id string) slog.Attr {
	if ValidRequestID(id) {
		return slog.String("request_id", id)
	}
	return slog.String("source", id)
}

// printfLines turns a line of the standard log package into a slog record.
type printfLines struct{}

func (printfLines) Write(p []byte) (int, error) {
	line := strings.TrimSpace(string(p))
	level := slog.LevelInfo
	if errorLine.MatchString(line) {
		level = slog.LevelError
	} else if warningLine.MatchString(line) {
		level = slog.LevelWarn
	}
	var attrs []slog.Attr
	if m := requestIDField.FindStringSubmatch(line); m != nil {
		attrs = append(attrs, Source(m[1]))
		line = strings.Replace(line, m[0], "", 1)
	}
	slog.LogAttrs(context.Background(), level, line, attrs...)
	return len(p), nil
}

var redactions = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile(`://[^/\s@]+@`), "://[hidden]@"},
	{regexp.MustCompile(`eyJ[\w-]+\.[\w-]+(\.[\w-]*)?`), "[token]"},
	{regexp.MustCompile(`(?i)\bbearer\s+[^\s"',]+`), "Bearer [token]"},
	{regexp.MustCompile(`([\w/])\?[\w.%-]+=[^\s"'<>]*`), "$1?[query]"},
	{regexp.MustCompile(`(?i)([\w-]*(?:password|passwd|secret|token|hash|mpin|cnic|cookie|authorization|api_?key)["\\]*(?:=|:\\?")\s*)[^\s"\\,&}]+`), "$1[hidden]"},
	{regexp.MustCompile(`[\w.+%-]+@[\w-]+(\.[\w-]+)+`), "[email]"},
	{regexp.MustCompile(`\b\d{5}-\d{7}-\d\b`), "[cnic]"},
	// The last digits are enough to find the payment in the admin panel.
	{regexp.MustCompile(`\bT\d{10,}(\w{4})\b`), "T..$1"},
}

// Phone numbers, CNICs and bank references. UUIDs are matched first, so that one that
// happens to end in digits stays whole.
var longNumbers = regexp.MustCompile(`[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}|\+?\b\d{4}[- ]\d{7}\b|\+?\b\d{10,}\b`)

// Redact masks what a log must not contain.
func Redact(s string) string {
	for _, r := range redactions {
		s = r.pattern.ReplaceAllString(s, r.replacement)
	}
	return longNumbers.ReplaceAllStringFunc(s, func(match string) string {
		if len(match) == 36 && strings.Count(match, "-") == 4 {
			return match
		}
		return "[number]"
	})
}
