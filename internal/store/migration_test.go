package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

const (
	countVisits    = "00001_count_visits.sql"
	startingCounts = "00003_add_starting_counts.sql"
	limitTraffic   = "00004_limit_traffic.sql"
	verifyOwners   = "00005_verify_owners.sql"
	breakDownViews = "00006_break_down_views.sql"
)

// alterRole finds the account's settings. They belong to the whole server, so a test must not change them.
var alterRole = regexp.MustCompile(`(?m)^ALTER ROLE .*$`)

// openEmptySchema gives a test its own schema, so it can migrate without disturbing other tests.
func openEmptySchema(t *testing.T) testDB {
	t.Helper()
	admin := openTestDB(t).owner
	schema := "test_" + strings.ToLower(rand.Text())
	t.Cleanup(func() {
		_, _ = admin.pool.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) // a leftover schema is harmless
	})
	for _, sql := range []string{`CREATE SCHEMA ` + schema, `GRANT USAGE ON SCHEMA ` + schema + ` TO counter_api`} {
		if _, err := admin.pool.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	path := "-c%20search_path%3D" + schema
	// The lock limit normally comes with the login, which these connections skip.
	return testDB{owner: openWith(t, path), api: openWith(t, path+"%20-c%20role%3Dcounter_api%20-c%20lock_timeout%3D3s")}
}

// migrate runs one direction of a migration file in a transaction, as goose does.
func (db testDB) migrate(t *testing.T, file, direction string) error {
	t.Helper()
	raw, err := os.ReadFile("../../migrations/" + file)
	if err != nil {
		t.Fatal(err)
	}
	up, down, found := strings.Cut(string(raw), "-- +goose Down")
	if !found {
		t.Fatalf("%s has no way back", file)
	}
	sql := up
	if direction == "down" {
		sql = down
	}
	sql = alterRole.ReplaceAllString(sql, "")
	// A migration without its own lock limit must fail the test, not hang it.
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	return pgx.BeginFunc(ctx, db.owner.pool, func(tx pgx.Tx) error {
		_, err := tx.Conn().PgConn().Exec(ctx, sql).ReadAll()
		return err
	})
}

func (db testDB) mustMigrate(t *testing.T, file, direction string) {
	t.Helper()
	if err := db.migrate(t, file, direction); err != nil {
		t.Fatalf("%s %s: %v", file, direction, err)
	}
}

