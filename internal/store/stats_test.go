package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// list adds one row to a list. countDay adds the day itself.
func (db testDB) list(t *testing.T, siteID, day, dimension, name string, views int) {
	t.Helper()
	if _, err := db.owner.pool.Exec(t.Context(), `INSERT INTO daily_breakdown VALUES ($1, $2, $3, $4, $5)`, siteID, day, dimension, name, views); err != nil {
		t.Fatal(err)
	}
}

func (db testDB) countDay(t *testing.T, siteID, day string, views, uniques int) {
	t.Helper()
	if _, err := db.owner.pool.Exec(t.Context(), `INSERT INTO daily_totals VALUES ($1, $2, $3, $4)`, siteID, day, views, uniques); err != nil {
		t.Fatal(err)
	}
}

func date(t *testing.T, text string) *time.Time {
	t.Helper()
	day, err := time.Parse(time.DateOnly, text)
	if err != nil {
		t.Fatal(err)
	}
	return &day
}

func (s *Store) readStats(t *testing.T, siteID, from, to string) Stats {
	t.Helper()
	stats, err := s.Stats(t.Context(), siteID, date(t, from), date(t, to))
	if err != nil {
		t.Fatal(err)
	}
	return stats
}

func text(list []NamedViews) string {
	var parts []string
	for _, item := range list {
		parts = append(parts, fmt.Sprint(item.Name, " ", item.TotalViews))
	}
	return strings.Join(parts, ", ")
}

func TestStatsHideSmallCounts(t *testing.T) {
	db := openClockDB(t) // it is 1 January 2030
	site := db.addSite(t)
	db.setClock(t, noon)
	for _, dimension := range []string{"country", "device", "referrer"} {
		for _, row := range []struct {
			day, name string
			views     int
		}{
			{"2029-12-30", "five", 5}, {"2029-12-30", "four", 4}, {"2029-12-30", "split", 4}, {"2029-12-31", "split", 1},
			{"2029-12-31", "unknown", 4}, {"2029-12-31", "other", 7},
		} {
			db.list(t, site.ID, row.day, dimension, row.name, row.views)
		}
	}
	for _, tt := range []struct{ from, to, want string }{
		{"2029-12-30", "2029-12-31", "five 5, split 5, other 15"},
		{"2029-12-30", "2029-12-30", "five 5, other 8"},
		{"2029-12-31", "2029-12-31", "other 12"},
		{"2029-12-29", "2029-12-29", ""},
	} {
		stats := db.api.readStats(t, site.ID, tt.from, tt.to)
		for name, list := range map[string][]NamedViews{"countries": stats.Countries, "devices": stats.Devices, "referrers": stats.Referrers} {
			if got := text(list); got != tt.want {
				t.Errorf("%s to %s, %s = %q, want %q", tt.from, tt.to, name, got, tt.want)
			}
		}
	}
}

func TestStatsNameNineteenReferrers(t *testing.T) {
	db := openClockDB(t)
	site := db.addSite(t)
	db.setClock(t, noon)
	name := func(i int) string { return fmt.Sprintf("site%02d.example", i) }
	for count, want := range map[int]int{19: 0, 20: 5, 21: 10} { // views of "other"
		day := fmt.Sprint("2029-12-", count)
		for i := range count {
			db.list(t, site.ID, day, "referrer", name(i), 5)
			db.list(t, site.ID, day, "country", name(i), 5)
		}
		stats := db.api.readStats(t, site.ID, day, day)
		var names []string
		for i := range 19 {
			names = append(names, name(i)+" 5")
		}
		if want > 0 {
			names = append(names, fmt.Sprint("other ", want))
		}
		if got := text(stats.Referrers); got != strings.Join(names, ", ") {
			t.Errorf("%d referrers = %s", count, got)
		}
		if len(stats.Countries) != count { // only referrers are cut
			t.Errorf("%d countries were returned, want %d", len(stats.Countries), count)
		}
	}
	// The largest keep their names, and a large "other" takes no place.
	db.list(t, site.ID, "2029-12-20", "referrer", "other", 100)
	db.list(t, site.ID, "2029-12-20", "referrer", "zz.example", 50)
	stats := db.api.readStats(t, site.ID, "2029-12-20", "2029-12-20")
	if n := len(stats.Referrers); n != 20 || stats.Referrers[0] != (NamedViews{"zz.example", 50}) || stats.Referrers[19] != (NamedViews{"other", 110}) {
		t.Errorf("referrers = %s", text(stats.Referrers))
	}
}

