package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/stretchr/testify/require"
)

type stubRefreshService struct {
	tokens *TokenPairs
	err    error
}

func (s stubRefreshService) RefreshToken(context.Context, string) (*TokenPairs, error) {
	return s.tokens, s.err
}

func refreshWith(t *testing.T, svc refreshTokenService) (int, []*http.Cookie) {
	t.Helper()

	h := NewHandler(&Service{}, nil, "/api/auth/refresh", nil)
	h.refreshSvc = svc

	req := httptest.NewRequest(http.MethodPost, "/auth/refresh", nil)
	req.AddCookie(&http.Cookie{Name: refreshTokenCookieName, Value: "current-token"})
	rec := httptest.NewRecorder()

	h.RefreshToken(rec, req)

	return rec.Code, rec.Result().Cookies()
}

func TestRefreshTokenClearsCookieWhenTokenIsRejected(t *testing.T) {
	for _, rejected := range []error{ErrInvalidRefreshToken, ErrRefreshTokenExpired} {
		t.Run(rejected.Error(), func(t *testing.T) {
			status, cookies := refreshWith(t, stubRefreshService{err: rejected})

			require.Equal(t, http.StatusUnauthorized, status)
			require.Len(t, cookies, 1)
			require.Equal(t, refreshTokenCookieName, cookies[0].Name)
			require.Equal(t, "/api/auth/refresh", cookies[0].Path)
			require.Empty(t, cookies[0].Value)
			require.Negative(t, cookies[0].MaxAge)
		})
	}
}

func TestRefreshTokenKeepsCookieOnServerFailure(t *testing.T) {
	cause := errors.New("connection refused")
	failures := map[string]error{
		"database":          commonerrors.Wrap(commonerrors.ErrDatabase, cause),
		"transaction begin": commonerrors.Wrap(commonerrors.ErrTransactionBegin, cause),
		"internal":          commonerrors.ErrInternal,
		"unknown":           cause,
	}

	for name, failure := range failures {
		t.Run(name, func(t *testing.T) {
			status, cookies := refreshWith(t, stubRefreshService{err: failure})

			require.Equal(t, http.StatusInternalServerError, status)
			require.Empty(t, cookies)
		})
	}
}

// The rotation may have been saved even though the commit reported an error. Sending the old
// token again would then look like reuse and sign the user out on every device.
func TestRefreshTokenClearsCookieWhenCommitFails(t *testing.T) {
	status, cookies := refreshWith(t, stubRefreshService{
		err: commonerrors.Wrap(commonerrors.ErrTransactionCommit, errors.New("connection reset")),
	})

	require.Equal(t, http.StatusInternalServerError, status)
	require.Len(t, cookies, 1)
	require.Equal(t, refreshTokenCookieName, cookies[0].Name)
	require.Equal(t, "/api/auth/refresh", cookies[0].Path)
	require.Empty(t, cookies[0].Value)
	require.Negative(t, cookies[0].MaxAge)
}

func TestRefreshTokenSetsRotatedCookieOnSuccess(t *testing.T) {
	status, cookies := refreshWith(t, stubRefreshService{
		tokens: &TokenPairs{AccessToken: "new-access", RefreshToken: "new-refresh", ExpiresAt: 1},
	})

	require.Equal(t, http.StatusOK, status)
	require.Len(t, cookies, 1)
	require.Equal(t, "new-refresh", cookies[0].Value)
	require.Equal(t, refreshTokenMaxAge, cookies[0].MaxAge)
}
