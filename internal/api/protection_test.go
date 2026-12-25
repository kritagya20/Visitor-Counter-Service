package api

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// privateService is the whole API on tables of its own, whose now() is set by the test. Faults and clock
// changes therefore reach no other test.
type privateService struct {
	*service
	options string // of a connection that finds the private tables
}

// noon is a moment far from midnight in India.
var noon = time.Date(2030, 1, 1, 6, 30, 0, 0, time.UTC)

func startPrivateService(t *testing.T, siteCount int) (privateService, []testSite) {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	owner, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	schema := "test_" + strings.ToLower(rand.Text())
	t.Cleanup(func() {
		_, _ = owner.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) // a leftover schema is harmless
		_ = owner.Close(context.Background())
	})
	statements := []string{`CREATE SCHEMA ` + schema, `SET search_path = ` + schema + `, pg_catalog`}
	for _, table := range []string{"sites", "daily_totals", "daily_breakdown", "site_keys", "visitor_windows", "traffic_limits"} {
		statements = append(statements, `CREATE TABLE `+table+` (LIKE public.`+table+` INCLUDING ALL)`)
	}
	statements = append(statements,
		`CREATE TABLE clock (at timestamptz)`,
		`INSERT INTO clock VALUES ('2030-01-01 06:30:00+00')`,
		`CREATE FUNCTION now() RETURNS timestamptz LANGUAGE sql STABLE AS 'SELECT at FROM `+schema+`.clock'`,
		`GRANT USAGE ON SCHEMA `+schema+` TO counter_api`,
		`GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA `+schema+` TO counter_api`)
	for _, sql := range statements {
		if _, err := owner.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	sites := make([]testSite, siteCount)
	for i := range sites {
		id := fmt.Sprint("site-", i)
		sites[i] = testSite{id: id, origin: "https://" + id + ".example"}
		if _, err := owner.Exec(t.Context(), `INSERT INTO sites (site_id, origin, state, refresh_seconds, window_minutes)
			VALUES ($1, $2, 'active', 45, 90)`, id, sites[i].origin); err != nil {
			t.Fatal(err)
		}
	}
	s := privateService{
		service: &service{hashKey: []byte(rand.Text()), owner: owner, logs: &lockedBuffer{}},
		options: "-c%20search_path%3D" + schema + "%2Cpg_catalog%20-c%20timezone%3DAmerica%2FLos_Angeles",
	}
	s.service = s.another(t)
	return s, sites
}

// another starts one more copy of the API, as the host does under load.
func (s privateService) another(t *testing.T) *service {
	t.Helper()
	instance := *s.service
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	db, err := store.Open(t.Context(), databaseURL+"&options="+s.options+"%20-c%20role%3Dcounter_api")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	server := httptest.NewServer(New(db, instance.hashKey, slog.New(slog.NewJSONHandler(instance.logs, nil))))
	t.Cleanup(func() {
		server.Close()
		db.Close()
	})
	instance.url = server.URL
	return &instance
}

func (s privateService) setClock(t *testing.T, at time.Time) {
	t.Helper()
	s.exec(t, `UPDATE clock SET at = $1`, at)
}

