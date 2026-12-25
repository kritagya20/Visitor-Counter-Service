package store

import (
	"context"
	"fmt"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// noon is a moment far from midnight in India.
var noon = time.Date(2030, 1, 1, 6, 30, 0, 0, time.UTC)

// fromOffice returns a visitor who shares one address with everybody else from the office.
func fromOffice(name string) visits.Visitor {
	return visits.Visitor{Hash: []byte(name), NetworkHash: []byte("office"), Country: "IN", Device: "mobile", Referrer: "direct"}
}

// officeVisit records a visit from the office and checks the totals that come back.
func (db clockDB) officeVisit(t *testing.T, site visits.Site, name string, views, uniques int64) {
	t.Helper()
	got, err := db.api.RecordVisit(t.Context(), site, fromOffice(name))
	if want := (Totals{views, uniques, 30, 60}); err != nil || got != want {
		t.Errorf("visit of %s returned %+v, %v, want %+v", name, got, err, want)
	}
}

// useUp stores a limit of the office as if this much of it was used already.
func (db clockDB) useUp(t *testing.T, limitType string, used int, ends time.Time) {
	t.Helper()
	if _, err := db.owner.pool.Exec(t.Context(), `INSERT INTO traffic_limits VALUES ('office', $1, $2, $3)`, limitType, used, ends); err != nil {
		t.Fatalf("use up %s: %v", limitType, err)
	}
}

func TestCapsHoldTogether(t *testing.T) {
	addresses := map[string]func(int) string{
		"one IPv4 address": func(int) string { return "203.0.113.7" },
		"one IPv6 block":   func(i int) string { return fmt.Sprintf("2001:db8:1:2::%x", i+1) },
	}
	for name, address := range addresses {
		t.Run(name, func(t *testing.T) {
			db := openClockDB(t)
			db.setClock(t, noon)
			site := db.addSite(t)
			pools := []*Store{db.api, db.openMore(t), db.openMore(t), db.openMore(t)}
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := range 600 {
				visitor := visits.NewVisitor([]byte("key"), site.ID, netip.MustParseAddr(address(i)), fmt.Sprint("browser ", i))
				visitor.Country, visitor.Device, visitor.Referrer = "IN", "mobile", "direct"
				wg.Go(func() {
					<-start
					ctx, cancel := context.WithTimeout(t.Context(), visitTimeout)
					defer cancel()
					if _, err := pools[i%len(pools)].RecordVisit(ctx, site, visitor); err != nil {
						t.Errorf("visit %d: %v", i, err)
					}
				})
			}
			close(start)
			wg.Wait()
			db.wantCounts(t, site, 500, 20)
			// The refused names leave nothing behind.
			if left := db.owner.count(t, `SELECT count(*) FROM visitor_windows`); left != 20 {
				t.Errorf("%d windows, want 20", left)
			}
		})
	}
}

func TestDailyViewsEndAtMidnightInIndia(t *testing.T) {
	db := openClockDB(t)
	site, other := db.addSite(t), db.addSite(t)
	midnight := time.Date(2029, 12, 31, 18, 30, 0, 0, time.UTC) // 00:00 on 1 January in India
	db.setClock(t, midnight.Add(-10*time.Minute))
	db.officeVisit(t, site, "ann", 1, 1)
	if _, err := db.owner.pool.Exec(t.Context(), `UPDATE traffic_limits SET used = 499 WHERE limit_type = 'views_day'`); err != nil {
		t.Fatal(err)
	}
	db.officeVisit(t, site, "ann", 2, 1)

	db.setClock(t, midnight.Add(-time.Microsecond))
	db.officeVisit(t, site, "bob", 2, 1)
	db.wantUsed(t, "views_day", "office", 500, midnight)
	if windows := db.owner.count(t, `SELECT count(*) FROM visitor_windows`); windows != 1 {
		t.Errorf("%d windows, want none for the refused visit", windows)
	}
	db.wantCounts(t, site, 2, 1)
	if _, err := db.api.RecordVisit(t.Context(), other, named(other, "ann")); err != nil {
		t.Fatal(err)
	}
	db.wantCounts(t, other, 1, 1)

	// Only the views start again. The window and the 20 new visitors go on.
	db.setClock(t, midnight)
	db.officeVisit(t, site, "ann", 3, 1)
	db.wantUsed(t, "views_day", "office", 1, midnight.Add(24*time.Hour))
	db.wantUsed(t, "uniques_window", "office", 1, midnight.Add(50*time.Minute))
}

// A visit can start before midnight, wait, and then find the next day's row.
func TestViewCountsOnTheDayItUsed(t *testing.T) {
	db := openClockDB(t)
	site := db.addSite(t)
	midnight := time.Date(2029, 12, 31, 18, 30, 0, 0, time.UTC)
	db.setClock(t, midnight.Add(-time.Second))
	db.useUp(t, "views_day", 7, midnight.Add(24*time.Hour))
	db.officeVisit(t, site, "ann", 1, 1)
	if views := db.owner.count(t, `SELECT total_views FROM daily_totals WHERE day = '2030-01-01'`); views != 1 {
		t.Errorf("%d views on the new day, want 1", views)
	}
	db.wantCounts(t, site, 1, 1)
}

func TestNewVisitorsAreCapped(t *testing.T) {
	db := openClockDB(t)
	site := db.addSite(t)
	ends := noon.Add(time.Hour)
	// The first 20 arrive two minutes apart. The period belongs to the first of them.
	for i := range int64(20) {
		db.setClock(t, noon.Add(time.Duration(i)*2*time.Minute))
		db.officeVisit(t, site, fmt.Sprint("visitor ", i), i+1, i+1)
	}
	db.officeVisit(t, site, "late", 21, 20)
	db.wantUsed(t, "uniques_window", "office", 20, ends)
	db.setClock(t, ends.Add(-time.Microsecond))
	db.officeVisit(t, site, "late", 22, 20)
	db.officeVisit(t, site, "visitor 19", 23, 20)
	db.wantUsed(t, "uniques_window", "office", 20, ends)
	if windows := db.owner.count(t, `SELECT count(*) FROM visitor_windows WHERE visitor_hash = 'late'`); windows != 0 {
		t.Error("a visitor who was not counted has a window")
	}
	if got := db.visit(t, site, "elsewhere"); got.UniqueVisitors != 21 {
		t.Errorf("a visitor from another address: %+v, want 21 unique visitors", got)
	}

	// The refused visitor counts as soon as the period ends.
	db.setClock(t, ends)
	db.officeVisit(t, site, "late", 25, 22)
	db.wantUsed(t, "uniques_window", "office", 1, ends.Add(time.Hour))
	db.wantCounts(t, site, 25, 22)
}

func TestVisitsOverTheCapNeedOneConnectionEach(t *testing.T) {
	db := openClockDB(t)
	db.setClock(t, noon)
	site := db.addSite(t)
	db.useUp(t, "views_day", 500, noon.Add(time.Hour))
	ctx, cancel := context.WithTimeout(t.Context(), visitTimeout)
	defer cancel()
	var wg sync.WaitGroup
	for range 10 * maxConns {
		wg.Go(func() {
			if got, err := db.api.RecordVisit(ctx, site, fromOffice("ann")); err != nil || got != (Totals{0, 0, 30, 60}) {
				t.Errorf("visit over the cap = %+v, %v", got, err)
			}
		})
	}
	wg.Wait()
	db.wantCounts(t, site, 0, 0)
}

// All rows expire between two bursts, so in each burst the clean-up meets visits that need the same rows.
func TestVisitsNeverDeadlock(t *testing.T) {
	db := openClockDB(t)
	sites := []visits.Site{db.addSite(t), db.addSite(t)}
	pools := []*Store{db.api, db.openMore(t), db.openMore(t), db.openMore(t)}
	const bursts = 10
	for burst := 0; burst < bursts && !t.Failed(); burst++ {
		ctx, cancel := context.WithTimeout(t.Context(), visitTimeout)
		defer cancel()
		db.setClock(t, noon.Add(time.Duration(burst)*25*time.Hour))
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range 200 {
			// Each of the 40 addresses has one visitor, who comes to each site two or three times.
			site, address := sites[i%2], fmt.Sprint("visitor ", i/2%40)
			wg.Go(func() {
				<-start
				if _, err := pools[i%len(pools)].RecordVisit(ctx, site, named(site, address)); err != nil {
					t.Errorf("visit %d: %v", i, err)
				}
			})
		}
		close(start)
		wg.Wait()
	}
	for _, site := range sites {
		db.wantCounts(t, site, 100*bursts, 40*bursts)
	}
}

func TestExpiredLimitsAreRemovedInBatches(t *testing.T) {
	db := openClockDB(t)
	db.setClock(t, noon)
	site := db.addSite(t)
	if _, err := db.owner.pool.Exec(t.Context(), `
		INSERT INTO traffic_limits SELECT convert_to('old ' || i, 'UTF8'), 'reads_minute', 1, $1::timestamptz - make_interval(mins => 1, secs => i)
		FROM generate_series(0, 249) i`, noon); err != nil { // the last one ended exactly a minute ago
		t.Fatal(err)
	}
	if _, err := db.owner.pool.Exec(t.Context(), `INSERT INTO traffic_limits VALUES ('open', 'reads_minute', 1, $1)`, noon.Add(time.Microsecond)); err != nil {
		t.Fatal(err)
	}
	db.useUp(t, "views_day", 500, noon.Add(time.Hour))
	db.officeVisit(t, site, "ann", 0, 0) // over the cap, so it cleans up nothing
	for _, want := range []int{250, 150, 50, 0} {
		if left := db.owner.count(t, `SELECT count(*) FROM traffic_limits WHERE expires_at <= $1`, noon); left != want {
			t.Errorf("%d expired limits left, want %d", left, want)
		}
		db.visit(t, site, "bob")
	}
	if open := db.owner.count(t, `SELECT count(*) FROM traffic_limits WHERE address_hash = 'open'`); open != 1 {
		t.Error("a limit was removed before its end")
	}
}
