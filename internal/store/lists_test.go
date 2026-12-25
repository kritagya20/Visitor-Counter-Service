package store

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// from is a visit by a new visitor with these names for the lists.
func from(site visits.Site, id int, country, device, referrer string) visits.Visitor {
	visitor := named(site, fmt.Sprint(id))
	visitor.Country, visitor.Device, visitor.Referrer = country, device, referrer
	return visitor
}

func (db testDB) record(t *testing.T, site visits.Site, visitor visits.Visitor) {
	t.Helper()
	if _, err := db.api.RecordVisit(t.Context(), site, visitor); err != nil {
		t.Error(err) // goroutines use this too, and may not stop the test
	}
}

// referrers counts the site's stored names, without the fixed ones.
func (db testDB) referrers(t *testing.T, site visits.Site) int {
	t.Helper()
	return db.owner.count(t, `
		SELECT count(*) FROM daily_breakdown
		WHERE site_id = $1 AND dimension = 'referrer' AND name LIKE '%.%'`, site.ID)
}

func (db testDB) viewsOf(t *testing.T, site visits.Site, name string) int {
	t.Helper()
	return db.owner.count(t, `SELECT coalesce(sum(total_views), 0) FROM daily_breakdown WHERE site_id = $1 AND name = $2`, site.ID, name)
}

// A script can send any number of referrers. Without a limit it could fill the database.
func TestOneDayKeepsHundredReferrers(t *testing.T) {
	db := openClockDB(t)
	site := db.addSite(t)
	db.setClock(t, noon)
	visit := func(id int, referrer string) {
		t.Helper()
		db.record(t, site, from(site, id, "IN", "mobile", referrer))
	}
	visit(1000, "direct") // the fixed names take no place
	visit(1001, "unknown")
	for i := range 99 {
		visit(i, fmt.Sprint("site", i, ".example"))
	}
	if got := db.referrers(t, site); got != 99 || db.viewsOf(t, site, "other") != 0 {
		t.Fatalf("%d referrers, want 99 and no other", got)
	}
	visit(99, "site99.example")
	visit(100, "site100.example")
	if got, other := db.referrers(t, site), db.viewsOf(t, site, "other"); got != 100 || other != 1 {
		t.Errorf("%d referrers and %d views of others, want 100 and 1", got, other)
	}
	visit(101, "site0.example")
	visit(102, "direct")
	visit(103, "unknown")
	if known, direct, unknown := db.viewsOf(t, site, "site0.example"), db.viewsOf(t, site, "direct"), db.viewsOf(t, site, "unknown"); known != 2 || direct != 2 || unknown != 2 {
		t.Errorf("known referrer, direct and unknown have %d, %d and %d views, want 2 each", known, direct, unknown)
	}
	db.wantCounts(t, site, 106, 106)

	// Another site and the next day have their own hundred.
	other := site
	other.ID = "another"
	if err := db.owner.AddOwnSite(t.Context(), other.ID, "https://another.example", visits.DefaultSettings); err != nil {
		t.Fatal(err)
	}
	db.record(t, other, from(other, 1, "IN", "mobile", "new.example"))
	db.setClock(t, noon.Add(24*time.Hour))
	visit(104, "new.example")
	if here, there := db.viewsOf(t, site, "new.example"), db.viewsOf(t, other, "new.example"); here != 1 || there != 1 {
		t.Errorf("the new referrer has %d and %d views, want 1 on the next day and 1 on the other site", here, there)
	}
}

// Several copies of the API save new referrers at the same moment. One pool alone would hide most collisions.
func TestHundredReferrersStayExactUnderLoad(t *testing.T) {
	db := openClockDB(t)
	pools := []*Store{db.api, db.openMore(t), db.openMore(t), db.openMore(t)}
	for round := range 5 {
		site := visits.Site{ID: fmt.Sprint("round-", round), Origin: "https://example.com", WindowMinutes: 60}
		if err := db.owner.AddOwnSite(t.Context(), site.ID, site.Origin, visits.DefaultSettings); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for i := range 600 {
			wg.Go(func() {
				visitor := from(site, i, "IN", "mobile", fmt.Sprint("site", i%150, ".example"))
				if _, err := pools[i%len(pools)].RecordVisit(t.Context(), site, visitor); err != nil {
					t.Errorf("visit %d: %v", i, err)
				}
			})
		}
		wg.Wait()
		if got := db.referrers(t, site); got != 100 {
			t.Errorf("round %d: %d referrers, want 100", round, got)
		}
		db.wantCounts(t, site, 600, 600)
	}
}

