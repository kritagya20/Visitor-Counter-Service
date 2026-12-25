package api

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kritagya20/Visitor-Counter-Service/internal/access"
	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// Only the exact origin gets numbers. Anything that merely looks like it is another website.
func TestOnlyTheExactOriginGetsTotals(t *testing.T) {
	s, sites := startPrivateService(t, 3)
	s.setState(t, sites[2], "pending")
	s.setStart(t, sites[0], 7000, 600)
	own, host := sites[0].origin, strings.TrimPrefix(sites[0].origin, "https://")
	ask := func(method, id string, origins []string) answer {
		return s.post(t, sites[0], "203.0.113.7", "Firefox", func(r *http.Request) {
			r.Method, r.URL.Path = method, "/v1/sites/"+id+"/summary"
			if method == "POST" {
				r.URL.Path = "/v1/sites/" + id + "/visits"
			}
			r.Header["Origin"] = origins
		})
	}
	for _, method := range []string{"GET", "HEAD", "POST"} {
		for _, origins := range [][]string{
			nil, {""}, {"null"}, {"*"}, {sites[1].origin}, {"http://" + host}, {own + "/"}, {own + ":443"}, {own + "."},
			{"https://www." + host}, {"https://sub." + host}, {own + ".evil.example"}, {"https://evil.example#" + own},
			{"https://" + strings.ToUpper(host)}, {host}, {own + ", https://evil.example"}, {own + "\u00a0"}, {"https://evil.example", own},
		} {
			got := ask(method, sites[0].id, origins)
			if got.status != 403 || got.header.Get("Cache-Control") != "no-store" || got.header.Get("Access-Control-Allow-Origin") != "" || got.header.Get("Vary") != "Origin" {
				t.Errorf("%s from %q = %d %v, want 403 that nobody may read or keep", method, origins, got.status, got.header)
			}
			if method != "HEAD" && strings.TrimSpace(got.body) != `{"error":"origin_not_allowed"}` {
				t.Errorf("%s from %q = %s, want no numbers", method, origins, got.body)
			}
			// Without this, a stranger could learn which IDs exist but wait for their owner.
			for _, id := range []string{sites[2].id, "missing"} {
				if got := ask(method, id, origins); got.status != 404 || got.header.Get("Access-Control-Allow-Origin") != "" {
					t.Errorf("%s for %s from %q = %d, want 404", method, id, origins, got.status)
				}
			}
		}
	}
	if used := s.number(t, `SELECT count(*) FROM traffic_limits`); used != 0 {
		t.Errorf("refused origins used %d limits", used)
	}
	s.wantCounts(t, sites[0], 0, 0)
	got := s.readFrom(t, sites[0], "203.0.113.7")
	if got.totals(t).TotalViews != 7000 || got.header.Get("Vary") != "Origin" || got.header.Get("Access-Control-Allow-Origin") != own || got.header.Get("Cache-Control") != "public, max-age=0, s-maxage=15" {
		t.Errorf("own origin = %d %s %v", got.status, got.body, got.header)
	}
}

// One address uses all three limits at once, in every way of writing it, on two copies of the API.
func TestThreeLimitsStaySeparate(t *testing.T) {
	for name, forms := range map[string][]string{
		"IPv4": {"203.0.113.7", "::ffff:203.0.113.7", "::FFFF:CB00:7107"},
		"IPv6": {"2001:db8:1:2::1", "2001:DB8:1:2:ffff:ffff:ffff:ffff", "2001:0db8:0001:0002:0000:0000:0000:0001"},
	} {
		t.Run(name, func(t *testing.T) {
			s, sites := startPrivateService(t, 2)
			key := s.newKey(t, sites[0])
			copies := []*service{s.service, s.another(t)}
			var visited, read, analysed tally
			var wg sync.WaitGroup
			for i := range 80 {
				ip, instance := forms[i%3], copies[i%2]
				wg.Go(func() { read.add(instance.readFrom(t, sites[0], ip)) })
				if i < 40 {
					wg.Go(func() { visited.add(instance.post(t, sites[0], ip, "Firefox", nil)) })
				}
				if i < 15 {
					wg.Go(func() { analysed.add(instance.statsFrom(t, sites[0], ip, "", key)) })
				}
			}
			wg.Wait()
			visited.want(t, "visits", 30, 10)
			read.want(t, "reads", 60, 20)
			analysed.want(t, "analytics", 5, 10)
			s.wantCounts(t, sites[0], 30, 1)

			// The next one is allowed exactly a minute after the first, for any site.
			s.setPublic(t, sites[1], true)
			s.setClock(t, noon.Add(time.Minute-time.Microsecond))
			for _, ip := range forms {
				got := s.statsFrom(t, sites[1], ip, "", "")
				if got.status != 429 || got.header.Get("Access-Control-Allow-Origin") != "" || got.header.Get("Cache-Control") != "no-store" {
					t.Errorf("%s just before the end = %d %v, want 429", ip, got.status, got.header)
				}
			}
			s.setClock(t, noon.Add(time.Minute))
			for i := range 6 {
				want := 200
				if i == 5 {
					want = 429
				}
				if got := s.statsFrom(t, sites[1], forms[i%3], "", ""); got.status != want {
					t.Errorf("request %d of the next minute = %d, want %d", i+1, got.status, want)
				}
			}
		})
	}
}

