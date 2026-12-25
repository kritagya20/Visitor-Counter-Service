package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// read asks for a site's totals from a new address each time. Unlike send, it can be used in goroutines.
func (s *service) read(t *testing.T, site testSite) answer {
	t.Helper()
	return s.readFrom(t, site, newAddress())
}

func (s *service) readFrom(t *testing.T, site testSite, ip string) answer {
	t.Helper()
	return s.post(t, site, ip, "", func(r *http.Request) {
		r.Method, r.URL.Path = "GET", "/v1/sites/"+site.id+"/summary"
	})
}

// decode reads totals without stopping the test, and reports whether that worked.
func (a answer) decode(t *testing.T) (got totalsResponse, ok bool) {
	t.Helper()
	if err := json.Unmarshal([]byte(a.body), &got); err != nil || a.status != http.StatusOK {
		t.Errorf("answer = %d %s, want totals", a.status, a.body)
		return got, false
	}
	return got, true
}

func (s *service) setStart(t *testing.T, site testSite, views, uniques int64) {
	t.Helper()
	if _, err := s.owner.Exec(t.Context(), `UPDATE sites SET starting_views = $2, starting_uniques = $3 WHERE site_id = $1`, site.id, views, uniques); err != nil {
		t.Errorf("set starting counts: %v", err)
	}
}

// visitAndRead sends 100 different visitors while four readers keep reading, and passes on every answer.
func (s *service) visitAndRead(t *testing.T, site testSite, visited func(totalsResponse), reader func() (read func(totalsResponse))) {
	t.Helper()
	var visitors, readers sync.WaitGroup
	done := make(chan struct{})
	for range 4 {
		check := reader()
		readers.Go(func() {
			for n, last := 0, false; n < 25 || !last; n++ {
				select {
				case <-done:
					last = true // read once more after the final visit
				default:
				}
				if got, ok := s.read(t, site).decode(t); ok {
					check(got)
				}
			}
		})
	}
	for i := range 100 {
		visitors.Go(func() {
			if got, ok := s.post(t, site, fmt.Sprint("203.0.113.", i), "Firefox", nil).decode(t); ok {
				visited(got)
			}
		})
	}
	visitors.Wait()
	close(done)
	readers.Wait()
}

func TestReadsDuringVisitsCountNothing(t *testing.T) {
	s, sites := startService(t, 1)
	s.setStart(t, sites[0], 1000, 200)
	s.visitAndRead(t, sites[0], func(totalsResponse) {}, func() func(totalsResponse) {
		last := totalsResponse{TotalViews: 1000, UniqueVisitors: 200}
		return func(got totalsResponse) {
			if got.TotalViews < last.TotalViews || got.UniqueVisitors < last.UniqueVisitors || got.TotalViews > 1100 {
				t.Errorf("totals went from %+v to %+v", last, got)
			}
			last = got
		}
	})
	if got, want := s.read(t, sites[0]).totals(t), (totalsResponse{sites[0].id, 1100, 300, 45, 90}); got != want {
		t.Errorf("summary = %+v, want %+v", got, want)
	}
	s.wantCounts(t, sites[0], 100, 100)
}

// Each visitor is new, so views minus visitors comes only from the starting counts, and shows a mixed-up pair.
func TestStartingCountsChangeWhileVisitsArrive(t *testing.T) {
	s, sites := startService(t, 1)
	starts := [][2]int64{{0, 0}, {1000, 200}, {5000, 5}, {1_000_000_000, 0}}
	check := func(got totalsResponse) {
		for _, start := range starts {
			views, uniques := got.TotalViews-start[0], got.UniqueVisitors-start[1]
			if views == uniques && views >= 0 && views <= 100 {
				return
			}
		}
		t.Errorf("%d views and %d visitors fit no starting counts", got.TotalViews, got.UniqueVisitors)
	}
	stop := make(chan struct{})
	var operator sync.WaitGroup
	changes := 0
	operator.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				s.setStart(t, sites[0], starts[changes%4][0], starts[changes%4][1])
				changes++
			}
		}
	})
	s.visitAndRead(t, sites[0], check, func() func(totalsResponse) { return check })
	close(stop)
	operator.Wait()
	if changes < len(starts) {
		t.Errorf("only %d changes were made during the visits", changes)
	}
	s.wantCounts(t, sites[0], 100, 100)
}

