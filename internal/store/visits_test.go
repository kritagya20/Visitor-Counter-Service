package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// testDB holds one connection pool as the owner and one with only the API's rights.
type testDB struct {
	owner, api *Store
}

// openTestDB needs a migrated database in TEST_DATABASE_URL.
func openTestDB(t *testing.T) testDB {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	open := func(databaseURL string) *Store {
		s, err := Open(t.Context(), databaseURL)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		t.Cleanup(s.Close)
		return s
	}
	return testDB{owner: open(databaseURL), api: open(databaseURL + "&options=-c%20role%3Dcounter_api")}
}

// addSite creates a site with a random ID, so tests never share counts.
func (db testDB) addSite(t *testing.T) visits.Site {
	t.Helper()
	site := visits.Site{ID: "test-" + strings.ToLower(rand.Text()), Origin: "https://example.com", WindowMinutes: 60}
	// Plain SQL also works on the older tables that the migration tests start from.
	if _, err := db.owner.pool.Exec(t.Context(), `
		INSERT INTO sites (site_id, origin, state, refresh_seconds, window_minutes) VALUES ($1, $2, 'active', 30, 60)`, site.ID, site.Origin); err != nil {
		t.Fatalf("add site: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.owner.pool.Exec(context.Background(), `DELETE FROM sites WHERE site_id = $1`, site.ID) // leftover test rows are harmless
	})
	return site
}

// named returns a visitor with an address of their own, so the caps matter only where a test wants them.
func named(site visits.Site, name string) visits.Visitor {
	return visits.Visitor{Hash: []byte(name), NetworkHash: []byte(site.ID + " " + name), Country: "IN", Device: "mobile", Referrer: "direct"}
}

func (db testDB) visit(t *testing.T, site visits.Site, visitor string) Totals {
	t.Helper()
	totals, err := db.api.RecordVisit(t.Context(), site, named(site, visitor))
	if err != nil {
		t.Fatalf("record visit: %v", err)
	}
	return totals
}

// setState changes a site the way the operator would.
func (db testDB) setState(t *testing.T, site visits.Site, state string) {
	t.Helper()
	if _, err := db.owner.pool.Exec(t.Context(), `UPDATE sites SET state = $2 WHERE site_id = $1`, site.ID, state); err != nil {
		t.Fatalf("set state: %v", err)
	}
}

// expireWindows ends every counting window of a site, as if the time had passed.
func (db testDB) expireWindows(t *testing.T, site visits.Site) {
	t.Helper()
	if _, err := db.owner.pool.Exec(t.Context(), `UPDATE visitor_windows SET expires_at = now() WHERE site_id = $1`, site.ID); err != nil {
		t.Fatalf("expire windows: %v", err)
	}
}

// wantCounts checks the site's row, today's row and the lists, not only what the visitor was told.
func (db testDB) wantCounts(t *testing.T, site visits.Site, views, uniques int64) {
	t.Helper()
	db.wantTotals(t, site, views, uniques)
	// Each list must hold every view of every day.
	for _, list := range []string{"country", "device", "referrer"} {
		if wrong := db.owner.count(t, `
			SELECT count(*) FROM daily_totals d
			WHERE site_id = $1 AND total_views IS DISTINCT FROM (
			  SELECT sum(total_views) FROM daily_breakdown b
			  WHERE b.site_id = d.site_id AND b.day = d.day AND dimension = $2)`, site.ID, list); wrong != 0 {
			t.Errorf("the %s list disagrees with the views of %d days", list, wrong)
		}
	}
}

// wantTotals leaves out the lists, which have no views from before they existed.
func (db testDB) wantTotals(t *testing.T, site visits.Site, views, uniques int64) {
	t.Helper()
	var siteViews, siteUniques, dayViews, dayUniques int64
	err := db.owner.pool.QueryRow(t.Context(), `
		SELECT s.total_views, s.unique_visitors, coalesce(sum(d.total_views), 0)::bigint, coalesce(sum(d.unique_visitors), 0)::bigint
		FROM sites s LEFT JOIN daily_totals d USING (site_id)
		WHERE s.site_id = $1 GROUP BY s.site_id`, site.ID).Scan(&siteViews, &siteUniques, &dayViews, &dayUniques)
	if err != nil {
		t.Fatalf("read counts: %v", err)
	}
	if siteViews != views || siteUniques != uniques {
		t.Errorf("site has %d views and %d unique visitors, want %d and %d", siteViews, siteUniques, views, uniques)
	}
	if dayViews != views || dayUniques != uniques {
		t.Errorf("days have %d views and %d unique visitors, want %d and %d", dayViews, dayUniques, views, uniques)
	}
}