func TestStatsLimitFailsAlone(t *testing.T) {
	s, sites := startPrivateService(t, 1)
	s.setPublic(t, sites[0], true)
	for _, values := range [][]string{nil, {""}, {"203.0.113.7", "203.0.113.7"}, {"203.0.113.7, 203.0.113.8"}, {"203.0.113.7:443"}, {"localhost"}} {
		got := s.post(t, sites[0], "", "", func(r *http.Request) {
			r.Method, r.URL.Path = "GET", "/v1/sites/"+sites[0].id+"/stats"
			r.Header[ipHeader] = values
		})
		wantInternalError(t, fmt.Sprintf("stats for %q", values), got, "")
	}
	if used := s.number(t, `SELECT count(*) FROM traffic_limits`); used != 0 {
		t.Errorf("requests without an address used %d limits", used)
	}
	s.exec(t, `CREATE FUNCTION fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'secret detail'; END $$`)
	s.exec(t, `CREATE TRIGGER broken BEFORE INSERT ON traffic_limits FOR EACH ROW WHEN (NEW.limit_type = 'stats_minute') EXECUTE FUNCTION fail()`)
	wantInternalError(t, "stats", s.statsFrom(t, sites[0], "203.0.113.7", "", ""), "")
	if got := s.post(t, sites[0], "203.0.113.7", "Firefox", nil).totals(t); got.TotalViews != 1 {
		t.Errorf("visit = %+v", got)
	}
	if got := s.readFrom(t, sites[0], "203.0.113.7").totals(t); got.TotalViews != 1 {
		t.Errorf("summary = %+v", got)
	}
}

type named struct {
	Name       string
	TotalViews int64
}

// group is the PRD's rule for a list, written again in Go: fewer than 5 views become "other", and so does
// everything after the 19 largest referrers. Equal ones are ordered by name.
func group(views map[string]int64, referrers bool) []named {
	list, rest := []named{}, int64(0)
	for name, n := range views {
		if name == "other" || n < 5 {
			rest += n
			continue
		}
		list = append(list, named{name, n})
	}
	slices.SortFunc(list, func(a, b named) int {
		return cmp.Or(cmp.Compare(b.TotalViews, a.TotalViews), cmp.Compare(a.Name, b.Name))
	})
	for referrers && len(list) > 19 {
		rest += list[len(list)-1].TotalViews
		list = list[:len(list)-1]
	}
	if rest > 0 {
		list = append(list, named{"other", rest})
	}
	return list
}

