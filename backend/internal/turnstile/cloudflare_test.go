package turnstile

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func testVerifier(t *testing.T, transport http.RoundTripper) *CloudflareVerifier {
	t.Helper()
	return NewCloudflareVerifier(Config{
		Secret: "test-secret",
		AllowedHostnames: map[string]struct{}{
			"localhost":                {},
			"giktransport.giki.edu.pk": {},
		},
		HTTPClient: &http.Client{Transport: transport},
	})
}

func jsonResponse(status int, body any) *http.Response {
	payload, _ := json.Marshal(body)
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(string(payload))),
	}
}

func TestVerifyValidToken(t *testing.T) {
	v := testVerifier(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, http.MethodPost, req.Method)
		require.Equal(t, siteverifyURL, req.URL.String())
		body, _ := io.ReadAll(req.Body)
		require.Contains(t, string(body), "secret=test-secret")
		require.Contains(t, string(body), "response=good-token")
		return jsonResponse(http.StatusOK, siteverifyResponse{
			Success:  true,
			Action:   LoginAction,
			Hostname: "localhost",
		}), nil
	}))

	err := v.Verify(context.Background(), "good-token", "203.0.113.10", LoginAction)
	require.NoError(t, err)
}

func TestVerifyMissingSecret(t *testing.T) {
	v := NewCloudflareVerifier(Config{
		Secret: "",
		AllowedHostnames: map[string]struct{}{
			"localhost": {},
		},
		HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			t.Fatal("siteverify should not be called when secret is not configured")
			return nil, nil
		})},
	})
	err := v.Verify(context.Background(), "token", "", LoginAction)
	require.Error(t, err)
	var appErr *commonerrors.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, commonerrors.ErrInternal.Code, appErr.Code)
	require.Empty(t, appErr.Details)
}

func TestVerifyMissingToken(t *testing.T) {
	v := testVerifier(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		t.Fatal("siteverify should not be called for missing token")
		return nil, nil
	}))
	err := v.Verify(context.Background(), "", "1.2.3.4", LoginAction)
	require.ErrorIs(t, err, ErrCaptchaRequired)
}

func TestVerifyInvalidToken(t *testing.T) {
	v := testVerifier(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return jsonResponse(http.StatusOK, siteverifyResponse{
			Success:    false,
			ErrorCodes: []string{"invalid-input-response"},
		}), nil
	}))
	err := v.Verify(context.Background(), "bad-token", "", LoginAction)
	require.ErrorIs(t, err, ErrCaptchaInvalid)
}

func TestVerifyInvalidSecretIsExternalServiceError(t *testing.T) {
	v := testVerifier(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return jsonResponse(http.StatusOK, siteverifyResponse{
			Success:    false,
			ErrorCodes: []string{"invalid-input-secret"},
		}), nil
	}))
	err := v.Verify(context.Background(), "token", "", LoginAction)
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrCaptchaInvalid)
	var appErr *commonerrors.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, commonerrors.ErrExternalService.Code, appErr.Code)
}

func TestVerifyExpiredOrReusedToken(t *testing.T) {
	v := testVerifier(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return jsonResponse(http.StatusOK, siteverifyResponse{
			Success:    false,
			ErrorCodes: []string{"timeout-or-duplicate"},
		}), nil
	}))
	err := v.Verify(context.Background(), "reused-token", "", LoginAction)
	require.ErrorIs(t, err, ErrCaptchaInvalid)
}

func TestVerifyWrongAction(t *testing.T) {
	v := testVerifier(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return jsonResponse(http.StatusOK, siteverifyResponse{
			Success:  true,
			Action:   "signup",
			Hostname: "localhost",
		}), nil
	}))
	err := v.Verify(context.Background(), "token", "", LoginAction)
	require.ErrorIs(t, err, ErrCaptchaFailed)
}

func TestVerifyRejectsLoginActionForBookingVerifier(t *testing.T) {
	v := NewCloudflareVerifier(Config{
		Secret: "test-secret",
		AllowedHostnames: map[string]struct{}{
			"localhost": {},
		},
		HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return jsonResponse(http.StatusOK, siteverifyResponse{
				Success:  true,
				Action:   LoginAction,
				Hostname: "localhost",
			}), nil
		})},
	})
	err := v.Verify(context.Background(), "token", "", ConfirmBookingAction)
	require.ErrorIs(t, err, ErrCaptchaFailed)
}

func TestVerifyRejectsEmptyHostnameAllowlist(t *testing.T) {
	v := NewCloudflareVerifier(Config{
		Secret: "test-secret",
		HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			t.Fatal("siteverify should not be called when hostname allowlist is empty")
			return nil, nil
		})},
	})
	err := v.Verify(context.Background(), "token", "", LoginAction)
	require.Error(t, err)
	var appErr *commonerrors.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, commonerrors.ErrInternal.Code, appErr.Code)
}

func TestVerifyUnapprovedHostname(t *testing.T) {
	v := testVerifier(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return jsonResponse(http.StatusOK, siteverifyResponse{
			Success:  true,
			Action:   LoginAction,
			Hostname: "evil.example",
		}), nil
	}))
	err := v.Verify(context.Background(), "token", "", LoginAction)
	require.ErrorIs(t, err, ErrCaptchaFailed)
}

func TestVerifySiteverifyNon2xx(t *testing.T) {
	v := testVerifier(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusBadGateway,
			Body:       io.NopCloser(strings.NewReader("upstream error")),
		}, nil
	}))
	err := v.Verify(context.Background(), "token", "", LoginAction)
	require.Error(t, err)
	var appErr *commonerrors.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, commonerrors.ErrExternalService.Code, appErr.Code)
}

func TestVerifyTimeout(t *testing.T) {
	v := testVerifier(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, &timeoutNetError{}
	}))
	err := v.Verify(context.Background(), "token", "", LoginAction)
	require.Error(t, err)
	var appErr *commonerrors.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, commonerrors.ErrTimeout.Code, appErr.Code)
}

func TestVerifyMalformedJSON(t *testing.T) {
	v := testVerifier(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("{not-json")),
		}, nil
	}))
	err := v.Verify(context.Background(), "token", "", LoginAction)
	require.Error(t, err)
	var appErr *commonerrors.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, commonerrors.ErrExternalService.Code, appErr.Code)
}

type timeoutNetError struct{}

func (timeoutNetError) Error() string   { return "timeout" }
func (timeoutNetError) Timeout() bool   { return true }
func (timeoutNetError) Temporary() bool { return true }

func TestVerifyNetworkFailure(t *testing.T) {
	v := testVerifier(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, context.DeadlineExceeded
	}))
	err := v.Verify(context.Background(), "token", "", LoginAction)
	require.Error(t, err)
}

func TestParseHostnames(t *testing.T) {
	set := ParseHostnames(" localhost, giktransport.giki.edu.pk, ,127.0.0.1 ")
	require.Len(t, set, 3)
	_, ok := set["localhost"]
	require.True(t, ok)
}

func TestNewCloudflareVerifierDefaultTimeout(t *testing.T) {
	v := NewCloudflareVerifier(Config{Secret: "s"})
	require.NotNil(t, v.httpClient)
	require.Equal(t, 10*time.Second, v.httpClient.Timeout)
}