func TestStartingCountsMigrationKeepsCounts(t *testing.T) {
	db := openEmptySchema(t)
	db.mustMigrate(t, countVisits, "up")
	site := db.addSite(t)
	for _, sql := range []string{
		`UPDATE sites SET total_views = 7, unique_visitors = 3 WHERE site_id = $1`,
		`INSERT INTO daily_totals VALUES ($1, '2026-01-01', 7, 3)`,
	} {
		if _, err := db.owner.pool.Exec(t.Context(), sql, site.ID); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	db.mustMigrate(t, startingCounts, "up")
	db.mustMigrate(t, limitTraffic, "up") // visits need this one and the next
	db.mustMigrate(t, breakDownViews, "up")
	if got, want := db.visit(t, site, "ann"), (Totals{8, 4, 30, 60}); got != want {
		t.Errorf("first visit after the migration = %+v, want %+v", got, want)
	}
	db.setStart(t, site, 1000, 200)
	if got, want := db.visit(t, site, "ann"), (Totals{1009, 204, 30, 60}); got != want {
		t.Errorf("visit with starting counts = %+v, want %+v", got, want)
	}

	// The API keeps its connections and prepared statements while the columns go and come back.
	db.mustMigrate(t, startingCounts, "down")
	db.wantTotals(t, site, 9, 4)
	if _, err := db.api.RecordVisit(t.Context(), site, named(site, "bob")); err == nil {
		t.Error("a visit succeeded without the columns it needs")
	}
	db.wantTotals(t, site, 9, 4)
	db.mustMigrate(t, startingCounts, "up")
	if got, want := db.visit(t, site, "bob"), (Totals{10, 5, 30, 60}); got != want {
		t.Errorf("visit after down and up = %+v, want %+v", got, want)
	}
	if got, err := db.api.SiteTotals(t.Context(), site.ID); err != nil || got != (Totals{10, 5, 30, 60}) {
		t.Errorf("totals after down and up = %+v, %v", got, err)
	}
	db.wantTotals(t, site, 10, 5)

	// The rights hold for the new columns too.
	_, err := db.api.pool.Exec(t.Context(), `UPDATE sites SET starting_views = 5`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" { // insufficient_privilege
		t.Errorf("API account changes starting counts: error = %v, want permission denied", err)
	}
}

// A long read, such as an export, holds up the migration, and every visit then queues behind the migration.
func TestStartingCountsMigrationLetsVisitsContinue(t *testing.T) {
	// The code from before the migration returns only the counted totals.
	earlierVisit := func(db testDB, site visits.Site) error {
		return db.api.pool.QueryRow(context.Background(), `
			UPDATE sites SET total_views = total_views + 1 WHERE site_id = $1 RETURNING total_views`, site.ID).Scan(new(int64))
	}
	currentVisit := func(db testDB, site visits.Site) error {
		_, err := db.api.RecordVisit(context.Background(), site, named(site, rand.Text()))
		return err
	}
	for _, tt := range []struct {
		direction string
		visit     func(testDB, visits.Site) error
		columns   int // left after the migration gave up
	}{
		{"up", earlierVisit, 0},
		{"down", currentVisit, 2},
	} {
		t.Run(tt.direction, func(t *testing.T) {
			db := openEmptySchema(t)
			db.mustMigrate(t, countVisits, "up")
			if tt.direction == "down" {
				db.mustMigrate(t, startingCounts, "up")
				db.mustMigrate(t, limitTraffic, "up") // visits need this one and the next
				db.mustMigrate(t, breakDownViews, "up")
			}
			site := db.addSite(t)
			reader, err := db.owner.pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = reader.Rollback(context.Background()) }()
			if _, err := reader.Exec(t.Context(), `SELECT count(*) FROM sites`); err != nil {
				t.Fatal(err)
			}

			var wg sync.WaitGroup
			var migrateErr error
			began := time.Now()
			wg.Go(func() { migrateErr = db.migrate(t, startingCounts, tt.direction) })
			waiting := `SELECT count(*) FROM pg_locks WHERE relation = 'sites'::regclass AND mode = 'AccessExclusiveLock' AND NOT granted`
			for db.owner.count(t, waiting) == 0 {
				if time.Since(began) > time.Second {
					t.Fatal("the migration never waited for the table")
				}
				time.Sleep(time.Millisecond)
			}
			const visitors = 20
			for range visitors {
				wg.Go(func() {
					if err := tt.visit(db, site); err != nil {
						t.Errorf("visit during the migration: %v", err)
					}
				})
			}
			wg.Wait()

			var pgErr *pgconn.PgError
			if !errors.As(migrateErr, &pgErr) || pgErr.Code != "55P03" { // lock_not_available
				t.Errorf("migration = %v, want it to give up waiting", migrateErr)
			}
			if got := db.owner.count(t, `SELECT total_views FROM sites WHERE site_id = $1`, site.ID); got != visitors {
				t.Errorf("%d views, want %d", got, visitors)
			}
			if got := db.owner.count(t, `SELECT count(*) FROM pg_attribute WHERE attrelid = 'sites'::regclass AND attname LIKE 'starting%' AND NOT attisdropped`); got != tt.columns {
				t.Errorf("%d starting columns, want %d", got, tt.columns)
			}
			// It can simply be run again.
			if err := reader.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			db.mustMigrate(t, startingCounts, tt.direction)
		})
	}
}

// visitBeforeLimits counts a visit the way the code did before traffic limits, and stops before the commit.
func visitBeforeLimits(ctx context.Context, tx pgx.Tx, siteID, visitor string) error {
	claim, err := tx.Exec(ctx, `
		INSERT INTO visitor_windows (site_id, visitor_hash, expires_at) VALUES ($1, $2, now() + make_interval(mins => 60))
		ON CONFLICT (site_id, visitor_hash) DO UPDATE SET expires_at = EXCLUDED.expires_at WHERE visitor_windows.expires_at <= now()`,
		siteID, []byte(visitor))
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM visitor_windows WHERE (site_id, visitor_hash) IN (
		  SELECT site_id, visitor_hash FROM visitor_windows WHERE expires_at <= now() ORDER BY expires_at LIMIT 100 FOR UPDATE SKIP LOCKED)`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO daily_totals (site_id, day, total_views, unique_visitors) VALUES ($1, (now() AT TIME ZONE 'Asia/Kolkata')::date, 1, $2)
		ON CONFLICT (site_id, day) DO UPDATE
		  SET total_views = daily_totals.total_views + 1, unique_visitors = daily_totals.unique_visitors + EXCLUDED.unique_visitors`,
		siteID, claim.RowsAffected()); err != nil {
		return err
	}
	return tx.QueryRow(ctx, `
		UPDATE sites SET total_views = total_views + 1, unique_visitors = unique_visitors + $2 WHERE site_id = $1 AND state = 'active'
		RETURNING total_views + starting_views`, siteID, claim.RowsAffected()).Scan(new(int64))
}

