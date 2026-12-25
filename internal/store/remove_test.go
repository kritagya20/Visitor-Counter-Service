package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// wantNoRows looks for a removed site in every table that names sites.
func (db testDB) wantNoRows(t *testing.T, siteID string) {
	t.Helper()
	rows, err := db.owner.pool.Query(t.Context(), `
		SELECT table_name FROM information_schema.columns WHERE table_schema = 'public' AND column_name = 'site_id'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, table)
	}
	if rows.Err() != nil || len(tables) < 4 {
		t.Fatalf("tables = %v, %v", tables, rows.Err())
	}
	for _, table := range tables {
		if n := db.owner.count(t, `SELECT count(*) FROM `+table+` WHERE site_id = $1`, siteID); n != 0 {
			t.Errorf("%s still has %d rows of the removed site", table, n)
		}
	}
}

func TestRemoveSiteDuringVisits(t *testing.T) {
	db := openTestDB(t)
	site, other := db.addVerified(t), db.addSite(t)
	if err := db.owner.IssueKey(t.Context(), site.ID, []byte("code"), []byte(site.ID), false); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			// A visit may fail while its site disappears.
			_, _ = db.api.RecordVisit(t.Context(), site, named(site, fmt.Sprint(i)))
			db.visit(t, other, fmt.Sprint(i))
		})
		if i == 20 {
			wg.Go(func() {
				if err := db.owner.RemoveSite(t.Context(), site.ID); err != nil {
					t.Error(err)
				}
			})
		}
	}
	wg.Wait()
	db.wantNoRows(t, site.ID)
	db.wantCounts(t, other, 40, 40)
	if err := db.owner.RemoveSite(t.Context(), site.ID); !errors.Is(err, visits.ErrUnknownSite) {
		t.Errorf("again: %v, want %v", err, visits.ErrUnknownSite)
	}
}

// The locks are taken in an order that always ends in a deadlock. PostgreSQL stops the one that notices it first.
func TestRemoveSiteTriesAgainAfterDeadlock(t *testing.T) {
	t.Parallel() // it waits for a second
	db := openTestDB(t)
	site := db.addSite(t)
	db.visit(t, site, "ann")
	visit, err := db.owner.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = visit.Rollback(context.Background()) }()
	if _, err := visit.Exec(t.Context(), `SET LOCAL deadlock_timeout = '30s'`); err != nil { // so it is always the removal
		t.Fatal(err)
	}
	if _, err := visit.Exec(t.Context(), `UPDATE daily_totals SET total_views = total_views + 1 WHERE site_id = $1`, site.ID); err != nil {
		t.Fatal(err)
	}
	var removal sync.WaitGroup
	removal.Go(func() {
		if err := db.owner.RemoveSite(t.Context(), site.ID); err != nil {
			t.Errorf("remove: %v", err)
		}
	})
	db.waitForStatement(t, "DELETE FROM sites", 1)
	if _, err := visit.Exec(t.Context(), `UPDATE sites SET total_views = total_views + 1 WHERE site_id = $1`, site.ID); err != nil {
		t.Errorf("visit: %v", err)
	}
	if err := visit.Commit(t.Context()); err != nil {
		t.Error(err)
	}
	removal.Wait()
	db.wantNoRows(t, site.ID)
}

func TestFailedRemovalOnlyPausesActiveSites(t *testing.T) {
	db := openClockDB(t)
	site := db.addSite(t)
	if _, err := db.owner.pool.Exec(t.Context(), `
		CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RAISE EXCEPTION ''refused''; END';
		CREATE TRIGGER refuse BEFORE DELETE ON sites FOR EACH ROW EXECUTE FUNCTION refuse()`); err != nil {
		t.Fatal(err)
	}
	for before, after := range map[string]string{"pending": "pending", "active": "paused", "paused": "paused"} {
		db.setState(t, site, before)
		if err := db.owner.RemoveSite(t.Context(), site.ID); err == nil || !strings.Contains(err.Error(), "not removed") {
			t.Errorf("%s: %v, want an error that says it was not removed", before, err)
		}
		var state string
		if err := db.owner.pool.QueryRow(t.Context(), `SELECT state FROM sites`).Scan(&state); err != nil || state != after {
			t.Errorf("%s site is now %s, want %s (%v)", before, state, after, err)
		}
	}
}

// Someone else can get a removed site's ID. Nothing of the old site may reach the new one, although a copy of
// the API still knows the old site.
func TestRemovedIDCanBeUsedAgain(t *testing.T) {
	db := openTestDB(t)
	old := db.addVerified(t)
	db.visit(t, old, "ann")
	if err := db.owner.IssueKey(t.Context(), old.ID, []byte("code"), []byte(old.ID), false); err != nil {
		t.Fatal(err)
	}
	if err := db.owner.RemoveSite(t.Context(), old.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.owner.AddPendingSite(t.Context(), old.ID, "https://new.example", visits.DefaultSettings, []byte("new code")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.api.RecordVisit(t.Context(), old, named(old, "bob")); !errors.Is(err, visits.ErrUnknownSite) {
		t.Errorf("visit to the pending site: %v, want %v", err, visits.ErrUnknownSite)
	}
	if err := db.owner.ActivateSite(t.Context(), old.ID, []byte("new code")); err != nil {
		t.Fatal(err)
	}
	db.owner.wantKeys(t, old.ID, "")
	db.wantCounts(t, old, 0, 0)
	if got := db.visit(t, old, "ann"); got.TotalViews != 1 || got.UniqueVisitors != 1 {
		t.Errorf("first visit = %+v, want counts from 1", got)
	}
}
