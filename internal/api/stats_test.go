package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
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
	"sync"
	"testing"
	"time"

	"github.com/kritagya20/Visitor-Counter-Service/internal/access"
)

const statsPath = "/v1/sites/portfolio/stats"

func statsRequest(method, target, key string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	r.Header.Set("Origin", "https://another.example") // a browser on any website
	r.Header.Set(ipHeader, "203.0.113.7")
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	return r
}

func TestParseRange(t *testing.T) {
	for query, want := range map[string]string{
		"from=2026-12-01&to=2026-12-22": "2026-12-01 2026-12-22",
		"to=2026-12-22&from=2026-12-01": "2026-12-01 2026-12-22",
		"from=2026-12-01&to=2026-12-01": "2026-12-01 2026-12-01",
		"from=2025-01-01&to=2025-12-31": "2025-01-01 2025-12-31", // 365 days
		"from=2028-02-29&to=2028-03-01": "2028-02-29 2028-03-01",
		"from=0001-01-01&to=0001-01-02": "0001-01-01 0001-01-02",
		"from=9999-12-30&to=9999-12-31": "9999-12-30 9999-12-31",

		"from=2025-01-01&to=2026-01-01":           "", // 366 days
		"from=2028-01-01&to=2028-12-31":           "", // a leap year
		"from=0001-01-01&to=9999-12-31":           "",
		"from=2026-12-02&to=2026-12-01":           "",
		"from=2026-12-01":                         "",
		"to=2026-12-01":                           "",
		"from=2026-12-01&from=2026-12-02":         "",
		"from=2026-12-01&to=2026-12-02&to=":       "",
		"from=2026-12-01&to=2026-12-02&a=1":       "",
		"from=2026-12-01&to=2026-12-02&":          "",
		"&from=2026-12-01&to=2026-12-02":          "",
		"from=2026-12-01&&to=2026-12-02":          "",
		"from=2026%2D12-01&to=2026-12-02":         "",
		"fro%6D=2026-12-01&to=2026-12-02":         "",
		"from=2026-12-01;to=2026-12-02":           "",
		"from=&to=":                               "",
		"from=2027-02-29&to=2027-03-01":           "",
		"from=2026-13-01&to=2026-13-02":           "",
		"from=0000-12-31&to=0001-01-01":           "",
		"from=2026-1-1&to=2026-1-2":               "",
		"from=2026-12-01T00:00&to=2026-12-02":     "",
		"FROM=2026-12-01&TO=2026-12-02":           "",
		"a=1":                                     "",
		"from=२०२६-12-01&to=2026-12-02":           "",
		"from=2026-12-01&to=2026-12-02\n":         "",
		"key=vck_abc&from=2026-12-01&to=2026-1-2": "",
	} {
		from, to, err := parseRange(query)
		got := ""
		if err == nil {
			got = from.Format(time.DateOnly) + " " + to.Format(time.DateOnly)
		}
		if got != want {
			t.Errorf("parseRange(%q) = %q, %v, want %q", query, got, err, want)
		}
	}
	if from, to, err := parseRange(""); from != nil || to != nil || err != nil {
		t.Errorf("without dates = %v, %v, %v, want none", from, to, err)
	}
}