// The earlier code knows nothing of the limits, so it must run on while their table comes and goes.
func TestLimitsMigrationDoesNotWaitForVisits(t *testing.T) {
	db := openEmptySchema(t)
	db.mustMigrate(t, countVisits, "up")
	db.mustMigrate(t, startingCounts, "up")
	site := db.addSite(t)

	visit, err := db.api.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = visit.Rollback(context.Background()) }()
	if err := visitBeforeLimits(t.Context(), visit, site.ID, "ann"); err != nil {
		t.Fatal(err)
	}
	for _, direction := range []string{"up", "down", "up"} {
		began := time.Now()
		db.mustMigrate(t, limitTraffic, direction)
		if took := time.Since(began); took > time.Second {
			t.Errorf("%s waited %v for a visit", direction, took)
		}
	}
	if err := visit.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	db.wantTotals(t, site, 1, 1)
	if allowed, err := db.api.UseUnit(t.Context(), visits.VisitsPerMinute, []byte("address")); !allowed || err != nil {
		t.Errorf("the API's account cannot use the new table: %v, %v", allowed, err)
	}
}

// During a release, both versions of the code count visits to the same site.
func TestEarlierAndCurrentCodeCountTogether(t *testing.T) {
	db := openEmptySchema(t)
	for _, file := range []string{countVisits, startingCounts, limitTraffic, breakDownViews} {
		db.mustMigrate(t, file, "up")
	}
	site := db.addSite(t)
	var wg sync.WaitGroup
	for i := range 50 {
		visitor := fmt.Sprint("visitor ", i%25)
		wg.Go(func() {
			if err := pgx.BeginFunc(t.Context(), db.api.pool, func(tx pgx.Tx) error {
				return visitBeforeLimits(t.Context(), tx, site.ID, visitor)
			}); err != nil {
				t.Errorf("earlier code: %v", err)
			}
		})
		wg.Go(func() {
			if _, err := db.api.RecordVisit(t.Context(), site, named(site, visitor)); err != nil {
				t.Errorf("current code: %v", err)
			}
		})
	}
	wg.Wait()
	db.wantTotals(t, site, 100, 25)
}

// Requests queue behind a change that waits for the table, and give up after 3 seconds.
func TestUndoingLimitsMigrationGivesUp(t *testing.T) {
	t.Parallel()
	db := openEmptySchema(t)
	db.mustMigrate(t, limitTraffic, "up")
	busy, err := db.api.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Rollback(context.Background()) }()
	if _, err := busy.Exec(t.Context(), `INSERT INTO traffic_limits VALUES ('busy', 'views_day', 1, now())`); err != nil {
		t.Fatal(err)
	}

	var undo sync.WaitGroup
	var undoErr error
	undo.Go(func() { undoErr = db.migrate(t, limitTraffic, "down") })
	waiting := `SELECT count(*) FROM pg_locks WHERE relation = 'traffic_limits'::regclass AND NOT granted`
	for end := time.Now().Add(time.Second); db.owner.count(t, waiting) == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the migration never waited for the table")
		}
	}
	if allowed, err := db.api.UseUnit(t.Context(), visits.VisitsPerMinute, []byte("address")); !allowed || err != nil {
		t.Errorf("a request during the migration: %v, %v", allowed, err)
	}
	undo.Wait()
	var pgErr *pgconn.PgError
	if !errors.As(undoErr, &pgErr) || pgErr.Code != "55P03" { // lock_not_available
		t.Errorf("migration = %v, want it to give up waiting", undoErr)
	}
}

