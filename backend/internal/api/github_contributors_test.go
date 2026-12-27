package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hash-walker/giki-wallet/internal/github"
	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// serve sends requests through the real routes, with GitHub replaced by the given answer.
func serve(t *testing.T, githubStatus int, githubBody string, req *http.Request) (*httptest.ResponseRecorder, []*http.Request) {
	t.Helper()
	var sent []*http.Request
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		sent = append(sent, r)
		return &http.Response{StatusCode: githubStatus, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(githubBody)), Request: r}, nil
	})}
	srv := NewServer(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, github.NewHandler(github.NewContributorCache(client)))
	srv.MountRoutes()

	rec := httptest.NewRecorder()
	srv.Router.ServeHTTP(rec, req)
	return rec, sent
}

func TestGitHubContributorsRouteIsPublicAndForwardsNothing(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/github/contributors?page=9&token=secret", nil)
	req.Header.Set("Cookie", "refresh_token=secret")
	req.Header.Set("Authorization", "Bearer secret")

	rec, sent := serve(t, http.StatusOK, `[{"login":"alice","avatar_url":"a","contributions":7,"html_url":"h","id":1}]`, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
	require.Contains(t, rec.Body.String(),
		`"data":[{"login":"alice","avatar_url":"a","contributions":7,"html_url":"h"}]`)

	require.Len(t, sent, 1)
	require.Equal(t, "per_page=100", sent[0].URL.RawQuery)
	require.Empty(t, sent[0].Header.Get("Cookie"))
	require.Empty(t, sent[0].Header.Get("Authorization"))
}

func TestGitHubContributorsRouteReportsGitHubFailure(t *testing.T) {
	rec, _ := serve(t, http.StatusForbidden, `{"message":"rate limit for 203.0.113.1"}`,
		httptest.NewRequest(http.MethodGet, "/github/contributors", nil))

	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.Contains(t, rec.Body.String(), "GITHUB_UNAVAILABLE")
	require.NotContains(t, rec.Body.String(), "203.0.113.1")
}

func TestGitHubContributorsRouteRejectsOtherMethods(t *testing.T) {
	rec, sent := serve(t, http.StatusOK, `[]`, httptest.NewRequest(http.MethodPost, "/github/contributors", nil))
	require.Equal(t, http.StatusMethodNotAllowed, rec.Code)
	require.Empty(t, sent)
}