// Random counts for two sites are read through the API and compared with sums made without SQL.
func TestStatsMatchSumsMadeElsewhere(t *testing.T) {
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	random := rand.New(rand.NewPCG(seed, 0))
	s, sites := startPrivateService(t, 2)
	today := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	type cell struct {
		site, day       int // days before today; negative is the future
		dimension, name string
	}
	counted := map[cell]int64{}
	days := map[[2]int][2]int64{}
	names := map[string][]string{"country": {"IN", "DE", "US", "FR", "unknown"}, "device": {"desktop", "mobile", "tablet", "unknown"}, "referrer": {"direct", "unknown", "other"}}
	for i := range 40 {
		names["referrer"] = append(names["referrer"], fmt.Sprintf("site%02d.example", i))
	}
	for site := range sites {
		s.setStart(t, sites[site], 5000, 400) // belongs to no day
		for day := -2; day <= 45; day++ {
			if random.IntN(3) == 0 {
				continue
			}
			views := int64(1 + random.IntN(30))
			uniques := random.Int64N(views + 1)
			days[[2]int{site, day}] = [2]int64{views, uniques}
			s.exec(t, `INSERT INTO daily_totals VALUES ($1, $2, $3, $4)`, sites[site].id, today.AddDate(0, 0, -day), views, uniques)
			for dimension, choices := range names {
				for range views {
					counted[cell{site, day, dimension, choices[random.IntN(len(choices))]}]++
				}
			}
		}
	}
	for c, views := range counted {
		s.exec(t, `INSERT INTO daily_breakdown VALUES ($1, $2, $3, $4, $5)`, sites[c.site].id, today.AddDate(0, 0, -c.day), c.dimension, c.name, views)
	}

	ranges := [][2]int{{30, 1}, {0, 0}, {1, 1}, {1, -2}, {45, -2}, {364, 0}, {-1, -2}}
	for range 25 {
		from := random.IntN(46)
		ranges = append(ranges, [2]int{from, random.IntN(from + 1)})
	}
	for i, r := range ranges {
		for site := range sites {
			query := fmt.Sprintf("from=%s&to=%s", today.AddDate(0, 0, -r[0]).Format(time.DateOnly), today.AddDate(0, 0, -r[1]).Format(time.DateOnly))
			if i == 0 {
				query = "" // the default is the 30 days that ended yesterday
			}
			got := s.readStats(t, sites[site], query, s.newKey(t, sites[site]))
			var body struct {
				Daily []struct {
					Date                       string
					TotalViews, UniqueVisitors int64
				}
				Countries, Devices, Referrers []named
			}
			if err := json.Unmarshal([]byte(got.body), &body); err != nil || got.status != 200 {
				t.Fatalf("%s = %d %s", query, got.status, got.body)
			}
			sums := map[string]map[string]int64{"country": {}, "device": {}, "referrer": {}}
			for c, views := range counted {
				if c.site == site && c.day <= r[0] && c.day >= max(r[1], 1) {
					sums[c.dimension][c.name] += views
				}
			}
			var total, listed int64
			if len(body.Daily) != r[0]-r[1]+1 {
				t.Fatalf("%q has %d days, want %d", query, len(body.Daily), r[0]-r[1]+1)
			}
			for n, day := range body.Daily {
				ago := r[0] - n
				want := days[[2]int{site, ago}]
				if ago < 1 {
					want = [2]int64{}
				}
				total += want[0]
				if day.Date != today.AddDate(0, 0, -ago).Format(time.DateOnly) || day.TotalViews != want[0] || day.UniqueVisitors != want[1] {
					t.Errorf("%q, %d days ago = %+v, want %v", query, ago, day, want)
				}
			}
			for dimension, list := range map[string][]named{"country": body.Countries, "device": body.Devices, "referrer": body.Referrers} {
				if want := group(sums[dimension], dimension == "referrer"); !slices.Equal(list, want) {
					t.Errorf("%q, %s = %v\nwant %v", query, dimension, list, want)
				}
				listed = 0
				for _, item := range list {
					listed += item.TotalViews
				}
				if listed != total {
					t.Errorf("%q, %s adds up to %d, and the days to %d", query, dimension, listed, total)
				}
			}
		}
	}
}

// A day appears in the analytics when it ends in India. The totals never wait.
func TestDayAppearsWhenItEndsInIndia(t *testing.T) {
	s, sites := startPrivateService(t, 1)
	key := s.newKey(t, sites[0])
	midnight := time.Date(2030, 1, 1, 18, 30, 0, 0, time.UTC) // 00:00 on 2 January in India
	s.setClock(t, midnight.Add(-time.Microsecond))
	s.visitFrom(t, sites[0], 6, "IN", iphone, `{"referrer":"https://a.example"}`)
	shows := func(query string, appears bool) {
		t.Helper()
		got := s.readStats(t, sites[0], query, key)
		for _, part := range []string{`{"date":"2030-01-01","totalViews":6,"uniqueVisitors":6}`, `"countries":[{"name":"IN","totalViews":6}]`,
			`"devices":[{"name":"mobile","totalViews":6}]`, `"referrers":[{"name":"a.example","totalViews":6}]`} {
			if got.status != 200 || strings.Contains(got.body, part) != appears {
				t.Errorf("%q = %d %s, shows %s: want %t", query, got.status, got.body, part, appears)
			}
		}
		if strings.Contains(got.body, `"uniqueVisitors":1`) {
			t.Errorf("%q shows an unfinished day: %s", query, got.body)
		}
	}
	const both = "from=2030-01-01&to=2030-01-02"
	shows("", false)
	shows(both, false)
	if got := s.read(t, sites[0]).totals(t); got.TotalViews != 6 {
		t.Errorf("totals before midnight = %+v", got)
	}
	s.setClock(t, midnight)
	s.visitFrom(t, sites[0], 1, "DE", windows, "")
	shows("", true)
	shows(both, true)
	if got := s.read(t, sites[0]).totals(t); got.TotalViews != 7 {
		t.Errorf("totals after midnight = %+v", got)
	}
	s.wantCounts(t, sites[0], 7, 7)
}

