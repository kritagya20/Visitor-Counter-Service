package store

import (
	"context"
	"crypto/rand"
	"errors"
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
	if got, want := db.visit(t, site, "ann"), (Totals{8, 4, 30, 60}); got != want {
		t.Errorf("first visit after the migration = %+v, want %+v", got, want)
	}
	db.setStart(t, site, 1000, 200)
	if got, want := db.visit(t, site, "ann"), (Totals{1009, 204, 30, 60}); got != want {
		t.Errorf("visit with starting counts = %+v, want %+v", got, want)
	}

	// The API keeps its connections and prepared statements while the columns go and come back.
	db.mustMigrate(t, startingCounts, "down")
	db.wantCounts(t, site, 9, 4)
	if _, err := db.api.RecordVisit(t.Context(), site, []byte("bob")); err == nil {
		t.Error("a visit succeeded without the columns it needs")
	}
	db.wantCounts(t, site, 9, 4)
	db.mustMigrate(t, startingCounts, "up")
	if got, want := db.visit(t, site, "bob"), (Totals{10, 5, 30, 60}); got != want {
		t.Errorf("visit after down and up = %+v, want %+v", got, want)
	}
	if got, err := db.api.SiteTotals(t.Context(), site.ID); err != nil || got != (Totals{10, 5, 30, 60}) {
		t.Errorf("totals after down and up = %+v, %v", got, err)
	}
	db.wantCounts(t, site, 10, 5)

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
		_, err := db.api.RecordVisit(context.Background(), site, []byte(rand.Text()))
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