// Each status has its own rules for caches and browsers. A mistake would show private numbers to others.
func TestStatsHeaders(t *testing.T) {
	const (
		shared  = "public, max-age=0, s-maxage=15"
		private = "private, no-store"
		never   = "no-store"
	)
	want := readContract(t)
	dbErr := errors.New("secret detail")
	key := access.NewKey()
	seen := map[string]bool{}
	for _, tt := range []struct {
		name, target, key string
		db                fakeDB
		status            int
		code              string
		cache, allowed    string
		used, accesses    int
	}{
		{"public", statsPath, "", fakeDB{public: true}, 200, "", shared, "*", 1, 1},
		{"public with a wrong key", statsPath, access.NewKey(), fakeDB{public: true}, 200, "", shared, "*", 1, 1},
		{"private with its key", statsPath, key, fakeDB{}, 200, "", private, "", 1, 1},
		{"paused site", "/v1/sites/resting/stats", key, fakeDB{}, 200, "", private, "", 1, 1},
		{"no key", statsPath, "", fakeDB{}, 401, "unauthorized", private, "", 1, 1},
		{"malformed key", statsPath, "vck_short", fakeDB{}, 401, "unauthorized", private, "", 1, 1},
		{"wrong key", statsPath, access.NewKey(), fakeDB{}, 401, "unauthorized", private, "", 1, 1},
		{"bad dates", statsPath + "?from=2026-12-01", key, fakeDB{public: true}, 400, "bad_request", never, "", 0, 0},
		{"key in the URL", statsPath + "?key=" + key, "", fakeDB{public: true}, 400, "bad_request", never, "", 0, 0},
		{"malformed site", "/v1/sites/Bad_ID/stats", key, fakeDB{public: true}, 404, "unknown_site", never, "", 0, 0},
		{"unknown site", "/v1/sites/other/stats", key, fakeDB{public: true}, 404, "unknown_site", never, "", 0, 0},
		{"over the limit", statsPath, key, fakeDB{public: true, refuse: true}, 429, "rate_limited", never, "", 1, 0},
		{"limit fails", statsPath, key, fakeDB{public: true, limitErr: dbErr}, 500, "internal", never, "", 1, 0},
		{"access fails", statsPath, key, fakeDB{public: true, accessErr: dbErr}, 500, "internal", never, "", 1, 1},
		{"public numbers fail", statsPath, "", fakeDB{public: true, statsErr: dbErr}, 500, "internal", never, "", 1, 1},
		{"a bug", statsPath, key, fakeDB{public: true, broken: true}, 500, "internal", never, "", 1, 1},
		{"private numbers fail", statsPath, key, fakeDB{statsErr: dbErr}, 500, "internal", never, "", 1, 1},
	} {
		for _, method := range []string{"GET", "HEAD"} {
			t.Run(tt.name+" "+method, func(t *testing.T) {
				db := tt.db
				db.keyHash = access.Hash(key)
				var logs bytes.Buffer
				rec := httptest.NewRecorder()
				New(&db, []byte("key"), slog.New(slog.NewJSONHandler(&logs, nil))).ServeHTTP(rec, statsRequest(method, tt.target, tt.key))
				seen[strconv.Itoa(rec.Code)] = true

				if rec.Code != tt.status {
					t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body, tt.status)
				}
				if body := strings.TrimSpace(rec.Body.String()); tt.code != "" && body != fmt.Sprintf(`{"error":%q}`, tt.code) {
					t.Errorf("body = %s, want %s", body, tt.code)
				}
				authenticate := ""
				if tt.status == 401 {
					authenticate = "Bearer"
				}
				for name, value := range map[string]string{
					"Cache-Control": tt.cache, "Access-Control-Allow-Origin": tt.allowed, "WWW-Authenticate": authenticate, "Content-Type": "application/json",
				} {
					if got := rec.Header().Values(name); value == "" && len(got) > 0 || value != "" && !slices.Equal(got, []string{value}) {
						t.Errorf("%s = %q, want %q", name, got, value)
					}
				}
				if len(db.used) != tt.used || (tt.used == 1 && db.used[0] != "stats_minute") || db.accesses != tt.accesses {
					t.Errorf("limits used = %v, access checks = %d, want %d and %d", db.used, db.accesses, tt.used, tt.accesses)
				}
				wantNoSecret(t, logs.String(), key)
				if strings.Contains(rec.Body.String(), "secret") {
					t.Errorf("the answer shows the cause: %s", rec.Body)
				}
			})
		}
	}
	// The paused service refuses before the route is known.
	rec := httptest.NewRecorder()
	Paused(slog.New(slog.DiscardHandler)).ServeHTTP(rec, statsRequest("GET", statsPath, key))
	if rec.Code != 503 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("paused service = %d %v", rec.Code, rec.Header())
	}
	seen["503"] = true
	if got := slices.Sorted(maps.Keys(seen)); !slices.Equal(got, want.stats) {
		t.Errorf("returned %v, but openapi.yaml lists %v", got, want.stats)
	}
	rec = httptest.NewRecorder()
	New(&fakeDB{public: true}, []byte("key"), slog.New(slog.DiscardHandler)).ServeHTTP(rec, statsRequest("OPTIONS", statsPath, ""))
	if rec.Code != 405 || rec.Header().Get("Access-Control-Allow-Origin") != "" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("OPTIONS = %d %v, want 405 without CORS, so that no page can send a key", rec.Code, rec.Header())
	}
}

