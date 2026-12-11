package turnstile

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
)

const siteverifyURL = "https://challenges.cloudflare.com/turnstile/v0/siteverify"

const maxTokenLength = 2048

// Config holds server-side Turnstile settings.
type Config struct {
	Secret            string
	ExpectedAction    string
	AllowedHostnames  map[string]struct{}
	HTTPClient        *http.Client
	SiteverifyTimeout time.Duration
}

type siteverifyResponse struct {
	Success     bool     `json:"success"`
	Action      string   `json:"action"`
	Hostname    string   `json:"hostname"`
	ErrorCodes  []string `json:"error-codes"`
	ChallengeTS string   `json:"challenge_ts"`
}

// NewCloudflareVerifier builds a production Siteverify client.
func NewCloudflareVerifier(cfg Config) *CloudflareVerifier {
	client := cfg.HTTPClient
	if client == nil {
		timeout := cfg.SiteverifyTimeout
		if timeout <= 0 {
			timeout = 10 * time.Second
		}
		client = &http.Client{Timeout: timeout}
	}

	expectedAction := cfg.ExpectedAction
	if expectedAction == "" {
		expectedAction = LoginAction
	}

	return &CloudflareVerifier{
		secret:           cfg.Secret,
		expectedAction:   expectedAction,
		allowedHostnames: cfg.AllowedHostnames,
		httpClient:       client,
	}
}

// CloudflareVerifier verifies tokens against Cloudflare Siteverify.
type CloudflareVerifier struct {
	secret           string
	expectedAction   string
	allowedHostnames map[string]struct{}
	httpClient       *http.Client
}

func (v *CloudflareVerifier) Verify(ctx context.Context, token string, remoteIP string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return ErrCaptchaRequired
	}
	if len(token) > maxTokenLength {
		return ErrCaptchaInvalid
	}
	if v.secret == "" {
		return commonerrors.ErrInternal
	}

	form := url.Values{
		"secret":   {v.secret},
		"response": {token},
	}
	if remoteIP != "" {
		if parsed := net.ParseIP(remoteIP); parsed != nil {
			form.Set("remoteip", remoteIP)
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, siteverifyURL, strings.NewReader(form.Encode()))
	if err != nil {
		return commonerrors.Wrap(commonerrors.ErrExternalService, fmt.Errorf("turnstile request: %w", err))
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := v.httpClient.Do(req)
	if err != nil {
		return classifyTransportError(err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return commonerrors.Wrap(commonerrors.ErrExternalService, fmt.Errorf("turnstile read body: %w", err))
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return commonerrors.ErrExternalService
	}

	var parsed siteverifyResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return commonerrors.Wrap(commonerrors.ErrExternalService, fmt.Errorf("turnstile decode: %w", err))
	}

	if !parsed.Success {
		return classifySiteverifyFailure(parsed.ErrorCodes)
	}

	if parsed.Action != v.expectedAction {
		return ErrCaptchaFailed
	}

	hostname := strings.TrimSpace(parsed.Hostname)
	if len(v.allowedHostnames) > 0 {
		if hostname == "" {
			return ErrCaptchaFailed
		}
		if _, ok := v.allowedHostnames[hostname]; !ok {
			return ErrCaptchaFailed
		}
	}

	return nil
}

func classifyTransportError(err error) error {
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		return commonerrors.ErrTimeout
	}
	return commonerrors.ErrExternalService
}

func classifySiteverifyFailure(codes []string) error {
	if len(codes) == 0 {
		return ErrCaptchaInvalid
	}
	for _, code := range codes {
		switch code {
		case "timeout-or-duplicate", "invalid-input-response", "invalid-input-secret", "missing-input-response":
			return ErrCaptchaInvalid
		}
	}
	return ErrCaptchaFailed
}

// ParseHostnames splits a comma-separated hostname allowlist into a set.
func ParseHostnames(raw string) map[string]struct{} {
	out := make(map[string]struct{})
	for _, part := range strings.Split(raw, ",") {
		h := strings.TrimSpace(part)
		if h == "" {
			continue
		}
		out[h] = struct{}{}
	}
	return out
}
