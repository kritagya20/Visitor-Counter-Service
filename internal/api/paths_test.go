package api

import (
	"bytes"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
)

// Each bad path must get the endpoint's usual error, without a redirect or a query.
func TestBadPathsAreRefused(t *testing.T) {
	const (
		visit   = "POST /v1/sites/{siteId}/visits"
		summary = "GET /v1/sites/{siteId}/summary"
		stats   = "GET /v1/sites/{siteId}/stats"
		unknown = `{"error":"unknown_site"}`
		encoded = `{"error":"bad_request"}`
		noRoute = "404 page not found"
	)
	for _, tt := range []struct {
		method, target string
		wantStatus     int
		wantBody       string
		wantRoute      string
	}{
		{"POST", "/v1/sites/./visits", 404, unknown, visit},
		{"POST", "/v1/sites/../visits", 404, unknown, visit},
		{"POST", "/v1/sites//visits", 404, unknown, visit},
		{"GET", "/v1/sites/./summary", 404, unknown, summary},
		{"GET", "/v1/sites/../summary", 404, unknown, summary},
		{"GET", "/v1/sites//summary", 404, unknown, summary},
		{"GET", "/v1/sites/./stats", 404, unknown, stats},
		{"GET", "/v1/sites/../stats?from=2026-12-01&to=2026-12-02", 404, unknown, stats},
		{"GET", "/v1/sites/portfoli%6F/stats", 400, encoded, stats},
		{"GET", "/v1/sites/portfolio/stat%73", 400, encoded, stats},

		{"POST", "/v1/sites/portfolio//visits", 404, noRoute, ""},
		{"POST", "/v1//sites/portfolio/visits", 404, noRoute, ""},
		{"GET", "/v1/sites/portfolio/./summary", 404, noRoute, ""},
		{"GET", "/v1/sites/other/../portfolio/summary", 404, noRoute, ""},
		{"GET", "/v1/../health", 404, noRoute, ""},
		{"GET", "/v1/sites/portfolio/summary/", 404, noRoute, ""},

		{"POST", "/v1/sites/portfoli%6F/visits", 400, encoded, visit},
		{"POST", "/v1/sites/portfoli%6f/visits", 400, encoded, visit},
		{"POST", "/v1/sites/portfolio/%76isits", 400, encoded, visit},
		{"POST", "/v1/sites/portfolio%2F/visits", 400, encoded, visit},
		{"POST", "/v1/sites/%2E%2E/visits", 400, encoded, visit},
		{"POST", "/v1/sites/../%76isits", 400, encoded, visit},
		{"GET", "/v1/sites/%2E/summary", 400, encoded, summary},
		{"GET", "/v1/sites//%73ummary", 400, encoded, summary},
		{"GET", "/%761/sites/../summary", 400, encoded, summary},
		{"POST", "/%76%31/sites//visits", 400, encoded, visit},
		{"GET", "/v1%2Fsites/../summary", 404, noRoute, ""},
	} {
		t.Run(tt.method+" "+tt.target, func(t *testing.T) {
			db := &fakeDB{}
			var logs bytes.Buffer
			r := visitRequest("http://localhost"+tt.target, "")
			r.Method = tt.method
			rec := httptest.NewRecorder()
			New(db, []byte("key"), slog.New(slog.NewJSONHandler(&logs, nil))).ServeHTTP(rec, r)

			if body := strings.TrimSpace(rec.Body.String()); rec.Code != tt.wantStatus || body != tt.wantBody {
				t.Errorf("answer = %d %s, want %d %s", rec.Code, body, tt.wantStatus, tt.wantBody)
			}
			header := rec.Header()
			if header.Get("Location") != "" || header.Get("Cache-Control") != "no-store" {
				t.Errorf("Location = %q, Cache-Control = %q, want none and no-store", header.Get("Location"), header.Get("Cache-Control"))
			}
			wantVary := ""
			switch tt.wantRoute {
			case visit, summary:
				wantVary = "Origin"
			}
			if header.Get("Vary") != wantVary || header.Get("Access-Control-Allow-Origin") != "" {
				t.Errorf("Vary = %q, allowed origin = %q, want %q and none", header.Get("Vary"), header.Get("Access-Control-Allow-Origin"), wantVary)
			}
			if lines := logLines(t, logs.String()); len(lines) != 1 || lines[0]["route"] != tt.wantRoute || lines[0]["status"] != float64(tt.wantStatus) {
				t.Errorf("log = %s, want one line with route %q and status %d", &logs, tt.wantRoute, tt.wantStatus)
			}
			if len(db.visitors)+db.loads+db.reads+db.pings > 0 {
				t.Error("a refused path reached the database")
			}
		})
	}
}
