package api

import (
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// tally counts answers by status. Goroutines can use it.
type tally struct {
	mu       sync.Mutex
	statuses map[int]int
}

func (c *tally) add(a answer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.statuses == nil {
		c.statuses = map[int]int{}
	}
	c.statuses[a.status]++
}

func (c *tally) want(t *testing.T, what string, allowed, refused int) {
	t.Helper()
	if c.statuses[200] != allowed || c.statuses[429] != refused || len(c.statuses) != 2 {
		t.Errorf("%s: %v answers by status, want %d with 200 and %d with 429", what, c.statuses, allowed, refused)
	}
}

func TestMinuteLimitsAreSharedByInstances(t *testing.T) {
	s, sites := startService(t, 1)
	first := *s
	s.start(t)
	instances := []*service{&first, s}
	var visited, read tally
	var wg sync.WaitGroup
	for i := range 80 {
		instance := instances[i%2]
		wg.Go(func() { read.add(instance.readFrom(t, sites[0], "203.0.113.7")) })
		if i < 40 {
			wg.Go(func() { visited.add(instance.post(t, sites[0], "203.0.113.7", "Firefox", nil)) })
		}
	}
	wg.Wait()
	visited.want(t, "visits", 30, 10)
	read.want(t, "reads", 60, 20)
	s.wantCounts(t, sites[0], 30, 1)

	head := s.post(t, sites[0], "203.0.113.7", "", func(r *http.Request) {
		r.Method, r.URL.Path = "HEAD", "/v1/sites/"+sites[0].id+"/summary"
	})
	if head.status != 429 || head.header.Get("Access-Control-Allow-Origin") != sites[0].origin || head.header.Get("Cache-Control") != "no-store" {
		t.Errorf("HEAD over the limit = %d %v", head.status, head.header)
	}
	refused := s.post(t, sites[0], "203.0.113.7", "Firefox", nil)
	if refused.header.Get("Access-Control-Allow-Origin") != sites[0].origin || strings.TrimSpace(refused.body) != `{"error":"rate_limited"}` {
		t.Errorf("visit over the limit = %s %v", refused.body, refused.header)
	}
	// Another person is not affected.
	if got := s.post(t, sites[0], "203.0.113.8", "Firefox", nil).totals(t); got.TotalViews != 31 {
		t.Errorf("another address got %+v, want view 31", got)
	}
}

func TestMinuteLimitsCoverAllSites(t *testing.T) {
	s, sites := startService(t, 2)
	for i := range 30 {
		s.post(t, sites[i%2], "203.0.113.7", "Firefox", nil).totals(t)
	}
	for i := range 60 {
		s.readFrom(t, sites[i%2], "203.0.113.7").totals(t)
	}
	for _, site := range sites {
		if got := s.post(t, site, "203.0.113.7", "Firefox", nil); got.status != 429 {
			t.Errorf("visit 31 = %d %s, want 429", got.status, got.body)
		}
		if got := s.readFrom(t, site, "203.0.113.7"); got.status != 429 {
			t.Errorf("read 61 = %d %s, want 429", got.status, got.body)
		}
		s.wantCounts(t, site, 15, 1)
	}
}

func TestNewVisitorCapOverHTTP(t *testing.T) {
	for name, address := range map[string]func(int) string{
		"one IPv4 address": func(int) string { return "203.0.113.7" },
		"one IPv6 block":   func(i int) string { return fmt.Sprintf("2001:db8:1:2::%x", i) },
	} {
		t.Run(name, func(t *testing.T) {
			s, sites := startService(t, 2)
			for i := range 21 {
				s.post(t, sites[0], address(i), fmt.Sprint("Firefox ", i), nil).totals(t)
			}
			s.wantCounts(t, sites[0], 21, 20)
			// Each site has its own cap.
			s.post(t, sites[1], address(21), "Firefox 21", nil).totals(t)
			s.wantCounts(t, sites[1], 1, 1)
		})
	}
}

func TestDailyViewCapOverHTTP(t *testing.T) {
	s, sites := startService(t, 1)
	s.post(t, sites[0], "203.0.113.7", "Firefox", nil).totals(t)
	address := visits.NetworkHash(s.hashKey, sites[0].id, netip.MustParseAddr("203.0.113.7"))
	changed, err := s.owner.Exec(t.Context(), `UPDATE traffic_limits SET used = 499 WHERE address_hash = $1 AND limit_type = 'views_day'`, address)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("use up the day: %v, %v", changed, err)
	}
	want := totalsResponse{sites[0].id, 2, 1, 45, 90}
	for visit := range 3 { // the first is number 500
		if got := s.post(t, sites[0], "203.0.113.7", "Firefox", nil).totals(t); got != want {
			t.Errorf("visit %d = %+v, want %+v", 500+visit, got, want)
		}
	}
	s.wantCounts(t, sites[0], 2, 1)
}
