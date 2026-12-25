package store

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// clockDB is a private copy of the tables whose now() is set by the test.
type clockDB struct {
	testDB
	options string // of a connection with the API's rights
}

// openMore adds another pool, as another serverless instance would.
func (db clockDB) openMore(t *testing.T) *Store {
	t.Helper()
	return openWith(t, db.options)
}

// openClockDB puts its own now() ahead of the built-in one, so the real SQL runs at an exact moment.
// The session time zone is far from India, because the day must not depend on it.
func openClockDB(t *testing.T) clockDB {
	t.Helper()
	admin := openTestDB(t).owner
	schema := "test_" + strings.ToLower(rand.Text())
	t.Cleanup(func() {
		_, _ = admin.pool.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) // a leftover schema is harmless
	})
	for _, sql := range []string{
		`CREATE SCHEMA ` + schema,
		`CREATE TABLE ` + schema + `.sites (LIKE public.sites INCLUDING ALL)`,
		`CREATE TABLE ` + schema + `.daily_totals (LIKE public.daily_totals INCLUDING ALL)`,
		`CREATE TABLE ` + schema + `.visitor_windows (LIKE public.visitor_windows INCLUDING ALL)`,
		`CREATE TABLE ` + schema + `.traffic_limits (LIKE public.traffic_limits INCLUDING ALL)`,
		`CREATE TABLE ` + schema + `.daily_breakdown (LIKE public.daily_breakdown INCLUDING ALL)`,
		`CREATE TABLE ` + schema + `.site_keys (LIKE public.site_keys INCLUDING ALL)`,
		`CREATE TABLE ` + schema + `.clock AS SELECT pg_catalog.now() AS at`,
		`CREATE FUNCTION ` + schema + `.now() RETURNS timestamptz LANGUAGE sql STABLE AS 'SELECT at FROM ` + schema + `.clock'`,
		`GRANT USAGE ON SCHEMA ` + schema + ` TO counter_api`,
		`GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA ` + schema + ` TO counter_api`,
	} {
		if _, err := admin.pool.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	path := "-c%20search_path%3D" + schema + "%2Cpg_catalog%20-c%20timezone%3DAmerica%2FLos_Angeles"
	options := path + "%20-c%20role%3Dcounter_api"
	return clockDB{testDB{owner: openWith(t, path), api: openWith(t, options)}, options}
}

// openWith connects to the test database with extra session options.
func openWith(t *testing.T, options string) *Store {
	t.Helper()
	s, err := Open(t.Context(), os.Getenv("TEST_DATABASE_URL")+"&options="+options)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(s.Close)
	return s
}

func (db clockDB) setClock(t *testing.T, at time.Time) {
	t.Helper()
	if _, err := db.owner.pool.Exec(t.Context(), `UPDATE clock SET at = $1`, at); err != nil {
		t.Fatalf("set clock: %v", err)
	}
}

