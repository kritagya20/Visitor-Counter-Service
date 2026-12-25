package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// openEmptyDatabase gives a test all tables, without a site.
func openEmptyDatabase(t *testing.T) testDB {
	t.Helper()
	db := openEmptySchema(t)
	files, err := os.ReadDir("../../migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		db.mustMigrate(t, file.Name(), "up")
	}
	return db
}

// fill adds two sites that differ in every column, and everything that must stay out of an export.
func (db testDB) fill(t *testing.T) {
	t.Helper()
	for _, sql := range []string{
		`INSERT INTO sites (site_id, origin, state, own_site, refresh_seconds, window_minutes, analytics_public, created_at,
		                    total_views, unique_visitors, starting_views, starting_uniques, verify_code_hash, verify_code_created_at)
		 VALUES ('a-b', 'https://a.example', 'active', true, 0, 15, true, '2026-01-02 03:04:05.678901+05:30', 9007199254740993, 11, 7300, 260, NULL, NULL),
		        ('ab', 'https://b.example:8443', 'pending', false, 300, 1440, false, '2026-02-03 00:00:00+00', 0, 0, 0, 0, 'secret-code', now()),
		        ('zz', 'https://z.example', 'paused', false, 45, 90, false, '2026-03-04 00:00:00+00', 3, 2, 1000000000, 1000000000, NULL, NULL)`,
		`INSERT INTO daily_totals VALUES ('a-b', '2026-01-02', 9007199254740983, 6), ('a-b', '2025-12-31', 10, 5), ('zz', '2026-03-04', 3, 2)`,
		`INSERT INTO daily_breakdown VALUES
		   ('a-b', '2026-01-02', 'country', 'IN', 9007199254740983), ('a-b', '2025-12-31', 'country', 'unknown', 10),
		   ('a-b', '2026-01-02', 'referrer', 'a.example', 1), ('a-b', '2026-01-02', 'referrer', 'a-b.example', 2),
		   ('zz', '2026-03-04', 'device', 'mobile', 3)`,
		`INSERT INTO site_keys VALUES ('secret-key', 'zz')`,
		`INSERT INTO visitor_windows VALUES ('zz', 'secret-visitor', now())`,
		`INSERT INTO traffic_limits VALUES ('secret-address', 'views_day', 7, now())`,
	} {
		if _, err := db.owner.pool.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
}

// The scheduled job uses the API's account, so that is enough for an export.
func (db testDB) export(t *testing.T) Backup {
	t.Helper()
	backup, err := db.api.Export(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return backup
}

func TestExportHoldsEveryNumber(t *testing.T) {
	db := openEmptyDatabase(t)
	db.fill(t)
	got := db.export(t)

	wantSites := []BackupSite{
		{"a-b", "https://a.example", "active", true, 0, 15, true, time.Date(2026, 1, 1, 21, 34, 5, 678901000, time.UTC), 9007199254740993, 11, 7300, 260},
		{"ab", "https://b.example:8443", "pending", false, 300, 1440, false, time.Date(2026, 2, 3, 0, 0, 0, 0, time.UTC), 0, 0, 0, 0},
		{"zz", "https://z.example", "paused", false, 45, 90, false, time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), 3, 2, 1000000000, 1000000000},
	}
	if !slices.Equal(got.Sites, wantSites) {
		t.Errorf("sites\n%+v, want\n%+v", got.Sites, wantSites)
	}
	wantDays := []BackupDay{{"a-b", "2025-12-31", 10, 5}, {"a-b", "2026-01-02", 9007199254740983, 6}, {"zz", "2026-03-04", 3, 2}}
	if !slices.Equal(got.DailyTotals, wantDays) {
		t.Errorf("days %+v, want %+v", got.DailyTotals, wantDays)
	}
	wantViews := []BackupView{
		{"a-b", "2025-12-31", "country", "unknown", 10}, {"a-b", "2026-01-02", "country", "IN", 9007199254740983},
		{"a-b", "2026-01-02", "referrer", "a-b.example", 2}, {"a-b", "2026-01-02", "referrer", "a.example", 1},
		{"zz", "2026-03-04", "device", "mobile", 3},
	}
	if !slices.Equal(got.DailyBreakdown, wantViews) {
		t.Errorf("breakdown %+v, want %+v", got.DailyBreakdown, wantViews)
	}
	wantSums := BackupSums{
		Rows:    ListNumbers{3, 3, 5},
		Views:   ListNumbers{9007199254740996, 9007199254740996, 9007199254740999},
		Uniques: ListNumbers{13, 13, 0},
	}
	if got.BackupSums != wantSums {
		t.Errorf("sums %+v, want %+v", got.BackupSums, wantSums)
	}
}

// A new column must be added to the export, or here with a reason.
func TestExportKnowsEveryColumn(t *testing.T) {
	db := openEmptyDatabase(t)
	leftOut := []string{"verify_code_created_at", "verify_code_hash"} // the owner needs a new code after a restore
	for table, want := range map[string]int{"sites": 12 + len(leftOut), "daily_totals": 4, "daily_breakdown": 5} {
		if got := db.owner.count(t, `SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = $1`, table); got != want {
			t.Errorf("%s has %d columns, but the export knows %d", table, got, want)
		}
	}
	if got := db.owner.count(t, `SELECT count(*) FROM information_schema.tables WHERE table_schema = current_schema()`); got != 6 {
		t.Errorf("%d tables, but the export knows 3 that it saves and 3 that it leaves out", got)
	}
}

func TestExportDuringVisitsBelongsTogether(t *testing.T) {
	db := openEmptyDatabase(t)
	site := db.addSite(t)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for worker := range 3 {
		wg.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := db.api.RecordVisit(t.Context(), site, named(site, fmt.Sprint(worker, " ", i))); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	var last int64
	for changes := 0; changes < 30; {
		backup, err := db.owner.Export(t.Context())
		if err != nil {
			t.Error(err)
			break
		}
		if backup.Views.Sites != last {
			changes++
			last = backup.Views.Sites
		}
		if backup.Views.DailyTotals != last || backup.Views.DailyBreakdown != 3*last || backup.Uniques.DailyTotals != backup.Uniques.Sites {
			t.Errorf("the numbers are from different moments: %+v", backup.BackupSums)
			break
		}
	}
	close(stop)
	wg.Wait()
}

// The job's account may read the real tables, not only the copies of the other tests.
func TestAPIAccountMayExport(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	db.visit(t, site, "ann")
	if !slices.ContainsFunc(db.export(t).Sites, func(s BackupSite) bool { return s.SiteID == site.ID && s.TotalViews == 1 }) {
		t.Error("the export does not hold the site")
	}
}

func TestImportRestoresEverything(t *testing.T) {
	old, restored := openEmptyDatabase(t), openEmptyDatabase(t)
	old.fill(t)
	want := old.export(t)
	if err := restored.owner.Import(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	got := restored.export(t)
	got.ExportedAt = want.ExportedAt
	if !reflect.DeepEqual(got, want) {
		t.Errorf("restored\n%+v, want\n%+v", got, want)
	}
	for _, id := range []string{"a-b", "zz"} { // a pending site has no public totals
		before, err := old.api.SiteTotals(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if after, err := restored.api.SiteTotals(t.Context(), id); err != nil || after != before {
			t.Errorf("%s has the totals %+v, error %v, want %+v", id, after, err, before)
		}
	}
	// Counting goes on where it stopped.
	site := visits.Site{ID: "a-b", WindowMinutes: 15}
	if got := restored.visit(t, site, "ann"); got.TotalViews != 9007199254740993+7300+1 || got.UniqueVisitors != 11+260+1 {
		t.Errorf("the next visit gets %+v", got)
	}
}

func TestImportNeedsEmptyDatabase(t *testing.T) {
	db := openEmptyDatabase(t)
	db.fill(t)
	backup := db.export(t)
	if _, err := db.owner.pool.Exec(t.Context(), `DELETE FROM sites WHERE site_id <> 'ab'`); err != nil {
		t.Fatal(err)
	}
	backup.Sites = slices.DeleteFunc(backup.Sites, func(s BackupSite) bool { return s.SiteID == "ab" }) // so that no key repeats
	backup.BackupSums = backup.addUp()
	if err := db.owner.Import(t.Context(), backup); !errors.Is(err, ErrNotEmpty) {
		t.Errorf("error %v, want %v", err, ErrNotEmpty)
	}
	if got := db.owner.count(t, `SELECT count(*) FROM sites`); got != 1 {
		t.Errorf("%d sites, want only the one from before", got)
	}
}

func TestFailedImportSavesNothing(t *testing.T) {
	old, db := openEmptyDatabase(t), openEmptyDatabase(t)
	old.fill(t)
	for name, damage := range map[string]func(*Backup){
		"other version":      func(b *Backup) { b.Version = 2 },
		"sums disagree":      func(b *Backup) { b.Views.DailyTotals++ },
		"bad last row":       func(b *Backup) { b.DailyBreakdown[len(b.DailyBreakdown)-1].Dimension = "planet" },
		"day without a site": func(b *Backup) { b.DailyTotals[len(b.DailyTotals)-1].SiteID = "nobody" },
	} {
		t.Run(name, func(t *testing.T) {
			backup := old.export(t)
			damage(&backup)
			if err := db.owner.Import(t.Context(), backup); err == nil {
				t.Error("the import worked")
			}
			for _, table := range []string{"sites", "daily_totals", "daily_breakdown"} {
				if got := db.owner.count(t, `SELECT count(*) FROM `+table); got != 0 {
					t.Errorf("%d rows left in %s", got, table)
				}
			}
		})
	}
	// Something in the database that changes the numbers must not go unseen.
	for _, sql := range []string{
		`CREATE FUNCTION add_one() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN NEW.total_views := NEW.total_views + 1; RETURN NEW; END'`,
		`CREATE TRIGGER add_one BEFORE INSERT ON daily_totals FOR EACH ROW EXECUTE FUNCTION add_one()`,
	} {
		if _, err := db.owner.pool.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.owner.Import(t.Context(), old.export(t)); err == nil || db.owner.count(t, `SELECT count(*) FROM sites`) != 0 {
		t.Errorf("error %v, want that the saved numbers differ and nothing is kept", err)
	}
}

func TestTwoImportsAtOnce(t *testing.T) {
	old, db := openEmptyDatabase(t), openEmptyDatabase(t)
	old.fill(t)
	backup := old.export(t)
	// Hold both imports back until they wait for the same lock.
	commit := db.holdSites(t)
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- db.owner.Import(t.Context(), backup) }()
	}
	db.waitForWaiting(t, 2)
	commit()
	one, two := <-results, <-results
	if one != nil {
		one, two = two, one
	}
	if one != nil || !errors.Is(two, ErrNotEmpty) {
		t.Errorf("errors %v and %v, want one success and %v", one, two, ErrNotEmpty)
	}
}

// holdSites locks the table until commit is called.
func (db testDB) holdSites(t *testing.T) (commit func()) {
	t.Helper()
	tx, err := db.owner.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(t.Context(), `LOCK TABLE sites`); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}