// The lists must name the same day as the totals, which is the day whose views the visit used.
func TestListsUseTheDayOfTheVisit(t *testing.T) {
	db := openClockDB(t)
	site := db.addSite(t)
	midnight := time.Date(2029, 12, 31, 18, 30, 0, 0, time.UTC) // 00:00 on 1 January in India
	days := func() string {
		t.Helper()
		var got string
		if err := db.owner.pool.QueryRow(t.Context(), `
			SELECT string_agg(DISTINCT day::text, ' ' ORDER BY day::text) FROM daily_breakdown`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	db.setClock(t, midnight.Add(-time.Microsecond))
	db.record(t, site, from(site, 1, "IN", "mobile", "direct"))
	if got := days(); got != "2029-12-31" {
		t.Errorf("just before midnight: days = %s", got)
	}
	db.setClock(t, midnight)
	db.record(t, site, from(site, 2, "IN", "mobile", "direct"))
	if got := days(); got != "2029-12-31 2030-01-01" {
		t.Errorf("at midnight: days = %s", got)
	}
	// This address already used a view of the next day, as if a visit had waited past midnight.
	db.useUp(t, "views_day", 1, midnight.Add(48*time.Hour))
	db.record(t, site, fromOffice("ann"))
	if got := days(); got != "2029-12-31 2030-01-01 2030-01-02" {
		t.Errorf("visit of the next day: days = %s", got)
	}
	db.wantCounts(t, site, 3, 3)
}

// The lists follow views, not visitors, and visits that do not count leave nothing in them.
func TestListsFollowCountedViews(t *testing.T) {
	db := openClockDB(t)
	site := db.addSite(t)
	db.setClock(t, noon)
	for i := range 21 { // the last one is over the cap of new visitors, but its view counts
		db.record(t, site, fromOffice(fmt.Sprint(i)))
	}
	db.wantCounts(t, site, 21, 20)
	if listed := db.viewsOf(t, site, "IN"); listed != 21 {
		t.Errorf("the list has %d views, want 21", listed)
	}
	if _, err := db.owner.pool.Exec(t.Context(), `UPDATE traffic_limits SET used = 500 WHERE limit_type = 'views_day'`); err != nil {
		t.Fatal(err)
	}
	db.record(t, site, fromOffice("1"))
	db.setState(t, site, "paused")
	db.record(t, site, from(site, 99, "DE", "desktop", "linkedin.com"))
	db.wantCounts(t, site, 21, 20)
	if listed := db.viewsOf(t, site, "DE") + db.viewsOf(t, site, "IN"); listed != 21 {
		t.Errorf("the list has %d views after visits that do not count, want 21", listed)
	}
}

func TestFailedListCountsNothing(t *testing.T) {
	db := openClockDB(t)
	site := db.addSite(t)
	db.setClock(t, noon)
	if _, err := db.owner.pool.Exec(t.Context(), `
		CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RAISE EXCEPTION ''refused''; END';
		CREATE TRIGGER refuse BEFORE INSERT ON daily_breakdown FOR EACH ROW EXECUTE FUNCTION refuse()`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.api.RecordVisit(t.Context(), site, fromOffice("ann")); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("error = %v, want the refused list", err)
	}
	db.wantCounts(t, site, 0, 0)
	if left := db.owner.count(t, `SELECT (SELECT count(*) FROM visitor_windows) + (SELECT count(*) FROM traffic_limits) + (SELECT count(*) FROM daily_totals)`); left != 0 {
		t.Errorf("the failed visit left %d rows", left)
	}
}
