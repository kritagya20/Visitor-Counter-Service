package store

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// The pause must wait for the visit ahead of it, and once the command has returned nothing more may count.
func TestPauseWaitsForVisitAhead(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	// PostgreSQL keeps the order only for a returning visitor. The check of a new visitor's foreign key already
	// locks the site's row lightly, and whoever has such a lock does not queue.
	db.visit(t, site, "ahead")
	release := db.holdSite(t, `SELECT FROM sites WHERE site_id = $1 FOR NO KEY UPDATE`, site)
	var wg sync.WaitGroup
	wg.Go(func() {
		if got, err := db.api.RecordVisit(t.Context(), site, named(site, "ahead")); err != nil || got.TotalViews != 2 {
			t.Errorf("the visit ahead of the pause = %+v, %v, want view 2", got, err)
		}
	})
	db.waitForWaiting(t, 1)
	var paused atomic.Bool
	wg.Go(func() {
		if err := db.owner.PauseSite(t.Context(), site.ID); err != nil {
			t.Errorf("pause: %v", err)
		}
		paused.Store(true)
	})
	db.waitForWaiting(t, 2)
	if paused.Load() {
		t.Error("the pause did not wait for the visit")
	}
	release()
	wg.Wait()
	db.wantCounts(t, site, 2, 1)
	if got := db.visit(t, site, "behind"); got.TotalViews != 2 {
		t.Errorf("a visit after the pause = %+v, want 2 views", got)
	}
	db.wantCounts(t, site, 2, 1)
	if used := db.owner.count(t, `SELECT count(*) FROM traffic_limits WHERE address_hash = $1`, named(site, "behind").NetworkHash); used != 0 {
		t.Errorf("the visit after the pause used %d limits", used)
	}
}

// Midnight in India passes while one address keeps visiting from four instances.
func TestMidnightPassesDuringVisits(t *testing.T) {
	db := openClockDB(t)
	site := db.addSite(t)
	midnight := time.Date(2029, 12, 31, 18, 30, 0, 0, time.UTC)
	db.setClock(t, midnight.Add(-time.Microsecond))
	db.useUp(t, "views_day", 400, midnight)
	pools := []*Store{db.api, db.openMore(t), db.openMore(t), db.openMore(t)}
	ctx, cancel := context.WithTimeout(t.Context(), 4*visitTimeout)
	defer cancel()
	var done atomic.Int64
	var wg sync.WaitGroup
	for i := range 400 {
		wg.Go(func() {
			if _, err := pools[i%4].RecordVisit(ctx, site, fromOffice("ann")); err != nil {
				t.Errorf("visit %d: %v", i, err)
			}
			done.Add(1)
		})
	}
	for done.Load() < 50 && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	db.setClock(t, midnight)
	wg.Wait()

	before := db.owner.count(t, `SELECT total_views FROM daily_totals WHERE day = '2029-12-31'`)
	after := db.owner.count(t, `SELECT total_views FROM daily_totals WHERE day = '2030-01-01'`)
	if before < 50 || before > 100 || after == 0 {
		t.Errorf("%d views before midnight and %d after, want 50 to 100 and some", before, after)
	}
	db.wantUsed(t, "views_day", "office", after, midnight.Add(24*time.Hour))
	db.wantCounts(t, site, int64(before+after), 1)
}

// A visitor whose expired window was renewed, and then refused by the cap, is left without a window too.
func TestReturningVisitorOverTheCap(t *testing.T) {
	db := openClockDB(t)
	db.setClock(t, noon)
	site := db.addSite(t)
	db.officeVisit(t, site, "ann", 1, 1)
	later := noon.Add(time.Hour)
	db.setClock(t, later)
	if _, err := db.owner.pool.Exec(t.Context(), `UPDATE traffic_limits SET used = 20, expires_at = $1 WHERE limit_type = 'uniques_window'`,
		later.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	db.officeVisit(t, site, "ann", 2, 1)
	if windows := db.owner.count(t, `SELECT count(*) FROM visitor_windows`); windows != 0 {
		t.Errorf("%d windows, want none", windows)
	}
	db.setClock(t, later.Add(time.Minute))
	db.officeVisit(t, site, "ann", 3, 2)
}

// The database must refuse a limit that the code misspells, or it would never end up in a test.
func TestUnknownLimitIsRefused(t *testing.T) {
	db := openTestDB(t)
	allowed, err := db.api.UseUnit(t.Context(), visits.Limit{Name: "typo", Max: 1, Period: time.Minute}, []byte("ann"))
	if err == nil || allowed || errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("allowed = %v, %v, want an error", allowed, err)
	}
}
