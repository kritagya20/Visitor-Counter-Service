package api

import (
	"bytes"
	"context"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

const testOrigin = "https://example.com"

// visitRequest builds a valid visit, which each test then changes.
func visitRequest(target, body string) *http.Request {
	r := httptest.NewRequest("POST", target, strings.NewReader(body))
	r.Header.Set("Origin", testOrigin)
	r.Header.Set(ipHeader, "203.0.113.7")
	r.Header.Set("User-Agent", "Firefox")
	return r
}

func TestRecordVisit(t *testing.T) {
	const path = "/v1/sites/portfolio/visits"
	dbErr := errors.New("secret detail")
	tests := []struct {
		name         string
		target, body string
		change       func(*http.Request)
		loadErr      error
		recordErr    error
		limitErr     error
		totalsErr    error
		refuse       bool
		wantStatus   int
		wantBody     string
		wantVisits   int
		wantLoads    int
		wantReads    int
	}{
		{name: "counted", target: path, wantStatus: 200, wantVisits: 1, wantLoads: 1,
			wantBody: `{"siteId":"portfolio","totalViews":5,"uniqueVisitors":2,"refreshSeconds":30,"windowMinutes":60}`},
		{name: "largest body", target: path, body: `{"referrer":""}` + strings.Repeat(" ", 2048-15), wantStatus: 200, wantVisits: 1, wantLoads: 1},
		{name: "largest body, not JSON", target: path, body: strings.Repeat("a", 2048), wantStatus: 400, wantBody: `{"error":"bad_request"}`},
		{name: "valid body too large", target: path, body: `{"referrer":""}` + strings.Repeat(" ", 2049-15), wantStatus: 413, wantBody: `{"error":"body_too_large"}`},
		{name: "body too large", target: path, body: strings.Repeat("a", 2049), wantStatus: 413, wantBody: `{"error":"body_too_large"}`},
		{name: "unknown parameter", target: path + "?a=1", wantStatus: 400, wantBody: `{"error":"bad_request"}`},
		{name: "malformed site", target: "/v1/sites/Bad_ID/visits", wantStatus: 404, wantBody: `{"error":"unknown_site"}`},
		{name: "unknown site", target: "/v1/sites/other/visits", wantStatus: 404, wantBody: `{"error":"unknown_site"}`, wantLoads: 1},
		{name: "paused site", target: "/v1/sites/resting/visits", wantStatus: 200, wantLoads: 1, wantReads: 1,
			wantBody: `{"siteId":"resting","totalViews":5,"uniqueVisitors":2,"refreshSeconds":30,"windowMinutes":60}`},
		{name: "paused site, other origin", target: "/v1/sites/resting/visits", change: func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") },
			wantStatus: 403, wantBody: `{"error":"origin_not_allowed"}`, wantLoads: 1},
		{name: "other origin", target: path, change: func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") },
			wantStatus: 403, wantBody: `{"error":"origin_not_allowed"}`, wantLoads: 1},
		{name: "no origin", target: path, change: func(r *http.Request) { r.Header.Del("Origin") },
			wantStatus: 403, wantBody: `{"error":"origin_not_allowed"}`, wantLoads: 1},
		{name: "no IP header", target: path, change: func(r *http.Request) { r.Header.Del(ipHeader) },
			wantStatus: 500, wantBody: `{"error":"internal"}`, wantLoads: 1},
		{name: "two IP headers", target: path, change: func(r *http.Request) { r.Header.Add(ipHeader, "203.0.113.8") },
			wantStatus: 500, wantBody: `{"error":"internal"}`, wantLoads: 1},
		{name: "bad IP header", target: path, change: func(r *http.Request) { r.Header.Set(ipHeader, "203.0.113.7, 203.0.113.8") },
			wantStatus: 500, wantBody: `{"error":"internal"}`, wantLoads: 1},
		{name: "bot", target: path, change: func(r *http.Request) { r.Header.Set("User-Agent", "Googlebot/2.1") }, wantStatus: 200, wantLoads: 1, wantReads: 1,
			wantBody: `{"siteId":"portfolio","totalViews":5,"uniqueVisitors":2,"refreshSeconds":30,"windowMinutes":60}`},
		{name: "bot without totals", target: path, change: func(r *http.Request) { r.Header.Del("User-Agent") }, totalsErr: dbErr,
			wantStatus: 500, wantBody: `{"error":"internal"}`, wantLoads: 1, wantReads: 1},
		{name: "bot over the limit", target: path, change: func(r *http.Request) { r.Header.Set("User-Agent", "Googlebot/2.1") }, refuse: true,
			wantStatus: 429, wantBody: `{"error":"rate_limited"}`, wantLoads: 1},
		{name: "bot from another origin", target: path, change: func(r *http.Request) {
			r.Header.Set("User-Agent", "Googlebot/2.1")
			r.Header.Set("Origin", "https://evil.example")
		}, wantStatus: 403, wantBody: `{"error":"origin_not_allowed"}`, wantLoads: 1},
		{name: "over the limit", target: path, refuse: true, wantStatus: 429, wantBody: `{"error":"rate_limited"}`, wantLoads: 1},
		{name: "limit cannot be checked", target: path, limitErr: dbErr, wantStatus: 500, wantBody: `{"error":"internal"}`, wantLoads: 1},
		{name: "sites cannot be loaded", target: path, loadErr: dbErr, wantStatus: 500, wantBody: `{"error":"internal"}`, wantLoads: 1},
		{name: "visit cannot be saved", target: path, recordErr: dbErr, wantStatus: 500, wantBody: `{"error":"internal"}`, wantVisits: 1, wantLoads: 1},
		{name: "site removed meanwhile", target: path, recordErr: visits.ErrUnknownSite, wantStatus: 404, wantBody: `{"error":"unknown_site"}`, wantVisits: 1, wantLoads: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := &fakeDB{loadErr: tt.loadErr, recordErr: tt.recordErr, limitErr: tt.limitErr, totalsErr: tt.totalsErr, refuse: tt.refuse}
			r := visitRequest(tt.target, tt.body)
			if tt.change != nil {
				tt.change(r)
			}
			var logs bytes.Buffer
			rec := httptest.NewRecorder()
			New(db, []byte("key"), slog.New(slog.NewJSONHandler(&logs, nil))).ServeHTTP(rec, r)

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if got := strings.TrimSpace(rec.Body.String()); tt.wantBody != "" && got != tt.wantBody {
				t.Errorf("body = %s, want %s", got, tt.wantBody)
			}
			if len(db.visitors) != tt.wantVisits || db.loads != tt.wantLoads || db.reads != tt.wantReads {
				t.Errorf("visits = %d, loads = %d, reads = %d, want %d, %d and %d", len(db.visitors), db.loads, db.reads, tt.wantVisits, tt.wantLoads, tt.wantReads)
			}
			// Only a visit that passed every other check uses a unit.
			if reached := tt.wantVisits > 0 || tt.wantReads > 0 || tt.refuse || tt.limitErr != nil; reached != (len(db.used) == 1) {
				t.Errorf("limits used = %v", db.used)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", got)
			}
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" && got != testOrigin {
				t.Errorf("Access-Control-Allow-Origin = %q", got)
			}
			if got := rec.Header().Get("Vary"); got != "Origin" {
				t.Errorf("Vary = %q, want Origin", got)
			}
			if (tt.wantStatus == 200 || tt.wantStatus == 429) && rec.Header().Get("Access-Control-Allow-Origin") != testOrigin {
				t.Error("the site's own page cannot read the response")
			}
			if strings.Contains(logs.String(), "203.0.113") {
				t.Errorf("log contains an IP address: %s", &logs)
			}
			if (tt.wantStatus == 500) != strings.Contains(logs.String(), "ERROR") {
				t.Errorf("status %d logged: %s", tt.wantStatus, &logs)
			}
		})
	}
}