func TestStatsPassTheDatesOn(t *testing.T) {
	for _, target := range []string{"?from=2026-12-01&to=2026-12-22", "?to=2026-12-22&from=2026-12-01"} {
		db := &fakeDB{public: true}
		New(db, []byte("key"), slog.New(slog.DiscardHandler)).ServeHTTP(httptest.NewRecorder(), statsRequest("GET", statsPath+target, ""))
		if len(db.ranges) != 1 || db.ranges[0][0].Format(time.DateOnly) != "2026-12-01" || db.ranges[0][1].Format(time.DateOnly) != "2026-12-22" {
			t.Errorf("%s was read as %v", target, db.ranges)
		}
	}
	db := &fakeDB{public: true}
	New(db, []byte("key"), slog.New(slog.DiscardHandler)).ServeHTTP(httptest.NewRecorder(), statsRequest("GET", statsPath, ""))
	if len(db.ranges) != 1 || db.ranges[0][0] != nil || db.ranges[0][1] != nil {
		t.Errorf("without dates, %v was read, want the database's default", db.ranges)
	}
}

// wantNoSecret looks for a key in every form in which it could be written down.
func wantNoSecret(t *testing.T, text, key string) {
	t.Helper()
	random := strings.TrimPrefix(key, "vck_")
	raw, err := base64.RawURLEncoding.DecodeString(random)
	if err != nil || len(raw) != 32 {
		t.Fatalf("%q is no key, so nothing would be checked", key)
	}
	for _, form := range []string{random, hex.EncodeToString([]byte(key)), hex.EncodeToString(raw), hex.EncodeToString(access.Hash(key))} {
		if strings.Contains(text, form) {
			t.Errorf("a key was written down as %q", form)
		}
	}
}

// readStats asks from a new address each time.
func (s *service) readStats(t *testing.T, site testSite, query, key string) answer {
	t.Helper()
	return s.statsFrom(t, site, newAddress(), query, key)
}

func (s *service) statsFrom(t *testing.T, site testSite, ip, query, key string) answer {
	t.Helper()
	return s.post(t, site, ip, "", func(r *http.Request) {
		r.Method, r.URL.Path, r.URL.RawQuery = "GET", "/v1/sites/"+site.id+"/stats", query
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
	})
}

// newKey gives a site a key, and cancels the old one.
func (s *service) newKey(t *testing.T, site testSite) string {
	t.Helper()
	key := access.NewKey()
	for _, sql := range []string{`UPDATE site_keys SET cancelled_at = now() WHERE site_id = $1 AND $2::bytea IS NOT NULL`, `INSERT INTO site_keys (site_id, key_hash) VALUES ($1, $2)`} {
		if _, err := s.owner.Exec(t.Context(), sql, site.id, access.Hash(key)); err != nil {
			t.Fatal(err)
		}
	}
	return key
}

func (s *service) setPublic(t *testing.T, site testSite, public bool) {
	t.Helper()
	if _, err := s.owner.Exec(t.Context(), `UPDATE sites SET analytics_public = $2 WHERE site_id = $1`, site.id, public); err != nil {
		t.Fatal(err)
	}
}

// finishToday moves today's counts to yesterday, as if the day had ended.
func (s *service) finishToday(t *testing.T, site testSite) {
	t.Helper()
	for _, table := range []string{"daily_totals", "daily_breakdown"} {
		if _, err := s.owner.Exec(t.Context(), `UPDATE `+table+` SET day = day - 1 WHERE site_id = $1`, site.id); err != nil {
			t.Fatal(err)
		}
	}
}