// visitBeforeAnalytics counts a visit the way the code did before sites had owners and analytics.
func visitBeforeAnalytics(ctx context.Context, tx pgx.Tx, siteID, visitor string) error {
	var day time.Time
	if err := tx.QueryRow(ctx, `
		INSERT INTO traffic_limits AS t (address_hash, limit_type, used, expires_at)
		VALUES ($1, 'views_day', 1, ((now() AT TIME ZONE 'Asia/Kolkata')::date + 1)::timestamp AT TIME ZONE 'Asia/Kolkata')
		ON CONFLICT (address_hash, limit_type) DO UPDATE SET used = t.used + 1 WHERE t.used < 500
		RETURNING (expires_at AT TIME ZONE 'Asia/Kolkata')::date - 1`, []byte(siteID+" "+visitor)).Scan(&day); err != nil {
		return err
	}
	claim, err := tx.Exec(ctx, `
		INSERT INTO visitor_windows (site_id, visitor_hash, expires_at) VALUES ($1, $2, now() + make_interval(mins => 60))
		ON CONFLICT (site_id, visitor_hash) DO UPDATE SET expires_at = EXCLUDED.expires_at WHERE visitor_windows.expires_at <= now()`,
		siteID, []byte(visitor))
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO daily_totals (site_id, day, total_views, unique_visitors) VALUES ($1, $2, 1, $3)
		ON CONFLICT (site_id, day) DO UPDATE
		  SET total_views = daily_totals.total_views + 1, unique_visitors = daily_totals.unique_visitors + EXCLUDED.unique_visitors`,
		siteID, day, claim.RowsAffected()); err != nil {
		return err
	}
	return tx.QueryRow(ctx, `
		UPDATE sites SET total_views = total_views + 1, unique_visitors = unique_visitors + $2 WHERE site_id = $1 AND state = 'active'
		RETURNING total_views + starting_views`, siteID, claim.RowsAffected()).Scan(new(int64))
}

// Both of these migrations lock the table of sites, which every visit needs.
func TestAnalyticsMigrationsLetEarlierVisitsContinue(t *testing.T) {
	earlier := []string{countVisits, startingCounts, limitTraffic}
	for _, tt := range []struct {
		file, direction string
		before          []string // what this migration builds on
	}{
		{verifyOwners, "up", nil},
		{verifyOwners, "down", nil},
		{breakDownViews, "up", []string{verifyOwners}},
		{breakDownViews, "down", []string{verifyOwners}},
	} {
		t.Run(tt.file+" "+tt.direction, func(t *testing.T) {
			t.Parallel() // each one waits for 2 seconds
			db := openEmptySchema(t)
			for _, file := range append(earlier, tt.before...) {
				db.mustMigrate(t, file, "up")
			}
			site := db.addSite(t)
			count := func(visitor string) error {
				return pgx.BeginFunc(t.Context(), db.api.pool, func(tx pgx.Tx) error {
					return visitBeforeAnalytics(t.Context(), tx, site.ID, visitor)
				})
			}
			if err := count("before"); err != nil {
				t.Fatal(err)
			}
			if tt.direction == "down" {
				db.mustMigrate(t, tt.file, "up")
				if err := count("between"); err != nil {
					t.Errorf("a visit by the earlier code on the new tables: %v", err)
				}
			}

			open, err := db.api.pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = open.Rollback(context.Background()) }()
			if err := visitBeforeAnalytics(t.Context(), open, site.ID, "slow"); err != nil {
				t.Fatal(err)
			}
			err = db.migrate(t, tt.file, tt.direction)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "55P03" { // lock_not_available
				t.Errorf("migration = %v, want it to give up waiting", err)
			}
			if err := open.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			db.mustMigrate(t, tt.file, tt.direction)
			if err := count("after"); err != nil {
				t.Errorf("a visit by the earlier code after the migration: %v", err)
			}
			views := int64(3)
			if tt.direction == "down" {
				views = 4
			}
			var got [2]int64
			if err := db.owner.pool.QueryRow(t.Context(), `SELECT s.total_views, d.total_views FROM sites s JOIN daily_totals d USING (site_id)`).Scan(&got[0], &got[1]); err != nil || got != [2]int64{views, views} {
				t.Errorf("site and day have %v views, %v, want %d", got, err, views)
			}
		})
	}
}

// Otherwise other people's sites would skip the ownership check after a repair.
func TestNoSiteBecomesOwnByMigrating(t *testing.T) {
	db := openEmptySchema(t)
	for _, file := range []string{countVisits, startingCounts, limitTraffic} {
		db.mustMigrate(t, file, "up")
	}
	db.addSite(t)
	for _, direction := range []string{"up", "down", "up"} {
		db.mustMigrate(t, verifyOwners, direction)
	}
	if own := db.owner.count(t, `SELECT count(*) FROM sites WHERE own_site`); own != 0 {
		t.Errorf("%d sites became the operator's own", own)
	}
}

// During a release, the earlier code still counts visits, but knows no lists. They are then too small, and
// nothing else is wrong.
func TestEarlierVisitsAreMissingOnlyFromLists(t *testing.T) {
	db := openEmptySchema(t)
	for _, file := range []string{countVisits, startingCounts, limitTraffic, breakDownViews} {
		db.mustMigrate(t, file, "up")
	}
	site := db.addSite(t)
	if err := pgx.BeginFunc(t.Context(), db.api.pool, func(tx pgx.Tx) error {
		return visitBeforeAnalytics(t.Context(), tx, site.ID, "ann")
	}); err != nil {
		t.Fatal(err)
	}
	db.visit(t, site, "bob")
	db.wantTotals(t, site, 2, 2)
	if listed := db.owner.count(t, `SELECT sum(total_views) FROM daily_breakdown WHERE dimension = 'device'`); listed != 1 {
		t.Errorf("the device list has %d views, want only the current code's 1", listed)
	}
}

// Undoing the change must not fail because somebody has just read a site's analytics.
func TestUndoingListsMigrationKeepsOtherLimits(t *testing.T) {
	db := openEmptySchema(t)
	for _, file := range []string{countVisits, limitTraffic, breakDownViews} {
		db.mustMigrate(t, file, "up")
	}
	statsLimit := visits.Limit{Name: "stats_minute", Max: 5, Period: time.Minute}
	db.use(t, statsLimit, "office", true)
	db.use(t, visits.ReadsPerMinute, "office", true)
	db.mustMigrate(t, breakDownViews, "down")
	if _, err := db.api.UseUnit(t.Context(), statsLimit, []byte("office")); err == nil {
		t.Error("the undone migration still allows its limit")
	}
	if left := db.owner.count(t, `SELECT count(*) FROM traffic_limits WHERE limit_type = 'reads_minute' AND used = 1`); left != 1 {
		t.Error("another limit was lost")
	}
	db.mustMigrate(t, breakDownViews, "up")
	db.use(t, statsLimit, "office", true)
}

// The migration must lock the tables in the order that visits use them. Otherwise it and a visit in progress
// could wait for each other, and PostgreSQL would stop one of them.
func TestListsMigrationWaitsForVisitInProgress(t *testing.T) {
	for _, direction := range []string{"up", "down"} {
		t.Run(direction, func(t *testing.T) {
			t.Parallel()
			db := openEmptySchema(t)
			for _, file := range []string{countVisits, startingCounts, limitTraffic} {
				db.mustMigrate(t, file, "up")
			}
			if direction == "down" {
				db.mustMigrate(t, breakDownViews, "up")
			}
			site := db.addSite(t)
			visit, err := db.api.pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = visit.Rollback(context.Background()) }()
			if _, err := visit.Exec(t.Context(), useView, []byte("office"), "views_day", 500); err != nil {
				t.Fatal(err)
			}
			var migration sync.WaitGroup
			migration.Go(func() {
				if err := db.migrate(t, breakDownViews, direction); err != nil {
					t.Errorf("migration: %v", err)
				}
			})
			waiting := `SELECT count(*) FROM pg_locks WHERE relation = 'traffic_limits'::regclass AND NOT granted`
			for end := time.Now().Add(time.Second); db.owner.count(t, waiting) == 0; time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the migration never waited for the visit")
				}
			}
			if _, err := visit.Exec(t.Context(), addToSite, site.ID, 1); err != nil {
				t.Errorf("the visit could not go on: %v", err)
			}
			if err := visit.Commit(t.Context()); err != nil {
				t.Error(err)
			}
			migration.Wait()
		})
	}
}