// The session's time zone is Los Angeles, where these moments are another day.
func TestStatsCoverFinishedDaysInIndia(t *testing.T) {
	db := openClockDB(t)
	site := db.addSite(t)
	for i, day := range []string{"2029-12-01", "2029-12-02", "2029-12-31", "2030-01-01", "2030-01-02"} {
		db.countDay(t, site.ID, day, 10+i, i)
		db.list(t, site.ID, day, "device", "mobile", 10+i)
	}
	midnight := time.Date(2029, 12, 31, 18, 30, 0, 0, time.UTC) // 00:00 on 1 January in India
	for _, tt := range []struct {
		at          time.Time
		first, last string
		views       int64
	}{
		{midnight.Add(-time.Microsecond), "2029-12-01", "2029-12-30", 10 + 11},
		{midnight, "2029-12-02", "2029-12-31", 11 + 12},
		{midnight.Add(24*time.Hour - time.Microsecond), "2029-12-02", "2029-12-31", 11 + 12},
		{midnight.Add(24 * time.Hour), "2029-12-03", "2030-01-01", 12 + 13},
	} {
		db.setClock(t, tt.at)
		stats, err := db.api.Stats(t.Context(), site.ID, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(stats.Days) != 30 {
			t.Fatalf("%v: %d days, want 30", tt.at, len(stats.Days))
		}
		first, last := stats.Days[0].Day.Format(time.DateOnly), stats.Days[29].Day.Format(time.DateOnly)
		var views int64
		for _, day := range stats.Days {
			views += day.TotalViews
		}
		if first != tt.first || last != tt.last || views != tt.views || text(stats.Devices) != fmt.Sprint("mobile ", tt.views) {
			t.Errorf("%v: %s to %s with %d views and %s, want %s to %s with %d", tt.at, first, last, views, text(stats.Devices), tt.first, tt.last, tt.views)
		}
	}

	// Asking for today or later gives zeros until the day has ended.
	db.setClock(t, midnight)
	stats := db.api.readStats(t, site.ID, "2029-12-31", "2030-01-02")
	want := []Day{{*date(t, "2029-12-31"), 12, 2}, {*date(t, "2030-01-01"), 0, 0}, {*date(t, "2030-01-02"), 0, 0}}
	if fmt.Sprint(stats.Days) != fmt.Sprint(want) || text(stats.Devices) != "mobile 12" {
		t.Errorf("with unfinished days = %v and %s, want %v", stats.Days, text(stats.Devices), want)
	}
	if days := len(db.api.readStats(t, site.ID, "2028-01-01", "2028-12-30").Days); days != 365 {
		t.Errorf("%d days, want 365", days)
	}
}

func TestStatsOfOtherSitesStayApart(t *testing.T) {
	db := openClockDB(t)
	db.setClock(t, noon)
	site := db.addSite(t)
	if err := db.owner.AddOwnSite(t.Context(), "another", "https://another.example", visits.DefaultSettings); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{site.ID, "another"} {
		db.countDay(t, id, "2029-12-31", 10+i, 1)
		db.list(t, id, "2029-12-31", "country", "IN", 10+i)
	}
	if stats := db.api.readStats(t, site.ID, "2029-12-31", "2029-12-31"); len(stats.Days) != 1 || stats.Days[0].TotalViews != 10 || text(stats.Countries) != "IN 10" {
		t.Errorf("stats = %+v", stats)
	}
}

// The reader sees the next day, so that the arriving visits are already on a finished day for it.
func TestStatsAgreeWhileVisitsArrive(t *testing.T) {
	db := openClockDB(t)
	site := db.addSite(t)
	db.setClock(t, noon)
	var schema string
	if err := db.owner.pool.QueryRow(t.Context(), `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	ahead := schema + "_ahead"
	t.Cleanup(func() {
		_, _ = db.owner.pool.Exec(context.Background(), `DROP SCHEMA `+ahead+` CASCADE`) // a leftover schema is harmless
	})
	for _, sql := range []string{
		`CREATE SCHEMA ` + ahead,
		`CREATE FUNCTION ` + ahead + `.now() RETURNS timestamptz LANGUAGE sql STABLE AS 'SELECT at + interval ''1 day'' FROM ` + schema + `.clock'`,
		`GRANT USAGE ON SCHEMA ` + ahead + ` TO counter_api`,
	} {
		if _, err := db.owner.pool.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	reader := openWith(t, "-c%20search_path%3D"+ahead+"%2C"+schema+"%2Cpg_catalog%20-c%20role%3Dcounter_api")

	const visitors = 600
	done := make(chan struct{})
	var visiting sync.WaitGroup
	for worker := range 4 {
		visiting.Go(func() {
			for i := worker; i < visitors; i += 4 {
				db.record(t, site, from(site, i, "IN", "mobile", fmt.Sprint("site", i%30, ".example")))
			}
		})
	}
	go func() { visiting.Wait(); close(done) }()
	overlapping, last := 0, false
	for !last {
		select {
		case <-done:
			last = true // read once more after the final visit
		default:
		}
		stats, err := reader.Stats(t.Context(), site.ID, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		views := stats.Days[29].TotalViews
		if views > 0 && views < visitors {
			overlapping++
		}
		for name, list := range map[string][]NamedViews{"countries": stats.Countries, "devices": stats.Devices, "referrers": stats.Referrers} {
			var sum int64
			for _, item := range list {
				sum += item.TotalViews
			}
			if sum != views {
				t.Errorf("%s have %d views, and their day %d", name, sum, views)
			}
		}
		if last && views != visitors {
			t.Errorf("%d views after the last visit, want %d", views, visitors)
		}
	}
	if overlapping < 20 {
		t.Errorf("only %d reads overlapped with visits, so little was checked", overlapping)
	}
}

func TestReadAccess(t *testing.T) {
	db := openTestDB(t)
	site, other := db.addVerified(t), db.addVerified(t)
	key := func(s visits.Site, name string) []byte { return []byte(s.ID + name) }
	for _, s := range []visits.Site{site, other} {
		if err := db.owner.IssueKey(t.Context(), s.ID, []byte("code"), key(s, "old"), false); err != nil {
			t.Fatal(err)
		}
		if _, err := db.owner.ReplaceCode(t.Context(), s.ID, []byte("code")); err != nil {
			t.Fatal(err)
		}
		if err := db.owner.IssueKey(t.Context(), s.ID, []byte("code"), key(s, "new"), true); err != nil {
			t.Fatal(err)
		}
	}
	want := func(name string, keyHash []byte, wantPublic, wantAllowed bool) {
		t.Helper()
		public, allowed, err := db.api.ReadAccess(t.Context(), site.ID, keyHash)
		if err != nil || public != wantPublic || allowed != wantAllowed {
			t.Errorf("%s: public %t, allowed %t, %v, want %t and %t", name, public, allowed, err, wantPublic, wantAllowed)
		}
	}
	want("right key", key(site, "new"), false, true)
	want("replaced key", key(site, "old"), false, false)
	want("another site's key", key(other, "new"), false, false)
	want("wrong key", []byte("wrong"), false, false)
	want("no key", nil, false, false)
	db.setState(t, site, "paused")
	want("paused site", key(site, "new"), false, true)
	if _, err := db.owner.pool.Exec(t.Context(), `UPDATE sites SET analytics_public = true WHERE site_id = $1`, site.ID); err != nil {
		t.Fatal(err)
	}
	want("public site", nil, true, true)
	want("public site, wrong key", []byte("wrong"), true, true)
	db.setState(t, site, "pending")
	if _, _, err := db.api.ReadAccess(t.Context(), site.ID, key(site, "new")); !errors.Is(err, visits.ErrUnknownSite) {
		t.Errorf("pending site: %v, want %v", err, visits.ErrUnknownSite)
	}
}
