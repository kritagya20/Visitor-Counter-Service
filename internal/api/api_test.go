package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// fakeDB returns fixed results and remembers what it was asked.
type fakeDB struct {
	err, loadErr, recordErr error
	pings, loads            int
	visitors                [][]byte
}

func (f *fakeDB) Ping(context.Context) error {
	f.pings++
	return f.err
}

func (f *fakeDB) ActiveSites(context.Context) ([]visits.Site, error) {
	f.loads++
	return []visits.Site{{ID: "portfolio", Origin: testOrigin, WindowMinutes: 60}}, f.loadErr
}

func (f *fakeDB) RecordVisit(_ context.Context, _ visits.Site, visitorHash []byte) (store.Totals, error) {
	f.visitors = append(f.visitors, visitorHash)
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
		{"wrong method", "POST", "/health", nil, http.StatusMethodNotAllowed, "Method Not Allowed\n", "", 0},
		{"unknown path", "GET", "/nothing", nil, http.StatusNotFound, "404 page not found\n", "", 0},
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