func TestSummaryWhileVisitHoldsSite(t *testing.T) {
	s, sites := startService(t, 1)
	s.post(t, sites[0], "203.0.113.7", "Firefox", nil).totals(t)
	// The reader's last minute is over, so a visit's clean-up may delete its row.
	reader := visits.NetworkHash(s.hashKey, "", netip.MustParseAddr("203.0.113.9"))
	if _, err := s.owner.Exec(t.Context(), `INSERT INTO traffic_limits VALUES ($1, 'reads_minute', 60, now() - interval '1 day')`, reader); err != nil {
		t.Fatal(err)
	}
	tx, err := s.owner.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	// The same change that a visit makes, not yet committed.
	if _, err := tx.Exec(t.Context(), `UPDATE sites SET total_views = total_views + 1 WHERE site_id = $1`, sites[0].id); err != nil {
		t.Fatal(err)
	}
	// A second visit waits for the site.
	var visit sync.WaitGroup
	visit.Go(func() { s.post(t, sites[0], "203.0.113.8", "Firefox", nil).decode(t) })
	waitFor(t, "a visit waits for the site", func() bool {
		var waiting int
		err := tx.QueryRow(t.Context(), `SELECT count(*) FROM pg_stat_activity WHERE pg_backend_pid() = ANY(pg_blocking_pids(pid))`).Scan(&waiting)
		return err == nil && waiting == 1
	})
	began := time.Now()
	if got := s.readFrom(t, sites[0], "203.0.113.9").totals(t); got.TotalViews != 1 {
		t.Errorf("summary = %+v, want only the finished visit", got)
	}
	if took := time.Since(began); took > time.Second {
		t.Errorf("the summary waited %v for a visit", took)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	visit.Wait()
	s.wantCounts(t, sites[0], 2, 2)
}

func TestStateChangesWhileSiteIsCached(t *testing.T) {
	s, sites := startService(t, 3)
	for _, site := range sites {
		s.setStart(t, site, 1000, 200)
		s.post(t, site, "203.0.113.7", "Firefox", nil).totals(t)
	}
	// The running copy still has all three listed as active.
	s.setState(t, sites[0], "paused")
	s.setState(t, sites[1], "pending")
	if _, err := s.owner.Exec(t.Context(), `DELETE FROM sites WHERE site_id = $1`, sites[2].id); err != nil {
		t.Fatal(err)
	}
	frozen := totalsResponse{sites[0].id, 1001, 201, 45, 90}
	for range 2 {
		if got := s.post(t, sites[0], "203.0.113.8", "Firefox", nil).totals(t); got != frozen {
			t.Errorf("visit to the paused site = %+v, want %+v", got, frozen)
		}
		if got := s.read(t, sites[0]).totals(t); got != frozen {
			t.Errorf("summary of the paused site = %+v, want %+v", got, frozen)
		}
		for _, site := range sites[1:] {
			visit := s.post(t, site, "203.0.113.8", "Firefox", nil)
			if visit.status != 404 || strings.TrimSpace(visit.body) != `{"error":"unknown_site"}` {
				t.Errorf("site %s: visit = %d %s, want 404", site.id, visit.status, visit.body)
			}
			if got := s.read(t, site); got.status != 404 {
				t.Errorf("site %s: summary = %d %s, want 404", site.id, got.status, got.body)
			}
		}
	}
	s.wantCounts(t, sites[0], 1, 1)
	s.wantCounts(t, sites[1], 1, 1)
}

func TestSummaryFailsWhileDatabaseIsStuck(t *testing.T) {
	s, sites := startService(t, 1)
	s.read(t, sites[0]).totals(t)
	warm := *s // has the list of sites in memory
	s.start(t)
	tx, err := s.owner.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `LOCK TABLE sites IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for name, tt := range map[string]struct {
		copy    *service
		allowed string // nobody, while the site's origin is not known
	}{"totals stuck": {&warm, sites[0].origin}, "site list stuck": {s, ""}} {
		wg.Go(func() {
			began := time.Now()
			got := tt.copy.read(t, sites[0])
			if took := time.Since(began); took < 3*time.Second || took > 8*time.Second {
				t.Errorf("%s: answer took %v, want about 5 seconds", name, took)
			}
			if got.status != 500 || strings.TrimSpace(got.body) != `{"error":"internal"}` {
				t.Errorf("%s: answer = %d %s, want 500 without details", name, got.status, got.body)
			}
			if cache, origin := got.header.Get("Cache-Control"), got.header.Get("Access-Control-Allow-Origin"); cache != "no-store" || origin != tt.allowed {
				t.Errorf("%s: Cache-Control = %q, allowed origin = %q", name, cache, origin)
			}
		})
	}
	wg.Wait()
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, copy := range []*service{&warm, s} {
		if got := copy.read(t, sites[0]).totals(t); got.TotalViews != 0 {
			t.Errorf("after the fault: %+v, want no views", got)
		}
	}
}

func TestLargestNumbersStayExact(t *testing.T) {
	s, sites := startService(t, 1)
	const largestStart = 1_000_000_000
	const counted = 3_000_000_000 // more than 32 bits hold
	if _, err := s.owner.Exec(t.Context(), `UPDATE sites SET total_views = $2, unique_visitors = $2 WHERE site_id = $1`, sites[0].id, int64(counted)); err != nil {
		t.Fatal(err)
	}
	s.setStart(t, sites[0], largestStart, largestStart)
	want := totalsResponse{sites[0].id, counted + largestStart + 1, counted + largestStart + 1, 45, 90}
	if got := s.post(t, sites[0], "203.0.113.7", "Firefox", nil); got.totals(t) != want {
		t.Errorf("visit = %s, want %+v", got.body, want)
	}
	if got := s.read(t, sites[0]); got.totals(t) != want {
		t.Errorf("summary = %s, want %+v", got.body, want)
	}
}
