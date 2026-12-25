package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
)

// waitFor checks a condition until it holds.
func waitFor(t *testing.T, what string, ready func() bool) {
	t.Helper()
	for end := time.Now().Add(4 * time.Second); !ready(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("gave up waiting until %s", what)
		}
	}
}

// Visitors of two sites leave while every visit is held up in the database.
func TestVisitorsLeavingTogether(t *testing.T) {
	const perSite = 40
	tests := map[string]struct {
		options                  string
		release                  bool // let the held visits finish
		wantViews, wantOneUnique int64
		wantStatus               float64
	}{
		"visits finish": {"", true, perSite, 10, 200},
		"visits fail":   {"%20-c%20lock_timeout%3D50ms", false, 0, 0, 500},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s, sites := startService(t, 2)
			db, err := store.Open(t.Context(), os.Getenv("TEST_DATABASE_URL")+"&options=-c%20role%3Dcounter_api"+tt.options)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			logs := &lockedBuffer{}
			h := New(db, s.hashKey, slog.New(slog.NewJSONHandler(logs, nil)))
			var arrived, left atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				arrived.Add(1)
				defer context.AfterFunc(r.Context(), func() { left.Add(1) })()
				h.ServeHTTP(w, r)
			}))
			defer server.Close()
			s.url = server.URL

			tx, err := s.owner.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, err := tx.Exec(t.Context(), `SELECT FROM sites WHERE site_id = ANY($1) FOR NO KEY UPDATE`, []string{sites[0].id, sites[1].id}); err != nil {
				t.Fatal(err)
			}

			// Every second visitor leaves. The first site sees 40 visitors, the second sees 10 four times.
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			var wg sync.WaitGroup
			for i := range perSite {
				for n, address := range []string{fmt.Sprint("203.0.113.", i), fmt.Sprint("198.51.100.", i%10)} {
					wg.Go(func() {
						r := httptest.NewRequest("POST", s.url+"/v1/sites/"+sites[n].id+"/visits", nil)
						r.RequestURI = "" // a client may not set it
						r.Header.Set("Origin", sites[n].origin)
						r.Header.Set(ipHeader, address)
						r.Header.Set("User-Agent", "Firefox")
						leaves := i%2 == 0
						if leaves {
							r = r.WithContext(ctx)
						}
						response, err := client.Do(r)
						if err == nil {
							_ = response.Body.Close()
						}
						if !leaves && err != nil {
							t.Errorf("a visitor who stayed got no answer: %v", err)
						}
					})
				}
			}
			waitFor(t, "all visits arrived", func() bool { return arrived.Load() == 2*perSite })
			leave()
			if tt.release {
				waitFor(t, "the server noticed who left", func() bool { return left.Load() == perSite })
				if err := tx.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			wg.Wait()
			server.Close() // waits for the visits that nobody waits for
			_ = tx.Rollback(t.Context())

			s.wantCounts(t, sites[0], tt.wantViews, tt.wantViews)
			s.wantCounts(t, sites[1], tt.wantViews, tt.wantOneUnique)
			finished := 0
			for _, line := range logLines(t, logs.String()) {
				if line["msg"] == "request finished" && line["status"] == tt.wantStatus {
					finished++
				}
			}
			if finished != 2*perSite {
				t.Errorf("%d visits ended with status %v, want %d", finished, tt.wantStatus, 2*perSite)
			}

			// Nothing may stay locked or taken after the visitors are gone.
			s.start(t)
			got := s.post(t, sites[1], "198.51.100.200", "Firefox", nil).totals(t)
			if got.TotalViews != tt.wantViews+1 || got.UniqueVisitors != tt.wantOneUnique+1 {
				t.Errorf("next visit returned %+v", got)
			}
		})
	}
}
