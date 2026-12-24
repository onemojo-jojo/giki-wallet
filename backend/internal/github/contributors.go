// Package github serves public repository data for the About page.
package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sync"
	"time"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
)

const (
	contributorsURL = "https://api.github.com/repos/onemojo-jojo/giki-wallet/contributors?per_page=100"

	requestTimeout  = 10 * time.Second
	maxResponseSize = 1 << 20
	refreshInterval = 6 * time.Hour
	retryInterval   = 5 * time.Minute
)

// ErrContributorsUnavailable is returned when GitHub fails and nothing is cached yet.
var ErrContributorsUnavailable = commonerrors.New("GITHUB_UNAVAILABLE", http.StatusBadGateway,
	"GitHub contributors are unavailable right now. Please try again later.")

// Contributor holds the public fields shown on the About page.
type Contributor struct {
	Login         string `json:"login"`
	AvatarURL     string `json:"avatar_url"`
	Contributions int    `json:"contributions"`
	HTMLURL       string `json:"html_url"`
}

// ContributorCache shares one contributor list between all visitors. GitHub allows
// 60 anonymous requests per hour per IP, and campus users share one NAT IP.
type ContributorCache struct {
	httpClient *http.Client
	now        func() time.Time

	mu           sync.Mutex
	contributors []Contributor // nil until the first successful fetch
	nextFetch    time.Time
	fetching     chan struct{} // closed when the current fetch ends; nil when idle
}

// NewContributorCache uses a default client when httpClient is nil.
func NewContributorCache(httpClient *http.Client) *ContributorCache {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: requestTimeout}
	}
	return &ContributorCache{httpClient: httpClient, now: time.Now}
}

// Get returns the cached list. An outdated list is returned immediately while one
// background fetch replaces it. Only callers with nothing cached wait for GitHub.
func (c *ContributorCache) Get(ctx context.Context) ([]Contributor, error) {
	c.mu.Lock()
	if c.fetching == nil && !c.now().Before(c.nextFetch) {
		c.fetching = make(chan struct{})
		// Not tied to ctx: one visitor leaving must not cancel the fetch for the others.
		go c.refresh(c.fetching)
	}
	contributors, fetching := c.contributors, c.fetching
	c.mu.Unlock()

	if contributors == nil && fetching != nil {
		select {
		case <-fetching:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		c.mu.Lock()
		contributors = c.contributors
		c.mu.Unlock()
	}

	if contributors == nil {
		return nil, ErrContributorsUnavailable
	}
	return contributors, nil
}

func (c *ContributorCache) refresh(done chan struct{}) {
	contributors, err := c.fetch()

	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		// Keep the last good list, and do not retry on every visit.
		log.Printf("WARNING: could not refresh GitHub contributors: %v", err)
		c.nextFetch = c.now().Add(retryInterval)
	} else {
		c.contributors = contributors
		c.nextFetch = c.now().Add(refreshInterval)
	}
	c.fetching = nil
	close(done)
}

func (c *ContributorCache) fetch() ([]Contributor, error) {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, contributorsURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "giki-wallet")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	// GitHub sends 204 for a repository without commits.
	if resp.StatusCode == http.StatusNoContent {
		return []Contributor{}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub returned HTTP %d", resp.StatusCode)
	}

	var contributors []Contributor
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseSize)).Decode(&contributors); err != nil {
		return nil, fmt.Errorf("decode contributors: %w", err)
	}
	if contributors == nil {
		return nil, fmt.Errorf("GitHub returned no contributor list")
	}
	return contributors, nil
}
