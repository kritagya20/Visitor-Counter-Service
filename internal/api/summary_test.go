package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

func TestSummary(t *testing.T) {
	const (
		path     = "/v1/sites/portfolio/summary"
		totals   = `{"siteId":"portfolio","totalViews":5,"uniqueVisitors":2,"refreshSeconds":30,"windowMinutes":60}`
		badInput = `{"error":"bad_request"}`
		unknown  = `{"error":"unknown_site"}`
		internal = `{"error":"internal"}`
	)
	dbErr := errors.New("secret detail")
	want := readContract(t)
	statuses := map[string]bool{}
	for _, tt := range []struct {
		name, target       string
		loadErr, totalsErr error
		wantStatus         int
		wantBody           string
		wantLoads          int
		wantReads          int
		change             func(*fakeDB, http.Header)
	}{
		{"totals", path, nil, nil, 200, totals, 1, 1, nil},
		{"paused site", "/v1/sites/resting/summary", nil, nil, 200, strings.Replace(totals, "portfolio", "resting", 1), 1, 1, nil},
		{"unknown parameter", path + "?a=1", nil, nil, 400, badInput, 0, 0, nil},
		{"encoded site", "/v1/sites/portfoli%6F/summary", nil, nil, 400, badInput, 0, 0, nil},
		{"encoded site, small letter", "/v1/sites/portfoli%6f/summary", nil, nil, 400, badInput, 0, 0, nil},
		{"encoded route", "/v1/sites/portfolio/%73ummary", nil, nil, 400, badInput, 0, 0, nil},
		{"encoded slash", "/v1/sites/portfolio%2F/summary", nil, nil, 400, badInput, 0, 0, nil},
		{"malformed site", "/v1/sites/Bad_ID/summary", nil, nil, 404, unknown, 0, 0, nil},
		{"unknown site", "/v1/sites/other/summary", nil, nil, 404, unknown, 1, 0, nil},
		{"site removed meanwhile", path, nil, visits.ErrUnknownSite, 404, unknown, 1, 1, nil},
		{"sites cannot be loaded", path, dbErr, nil, 500, internal, 1, 0, nil},
		{"totals cannot be read", path, nil, dbErr, 500, internal, 1, 1, nil},
		{"over the limit", path, nil, nil, 429, `{"error":"rate_limited"}`, 1, 0, func(db *fakeDB, _ http.Header) { db.refuse = true }},
		{"limit cannot be checked", path, nil, nil, 500, internal, 1, 0, func(db *fakeDB, _ http.Header) { db.limitErr = dbErr }},
		// Without an address there is nothing to limit.
		{"no address", path, nil, nil, 500, internal, 1, 0, func(_ *fakeDB, h http.Header) { h.Del(ipHeader) }},
		{"two addresses", path, nil, nil, 500, internal, 1, 0, func(_ *fakeDB, h http.Header) { h.Add(ipHeader, "203.0.113.8") }},
		{"bad address", path, nil, nil, 500, internal, 1, 0, func(_ *fakeDB, h http.Header) { h.Set(ipHeader, "203.0.113.7, 203.0.113.8") }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := &fakeDB{loadErr: tt.loadErr, totalsErr: tt.totalsErr}
			r := summaryRequest(tt.target)
			if tt.change != nil {
				tt.change(db, r.Header)
			}
			r.Header.Set("Origin", "https://another.example")
			var logs bytes.Buffer
			rec := httptest.NewRecorder()
			New(db, []byte("key"), slog.New(slog.NewJSONHandler(&logs, nil))).ServeHTTP(rec, r)
			statuses[strconv.Itoa(rec.Code)] = true

			if body := strings.TrimSpace(rec.Body.String()); rec.Code != tt.wantStatus || body != tt.wantBody {
				t.Errorf("answer = %d %s, want %d %s", rec.Code, body, tt.wantStatus, tt.wantBody)
			}
			wantCache := "no-store"
			if tt.wantStatus == 200 {
				wantCache = "public, max-age=0, s-maxage=15"
			}
			wantSummaryHeaders(t, rec, wantCache)
			if db.loads != tt.wantLoads || db.reads != tt.wantReads || len(db.visitors) != 0 {
				t.Errorf("loads = %d, reads = %d, visits = %d, want %d, %d and 0", db.loads, db.reads, len(db.visitors), tt.wantLoads, tt.wantReads)
			}
			if (tt.wantStatus == 500) != strings.Contains(logs.String(), "ERROR") || strings.Contains(logs.String(), "203.0.113") {
				t.Errorf("status %d logged: %s", tt.wantStatus, &logs)
			}
		})
	}
	paused := httptest.NewRecorder()
	Paused(slog.New(slog.DiscardHandler)).ServeHTTP(paused, summaryRequest(path))
	wantSummaryHeaders(t, paused, "no-store")
	statuses[strconv.Itoa(paused.Code)] = true
	if got := slices.Sorted(maps.Keys(statuses)); !slices.Equal(got, want.summary) {
		t.Errorf("returned %v, but openapi.yaml lists %v", got, want.summary)
	}
}