// The same visits as a page sends them, up to the whole answer that a dashboard gets.
func TestVisitsReachTheStats(t *testing.T) {
	s, sites := startService(t, 1)
	s.setStart(t, sites[0], 1000, 200) // belongs to no day, so it must not appear
	key := s.newKey(t, sites[0])
	s.visitFrom(t, sites[0], 4, "IN", iphone, `{"referrer":"https://www.linkedin.com/feed"}`)
	s.visitFrom(t, sites[0], 2, "IN", windows, `{"referrer":"https://linkedin.com"}`)
	s.visitFrom(t, sites[0], 1, "IN", windows, `{"referrer":""}`)
	s.visitFrom(t, sites[0], 5, "DE", windows, `{"referrer":""}`)
	var today, yesterday, before string
	if err := s.owner.QueryRow(t.Context(), `
		SELECT day::text, (day - 1)::text, (day - 2)::text FROM daily_totals WHERE site_id = $1`, sites[0].id).Scan(&today, &yesterday, &before); err != nil {
		t.Fatal(err)
	}
	want := func(from, to, days, lists string) {
		t.Helper()
		got := s.readStats(t, sites[0], "from="+from+"&to="+to, key)
		body := fmt.Sprintf(`{"siteId":%q,"from":%q,"to":%q,"daily":[%s],%s}`, sites[0].id, from, to, days, lists)
		if got.status != 200 || strings.TrimSpace(got.body) != body {
			t.Errorf("%s to %s = %d\n%s, want\n%s", from, to, got.status, got.body, body)
		}
	}
	zero := func(day string) string { return fmt.Sprintf(`{"date":%q,"totalViews":0,"uniqueVisitors":0}`, day) }
	const none = `"countries":[],"devices":[],"referrers":[]`
	want(yesterday, today, zero(yesterday)+","+zero(today), none) // the day has not ended

	s.finishToday(t, sites[0])
	full := fmt.Sprintf(`{"date":%q,"totalViews":12,"uniqueVisitors":12}`, yesterday)
	want(before, yesterday, zero(before)+","+full,
		`"countries":[{"name":"IN","totalViews":7},{"name":"DE","totalViews":5}],`+
			`"devices":[{"name":"desktop","totalViews":8},{"name":"other","totalViews":4}],`+
			`"referrers":[{"name":"direct","totalViews":6},{"name":"linkedin.com","totalViews":6}]`)
	want(before, before, zero(before), none)

	got := s.readStats(t, sites[0], "", key)
	var body struct {
		From, To string
		Daily    []struct{ TotalViews int64 }
	}
	if err := json.Unmarshal([]byte(got.body), &body); err != nil || body.To != yesterday || len(body.Daily) != 30 || body.Daily[29].TotalViews != 12 {
		t.Errorf("without dates = %s, want 30 days up to %s", got.body, yesterday)
	}
	// The totals of the site still have both.
	if totals := s.read(t, sites[0]).totals(t); totals.TotalViews != 1012 || totals.UniqueVisitors != 212 {
		t.Errorf("summary = %+v", totals)
	}
}

func TestStatsFieldsMatchContract(t *testing.T) {
	want := readContract(t)
	s, sites := startService(t, 1)
	s.setPublic(t, sites[0], true)
	s.visitFrom(t, sites[0], 1, "IN", iphone, "")
	s.finishToday(t, sites[0])
	var body map[string]any
	if err := json.Unmarshal([]byte(s.readStats(t, sites[0], "", "").body), &body); err != nil {
		t.Fatal(err)
	}
	fields := func(value any) []string { return slices.Sorted(maps.Keys(value.(map[string]any))) }
	if got := fields(body); !slices.Equal(got, want.statsFields) {
		t.Errorf("fields = %v, want %v", got, want.statsFields)
	}
	if got := fields(body["daily"].([]any)[0]); !slices.Equal(got, want.dayFields) {
		t.Errorf("fields of a day = %v, want %v", got, want.dayFields)
	}
	for _, list := range []string{"countries", "devices", "referrers"} {
		if got := fields(body[list].([]any)[0]); !slices.Equal(got, want.namedFields) {
			t.Errorf("fields in %s = %v, want %v", list, got, want.namedFields)
		}
	}
}

// The API keeps its list of sites for a minute. What the database says about keys and visibility counts at once.
func TestWhoMayReadStats(t *testing.T) {
	s, sites := startService(t, 2)
	old := s.newKey(t, sites[0])
	key := s.newKey(t, sites[0])
	other := s.newKey(t, sites[1])
	refused := map[string]string{"no key": "", "malformed": "vck_abc", "wrong": access.NewKey(), "replaced": old, "another site's": other}
	private := func(when string) {
		t.Helper()
		for name, wrong := range refused {
			got := s.readStats(t, sites[0], "", wrong)
			if got.status != 401 || strings.TrimSpace(got.body) != `{"error":"unauthorized"}` || got.header.Get("Cache-Control") != "private, no-store" || got.header.Get("Access-Control-Allow-Origin") != "" {
				t.Errorf("%s, %s = %d %s %v, want 401", when, name, got.status, got.body, got.header)
			}
		}
		if got := s.readStats(t, sites[0], "", key); got.status != 200 || got.header.Get("Cache-Control") != "private, no-store" || got.header.Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("%s, right key = %d %v, want 200 for nobody else", when, got.status, got.header)
		}
	}
	private("private")
	s.setPublic(t, sites[0], true)
	for name, any := range refused {
		if got := s.readStats(t, sites[0], "", any); got.status != 200 || got.header.Get("Cache-Control") != "public, max-age=0, s-maxage=15" || got.header.Get("Access-Control-Allow-Origin") != "*" {
			t.Errorf("public, %s = %d %v, want 200 for everybody", name, got.status, got.header)
		}
	}
	s.setPublic(t, sites[0], false)
	private("private again")

	if _, err := s.owner.Exec(t.Context(), `UPDATE site_keys SET cancelled_at = now() WHERE site_id = $1`, sites[0].id); err != nil {
		t.Fatal(err)
	}
	if got := s.readStats(t, sites[0], "", key); got.status != 401 {
		t.Errorf("cancelled key = %d, want 401", got.status)
	}
	s.setState(t, sites[0], "paused")
	if got := s.readStats(t, sites[0], "", s.newKey(t, sites[0])); got.status != 200 {
		t.Errorf("paused site = %d, want 200", got.status)
	}
	s.setState(t, sites[1], "pending")
	if got := s.readStats(t, sites[1], "", other); got.status != 404 {
		t.Errorf("pending site = %d, want 404", got.status)
	}
	if _, err := s.owner.Exec(t.Context(), `DELETE FROM sites WHERE site_id = $1`, sites[1].id); err != nil {
		t.Fatal(err)
	}
	if got := s.readStats(t, sites[1], "", other); got.status != 404 {
		t.Errorf("removed site = %d, want 404", got.status)
	}
	for _, secret := range []string{key, old, other} {
		wantNoSecret(t, s.logs.String(), secret)
	}
}

