package visits

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Site is a website whose owner is verified.
type Site struct {
	ID            string
	Origin        string
	WindowMinutes int
	Paused        bool // keeps its totals but counts no visits
}

// Settings are the choices an owner makes for a site.
type Settings struct {
	RefreshSeconds  int
	WindowMinutes   int
	AnalyticsPublic bool
}

// DefaultSettings apply to a new site unless the owner chooses others.
var DefaultSettings = Settings{RefreshSeconds: 30, WindowMinutes: 60}

// SettingsChange holds new values for some of a site's settings. Nil keeps the old value.
type SettingsChange struct {
	RefreshSeconds  *int
	WindowMinutes   *int
	AnalyticsPublic *bool
}

// ErrUnknownSite means no verified site has the given ID.
var ErrUnknownSite = errors.New("unknown site")

var siteIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// ValidSiteID reports whether an ID has the right form.
func ValidSiteID(id string) bool {
	return siteIDPattern.MatchString(id)
}

// Check refuses settings outside the allowed ranges.
func (s Settings) Check() error {
	if s.RefreshSeconds != 0 && (s.RefreshSeconds < 15 || s.RefreshSeconds > 300) {
		return fmt.Errorf("refresh interval must be 0 (off) or 15 to 300 seconds, got %d", s.RefreshSeconds)
	}
	if s.WindowMinutes < 15 || s.WindowMinutes > 1440 {
		return fmt.Errorf("counting window must be 15 to 1440 minutes, got %d", s.WindowMinutes)
	}
	return nil
}

// maxStartingCount is the largest number a site can start from.
const maxStartingCount = 1_000_000_000

// StartingCounts are added to what the service counted for a site.
type StartingCounts struct {
	Views   int64
	Uniques int64
}

// Check refuses numbers that no real site could have.
func (c StartingCounts) Check() error {
	if c.Views < 0 || c.Views > maxStartingCount {
		return fmt.Errorf("starting views must be 0 to %d, got %d", maxStartingCount, c.Views)
	}
	if c.Uniques < 0 || c.Uniques > c.Views {
		return fmt.Errorf("starting unique visitors must be 0 to %d, the starting views, got %d", c.Views, c.Uniques)
	}
	return nil
}

// domainPattern allows only names that browsers send unchanged, apart from upper case. The last part
// starts with a letter, which leaves out IP addresses, because browsers rewrite some of them.
var domainPattern = regexp.MustCompile(`^([A-Za-z0-9_-]+\.)*[A-Za-z][A-Za-z0-9-]*$`)

// ParseOrigin returns an origin the way browsers send it, and refuses anything more than scheme and host.
func ParseOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("origin %q: %w", raw, err)
	}
	if u.Scheme != "https" && (u.Scheme != "http" || u.Hostname() != "localhost") {
		return "", fmt.Errorf("origin %q must start with https://, or be http://localhost", raw)
	}
	if u.Hostname() == "" || strings.Contains(u.Host, "*") || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("origin %q must be only scheme and host, like https://example.com", raw)
	}
	if !domainPattern.MatchString(u.Hostname()) {
		return "", fmt.Errorf("origin %q must use a domain name in plain ASCII letters (the xn-- form of an international name), "+
			"not an IP address, and without a dot at the end", raw)
	}

	origin := strings.ToLower(u.Scheme + "://" + u.Hostname())
	if u.Port() == "" {
		return origin, nil
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 {
		return "", fmt.Errorf("origin %q must have a port from 1 to 65535, or none", raw)
	}
	// Browsers leave out the usual port, so an origin saved with it would never match.
	if (u.Scheme == "https" && port == 443) || (u.Scheme == "http" && port == 80) {
		return origin, nil
	}
	return fmt.Sprintf("%s:%d", origin, port), nil
}

// siteCacheLife is how long a change to a site can take to be noticed.
const siteCacheLife = time.Minute

// SiteCache remembers the verified sites, so unknown IDs are refused without a query.
type SiteCache struct {
	load func(context.Context) ([]Site, error)
	now  func() time.Time

	busy    chan struct{} // holds one value while a request uses the fields below
	sites   map[string]Site
	expires time.Time
}

// NewSiteCache returns an empty cache that fills itself with load.
func NewSiteCache(load func(context.Context) ([]Site, error)) *SiteCache {
	return &SiteCache{load: load, now: time.Now, busy: make(chan struct{}, 1)}
}

// Find returns a verified site, or ErrUnknownSite.
func (c *SiteCache) Find(ctx context.Context, id string) (Site, error) {
	// Taking turns while loading means one query, however many requests are waiting. Waiting for a
	// mutex would ignore the request's time limit.
	select {
	case c.busy <- struct{}{}:
		defer func() { <-c.busy }()
	case <-ctx.Done():
		return Site{}, fmt.Errorf("wait for sites: %w", ctx.Err())
	}

	if !c.now().Before(c.expires) {
		sites, err := c.load(ctx)
		if err != nil {
			return Site{}, fmt.Errorf("load sites: %w", err)
		}
		c.sites = make(map[string]Site, len(sites))
		for _, site := range sites {
			c.sites[site.ID] = site
		}
		c.expires = c.now().Add(siteCacheLife)
	}

	site, ok := c.sites[id]
	if !ok {
		return Site{}, ErrUnknownSite
	}
	return site, nil
}
