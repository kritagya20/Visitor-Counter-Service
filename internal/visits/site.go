package visits

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Site is a website that accepts visits.
type Site struct {
	ID            string
	Origin        string
	WindowMinutes int
}

// Settings are the choices an owner makes for a site.
type Settings struct {
	RefreshSeconds  int
	WindowMinutes   int
	AnalyticsPublic bool
}

// ErrUnknownSite means no active site has the given ID.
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
	return strings.ToLower(u.Scheme + "://" + u.Host), nil
}

// siteCacheLife is how long a change to a site can take to be noticed.
const siteCacheLife = time.Minute

// SiteCache remembers the active sites, so unknown IDs are refused without a query.
type SiteCache struct {
	load func(context.Context) ([]Site, error)
	now  func() time.Time

	mu      sync.Mutex
	sites   map[string]Site
	expires time.Time
}

// NewSiteCache returns an empty cache that fills itself with load.
func NewSiteCache(load func(context.Context) ([]Site, error)) *SiteCache {
	return &SiteCache{load: load, now: time.Now}
}

// Find returns an active site, or ErrUnknownSite.
func (c *SiteCache) Find(ctx context.Context, id string) (Site, error) {
	// Holding the lock while loading means one query, however many requests are waiting.
	c.mu.Lock()
	defer c.mu.Unlock()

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
