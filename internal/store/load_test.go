package store

import (
	"context"
	"crypto/rand"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// openNamed connects as the API's account, under a name that finds its connections again.
func openNamed(t *testing.T) (*Store, string) {
	t.Helper()
	name := "test-" + rand.Text()
	return openWith(t, "-c%20role%3Dcounter_api%20-c%20application_name%3D"+name), name
}

// Several serverless instances share one small database, so none may take many connections.
func TestVisitsShareFourConnections(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	var name string
	db.api, name = openNamed(t)

	tx, err := db.owner.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `SELECT FROM sites WHERE site_id = $1 FOR NO KEY UPDATE`, site.ID); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() { db.visitTogether(t, site, 50, func(i int) string { return fmt.Sprint("visitor ", i) }) })
	// The held visits take every connection that the pool allows.
	for end := time.Now().Add(5 * time.Second); db.api.pool.Stat().AcquiredConns() < db.api.pool.Stat().MaxConns(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the visits never filled the pool")
		}
	}
	if got := db.owner.count(t, `SELECT count(*) FROM pg_stat_activity WHERE application_name = $1`, name); got != 4 {
		t.Errorf("%d connections, want 4", got)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	db.wantCounts(t, site, 50, 50)
}

// A visit whose connection breaks during COMMIT may or may not count, but the numbers must still agree.
func TestCountsAgreeWhenConnectionsBreakUnderLoad(t *testing.T) {
	db := openTestDB(t)
	site := db.addSite(t)
	var name string
	db.api, name = openNamed(t)

	const visitors = 400
	var saved, failed atomic.Int64
	done := make(chan struct{})
	var wg sync.WaitGroup
	for i := range visitors {
		wg.Go(func() {
			if _, err := db.api.RecordVisit(t.Context(), site, named(site, fmt.Sprint("visitor ", i))); err != nil {
				failed.Add(1)
			} else {
				saved.Add(1)
			}
		})
	}
	go func() {
		wg.Wait()
		close(done)
	}()
	// Break every connection each time 20 more visits were saved, so both outcomes happen on any machine.
	next := int64(20)
	for running := true; running; {
		select {
		case <-done:
			running = false
		case <-time.After(time.Millisecond):
			if saved.Load() >= next {
				db.owner.count(t, `SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE application_name = $1`, name)
				next = saved.Load() + 20
			}
		}
	}
	// A broken connection may still be finishing its COMMIT, so wait until the database has ended them all.
	db.api.Close()
	for end := time.Now().Add(5 * time.Second); db.owner.count(t, `SELECT count(*) FROM pg_stat_activity WHERE application_name = $1`, name) > 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("connections are still open")
		}
	}
	if saved.Load() == 0 || failed.Load() == 0 {
		t.Fatalf("%d visits saved and %d failed, so nothing was proved", saved.Load(), failed.Load())
	}

	views := int64(db.owner.count(t, `SELECT total_views FROM sites WHERE site_id = $1`, site.ID))
	if views < saved.Load() || views > visitors {
		t.Errorf("%d views, want at least the %d that were confirmed and at most %d", views, saved.Load(), visitors)
	}
	db.wantCounts(t, site, views, views) // every visitor was different
	if windows := db.owner.count(t, `SELECT count(*) FROM visitor_windows WHERE site_id = $1`, site.ID); int64(windows) != views {
		t.Errorf("%d windows for %d views", windows, views)
	}
	t.Logf("%d confirmed, %d failed, %d counted", saved.Load(), failed.Load(), views)
}