func (s privateService) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := s.owner.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (s privateService) number(t *testing.T, sql string, args ...any) (n int) {
	t.Helper()
	if err := s.owner.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func wantInternalError(t *testing.T, what string, got answer, allowedOrigin string) {
	t.Helper()
	if got.status != http.StatusInternalServerError || strings.TrimSpace(got.body) != `{"error":"internal"}` ||
		got.header.Get("Cache-Control") != "no-store" || got.header.Get("Access-Control-Allow-Origin") != allowedOrigin {
		t.Errorf("%s = %d %s %v, want a plain 500 that %s may read", what, got.status, got.body, got.header, allowedOrigin)
	}
}

// A limit that cannot be checked must refuse the request, and must not disturb the other limits.
func TestOneLimitFails(t *testing.T) {
	for _, tt := range []struct {
		limit                 string
		visitFails, readFails bool
		minuteUsed            int // by the failed visit
	}{
		{"visits_minute", true, false, 0},
		{"reads_minute", false, true, 1},
		{"views_day", true, false, 1},
		{"uniques_window", true, false, 1},
	} {
		t.Run(tt.limit, func(t *testing.T) {
			s, sites := startPrivateService(t, 1)
			site := sites[0]
			s.exec(t, `CREATE FUNCTION fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'secret detail'; END $$`)
			s.exec(t, `CREATE TRIGGER broken BEFORE INSERT ON traffic_limits FOR EACH ROW WHEN (NEW.limit_type = '`+tt.limit+`') EXECUTE FUNCTION fail()`)

			visit := s.post(t, site, "203.0.113.7", "Firefox", nil)
			read := s.readFrom(t, site, "203.0.113.7")
			counted := int64(1)
			if tt.visitFails {
				counted = 0
				wantInternalError(t, "visit", visit, site.origin)
				if rows := s.number(t, `SELECT (SELECT count(*) FROM visitor_windows) + (SELECT count(*) FROM daily_totals)
					+ (SELECT count(*) FROM traffic_limits WHERE limit_type IN ('views_day', 'uniques_window'))`); rows != 0 {
					t.Errorf("the failed visit left %d rows", rows)
				}
			} else if got := visit.totals(t); got.TotalViews != 1 {
				t.Errorf("visit = %+v, want view 1", got)
			}
			if tt.readFails {
				wantInternalError(t, "summary", read, site.origin)
			} else if got := read.totals(t); got.TotalViews != counted {
				t.Errorf("summary = %+v, want %d views", got, counted)
			}
			s.wantCounts(t, site, counted, counted)
			// The minute is checked before the visit and is not given back.
			if used := s.number(t, `SELECT coalesce(sum(used), 0) FROM traffic_limits WHERE limit_type = 'visits_minute'`); used != tt.minuteUsed {
				t.Errorf("the visit used %d units of the minute, want %d", used, tt.minuteUsed)
			}

			s.exec(t, `DROP TRIGGER broken ON traffic_limits`)
			if got := s.post(t, site, "203.0.113.7", "Firefox", nil).totals(t); got.TotalViews != counted+1 || got.UniqueVisitors != 1 {
				t.Errorf("after the fault = %+v, want %d views and 1 visitor", got, counted+1)
			}
			if used := s.number(t, `SELECT used FROM traffic_limits WHERE limit_type = 'visits_minute'`); used != tt.minuteUsed+1 {
				t.Errorf("%d units of the minute used after two visits, want %d", used, tt.minuteUsed+1)
			}
			if strings.Contains(s.logs.String(), "203.0.113") {
				t.Error("the log contains an address")
			}
		})
	}
}

// Every way of writing one address, or an address in one IPv6 block, meets the same four limits.
func TestAddressFormsShareEveryLimit(t *testing.T) {
	for name, tt := range map[string]struct {
		forms []string
		other string
	}{
		"IPv4": {[]string{"203.0.113.7", "::ffff:203.0.113.7", "::FFFF:CB00:7107", "0:0:0:0:0:ffff:cb00:7107"}, "203.0.113.8"},
		"IPv6": {[]string{"2001:db8:1:2::1", "2001:DB8:1:2:ffff:ffff:ffff:ffff", "2001:0db8:0001:0002:0000:0000:0000:0001", "2001:db8:1:2::1%eth0"}, "2001:db8:1:3::1"},
	} {
		t.Run(name, func(t *testing.T) {
			s, sites := startPrivateService(t, 2)
			copies := []*service{s.service, s.another(t)}
			var visited, read tally
			var wg sync.WaitGroup
			for i := range 80 {
				ip, instance := tt.forms[i%4], copies[i/4%2]
				wg.Go(func() { read.add(instance.readFrom(t, sites[0], ip)) })
				if i < 40 {
					wg.Go(func() { visited.add(instance.post(t, sites[0], ip, fmt.Sprint("Firefox ", i), nil)) })
				}
			}
			wg.Wait()
			visited.want(t, "visits", 30, 10)
			read.want(t, "reads", 60, 20)
			s.wantCounts(t, sites[0], 30, 20)

			// One microsecond before the minute ends every form is still refused; at its end one is allowed.
			s.setClock(t, noon.Add(time.Minute-time.Microsecond))
			for _, ip := range tt.forms {
				if a, b := s.post(t, sites[1], ip, "Firefox", nil), s.readFrom(t, sites[1], ip); a.status != 429 || b.status != 429 {
					t.Errorf("%s just before the end: visit %d, read %d, want 429", ip, a.status, b.status)
				}
			}
			s.setClock(t, noon.Add(time.Minute))
			s.exec(t, `UPDATE traffic_limits SET used = 499 WHERE limit_type = 'views_day'`)
			for i, ip := range tt.forms {
				if got := s.post(t, sites[0], ip, "Firefox", nil).totals(t); got.TotalViews != 31 {
					t.Errorf("%s, visit %d of the day = %+v, want 31 views", ip, 500+i, got)
				}
			}
			// The neighbour has their own limits.
			if got := s.post(t, sites[0], tt.other, "Firefox", nil).totals(t); got.TotalViews != 32 {
				t.Errorf("%s = %+v, want view 32", tt.other, got)
			}
		})
	}
}

// Anything but exactly one address is a fault of the host, and must not be guessed around.
func TestOddAddressHeadersAreRefused(t *testing.T) {
	s, sites := startPrivateService(t, 1)
	for _, values := range [][]string{
		nil, {""}, {"203.0.113.7", "203.0.113.7"}, {"203.0.113.7, 203.0.113.8"}, {"203.0.113.7:443"}, {"[2001:db8::1]"},
		{"203.000.113.007"}, {"203.0.113"}, {"3405803783"}, {"2001:db8:1:2::/64"}, {"localhost"}, {"203.0.113.7' OR 1=1"},
	} {
		change := func(r *http.Request) { r.Header[ipHeader] = values }
		wantInternalError(t, fmt.Sprintf("visit from %q", values), s.post(t, sites[0], "", "Firefox", change), sites[0].origin)
		wantInternalError(t, fmt.Sprintf("summary for %q", values), s.post(t, sites[0], "", "Firefox", func(r *http.Request) {
			change(r)
			r.Method, r.URL.Path = "GET", "/v1/sites/"+sites[0].id+"/summary"
		}), sites[0].origin)
	}
	s.wantCounts(t, sites[0], 0, 0)
	if rows := s.number(t, `SELECT count(*) FROM traffic_limits`); rows != 0 {
		t.Errorf("refused requests used %d limits", rows)
	}
	for _, private := range []string{"203.0", "203.000", "2001:db8", "3405803783", "localhost"} {
		if strings.Contains(s.logs.String(), private) {
			t.Errorf("the log contains %q", private)
		}
	}
}

// Go's own client cannot send these, so they are written by hand.
func TestOddSignatures(t *testing.T) {
	s, sites := startPrivateService(t, 1)
	address, err := url.Parse(s.url)
	if err != nil {
		t.Fatal(err)
	}
	views := int64(0)
	for _, tt := range []struct {
		name, headers string
		counts        bool
	}{
		{"no header", "", false},
		{"empty header", "User-Agent:\r\n", false},
		{"only spaces and tabs", "User-Agent: \t  \t\r\n", false},
		{"bot after a browser", "User-Agent: Firefox\t(compatible; GOOGLEBOT)\r\n", false},
		{"mixed case", "user-agent: hEaDlEsScHrOmE/143\r\n", false},
		{"browser", "User-Agent: Firefox/146.0\r\n", true},
		{"not UTF-8", "User-Agent: Firefox \xff\xfe\r\n", true},
		{"emoji", "User-Agent: Firefox \U0001F600\r\n", true},
	} {
		conn, err := net.Dial("tcp", address.Host)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fmt.Fprintf(conn, "POST /v1/sites/%s/visits HTTP/1.1\r\nHost: x\r\nOrigin: %s\r\n%s: %s\r\nContent-Length: 0\r\nConnection: close\r\n%s\r\n",
			sites[0].id, sites[0].origin, ipHeader, newAddress(), tt.headers)
		response, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		_ = conn.Close()
		if tt.counts {
			views++
		}
		if got := (answer{response.StatusCode, response.Header, string(body)}).totals(t); got.TotalViews != views {
			t.Errorf("%s: %d views, want %d", tt.name, got.TotalViews, views)
		}
	}
	s.wantCounts(t, sites[0], views, views)
}

// Everything the operator and the public can do, at the same moment, on two copies of the API.
func TestEverythingTogether(t *testing.T) {
	s, sites := startPrivateService(t, 1)
	site := sites[0]
	copies := []*service{s.service, s.another(t)}
	operator, err := store.Open(t.Context(), os.Getenv("TEST_DATABASE_URL")+"&options="+s.options)
	if err != nil {
		t.Fatal(err)
	}
	defer operator.Close()
	var mu sync.Mutex
	told := map[int64]bool{}
	var people, others sync.WaitGroup
	stop := make(chan struct{})
	others.Go(func() { // the operator
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			refresh, window := 15+i%200, 15+i%1000
			_, err := operator.ChangeSettings(t.Context(), site.id, visits.SettingsChange{RefreshSeconds: &refresh, WindowMinutes: &window})
			if err != nil {
				t.Errorf("change settings: %v", err)
			}
			if err := operator.PauseSite(t.Context(), site.id); err != nil {
				t.Errorf("pause: %v", err)
			}
			if err := operator.ResumeSite(t.Context(), site.id); err != nil {
				t.Errorf("resume: %v", err)
			}
		}
	})
	for i := range 300 {
		people.Go(func() {
			instance, ip := copies[i%2], netip.AddrFrom4([4]byte{198, 51, 100, byte(i % 150)}).String()
			var got totalsResponse
			a := instance.post(t, site, ip, "Firefox", nil)
			if err := json.Unmarshal([]byte(a.body), &got); err != nil || a.status != 200 {
				t.Errorf("visit = %d %s", a.status, a.body)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			told[got.TotalViews] = true
		})
		if i%3 == 0 {
			people.Go(func() { copies[i%2].read(t, site).decode(t) })
			people.Go(func() { copies[i%2].post(t, site, newAddress(), "Googlebot/2.1", nil).decode(t) })
		}
	}
	people.Wait()
	close(stop)
	others.Wait()

	// A counted visit is told a new number. A visit during a pause repeats one, or is told 0.
	delete(told, 0)
	views := s.number(t, `SELECT total_views FROM sites`)
	windows := s.number(t, `SELECT count(*) FROM visitor_windows`)
	if len(told) != views {
		t.Errorf("%d different totals were told for %d views", len(told), views)
	}
	if views == 0 || views == 300 {
		t.Logf("%d of 300 visits were counted, so the pauses met none or all", views)
	}
	s.wantCounts(t, site, int64(views), int64(windows))
}
