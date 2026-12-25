package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const aliceJSON = `[{"login":"alice","avatar_url":"https://avatars.githubusercontent.com/u/1","contributions":7,"html_url":"https://github.com/alice","id":1}]`

var alice = Contributor{
	Login:         "alice",
	AvatarURL:     "https://avatars.githubusercontent.com/u/1",
	Contributions: 7,
	HTMLURL:       "https://github.com/alice",
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// fakeGitHub answers with a status and body that tests can change, and counts requests.
type fakeGitHub struct {
	mu     sync.Mutex
	status int
	body   string
	err    error
	hits   atomic.Int32
	last   *http.Request
}

func (g *fakeGitHub) set(status int, body string, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.status, g.body, g.err = status, body, err
}

func (g *fakeGitHub) RoundTrip(req *http.Request) (*http.Response, error) {
	g.hits.Add(1)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.last = req
	if g.err != nil {
		return nil, g.err
	}
	return &http.Response{StatusCode: g.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(g.body)), Request: req}, nil
}

type fakeClock struct{ nanos atomic.Int64 }

func (c *fakeClock) now() time.Time          { return time.Unix(0, c.nanos.Load()) }
func (c *fakeClock) advance(d time.Duration) { c.nanos.Add(int64(d)) }

func newTestCache(transport http.RoundTripper) (*ContributorCache, *fakeClock) {
	clock := &fakeClock{}
	clock.nanos.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	cache := NewContributorCache(&http.Client{Transport: transport})
	cache.now = clock.now
	return cache, clock
}

func waitUntilIdle(t *testing.T, c *ContributorCache) {
	t.Helper()
	require.Eventually(t, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.fetching == nil
	}, 5*time.Second, time.Millisecond)
}

func TestFetchesOnceUntilRefreshInterval(t *testing.T) {
	gh := &fakeGitHub{status: http.StatusOK, body: aliceJSON}
	cache, clock := newTestCache(gh)

	for range 5 {
		got, err := cache.Get(context.Background())
		require.NoError(t, err)
		require.Equal(t, []Contributor{alice}, got)
	}
	clock.advance(refreshInterval - time.Second)
	_, err := cache.Get(context.Background())
	require.NoError(t, err)
	require.EqualValues(t, 1, gh.hits.Load())

	require.Equal(t, http.MethodGet, gh.last.Method)
	require.Equal(t, contributorsURL, gh.last.URL.String())
	require.NotEmpty(t, gh.last.Header.Get("User-Agent"), "GitHub rejects requests without one")
	require.Empty(t, gh.last.Header.Get("Authorization"))
}

func TestConcurrentFirstVisitorsShareOneRequest(t *testing.T) {
	release := make(chan struct{})
	gh := &fakeGitHub{status: http.StatusOK, body: aliceJSON}
	cache, _ := newTestCache(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		<-release
		return gh.RoundTrip(req)
	}))

	var wg sync.WaitGroup
	var served atomic.Int32
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got, err := cache.Get(context.Background()); err == nil && len(got) == 1 {
				served.Add(1)
			}
		}()
	}
	close(release)
	wg.Wait()

	require.EqualValues(t, 50, served.Load())
	require.EqualValues(t, 1, gh.hits.Load())
}

func TestOutdatedListIsServedWhileRefreshing(t *testing.T) {
	gh := &fakeGitHub{status: http.StatusOK, body: aliceJSON}
	release := make(chan struct{})
	var block atomic.Bool
	cache, clock := newTestCache(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if block.Load() {
			<-release
		}
		return gh.RoundTrip(req)
	}))
	_, err := cache.Get(context.Background())
	require.NoError(t, err)

	gh.set(http.StatusOK, `[]`, nil)
	block.Store(true)
	clock.advance(refreshInterval)
	for range 3 {
		// Returns although GitHub has not answered.
		got, err := cache.Get(context.Background())
		require.NoError(t, err)
		require.Equal(t, []Contributor{alice}, got)
	}

	close(release)
	waitUntilIdle(t, cache)
	got, err := cache.Get(context.Background())
	require.NoError(t, err)
	require.Empty(t, got)
	require.EqualValues(t, 2, gh.hits.Load())
}

func TestFailedRefreshKeepsLastGoodList(t *testing.T) {
	failures := map[string]struct {
		status int
		body   string
		err    error
	}{
		"rate limited":  {http.StatusForbidden, `{"message":"rate limit"}`, nil},
		"server error":  {http.StatusBadGateway, ``, nil},
		"not JSON":      {http.StatusOK, `<!doctype html>`, nil},
		"null":          {http.StatusOK, `null`, nil},
		"network error": {0, ``, errors.New("connection refused")},
	}
	for name, failure := range failures {
		t.Run(name, func(t *testing.T) {
			gh := &fakeGitHub{status: http.StatusOK, body: aliceJSON}
			cache, clock := newTestCache(gh)
			_, err := cache.Get(context.Background())
			require.NoError(t, err)

			gh.set(failure.status, failure.body, failure.err)
			clock.advance(refreshInterval)
			for range 5 {
				got, err := cache.Get(context.Background())
				require.NoError(t, err)
				require.Equal(t, []Contributor{alice}, got)
				waitUntilIdle(t, cache)
			}
			require.EqualValues(t, 2, gh.hits.Load(), "must not retry on every visit")

			clock.advance(retryInterval)
			_, err = cache.Get(context.Background())
			require.NoError(t, err)
			waitUntilIdle(t, cache)
			require.EqualValues(t, 3, gh.hits.Load())
		})
	}
}

func TestFailureWithNothingCachedRecovers(t *testing.T) {
	gh := &fakeGitHub{status: http.StatusForbidden}
	cache, clock := newTestCache(gh)

	for range 4 {
		_, err := cache.Get(context.Background())
		require.ErrorIs(t, err, ErrContributorsUnavailable)
	}
	require.EqualValues(t, 1, gh.hits.Load())

	gh.set(http.StatusOK, aliceJSON, nil)
	clock.advance(retryInterval)
	got, err := cache.Get(context.Background())
	require.NoError(t, err)
	require.Equal(t, []Contributor{alice}, got)
}

func TestVisitorLeavingDoesNotCancelTheFetch(t *testing.T) {
	release := make(chan struct{})
	gh := &fakeGitHub{status: http.StatusOK, body: aliceJSON}
	cache, _ := newTestCache(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		<-release
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		return gh.RoundTrip(req)
	}))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := cache.Get(ctx)
	require.ErrorIs(t, err, context.Canceled)

	close(release)
	got, err := cache.Get(context.Background())
	require.NoError(t, err)
	require.Equal(t, []Contributor{alice}, got)
	require.EqualValues(t, 1, gh.hits.Load())
}

func TestEmptyRepositoryIsAnEmptyList(t *testing.T) {
	cache, _ := newTestCache(&fakeGitHub{status: http.StatusNoContent})
	got, err := cache.Get(context.Background())
	require.NoError(t, err)
	require.NotNil(t, got, "must encode as [] and not null")
	require.Empty(t, got)
}
