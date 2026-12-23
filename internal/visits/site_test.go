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