// visitTogether sends all visits at the same moment.
func (db testDB) visitTogether(t *testing.T, site visits.Site, count int, visitor func(int) string) {
	t.Helper()
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range count {
		wg.Go(func() {
			<-start
			if _, err := db.api.RecordVisit(t.Context(), site, named(site, visitor(i))); err != nil {
				t.Errorf("visit %d: %v", i, err)
			}
		})
	}
	close(start)
	wg.Wait()
}

func TestRefreshesCountOneUniqueVisitor(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	for want := int64(1); want <= 3; want++ {
		if got := db.visit(t, site, "ann"); got != (Totals{want, 1, 30, 60}) {
			t.Errorf("visit %d returned %+v", want, got)
		}
	}
	db.wantCounts(t, site, 3, 1)
}

func TestVisitorCountsAgainAfterWindow(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	db.visit(t, site, "ann")
	db.expireWindows(t, site)
	db.visit(t, site, "ann")
	db.visit(t, site, "ann")
	db.wantCounts(t, site, 3, 2)
}

func TestRefreshDoesNotExtendWindow(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	expiry := func() (at time.Time) {
		if err := db.owner.pool.QueryRow(t.Context(), `SELECT expires_at FROM visitor_windows WHERE site_id = $1`, site.ID).Scan(&at); err != nil {
			t.Fatalf("read expiry: %v", err)
		}
		return at
	}
	db.visit(t, site, "ann")
	first := expiry()
	db.visit(t, site, "ann")
	if second := expiry(); !second.Equal(first) {
		t.Errorf("window end moved from %v to %v", first, second)
	}
	if left := time.Until(first); left < 58*time.Minute || left > 61*time.Minute {
		t.Errorf("window ends in %v, want about an hour", left)
	}
}

func TestSimultaneousDifferentVisitors(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	db.visitTogether(t, site, 100, func(i int) string { return fmt.Sprint("visitor ", i) })
	db.wantCounts(t, site, 100, 100)
}

func TestSimultaneousVisitsFromOneVisitor(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	db.visitTogether(t, site, 20, func(int) string { return "ann" })
	db.wantCounts(t, site, 20, 1)

	// The window ends while cleanup and new claims compete for the same row.
	db.expireWindows(t, site)
	db.visitTogether(t, site, 20, func(int) string { return "ann" })
	db.wantCounts(t, site, 40, 2)
}

func TestSimultaneousReturningVisitors(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	visitor := func(i int) string { return fmt.Sprint("visitor ", i%25) }
	db.visitTogether(t, site, 100, visitor)
	db.expireWindows(t, site)
	db.visitTogether(t, site, 100, visitor)
	db.wantCounts(t, site, 200, 50)
}

func TestSitesCountSeparately(t *testing.T) {
	db := openTestDB(t)
	one, two := db.addSite(t), db.addSite(t)
	db.visit(t, one, "ann")
	db.visit(t, one, "ann")
	db.visit(t, two, "ann")
	db.wantCounts(t, one, 2, 1)
	db.wantCounts(t, two, 1, 1)
}

func TestExpiredWindowsAreRemoved(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	db.visit(t, site, "ann")
	db.expireWindows(t, site)
	db.visit(t, site, "bob")
	var left int
	if err := db.owner.pool.QueryRow(t.Context(), `SELECT count(*) FROM visitor_windows WHERE site_id = $1`, site.ID).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 1 {
		t.Errorf("%d windows left, want only the new one", left)
	}
}

