package api

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// fakeDB returns fixed results and remembers what it was asked.
type fakeDB struct {
	err, loadErr, recordErr, totalsErr error
	pings, loads, reads                int
	visitors                           [][]byte
	referrers                          []string

	limitErr error
	refuse   bool     // no unit is left
	used     []string // names of the limits that were asked

	public, broken      bool
	keyHash             []byte // the right one
	accessErr, statsErr error
	accesses            int
	ranges              [][2]*time.Time // that were read
}

func (f *fakeDB) UseUnit(_ context.Context, limit visits.Limit, _ []byte) (bool, error) {
	f.used = append(f.used, limit.Name)
	return !f.refuse && f.limitErr == nil, f.limitErr
}

func (f *fakeDB) Ping(context.Context) error {
	f.pings++
	return f.err
}

func (f *fakeDB) VerifiedSites(context.Context) ([]visits.Site, error) {
	f.loads++
	return []visits.Site{
		{ID: "portfolio", Origin: testOrigin, WindowMinutes: 60},
		{ID: "resting", Origin: testOrigin, WindowMinutes: 60, Paused: true},
	}, f.loadErr
}

func (f *fakeDB) SiteTotals(context.Context, string) (store.Totals, error) {
	f.reads++
	return store.Totals{TotalViews: 5, UniqueVisitors: 2, RefreshSeconds: 30, WindowMinutes: 60}, f.totalsErr
}

func (f *fakeDB) ReadAccess(_ context.Context, _ string, keyHash []byte) (public, allowed bool, err error) {
	f.accesses++
	return f.public, f.public || (keyHash != nil && bytes.Equal(keyHash, f.keyHash)), f.accessErr
}

func (f *fakeDB) Stats(_ context.Context, _ string, from, to *time.Time) (store.Stats, error) {
	f.ranges = append(f.ranges, [2]*time.Time{from, to})
	if f.broken {
		panic("a bug in the store")
	}
	return store.Stats{Days: []store.Day{{Day: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)}}}, f.statsErr
}

func (f *fakeDB) RecordVisit(_ context.Context, _ visits.Site, visitor visits.Visitor) (store.Totals, error) {
	f.visitors = append(f.visitors, visitor.Hash)
	f.referrers = append(f.referrers, visitor.Referrer)
	return store.Totals{TotalViews: 5, UniqueVisitors: 2, RefreshSeconds: 30, WindowMinutes: 60}, f.recordErr
}

func TestRoutes(t *testing.T) {
	const cached = "public, max-age=0, s-maxage=15"
	tests := []struct {
		name, method, target string
		dbErr                error
		wantStatus           int
		wantBody, wantCache  string
		wantPings            int
	}{
		{"healthy", "GET", "/health", nil, http.StatusOK, "ok", cached, 1},
		{"database down hides the cause", "GET", "/health", errors.New("secret detail"), http.StatusServiceUnavailable, "unavailable", "no-store", 1},
		{"unknown parameter skips the database", "GET", "/health?x=1", nil, http.StatusBadRequest, "bad request", "no-store", 0},
		{"wrong method", "POST", "/health", nil, http.StatusMethodNotAllowed, "Method Not Allowed\n", "no-store", 0},
		{"unknown path", "GET", "/nothing", nil, http.StatusNotFound, "404 page not found\n", "no-store", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := &fakeDB{err: tt.dbErr}
			rec := httptest.NewRecorder()
			New(db, []byte("key"), slog.New(slog.DiscardHandler)).ServeHTTP(rec, httptest.NewRequest(tt.method, tt.target, nil))

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if rec.Body.String() != tt.wantBody {
				t.Errorf("body = %q, want %q", rec.Body, tt.wantBody)
			}
			if got := rec.Header().Get("Cache-Control"); got != tt.wantCache {
				t.Errorf("Cache-Control = %q, want %q", got, tt.wantCache)
			}
			if db.pings != tt.wantPings {
				t.Errorf("pings = %d, want %d", db.pings, tt.wantPings)
			}
		})
	}
}

func TestRouterAnswersAreNotCached(t *testing.T) {
	for _, tt := range []struct {
		name, method, target string
		wantStatus           int
		wantAllow            string
	}{
		{"unknown path", "GET", "/nothing", 404, ""},
		{"wrong method on health", "POST", "/health", 405, "GET, HEAD"},
		{"wrong method on visits", "GET", "/v1/sites/portfolio/visits", 405, "POST"},
		{"untidy path", "GET", "//health", 307, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			New(&fakeDB{}, []byte("key"), slog.New(slog.DiscardHandler)).ServeHTTP(rec, httptest.NewRequest(tt.method, "http://localhost"+tt.target, nil))
			if rec.Code != tt.wantStatus || rec.Header().Get("Allow") != tt.wantAllow {
				t.Errorf("status = %d, Allow = %q, want %d and %q", rec.Code, rec.Header().Get("Allow"), tt.wantStatus, tt.wantAllow)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", got)
			}
		})
	}
}

// Encoded letters would give a cache hundreds of names for the same answer.
func TestHealthRefusesEncodedPaths(t *testing.T) {
	for _, target := range []string{"/%68ealth", "/h%65alth", "/healt%68"} {
		db := &fakeDB{}
		rec := httptest.NewRecorder()
		New(db, []byte("key"), slog.New(slog.DiscardHandler)).ServeHTTP(rec, httptest.NewRequest("GET", target, nil))
		if rec.Code != http.StatusBadRequest || rec.Header().Get("Cache-Control") != "no-store" || db.pings != 0 {
			t.Errorf("%s: status = %d, Cache-Control = %q, pings = %d", target, rec.Code, rec.Header().Get("Cache-Control"), db.pings)
		}
	}
}