// The operator replaces and cancels keys and changes who may read, while two copies of the API answer. A
// request that ran while nothing changed must follow the rules of that moment, without any delay.
func TestAccessChangesWhileAnalyticsAreRead(t *testing.T) {
	s, sites := startPrivateService(t, 2)
	copies := []*service{s.service, s.another(t)}
	operator, err := store.Open(t.Context(), os.Getenv("TEST_DATABASE_URL")+"&options="+s.options)
	if err != nil {
		t.Fatal(err)
	}
	defer operator.Close()
	s.exec(t, `UPDATE sites SET own_site = true`)
	s.visitFrom(t, sites[0], 9, "IN", iphone, "")
	s.setClock(t, noon.Add(24*time.Hour))
	other := access.NewKey()
	if err := operator.IssueKey(t.Context(), sites[1].id, nil, access.Hash(other), false); err != nil {
		t.Fatal(err)
	}

	type rules struct {
		current, old string
		public       bool
	}
	var state atomic.Pointer[rules] // nil while a change is on its way
	now := rules{current: access.NewKey(), old: access.NewKey()}
	if err := operator.IssueKey(t.Context(), sites[0].id, nil, access.Hash(now.current), false); err != nil {
		t.Fatal(err)
	}
	first := now
	state.Store(&first)

	stop := make(chan struct{})
	var readers sync.WaitGroup
	var checked, allowed, refused atomic.Int64
	for i := range 6 {
		readers.Go(func() {
			for n := i; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				before := state.Load()
				if before == nil {
					continue
				}
				key, right := "", false
				switch n % 4 {
				case 0, 1:
					key, right = before.current, before.current != ""
				case 2:
					key = before.old
				case 3:
					key = other
				}
				got := copies[n%2].readStats(t, sites[0], "", key)
				if state.Load() != before {
					continue // the rules changed on the way, so both answers can be right
				}
				checked.Add(1)
				want, cache, origin := 401, "private, no-store", ""
				if right || before.public {
					want = 200
				}
				if before.public {
					cache, origin = "public, max-age=0, s-maxage=15", "*"
				}
				if got.status != want || got.header.Get("Cache-Control") != cache || got.header.Get("Access-Control-Allow-Origin") != origin {
					t.Errorf("key %d, public %t = %d %v, want %d", n%4, before.public, got.status, got.header, want)
				}
				if got.status == 200 {
					allowed.Add(1)
					if !strings.Contains(got.body, `"countries":[{"name":"IN","totalViews":9}]`) {
						t.Errorf("body = %s", got.body)
					}
				} else {
					refused.Add(1)
					if strings.TrimSpace(got.body) != `{"error":"unauthorized"}` {
						t.Errorf("body = %s", got.body)
					}
				}
			}
		})
	}
	readers.Go(func() { // visits go on meanwhile
		for i := range 100 {
			copies[i%2].post(t, sites[0], newAddress(), "Firefox", nil).decode(t)
		}
	})
	for i := range 60 {
		state.Store(nil)
		switch i % 4 {
		case 0, 3:
			key := access.NewKey()
			if err := operator.IssueKey(t.Context(), sites[0].id, nil, access.Hash(key), true); err != nil {
				t.Fatal(err)
			}
			if now.current != "" {
				now.old = now.current
			}
			now.current = key
		case 1:
			now.public = !now.public
			if _, err := operator.ChangeSettings(t.Context(), sites[0].id, visits.SettingsChange{AnalyticsPublic: &now.public}); err != nil {
				t.Fatal(err)
			}
		case 2:
			if err := operator.CancelKey(t.Context(), sites[0].id); err != nil {
				t.Fatal(err)
			}
			now.old, now.current = now.current, ""
		}
		next := now
		state.Store(&next)
		for goal := checked.Load() + 8; checked.Load() < goal && !t.Failed(); {
			time.Sleep(time.Millisecond) // until enough answers met these rules
		}
	}
	close(stop)
	readers.Wait()
	if allowed.Load() < 50 || refused.Load() < 50 {
		t.Errorf("%d answers allowed and %d refused, so little was checked", allowed.Load(), refused.Load())
	}
	s.wantCounts(t, sites[0], 109, 109)
	for _, key := range []string{now.current, now.old, other} {
		if key != "" {
			wantNoSecret(t, s.logs.String(), key)
		}
	}
}