func TestInactiveSiteCountsNothing(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	if _, err := db.owner.pool.Exec(t.Context(), `UPDATE sites SET state = 'pending' WHERE site_id = $1`, site.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.api.RecordVisit(t.Context(), site, named(site, "ann")); !errors.Is(err, visits.ErrUnknownSite) {
		t.Errorf("pending site: error = %v, want %v", err, visits.ErrUnknownSite)
	}
	db.wantCounts(t, site, 0, 0)

	missing := visits.Site{ID: "test-missing", WindowMinutes: 60}
	if _, err := db.api.RecordVisit(t.Context(), missing, named(missing, "ann")); !errors.Is(err, visits.ErrUnknownSite) {
		t.Errorf("missing site: error = %v, want %v", err, visits.ErrUnknownSite)
	}
}

func TestVerifiedSites(t *testing.T) {
	db := openTestDB(t)
	active, paused, pending := db.addSite(t), db.addSite(t), db.addSite(t)
	db.setState(t, paused, "paused")
	db.setState(t, pending, "pending")
	paused.Paused = true
	sites, err := db.api.VerifiedSites(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]visits.Site{}
	for _, site := range sites {
		found[site.ID] = site
	}
	if found[active.ID] != active {
		t.Errorf("active site = %+v, want %+v", found[active.ID], active)
	}
	if found[paused.ID] != paused {
		t.Errorf("paused site = %+v, want %+v", found[paused.ID], paused)
	}
	if _, ok := found[pending.ID]; ok {
		t.Error("pending site is listed as verified")
	}
}

func TestSiteTotals(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	db.visit(t, site, "ann")
	db.visit(t, site, "ann")
	db.expireWindows(t, site) // a read must not remove this row either
	want := Totals{TotalViews: 2, UniqueVisitors: 1, RefreshSeconds: 30, WindowMinutes: 60}
	for _, tt := range []struct {
		state   string
		want    Totals
		wantErr error
	}{
		{"active", want, nil},
		{"paused", want, nil},
		{"pending", Totals{}, visits.ErrUnknownSite},
	} {
		db.setState(t, site, tt.state)
		got, err := db.api.SiteTotals(t.Context(), site.ID)
		if got != tt.want || !errors.Is(err, tt.wantErr) {
			t.Errorf("%s site = %+v, %v, want %+v, %v", tt.state, got, err, tt.want, tt.wantErr)
		}
	}
	if _, err := db.api.SiteTotals(t.Context(), "test-missing"); !errors.Is(err, visits.ErrUnknownSite) {
		t.Errorf("missing site: error = %v, want %v", err, visits.ErrUnknownSite)
	}
	db.wantCounts(t, site, 2, 1)
	if rows := db.owner.count(t, `SELECT count(*) FROM visitor_windows WHERE site_id = $1`, site.ID); rows != 1 {
		t.Errorf("%d visitor windows after reading, want 1", rows)
	}
}

// setStart sets a site's starting counts the way the operator would.
func (db testDB) setStart(t *testing.T, site visits.Site, views, uniques int64) {
	t.Helper()
	if err := db.owner.SetStartingCounts(t.Context(), site.ID, visits.StartingCounts{Views: views, Uniques: uniques}); err != nil {
		t.Fatalf("set starting counts: %v", err)
	}
}

func TestStartingCountsAreAddedToAnswers(t *testing.T) {
	db := openTestDB(t)
	site, other := db.addSite(t), db.addSite(t)
	db.visit(t, site, "ann")
	db.setStart(t, site, 1000, 200)
	if got, want := db.visit(t, site, "bob"), (Totals{1002, 202, 30, 60}); got != want {
		t.Errorf("visit returned %+v, want %+v", got, want)
	}

	// Setting replaces the earlier numbers, so repeating it changes nothing and 0 removes them.
	for _, tt := range []struct{ views, uniques int64 }{{1000, 200}, {1000, 200}, {50, 5}, {0, 0}} {
		db.setStart(t, site, tt.views, tt.uniques)
		for _, state := range []string{"active", "paused"} {
			db.setState(t, site, state)
			got, err := db.api.SiteTotals(t.Context(), site.ID)
			if want := (Totals{tt.views + 2, tt.uniques + 2, 30, 60}); err != nil || got != want {
				t.Errorf("%s site starting from %+v = %+v, %v, want %+v", state, tt, got, err, want)
			}
		}
	}
	// The stored totals and the days hold only real visits.
	db.wantCounts(t, site, 2, 2)
	if got, want := db.visit(t, other, "ann"), (Totals{1, 1, 30, 60}); got != want {
		t.Errorf("another site returned %+v, want %+v", got, want)
	}
}

func TestSimultaneousVisitorsWithStartingCounts(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	db.setStart(t, site, 1000, 200)
	db.visitTogether(t, site, 100, func(i int) string { return fmt.Sprint("visitor ", i) })
	got, err := db.api.SiteTotals(t.Context(), site.ID)
	if want := (Totals{1100, 300, 30, 60}); err != nil || got != want {
		t.Errorf("totals = %+v, %v, want %+v", got, err, want)
	}
	db.wantCounts(t, site, 100, 100)
}

func TestSetStartingCountsDuringVisits(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 20 {
			if err := db.owner.SetStartingCounts(t.Context(), site.ID, visits.StartingCounts{Views: 1000, Uniques: 200}); err != nil {
				t.Errorf("set starting counts: %v", err)
			}
		}
	})
	db.visitTogether(t, site, 100, func(i int) string { return fmt.Sprint("visitor ", i) })
	wg.Wait()
	db.wantCounts(t, site, 100, 100)
}