func TestStatsLimit(t *testing.T) {
	s, sites := startService(t, 2)
	key := s.newKey(t, sites[0])
	other := s.newKey(t, sites[1])
	const ip = "203.0.113.7"
	for range 10 { // refused before any query
		if got := s.statsFrom(t, sites[0], ip, "from=2026-12-02&to=2026-12-01", key); got.status != 400 {
			t.Errorf("bad dates = %d, want 400", got.status)
		}
	}
	for i, request := range []struct {
		site   testSite
		key    string
		status int
	}{
		{sites[0], "", 401}, {sites[0], access.NewKey(), 401}, {sites[0], key, 200}, {sites[1], other, 200}, {sites[1], key, 401},
		{sites[0], key, 429}, {sites[1], other, 429}, {sites[0], access.NewKey(), 429},
	} {
		if got := s.statsFrom(t, request.site, ip, "", request.key); got.status != request.status {
			t.Errorf("request %d = %d, want %d", i+1, got.status, request.status)
		}
	}
	// The totals have their own limit, and other addresses their own five.
	for range 60 {
		s.readFrom(t, sites[0], ip).totals(t)
	}
	if got := s.readStats(t, sites[0], "", key); got.status != 200 {
		t.Errorf("another address = %d, want 200", got.status)
	}
}

func TestStatsDoNotWaitForVisits(t *testing.T) {
	s, sites := startService(t, 1)
	key := s.newKey(t, sites[0])
	s.visitFrom(t, sites[0], 5, "IN", iphone, "")
	s.finishToday(t, sites[0])
	tx, err := s.owner.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	for _, table := range []string{"daily_totals", "daily_breakdown", "sites"} {
		if _, err := tx.Exec(t.Context(), `UPDATE `+table+` SET total_views = total_views + 1 WHERE site_id = $1`, sites[0].id); err != nil {
			t.Fatal(err)
		}
	}
	began := time.Now()
	if got := s.readStats(t, sites[0], "", key); got.status != 200 || !strings.Contains(got.body, `"countries":[{"name":"IN","totalViews":5}]`) {
		t.Errorf("stats = %d %s, want the finished visits", got.status, got.body)
	}
	if took := time.Since(began); took > time.Second {
		t.Errorf("the stats waited %v for a visit", took)
	}
}

// A failure must not leave the headers of a public answer behind.
func TestStatsFailWithTheirTable(t *testing.T) {
	s, sites := startPrivateService(t, 2)
	s.setPublic(t, sites[0], true)
	key := s.newKey(t, sites[1])
	if _, err := s.owner.Exec(t.Context(), `REVOKE SELECT ON daily_breakdown FROM counter_api`); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i, site := range sites {
		wg.Go(func() {
			got := s.readStats(t, site, "", []string{"", key}[i])
			if got.status != 500 || strings.TrimSpace(got.body) != `{"error":"internal"}` || got.header.Get("Cache-Control") != "no-store" || got.header.Get("Access-Control-Allow-Origin") != "" {
				t.Errorf("site %d = %d %s %v, want a plain 500", i, got.status, got.body, got.header)
			}
		})
	}
	wg.Wait()
}
