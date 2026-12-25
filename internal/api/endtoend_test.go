package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// testLock must match the one in the store package, which uses the same database.
const testLock = 20260001

// client opens at most 100 connections, because macOS resets some when more than 128 wait to be accepted.
var client = &http.Client{Transport: &http.Transport{MaxConnsPerHost: 100, MaxIdleConnsPerHost: 100}}

// service is the whole API on a real port and a real database, with only the API account's rights.
type service struct {
	url     string
	hashKey []byte // each test has its own, so tests never share an address's limits
	owner   *pgx.Conn
	logs    *lockedBuffer
}

// lockedBuffer lets requests log at the same time.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// testSite is one site a test may visit.
type testSite struct {
	id, origin string
}

// startService adds the given number of sites, then starts the API, which reads them on its first visit.
func startService(t *testing.T, siteCount int) (*service, []testSite) {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	owner, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = owner.Close(context.Background()) })
	if _, err := owner.Exec(t.Context(), `SELECT pg_advisory_lock($1)`, testLock); err != nil {
		t.Fatalf("lock test database: %v", err)
	}

	admin, err := store.Open(t.Context(), databaseURL)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer admin.Close()
	sites := make([]testSite, siteCount)
	for i := range sites {
		id := "test-" + strings.ToLower(rand.Text())
		sites[i] = testSite{id: id, origin: "https://" + id + ".example"}
		if err := admin.AddOwnSite(t.Context(), id, sites[i].origin, visits.Settings{RefreshSeconds: 45, WindowMinutes: 90}); err != nil {
			t.Fatalf("add site: %v", err)
		}
		t.Cleanup(func() {
			_, _ = owner.Exec(context.Background(), `DELETE FROM sites WHERE site_id = $1`, id) // leftover test rows are harmless
		})
	}
	s := &service{hashKey: []byte(rand.Text()), owner: owner, logs: &lockedBuffer{}}
	s.start(t)
	return s, sites
}