func TestDatabaseRefusesBadStartingCounts(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	db.setStart(t, site, 1000, 200)
	for _, counts := range []visits.StartingCounts{
		{Views: -1, Uniques: -1},
		{Views: 1000, Uniques: -1},
		{Views: 1_000_000_001, Uniques: 0},
		{Views: 199, Uniques: 200},
	} {
		err := db.owner.SetStartingCounts(t.Context(), site.ID, counts)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" { // check_violation
			t.Errorf("%+v: error = %v, want a failed check", counts, err)
		}
	}
	if got, err := db.api.SiteTotals(t.Context(), site.ID); err != nil || got != (Totals{1000, 200, 30, 60}) {
		t.Errorf("totals = %+v, %v, want them unchanged", got, err)
	}
	if err := db.owner.SetStartingCounts(t.Context(), "test-missing", visits.StartingCounts{}); !errors.Is(err, visits.ErrUnknownSite) {
		t.Errorf("missing site: error = %v, want %v", err, visits.ErrUnknownSite)
	}
}

func TestAddOwnSiteRefusesDuplicate(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	err := db.owner.AddOwnSite(t.Context(), site.ID, site.Origin, visits.Settings{RefreshSeconds: 30, WindowMinutes: 60})
	if !errors.Is(err, ErrSiteExists) {
		t.Errorf("error = %v, want %v", err, ErrSiteExists)
	}
}

func TestAPIAccountRights(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	for _, sql := range []string{
		`CREATE TABLE hack (id int)`,
		`ALTER TABLE sites ADD COLUMN hack int`,
		`DROP TABLE visitor_windows`,
		`DROP TABLE traffic_limits`,
		`TRUNCATE traffic_limits`,
		`ALTER TABLE traffic_limits ADD COLUMN hack int`,
		`INSERT INTO sites (site_id, origin, state) VALUES ('hack', 'https://example.com', 'active')`,
		`UPDATE sites SET origin = 'https://evil.example' WHERE site_id = '` + site.ID + `'`,
		`UPDATE sites SET starting_views = 5 WHERE site_id = '` + site.ID + `'`,
		`UPDATE sites SET starting_uniques = 0 WHERE site_id = '` + site.ID + `'`,
		`DELETE FROM sites WHERE site_id = '` + site.ID + `'`,
		`UPDATE sites SET own_site = true WHERE site_id = '` + site.ID + `'`,
		`UPDATE sites SET verify_code_hash = NULL, verify_code_created_at = NULL WHERE site_id = '` + site.ID + `'`,
		`INSERT INTO site_keys (key_hash, site_id) VALUES ('hack', '` + site.ID + `')`,
		`UPDATE site_keys SET cancelled_at = NULL`,
		`DELETE FROM site_keys`,
		`DELETE FROM daily_breakdown`,
		`TRUNCATE daily_breakdown`,
	} {
		_, err := db.api.pool.Exec(t.Context(), sql)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" { // insufficient_privilege
			t.Errorf("%s: error = %v, want permission denied", sql, err)
		}
	}
}

// These limits come from the migrations and apply when the API's account logs in.
func TestAPIAccountLimits(t *testing.T) {
	db := openTestDB(t)
	var settings []string
	if err := db.owner.pool.QueryRow(t.Context(), `SELECT rolconfig FROM pg_roles WHERE rolname = 'counter_api'`).Scan(&settings); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"lock_timeout=3s",                        // a visit gives up waiting for a row
		"idle_in_transaction_session_timeout=5s", // a transaction whose client vanished gives its rows back
	} {
		if !slices.Contains(settings, want) {
			t.Errorf("counter_api has %v, want %s", settings, want)
		}
	}
}