// summaryRequest builds a valid read, with the address header that Vercel adds.
func summaryRequest(target string) *http.Request {
	r := httptest.NewRequest("GET", target, nil)
	r.Header.Set(ipHeader, "203.0.113.7")
	return r
}

// wantSummaryHeaders checks what lets one cached copy serve every website.
func wantSummaryHeaders(t *testing.T, rec *httptest.ResponseRecorder, cacheControl string) {
	t.Helper()
	for name, want := range map[string]string{
		"Cache-Control":               cacheControl,
		"Access-Control-Allow-Origin": "*",
		"Vary":                        "",
		"Content-Type":                "application/json",
	} {
		if got := strings.Join(rec.Header().Values(name), ", "); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestSummaryFieldsMatchContract(t *testing.T) {
	rec := httptest.NewRecorder()
	New(&fakeDB{}, []byte("key"), slog.New(slog.DiscardHandler)).ServeHTTP(rec, summaryRequest("/v1/sites/portfolio/summary"))
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if got, want := slices.Sorted(maps.Keys(body)), readContract(t).totalsFields; !slices.Equal(got, want) {
		t.Errorf("summary has the fields %v, want %v", got, want)
	}
}

// panickingTotals fails after the site was found.
type panickingTotals struct{ *fakeDB }

func (panickingTotals) SiteTotals(context.Context, string) (store.Totals, error) { panic("failed") }

func TestSummaryHeadersAfterPanic(t *testing.T) {
	rec := httptest.NewRecorder()
	New(panickingTotals{&fakeDB{}}, []byte("key"), slog.New(slog.DiscardHandler)).ServeHTTP(rec, summaryRequest("/v1/sites/portfolio/summary"))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
	wantSummaryHeaders(t, rec, "no-store")
}

func TestSummaryOverHTTP(t *testing.T) {
	s, sites := startService(t, 2)
	s.post(t, sites[0], "203.0.113.7", "Firefox", nil).totals(t)
	want := totalsResponse{sites[0].id, 1, 1, 45, 90}
	for _, state := range []string{"active", "paused"} {
		s.setState(t, sites[0], state)
		s.start(t) // a fresh copy reads the new state at once
		for range 3 {
			if got := s.send(t, "GET", "/v1/sites/"+sites[0].id+"/summary"); got.totals(t) != want {
				t.Errorf("%s site = %s, want %+v", state, got.body, want)
			}
		}
	}
	head := s.send(t, "HEAD", "/v1/sites/"+sites[0].id+"/summary")
	if head.status != 200 || head.body != "" || head.header.Get("Cache-Control") != "public, max-age=0, s-maxage=15" {
		t.Errorf("HEAD = %d %q %v", head.status, head.body, head.header)
	}
	s.wantCounts(t, sites[0], 1, 1)

	s.setState(t, sites[1], "pending")
	s.start(t)
	if got := s.send(t, "GET", "/v1/sites/"+sites[1].id+"/summary"); got.status != 404 {
		t.Errorf("pending site = %d %s, want 404", got.status, got.body)
	}
}

func TestStartingCountsOverHTTP(t *testing.T) {
	s, sites := startService(t, 1)
	for i := range 10 {
		s.post(t, sites[0], fmt.Sprint("203.0.113.", i%4), "Firefox", nil).totals(t)
	}
	if _, err := s.owner.Exec(t.Context(), `UPDATE sites SET starting_views = 1000, starting_uniques = 200 WHERE site_id = $1`, sites[0].id); err != nil {
		t.Fatal(err)
	}
	// The same copy of the API keeps running, because the numbers are not held in memory.
	want := totalsResponse{sites[0].id, 1011, 204, 45, 90}
	if got := s.post(t, sites[0], "203.0.113.0", "Firefox", nil).totals(t); got != want {
		t.Errorf("visit = %+v, want %+v", got, want)
	}
	if got := s.send(t, "GET", "/v1/sites/"+sites[0].id+"/summary").totals(t); got != want {
		t.Errorf("summary = %+v, want %+v", got, want)
	}
	s.wantCounts(t, sites[0], 11, 4)
}