func (s *Store) count(t *testing.T, sql string, args ...any) (n int) {
	t.Helper()
	if err := s.pool.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func TestWindowEndsExactlyOnTime(t *testing.T) {
	for _, minutes := range []int{15, 60, 1440} {
		t.Run(fmt.Sprint(minutes, " minutes"), func(t *testing.T) {
			db := openClockDB(t)
			site := db.addSite(t)
			site.WindowMinutes = minutes
			start := time.Date(2030, 1, 1, 6, 0, 0, 0, time.UTC)
			window := time.Duration(minutes) * time.Minute
			steps := []struct {
				at      time.Duration
				uniques int64
			}{
				{0, 1},
				{window - time.Microsecond, 1},
				{window, 2},
				// The new window starts at the return, not at the old window's start.
				{2*window - time.Microsecond, 2},
				{2 * window, 3},
			}
			for i, step := range steps {
				db.setClock(t, start.Add(step.at))
				got := db.visit(t, site, "ann")
				if got.TotalViews != int64(i+1) || got.UniqueVisitors != step.uniques {
					t.Errorf("after %v: %d views and %d unique visitors, want %d and %d",
						step.at, got.TotalViews, got.UniqueVisitors, i+1, step.uniques)
				}
			}
			db.wantCounts(t, site, 5, 3)
		})
	}
}

func TestDayChangesAtMidnightInIndia(t *testing.T) {
	db := openClockDB(t)
	site := db.addSite(t)
	midnight := time.Date(2029, 12, 31, 18, 30, 0, 0, time.UTC) // 00:00 on 1 January in India
	for _, visit := range []struct {
		at      time.Time
		visitor string
	}{
		{midnight.Add(-time.Microsecond), "ann"},
		{midnight, "ann"}, // the window is still open, so only a view
		{midnight, "bob"},
		{midnight.Add(24*time.Hour - time.Microsecond), "cat"},
		{midnight.Add(24 * time.Hour), "dan"},
	} {
		db.setClock(t, visit.at)
		db.visit(t, site, visit.visitor)
	}

	for day, want := range map[string][2]int{"2029-12-31": {1, 1}, "2030-01-01": {3, 2}, "2030-01-02": {1, 1}} {
		views := db.owner.count(t, `SELECT total_views FROM daily_totals WHERE site_id = $1 AND day = $2::text::date`, site.ID, day)
		uniques := db.owner.count(t, `SELECT unique_visitors FROM daily_totals WHERE site_id = $1 AND day = $2::text::date`, site.ID, day)
		if views != want[0] || uniques != want[1] {
			t.Errorf("%s has %d views and %d unique visitors, want %v", day, views, uniques, want)
		}
	}
	db.wantCounts(t, site, 5, 4)
}

func TestCleanupUnderLoad(t *testing.T) {
	db := openClockDB(t)
	busy, quiet := db.addSite(t), db.addSite(t)
	start := time.Date(2030, 1, 1, 6, 0, 0, 0, time.UTC)
	db.setClock(t, start)
	for _, site := range []visits.Site{busy, quiet} {
		if _, err := db.owner.pool.Exec(t.Context(), `
			INSERT INTO visitor_windows
			SELECT $1, convert_to('visitor ' || i, 'UTF8'), $2 FROM generate_series(0, 999) i`, site.ID, start); err != nil {
			t.Fatal(err)
		}
	}
	// 50 visitors come back twice each while the cleanup deletes the same expired rows.
	db.visitTogether(t, busy, 100, func(i int) string { return fmt.Sprint("visitor ", i%50) })
	db.wantCounts(t, busy, 100, 50)
	db.wantCounts(t, quiet, 0, 0)
	if left := db.owner.count(t, `SELECT count(*) FROM visitor_windows WHERE expires_at <= $1`, start); left != 0 {
		t.Errorf("%d expired windows left", left)
	}
	if left := db.owner.count(t, `SELECT count(*) FROM visitor_windows WHERE site_id = $1`, busy.ID); left != 50 {
		t.Errorf("%d open windows, want 50", left)
	}
}

func TestSitesVisitedTogetherStayExact(t *testing.T) {
	db := openTestDB(t)
	one, two := db.addSite(t), db.addSite(t)
	db.visit(t, one, "visitor 0")
	db.visit(t, two, "visitor 0")
	// Known visitor 0 and new visitors arrive mixed, with the same names on both sites.
	var wg sync.WaitGroup
	wg.Go(func() { db.visitTogether(t, one, 60, func(i int) string { return fmt.Sprint("visitor ", i%20) }) })
	wg.Go(func() { db.visitTogether(t, two, 80, func(i int) string { return fmt.Sprint("visitor ", i%10) }) })
	wg.Wait()
	db.wantCounts(t, one, 61, 20)
	db.wantCounts(t, two, 81, 10)
}

func TestFailureHalfwayCountsNothing(t *testing.T) {
	tests := map[string]func(t *testing.T, db testDB, blocker int, cancel context.CancelFunc){
		"caller gives up": func(_ *testing.T, _ testDB, _ int, cancel context.CancelFunc) { cancel() },
		"connection lost": func(t *testing.T, db testDB, blocker int, _ context.CancelFunc) {
			db.owner.count(t, `SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, blocker)
		},
		"lock timeout": nil, // the session's own limit ends the wait
	}
	for name, fail := range tests {
		t.Run(name, func(t *testing.T) {
			db := openTestDB(t)
			if fail == nil {
				db.api = openWith(t, "-c%20role%3Dcounter_api%20-c%20lock_timeout%3D200ms")
			}
			site := db.addSite(t)

			// Holding the site's row stops the visit at its last step, after every other write.
			tx, err := db.owner.pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			var blocker int
			if err := tx.QueryRow(t.Context(), `SELECT pg_backend_pid() FROM sites WHERE site_id = $1 FOR NO KEY UPDATE`, site.ID).Scan(&blocker); err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			failed := make(chan error, 1)
			go func() {
				_, err := db.api.RecordVisit(ctx, site, named(site, "ann"))
				failed <- err
			}()
			if fail != nil {
				for db.owner.count(t, `SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, blocker) == 0 {
					if ctx.Err() != nil {
						t.Fatal("the visit never reached the site's row")
					}
				}
				fail(t, db, blocker, cancel)
			}
			if err := <-failed; err == nil {
				t.Fatal("visit succeeded without its last step")
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}

			db.wantCounts(t, site, 0, 0)
			if left := db.owner.count(t, `SELECT count(*) FROM visitor_windows WHERE site_id = $1`, site.ID); left != 0 {
				t.Errorf("%d windows left by the failed visit", left)
			}
			if left := db.owner.count(t, `SELECT count(*) FROM traffic_limits WHERE address_hash = $1`, named(site, "ann").NetworkHash); left != 0 {
				t.Errorf("the failed visit used up %d limits", left)
			}
			// The retry must still count as a new visitor.
			if got := db.visit(t, site, "ann"); got.TotalViews != 1 || got.UniqueVisitors != 1 {
				t.Errorf("retry returned %+v, want 1 view and 1 unique visitor", got)
			}
			db.wantCounts(t, site, 1, 1)
		})
	}
}

func TestAPIAccountCannotRemoveCounts(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	db.visit(t, site, "ann")
	for _, sql := range []string{
		`DELETE FROM daily_totals`,
		`TRUNCATE visitor_windows`,
		`UPDATE sites SET state = 'paused'`,
		`UPDATE sites SET window_minutes = 15`,
		`UPDATE sites SET analytics_public = true`,
		`CREATE SCHEMA hack`,
		`CREATE ROLE hack`,
	} {
		if _, err := db.api.pool.Exec(t.Context(), sql); err == nil || !strings.Contains(err.Error(), "42501") {
			t.Errorf("%s: error = %v, want permission denied", sql, err)
		}
	}
	db.wantCounts(t, site, 1, 1)
}
