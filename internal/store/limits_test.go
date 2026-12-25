package store

import (
	"crypto/rand"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// use uses one unit and fails the test unless the answer is the expected one.
func (db testDB) use(t *testing.T, limit visits.Limit, address string, want bool) {
	t.Helper()
	if allowed, err := db.api.UseUnit(t.Context(), limit, []byte(address)); err != nil || allowed != want {
		t.Errorf("%s for %s: allowed = %v, %v, want %v", limit.Name, address, allowed, err, want)
	}
}

// wantUsed checks a stored limit: how much is used and when its period ends.
func (db testDB) wantUsed(t *testing.T, limitType, address string, used int, ends time.Time) {
	t.Helper()
	var gotUsed int
	var gotEnds time.Time
	if err := db.owner.pool.QueryRow(t.Context(), `SELECT used, expires_at FROM traffic_limits WHERE address_hash = $1 AND limit_type = $2`,
		[]byte(address), limitType).Scan(&gotUsed, &gotEnds); err != nil {
		t.Fatalf("read %s: %v", limitType, err)
	}
	if gotUsed != used || !gotEnds.Equal(ends) {
		t.Errorf("%s of %s: %d used until %v, want %d until %v", limitType, address, gotUsed, gotEnds.UTC(), used, ends)
	}
}

func TestMinuteStartsWithFirstRequest(t *testing.T) {
	for _, tt := range []struct {
		limit visits.Limit
		max   int
	}{{visits.VisitsPerMinute, 30}, {visits.ReadsPerMinute, 60}} {
		t.Run(tt.limit.Name, func(t *testing.T) {
			db := openClockDB(t)
			start := time.Date(2030, 1, 1, 6, 0, 0, 0, time.UTC)
			ends := start.Add(time.Minute)
			db.setClock(t, start)
			db.use(t, tt.limit, "ann", true)
			// Later requests, allowed or not, must not move the end of the minute.
			db.setClock(t, start.Add(30*time.Second))
			for range tt.max - 1 {
				db.use(t, tt.limit, "ann", true)
			}
			db.use(t, tt.limit, "ann", false)
			db.wantUsed(t, tt.limit.Name, "ann", tt.max, ends)
			db.setClock(t, ends.Add(-time.Microsecond))
			db.use(t, tt.limit, "ann", false)
			db.wantUsed(t, tt.limit.Name, "ann", tt.max, ends)

			db.setClock(t, ends)
			db.use(t, tt.limit, "ann", true)
			db.wantUsed(t, tt.limit.Name, "ann", 1, ends.Add(time.Minute))
		})
	}
}

func TestLimitsAreSeparate(t *testing.T) {
	db := openClockDB(t)
	for range visits.VisitsPerMinute.Max {
		db.use(t, visits.VisitsPerMinute, "ann", true)
	}
	db.use(t, visits.VisitsPerMinute, "ann", false)
	db.use(t, visits.VisitsPerMinute, "bob", true)
	db.use(t, visits.ReadsPerMinute, "ann", true)
}

// Two pools stand for two serverless instances, which share nothing but the database.
func TestSimultaneousRequestsShareLimit(t *testing.T) {
	db := openTestDB(t)
	pools := []*Store{db.api, openWith(t, "-c%20role%3Dcounter_api")}
	address := []byte(rand.Text())
	var allowed atomic.Int64
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() {
			<-start
			ok, err := pools[i%2].UseUnit(t.Context(), visits.VisitsPerMinute, address)
			if err != nil {
				t.Errorf("request %d: %v", i, err)
			}
			if ok {
				allowed.Add(1)
			}
		})
	}
	close(start)
	wg.Wait()
	if got := allowed.Load(); got != 30 {
		t.Errorf("%d of 100 requests were allowed, want 30", got)
	}
}