func TestVisitorIdentityIgnoresForgedHeaders(t *testing.T) {
	db := &fakeDB{}
	h := New(db, []byte("key"), slog.New(slog.DiscardHandler))
	send := func(change func(*http.Request)) {
		r := visitRequest("/v1/sites/portfolio/visits", "")
		change(r)
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	send(func(*http.Request) {})
	send(func(r *http.Request) {
		r.Header.Set("X-Forwarded-For", "198.51.100.1")
		r.Header.Set("X-Real-Ip", "198.51.100.1")
	})
	send(func(r *http.Request) { r.Header.Set("User-Agent", "Chrome") })

	if len(db.visitors) != 3 {
		t.Fatalf("visits = %d, want 3", len(db.visitors))
	}
	if !bytes.Equal(db.visitors[0], db.visitors[1]) {
		t.Error("a forged address header changed the visitor")
	}
	if bytes.Equal(db.visitors[0], db.visitors[2]) {
		t.Error("another browser is the same visitor")
	}
}

// slowDB waits in the middle of a visit until the test lets it go on.
type slowDB struct {
	fakeDB
	started, resume chan struct{}
	limit           time.Duration
}

func (s *slowDB) RecordVisit(ctx context.Context, site visits.Site, visitor visits.Visitor) (store.Totals, error) {
	if deadline, ok := ctx.Deadline(); ok {
		s.limit = time.Until(deadline)
	}
	close(s.started)
	<-s.resume
	if ctx.Err() != nil {
		return store.Totals{}, ctx.Err()
	}
	return s.fakeDB.RecordVisit(ctx, site, visitor)
}

func TestVisitCountsWhenVisitorLeaves(t *testing.T) {
	db := &slowDB{started: make(chan struct{}), resume: make(chan struct{})}
	var logs, serverLog bytes.Buffer
	h := New(db, []byte("key"), slog.New(slog.NewJSONHandler(&logs, nil)))
	left := make(chan struct{})
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		context.AfterFunc(r.Context(), func() { close(left) }) // the server noticed that the client is gone
		h.ServeHTTP(w, r)
	}))
	s.Config.ErrorLog = log.New(&serverLog, "", 0)
	s.Start()

	ctx, leave := context.WithCancel(t.Context())
	r := visitRequest(s.URL+"/v1/sites/portfolio/visits", "").WithContext(ctx)
	r.RequestURI = "" // a client may not set it
	go func() {
		<-db.started
		leave()
		<-left
		close(db.resume)
	}()
	if response, err := s.Client().Do(r); err == nil {
		_ = response.Body.Close()
		t.Error("the client got an answer, so it never left")
	}
	s.Close() // waits for the visit to finish

	if len(db.visitors) != 1 {
		t.Errorf("visits = %d, want 1", len(db.visitors))
	}
	if db.limit <= 0 || db.limit > dbTimeout {
		t.Errorf("the visit had %v left, want at most %v", db.limit, dbTimeout)
	}
	if lines := logLines(t, logs.String()); len(lines) != 1 || lines[0]["level"] != "INFO" || lines[0]["status"] != 200.0 {
		t.Errorf("log = %s, want one normal line", &logs)
	}
	if serverLog.Len() > 0 {
		t.Errorf("the server logged: %s", &serverLog)
	}
}
