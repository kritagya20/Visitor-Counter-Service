package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// waitForWaiting waits until this many connections are held up by a row. Other packages wait for the test
// database with an advisory lock, and must not be counted.
func (db testDB) waitForWaiting(t *testing.T, want int) {
	t.Helper()
	for end := time.Now().Add(2 * time.Second); ; time.Sleep(time.Millisecond) {
		got := db.owner.count(t, `
			SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock' AND wait_event <> 'advisory'`)
		if got == want {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%d connections are waiting, want %d", got, want)
		}
	}
}

// holdSite runs one statement on the site and keeps its row locked until the returned function commits.
func (db testDB) holdSite(t *testing.T, sql string, site visits.Site) (commit func()) {
	t.Helper()
	tx, err := db.owner.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) }) // does nothing after a commit
	if _, err := tx.Exec(t.Context(), sql, site.ID); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestVisitWaitingForPauseIsNotCounted(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	db.visit(t, site, "ann")
	finishPause := db.holdSite(t, `UPDATE sites SET state = 'paused' WHERE site_id = $1`, site)
	var visit sync.WaitGroup
	visit.Go(func() {
		if got, err := db.api.RecordVisit(t.Context(), site, named(site, "bob")); err != nil || got != (Totals{1, 1, 30, 60}) {
			t.Errorf("visit = %+v, %v, want the totals from before the pause", got, err)
		}
	})
	db.waitForWaiting(t, 1)
	finishPause()
	visit.Wait()
	db.wantCounts(t, site, 1, 1)
	if windows := db.owner.count(t, `SELECT count(*) FROM visitor_windows WHERE site_id = $1`, site.ID); windows != 1 {
		t.Errorf("%d windows, want 1", windows)
	}
	if used := db.owner.count(t, `SELECT count(*) FROM traffic_limits WHERE address_hash = $1`, named(site, "bob").NetworkHash); used != 0 {
		t.Errorf("the visit used %d limits", used)
	}
}

func TestPauseDuringVisits(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	release := db.holdSite(t, `SELECT FROM sites WHERE site_id = $1 FOR NO KEY UPDATE`, site)
	var wg sync.WaitGroup
	wg.Go(func() { db.visitTogether(t, site, 50, func(i int) string { return fmt.Sprint("visitor ", i) }) })
	db.waitForWaiting(t, maxConns)
	wg.Go(func() {
		if err := db.owner.PauseSite(t.Context(), site.ID); err != nil {
			t.Errorf("pause: %v", err)
		}
	})
	db.waitForWaiting(t, maxConns+1)
	release()
	wg.Wait()

	// How many visits came first is up to the database, but each counted completely or not at all.
	views := int64(db.owner.count(t, `SELECT total_views FROM sites WHERE site_id = $1`, site.ID))
	if views == 50 {
		t.Error("every visit was counted, so none met the pause")
	}
	db.wantPaused(t, site, views)
	// The API may still have the site listed as active for up to a minute.
	db.visitTogether(t, site, 20, func(i int) string { return fmt.Sprint("later ", i) })
	db.wantPaused(t, site, views)

	if err := db.owner.ResumeSite(t.Context(), site.ID); err != nil {
		t.Fatal(err)
	}
	db.visit(t, site, "later 0")
	if got := db.owner.count(t, `SELECT total_views FROM sites WHERE site_id = $1`, site.ID); int64(got) != views+1 {
		t.Errorf("%d views after one more visit, want %d", got, views+1)
	}
}

// wantPaused checks that every counted visitor, and nobody else, left a window.
func (db testDB) wantPaused(t *testing.T, site visits.Site, views int64) {
	t.Helper()
	db.wantCounts(t, site, views, views)
	if windows := db.owner.count(t, `SELECT count(*) FROM visitor_windows WHERE site_id = $1`, site.ID); int64(windows) != views {
		t.Errorf("%d windows for %d views", windows, views)
	}
}

func TestStateChangesAreRefused(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	for _, tt := range []struct {
		state  string
		change func(context.Context, string) error
		want   string
	}{
		{"pending", db.owner.PauseSite, "the site is pending, not active"},
		{"pending", db.owner.ResumeSite, "the site is pending, not paused"},
		{"paused", db.owner.PauseSite, "the site is paused, not active"},
		{"active", db.owner.ResumeSite, "the site is active, not paused"},
	} {
		db.setState(t, site, tt.state)
		if err := tt.change(t.Context(), site.ID); err == nil || err.Error() != tt.want {
			t.Errorf("error = %v, want %q", err, tt.want)
		}
		if same := db.owner.count(t, `SELECT count(*) FROM sites WHERE site_id = $1 AND state = $2`, site.ID, tt.state); same != 1 {
			t.Errorf("a refused change altered a %s site", tt.state)
		}
	}
	if err := db.owner.PauseSite(t.Context(), "test-missing"); !errors.Is(err, visits.ErrUnknownSite) {
		t.Errorf("missing site: error = %v, want %v", err, visits.ErrUnknownSite)
	}
}
