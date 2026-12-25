package visits

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestValidSiteID(t *testing.T) {
	for id, want := range map[string]bool{
		"portfolio": true, "my-site-2": true, strings.Repeat("a", 63): true,
		"": false, "-a": false, "Portfolio": false, "a b": false, "a/b": false, "a\n": false, strings.Repeat("a", 64): false,
	} {
		if got := ValidSiteID(id); got != want {
			t.Errorf("ValidSiteID(%q) = %v, want %v", id, got, want)
		}
	}
}

func TestSettingsCheck(t *testing.T) {
	tests := []struct {
		refresh, window int
		ok              bool
	}{
		{0, 60, true}, {15, 15, true}, {300, 1440, true},
		{14, 60, false}, {301, 60, false}, {-1, 60, false},
		{30, 14, false}, {30, 1441, false}, {30, 0, false},
	}
	for _, tt := range tests {
		err := Settings{RefreshSeconds: tt.refresh, WindowMinutes: tt.window}.Check()
		if (err == nil) != tt.ok {
			t.Errorf("refresh %d, window %d: error = %v, want ok = %v", tt.refresh, tt.window, err, tt.ok)
		}
	}
}

func TestParseOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://Example.com/":  "https://example.com",
		"https://example.com":   "https://example.com",
		"http://localhost:5173": "http://localhost:5173",
	} {
		if got, err := ParseOrigin(in); err != nil || got != want {
			t.Errorf("ParseOrigin(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"", "example.com", "http://example.com", "https://", "https://*.example.com", "https://example.com/page",
		"https://example.com?a=1", "https://example.com#a", "https://user@example.com", "ftp://example.com",
	} {
		if got, err := ParseOrigin(in); err == nil {
			t.Errorf("ParseOrigin(%q) accepted as %q", in, got)
		}
	}
}

// A browser leaves out the default port and writes the host in ASCII. An origin saved in any
// other form never matches, so the site would silently count nothing.
func TestParseOriginGivesWhatBrowsersSend(t *testing.T) {
	for in, browser := range map[string]string{
		"https://example.com:8443":    "https://example.com:8443",
		"https://example.com:443":     "https://example.com",
		"https://example.com:":        "https://example.com",
		"http://localhost:80":         "http://localhost",
		"https://b\u00fccher.example": "https://xn--bcher-kva.example",
	} {
		// Refusing the input is fine too, because the operator then sees the problem.
		if got, err := ParseOrigin(in); err == nil && got != browser {
			t.Errorf("ParseOrigin(%q) = %q, but a browser sends %q", in, got, browser)
		}
	}
}

func TestParseOriginNormalizesPort(t *testing.T) {
	for in, want := range map[string]string{
		"https://example.com:443":    "https://example.com",
		"https://example.com:0443":   "https://example.com",
		"https://example.com:":       "https://example.com",
		"https://example.com:80":     "https://example.com:80",
		"https://example.com:08443":  "https://example.com:8443",
		"https://example.com:65535":  "https://example.com:65535",
		"http://localhost:80":        "http://localhost",
		"http://localhost:443":       "http://localhost:443",
		"https://xn--bcher-kva.com/": "https://xn--bcher-kva.com",
		"https://my_site.a-b.dev":    "https://my_site.a-b.dev",
	} {
		if got, err := ParseOrigin(in); err != nil || got != want {
			t.Errorf("ParseOrigin(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
}

func TestParseOriginRefusesHostsBrowsersRewrite(t *testing.T) {
	for _, in := range []string{
		"https://b\u00fccher.example", "https://b%C3%BCcher.example",
		"https://\u0130.example", // lower case turns this letter into a plain i, which is another site
		"https://203.0.113.7", "https://0x7f.1", "https://2130706433", "https://[2001:db8::1]", "https://[::1]:8443",
		"https://example.com.", "https://.example.com", "https://a..example", "https://a,b.example",
		"https://example.com:0", "https://example.com:65536", "https://example.com:99999999999999999999",
	} {
		if got, err := ParseOrigin(in); err == nil {
			t.Errorf("ParseOrigin(%q) accepted as %q", in, got)
		}
	}
}

func TestSiteCache(t *testing.T) {
	now := time.Now()
	loads := 0
	sites := []Site{{ID: "one"}}
	var loadErr error
	cache := NewSiteCache(func(context.Context) ([]Site, error) { loads++; return sites, loadErr })
	cache.now = func() time.Time { return now }

	find := func(id string, want error) {
		t.Helper()
		if _, err := cache.Find(t.Context(), id); !errors.Is(err, want) {
			t.Errorf("Find(%q) error = %v, want %v", id, err, want)
		}
	}

	find("one", nil)
	find("two", ErrUnknownSite)
	if loads != 1 {
		t.Errorf("loads = %d, want 1: unknown sites must not cause queries", loads)
	}

	sites = []Site{{ID: "two"}}
	now = now.Add(siteCacheLife - time.Second)
	find("one", nil)
	now = now.Add(time.Second)
	find("two", nil)
	find("one", ErrUnknownSite)

	loadErr = errors.New("database down")
	now = now.Add(siteCacheLife)
	find("two", loadErr)
	loadErr = nil
	find("two", nil)
}

// Requests share one query, but a request that waits for it must still end at its own time limit.
func TestSiteCacheWaitEndsWithRequest(t *testing.T) {
	loading, finish := make(chan struct{}), make(chan struct{})
	loads := 0
	cache := NewSiteCache(func(context.Context) ([]Site, error) {
		loads++
		close(loading)
		<-finish
		return []Site{{ID: "one"}}, nil
	})
	first := make(chan error, 1)
	go func() {
		_, err := cache.Find(t.Context(), "one")
		first <- err
	}()
	<-loading

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	second := make(chan error, 1)
	go func() {
		_, err := cache.Find(ctx, "one")
		second <- err
	}()
	select {
	case err := <-second:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("waiting request got %v, want %v", err, context.Canceled)
		}
	case <-time.After(2 * time.Second):
		t.Error("the request kept waiting after its time was up")
	}

	close(finish)
	if err := <-first; err != nil || loads != 1 {
		t.Errorf("first request got %v after %d loads, want no error after 1", err, loads)
	}
}

func TestStartingCountsCheck(t *testing.T) {
	tests := map[string]struct {
		counts StartingCounts
		ok     bool
	}{
		"none":                {StartingCounts{0, 0}, true},
		"largest":             {StartingCounts{1_000_000_000, 1_000_000_000}, true},
		"views only":          {StartingCounts{1, 0}, true},
		"negative views":      {StartingCounts{-1, 0}, false},
		"negative uniques":    {StartingCounts{1, -1}, false},
		"too many views":      {StartingCounts{1_000_000_001, 0}, false},
		"too many of both":    {StartingCounts{1_000_000_001, 1_000_000_001}, false},
		"uniques above views": {StartingCounts{1, 2}, false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if err := tt.counts.Check(); (err == nil) != tt.ok {
				t.Errorf("error = %v, want accepted = %v", err, tt.ok)
			}
		})
	}
}