// start runs a fresh copy of the API, as a restart or another serverless instance would.
func (s *service) start(t *testing.T) (stop func()) {
	t.Helper()
	db, err := store.Open(t.Context(), os.Getenv("TEST_DATABASE_URL")+"&options=-c%20role%3Dcounter_api")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	logger := slog.New(slog.NewJSONHandler(s.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	server := httptest.NewServer(New(db, s.hashKey, logger))
	stop = sync.OnceFunc(func() {
		server.Close()
		db.Close()
	})
	t.Cleanup(stop)
	s.url = server.URL
	return stop
}

// answer is what a caller of the API sees.
type answer struct {
	status int
	header http.Header
	body   string
}

// totals reads the body, and refuses one that does not match the contract.
func (a answer) totals(t *testing.T) (got totalsResponse) {
	t.Helper()
	if a.status != http.StatusOK {
		t.Fatalf("status = %d %s, want 200", a.status, a.body)
	}
	decoder := json.NewDecoder(strings.NewReader(a.body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&got); err != nil {
		t.Fatalf("body %s: %v", a.body, err)
	}
	return got
}

// post sends one visit over HTTP. It reports errors without stopping, so goroutines can use it.
func (s *service) post(t *testing.T, site testSite, ip, userAgent string, change func(*http.Request)) answer {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), "POST", s.url+"/v1/sites/"+site.id+"/visits", nil)
	if err != nil {
		t.Errorf("build request: %v", err)
		return answer{}
	}
	r.Header.Set("Origin", site.origin)
	r.Header.Set("X-Vercel-Forwarded-For", ip)
	r.Header.Set("User-Agent", userAgent)
	if change != nil {
		change(r)
	}
	response, err := client.Do(r)
	if err != nil {
		t.Errorf("send visit: %v", err)
		return answer{}
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Errorf("read response: %v", err)
	}
	return answer{response.StatusCode, response.Header, string(body)}
}

// newAddress returns an address in an IPv6 block that nobody else uses.
func newAddress() string {
	block := make([]byte, 4)
	_, _ = rand.Read(block) // it never fails
	return fmt.Sprintf("2001:db8:%x:%x::1", block[:2], block[2:])
}

// send asks for a path as a stranger would, from a new address each time.
func (s *service) send(t *testing.T, method, path string) answer {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), method, s.url+path, nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	r.Header.Set(ipHeader, newAddress())
	response, err := client.Do(r)
	if err != nil {
		t.Fatalf("send request: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return answer{response.StatusCode, response.Header, string(body)}
}

// setState changes a site the way the operator would.
func (s *service) setState(t *testing.T, site testSite, state string) {
	t.Helper()
	if _, err := s.owner.Exec(t.Context(), `UPDATE sites SET state = $2 WHERE site_id = $1`, site.id, state); err != nil {
		t.Fatalf("set state: %v", err)
	}
}

// wantCounts checks the site's row, and that the days add up to it.
func (s *service) wantCounts(t *testing.T, site testSite, views, uniques int64) {
	t.Helper()
	var got [4]int64
	err := s.owner.QueryRow(t.Context(), `
		SELECT s.total_views, s.unique_visitors, coalesce(sum(d.total_views), 0)::bigint, coalesce(sum(d.unique_visitors), 0)::bigint
		FROM sites s LEFT JOIN daily_totals d USING (site_id)
		WHERE s.site_id = $1 GROUP BY s.site_id`, site.id).Scan(&got[0], &got[1], &got[2], &got[3])
	if err != nil {
		t.Fatalf("read counts: %v", err)
	}
	if want := [4]int64{views, uniques, views, uniques}; got != want {
		t.Errorf("site views, site uniques, day views, day uniques = %v, want %v", got, want)
	}
}

func TestThreeLoadsAddThreeViews(t *testing.T) {
	s, sites := startService(t, 2)
	for want := int64(1); want <= 3; want++ {
		got := s.post(t, sites[0], "203.0.113.7", "Firefox", nil).totals(t)
		if got != (totalsResponse{sites[0].id, want, 1, 45, 90}) {
			t.Errorf("load %d returned %+v", want, got)
		}
	}
	s.wantCounts(t, sites[0], 3, 1)
	s.wantCounts(t, sites[1], 0, 0)
}

func TestSimultaneousVisitsOverHTTP(t *testing.T) {
	s, sites := startService(t, 2)
	// The first site gets 100 addresses once; the second gets 5 addresses 20 times each.
	kinds := []func(int) string{
		func(i int) string { return fmt.Sprint("203.0.113.", i) },
		func(i int) string { return fmt.Sprint("198.51.100.", i%5) },
	}
	start := make(chan struct{})
	var mu sync.Mutex
	seen := map[string]map[int64]bool{sites[0].id: {}, sites[1].id: {}}
	var wg sync.WaitGroup
	for n, address := range kinds {
		for i := range 100 {
			wg.Go(func() {
				<-start
				a := s.post(t, sites[n], address(i), "Firefox", nil)
				var got totalsResponse
				if err := json.Unmarshal([]byte(a.body), &got); err != nil || a.status != http.StatusOK {
					t.Errorf("visit = %d %s", a.status, a.body)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				seen[got.SiteID][got.TotalViews] = true
			})
		}
	}
	close(start)
	wg.Wait()
	s.wantCounts(t, sites[0], 100, 100)
	s.wantCounts(t, sites[1], 100, 5)
	// Every visitor was told a different total, so no view was lost or reported twice.
	for id, totals := range seen {
		if len(totals) != 100 {
			t.Errorf("%s: %d different totals, want 100", id, len(totals))
		}
	}
}

func TestSameVisitorOverHTTP(t *testing.T) {
	s, sites := startService(t, 1)
	long := strings.Repeat("Mozilla/5.0 ", 2000)
	steps := []struct {
		name, ip, userAgent string
		uniques             int64
	}{
		{"IPv4", "203.0.113.7", "Firefox", 1},
		{"same IPv4 written as IPv6", "::ffff:203.0.113.7", "Firefox", 1},
		{"same IPv4 in hexadecimal", "::FFFF:CB00:7107", "Firefox", 1},
		{"IPv6", "2001:db8:1:2::1", "Firefox", 2},
		{"same /64 block", "2001:DB8:1:2:ffff:ffff:ffff:ffff", "Firefox", 2},
		{"next /64 block", "2001:db8:1:3::1", "Firefox", 3},
		{"another browser", "203.0.113.7", "Chrome", 4},
		{"another browser again", "203.0.113.7", "Chrome", 4},
		{"long user agent", "203.0.113.7", long, 5},
		{"long user agent again", "203.0.113.7", long, 5},
		{"long user agent with another end", "203.0.113.7", long + "x", 6},
	}
	for i, step := range steps {
		got := s.post(t, sites[0], step.ip, step.userAgent, nil).totals(t)
		if got.TotalViews != int64(i+1) || got.UniqueVisitors != step.uniques {
			t.Errorf("%s: %d views and %d unique visitors, want %d and %d", step.name, got.TotalViews, got.UniqueVisitors, i+1, step.uniques)
		}
	}
	s.wantCounts(t, sites[0], int64(len(steps)), 6)
}

func TestBotsWriteNothing(t *testing.T) {
	s, sites := startService(t, 1)
	s.post(t, sites[0], "203.0.113.7", "Firefox", nil).totals(t)
	want := totalsResponse{sites[0].id, 1, 1, 45, 90}
	stored := func() (rows int) {
		if err := s.owner.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM visitor_windows) + (SELECT count(*) FROM daily_totals)
			+ (SELECT count(*) FROM traffic_limits WHERE limit_type IN ('views_day', 'uniques_window'))`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	before := stored()
	for _, bot := range []string{"", "Googlebot/2.1", "HeadlessChrome/143.0", "curl/8.7.1", "CUBOT X30 Googlebot/2.1"} {
		if got := s.post(t, sites[0], "203.0.113.8", bot, nil).totals(t); got != want {
			t.Errorf("bot %q got %+v, want %+v", bot, got, want)
		}
	}
	if after := stored(); after != before {
		t.Errorf("bots changed the number of stored rows from %d to %d", before, after)
	}
	s.wantCounts(t, sites[0], 1, 1)

	// Calling oneself a bot does not avoid the limit.
	for range 25 {
		s.post(t, sites[0], "203.0.113.8", "Googlebot/2.1", nil).totals(t)
	}
	if got := s.post(t, sites[0], "203.0.113.8", "Googlebot/2.1", nil); got.status != 429 {
		t.Errorf("bot visit 31 = %d %s, want 429", got.status, got.body)
	}
	// Reading is still open to everybody.
	if got := s.post(t, sites[0], "203.0.113.8", "Googlebot/2.1", func(r *http.Request) {
		r.Method, r.URL.Path = "GET", "/v1/sites/"+sites[0].id+"/summary"
	}).totals(t); got != want {
		t.Errorf("summary for a bot = %+v, want %+v", got, want)
	}
}

func TestCountsSurviveRestart(t *testing.T) {
	s, sites := startService(t, 1)
	stop := s.start(t)
	s.post(t, sites[0], "203.0.113.7", "Firefox", nil).totals(t)
	stop()
	s.start(t)
	got := s.post(t, sites[0], "203.0.113.7", "Firefox", nil).totals(t)
	if got.TotalViews != 2 || got.UniqueVisitors != 1 {
		t.Errorf("after a restart: %+v, want 2 views and 1 unique visitor", got)
	}
}

func TestRefusedVisitsChangeNothing(t *testing.T) {
	s, sites := startService(t, 2)
	tests := map[string]struct {
		change func(*http.Request)
		status int
	}{
		"unknown parameter":     {func(r *http.Request) { r.URL.RawQuery = "window=0" }, 400},
		"another site's origin": {func(r *http.Request) { r.Header.Set("Origin", sites[1].origin) }, 403},
		"null origin":           {func(r *http.Request) { r.Header.Set("Origin", "null") }, 403},
		"origin as a prefix":    {func(r *http.Request) { r.Header.Set("Origin", sites[0].origin+".evil.example") }, 403},
		"plain HTTP origin":     {func(r *http.Request) { r.Header.Set("Origin", "http://"+sites[0].id+".example") }, 403},
		"body over 2 KB": {func(r *http.Request) {
			r.Body, r.ContentLength = io.NopCloser(strings.NewReader(strings.Repeat("a", 2049))), 2049
		}, 413},
		"body over 2 KB without a length": {func(r *http.Request) {
			r.Body, r.ContentLength = io.NopCloser(strings.NewReader(strings.Repeat("a", 2049))), -1
		}, 413},
		"unknown site": {func(r *http.Request) { r.URL.Path = "/v1/sites/test-none/visits" }, 404},
		"wrong method": {func(r *http.Request) { r.Method = "GET" }, 405},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got := s.post(t, sites[0], "203.0.113.7", "Firefox", tt.change)
			if got.status != tt.status {
				t.Errorf("status = %d %s, want %d", got.status, got.body, tt.status)
			}
			if allowed := got.header.Get("Access-Control-Allow-Origin"); allowed != "" {
				t.Errorf("refused visit allows origin %q", allowed)
			}
			s.wantCounts(t, sites[0], 0, 0)
			s.wantCounts(t, sites[1], 0, 0)
		})
	}
}

func TestVisitFailsWhileDatabaseIsStuck(t *testing.T) {
	s, sites := startService(t, 1)
	s.post(t, sites[0], "203.0.113.7", "Firefox", nil).totals(t)
	tx, err := s.owner.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `SELECT FROM sites WHERE site_id = $1 FOR NO KEY UPDATE`, sites[0].id); err != nil {
		t.Fatal(err)
	}

	// The request must end by itself, at the API's own time limit.
	began := time.Now()
	got := s.post(t, sites[0], "203.0.113.8", "Firefox", nil)
	// The page gives up after 5 seconds, so a much later answer helps nobody.
	if took := time.Since(began); took > 8*time.Second {
		t.Errorf("answer took %v, want about 5 seconds at most", took)
	}
	if got.status != 500 || strings.TrimSpace(got.body) != `{"error":"internal"}` {
		t.Errorf("answer = %d %s, want 500 without details", got.status, got.body)
	}
	if allowed := got.header.Get("Access-Control-Allow-Origin"); allowed != sites[0].origin {
		t.Errorf("the page cannot read the error: allowed origin = %q", allowed)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.wantCounts(t, sites[0], 1, 1)
	if got := s.post(t, sites[0], "203.0.113.8", "Firefox", nil).totals(t); got.TotalViews != 2 || got.UniqueVisitors != 2 {
		t.Errorf("retry returned %+v, want 2 views and 2 unique visitors", got)
	}
	if strings.Contains(s.logs.String(), "203.0.113") {
		t.Errorf("log contains an IP address: %s", s.logs)
	}
}

func TestAddressesAreNeverStored(t *testing.T) {
	s, sites := startService(t, 1)
	s.post(t, sites[0], "203.0.113.7", "SecretBrowser", nil).totals(t)
	s.post(t, sites[0], "2001:db8:1:2::1", "SecretBrowser", nil).totals(t)
	s.post(t, sites[0], "not-an-address-203.0.113.7", "SecretBrowser", nil)

	// Every column of every table that the site has rows in, as text. The limits do not name their site.
	rows, err := s.owner.Query(t.Context(), `
		SELECT table_name FROM information_schema.columns WHERE table_schema = 'public' AND column_name = 'site_id'`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) < 3 {
		t.Fatalf("found only the tables %v", tables)
	}
	var limits string
	if err := s.owner.QueryRow(t.Context(), `SELECT coalesce(string_agg(l::text, E'\n'), '') FROM traffic_limits l`).Scan(&limits); err != nil || limits == "" {
		t.Fatalf("no limits were stored, so nothing was checked: %v", err)
	}
	stored := s.logs.String() + "\n" + limits
	for _, table := range tables {
		var text string
		err := s.owner.QueryRow(t.Context(),
			`SELECT coalesce(string_agg(r::text, E'\n'), '') FROM `+pgx.Identifier{table}.Sanitize()+` r WHERE site_id = $1`, sites[0].id).Scan(&text)
		if err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		if text == "" {
			t.Errorf("no rows in %s, so nothing was checked", table)
		}
		stored += "\n" + text
	}
	// Byte columns print as hexadecimal, so look for that form too.
	for _, private := range []string{"203.0.113", "2001:db8", "SecretBrowser"} {
		if strings.Contains(stored, private) || strings.Contains(stored, fmt.Sprintf("%x", private)) {
			t.Errorf("%q was stored or logged:\n%s", private, stored)
		}
	}
	if strings.Contains(stored, "cb007107") || strings.Contains(stored, "20010db800010002") {
		t.Errorf("the bytes of an address were stored:\n%s", stored)
	}

	var size int
	if err := s.owner.QueryRow(t.Context(), `SELECT min(length(visitor_hash)) FROM visitor_windows WHERE site_id = $1`, sites[0].id).Scan(&size); err != nil || size != 32 {
		t.Errorf("visitor hash has %d bytes (%v), want 32", size, err)
	}
}

func TestVisitToPausedSiteCountsNothing(t *testing.T) {
	s, sites := startService(t, 1)
	s.post(t, sites[0], "203.0.113.7", "Firefox", nil).totals(t)
	s.setState(t, sites[0], "paused")
	s.start(t) // a fresh copy reads the new state at once
	frozen := totalsResponse{sites[0].id, 1, 1, 45, 90}
	for visit := range 30 {
		if got := s.post(t, sites[0], "203.0.113.8", "Firefox", nil).totals(t); got != frozen {
			t.Errorf("visit %d = %+v, want %+v", visit+1, got, frozen)
		}
	}
	if a := s.post(t, sites[0], "203.0.113.8", "Firefox", nil); a.status != http.StatusTooManyRequests {
		t.Errorf("visit 31 = %d %s, want 429", a.status, a.body)
	}
	a := s.post(t, sites[0], "203.0.113.9", "Firefox", func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") })
	if a.status != http.StatusForbidden || strings.TrimSpace(a.body) != `{"error":"origin_not_allowed"}` {
		t.Errorf("visit from another website = %d %s, want 403", a.status, a.body)
	}
	s.wantCounts(t, sites[0], 1, 1)
}
