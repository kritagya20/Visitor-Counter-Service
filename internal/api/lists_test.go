package api

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const (
	iphone  = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_7 like Mac OS X) Mobile/15E148 Safari/604.1"
	windows = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/143.0.0.0 Safari/537.36"
	ipad    = "Mozilla/5.0 (iPad; CPU OS 12_5 like Mac OS X) Version/12.1 Mobile/15E148 Safari/604.1"
)

// visitFrom sends visits of new visitors with these headers and this body.
func (s *service) visitFrom(t *testing.T, site testSite, count int, country, userAgent, body string) {
	t.Helper()
	for range count {
		got := s.post(t, site, newAddress(), userAgent, func(r *http.Request) {
			r.Header.Set("X-Vercel-IP-Country", country)
			r.Body = http.NoBody
			if body != "" {
				r.Body, r.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
			}
		})
		got.totals(t)
	}
}

// lists returns every stored row of a site, sorted.
func (s *service) lists(t *testing.T, site testSite) []string {
	t.Helper()
	rows, err := s.owner.Query(t.Context(), `
		SELECT dimension || ' ' || name || ' ' || sum(total_views) FROM daily_breakdown WHERE site_id = $1 GROUP BY dimension, name`, site.id)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	return got
}

// Each list gets other numbers, so that swapped or fixed names cannot go unseen.
func TestVisitsReachTheirLists(t *testing.T) {
	s, sites := startService(t, 2)
	s.visitFrom(t, sites[0], 5, "IN", windows, `{"referrer":"https://www.LinkedIn.com/secret-path?token=1"}`)
	s.visitFrom(t, sites[0], 2, "IN", iphone, `{"referrer":""}`)
	s.visitFrom(t, sites[0], 1, "DE", ipad, "")
	s.visitFrom(t, sites[0], 3, "de", windows, fmt.Sprintf(`{"referrer":"%s/page"}`, sites[0].origin))
	s.visitFrom(t, sites[1], 1, "US", "Firefox", `{"referrer":"https://www.other"}`)

	want := []string{
		"country DE 1", "country IN 7", "country unknown 3",
		"device desktop 8", "device mobile 2", "device tablet 1",
		"referrer direct 5", "referrer linkedin.com 5", "referrer unknown 1",
	}
	if got := s.lists(t, sites[0]); !slices.Equal(got, want) {
		t.Errorf("first site:\n%v, want\n%v", got, want)
	}
	if got, want := s.lists(t, sites[1]), []string{"country US 1", "device unknown 1", "referrer unknown 1"}; !slices.Equal(got, want) {
		t.Errorf("second site:\n%v, want\n%v", got, want)
	}
	s.wantCounts(t, sites[0], 11, 11)
	if logs := s.logs.String(); strings.Contains(logs, "secret-path") || strings.Contains(logs, "LinkedIn") {
		t.Errorf("the log contains a referrer: %s", logs)
	}

	// None of these count, so none may change a list.
	before := s.lists(t, sites[0])
	s.post(t, sites[0], newAddress(), "Googlebot/2.1", nil)
	s.post(t, sites[0], newAddress(), windows, func(r *http.Request) { r.Header.Set("Origin", sites[1].origin) })
	s.post(t, sites[0], newAddress(), windows, func(r *http.Request) { r.Body, r.ContentLength = io.NopCloser(strings.NewReader("{")), 1 })
	if got := s.lists(t, sites[0]); !slices.Equal(got, before) {
		t.Errorf("lists after refused visits = %v, want %v", got, before)
	}
}

func TestVisitBody(t *testing.T) {
	const bad = "400"
	for body, want := range map[string]string{
		"":                  "unknown",
		" \n":               "unknown",
		"{}":                "unknown",
		"null":              "unknown",
		`{"referrer":null}`: "unknown",
		`{"referrer":""}`:   "direct",
		`{"referrer":"https://example.com/page"}`:           "direct", // the site itself
		`{"referrer":"https://www.linkedin.com"}`:           "linkedin.com",
		`{"referrer":"not an address"}`:                     "unknown",
		"{\"referrer\":\"https://a\xff.example\"}":          "unknown",
		`{"referrer":"https://a\u0000.example"}`:            "unknown",
		`{"REFERRER":"https://a.example"}`:                  "a.example",
		`{"referrer":"https://a.example","referrer":""}`:    "direct", // Go takes the last one
		`{"referrer":"https://a.example","page":"/secret"}`: bad,
		`{"referrer":5}`:                     bad,
		`{"referrer":["https://a.example"]}`: bad,
		`["https://a.example"]`:              bad,
		`"https://a.example"`:                bad,
		`{"referrer":""}{}`:                  bad,
		`{"referrer":""} x`:                  bad,
		`{"referrer":""`:                     bad,
		"https://a.example":                  bad,
	} {
		db := &fakeDB{}
		rec := httptest.NewRecorder()
		New(db, []byte("key"), slog.New(slog.DiscardHandler)).ServeHTTP(rec, visitRequest("/v1/sites/portfolio/visits", body))
		if want == bad {
			if rec.Code != 400 || db.loads != 0 || len(db.used) != 0 || len(db.visitors) != 0 {
				t.Errorf("%q = %d, with %d site lookups, want 400 and none", body, rec.Code, db.loads)
			}
			continue
		}
		if rec.Code != 200 || !slices.Equal(db.referrers, []string{want}) {
			t.Errorf("%q = %d %+v, want one visit from %s", body, rec.Code, db.referrers, want)
		}
	}
}

func TestCountryHeader(t *testing.T) {
	for _, tt := range []struct {
		values []string
		want   string
	}{
		{[]string{"IN"}, "IN"}, {nil, "unknown"}, {[]string{""}, "unknown"}, {[]string{"in"}, "unknown"}, {[]string{"IND"}, "unknown"},
		{[]string{"I1"}, "unknown"}, {[]string{"IN\n"}, "unknown"}, {[]string{"IN", "DE"}, "unknown"}, {[]string{"IN, DE"}, "unknown"},
		{[]string{"XX"}, "unknown"},
	} {
		r := httptest.NewRequest("POST", "/", nil)
		r.Header["X-Vercel-Ip-Country"] = tt.values
		if got := country(r); got != tt.want {
			t.Errorf("country(%q) = %q, want %q", tt.values, got, tt.want)
		}
	}
}
