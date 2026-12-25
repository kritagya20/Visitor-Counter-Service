package store

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// fillRandom adds sites in every state with settings, days and lists that differ. The lists of a day add up to it.
func (db testDB) fillRandom(t *testing.T, random *rand.Rand, siteCount int) {
	t.Helper()
	names := map[string][]string{
		"country":  {"IN", "DE", "unknown"},
		"device":   {"desktop", "mobile", "tablet", "unknown"},
		"referrer": {"direct", "unknown", "other", "a-b.example", "a.example", "xn--bcher-kva.example", strings.Repeat("a.", 125) + "abc"},
	}
	var days, views [][]any
	for i := range siteCount {
		id := fmt.Sprintf("site-%c%d", 'a'+random.IntN(26), i)
		var total, uniques int64
		for day := range 20 + random.IntN(380) {
			date := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -day).Format(time.DateOnly)
			n := int64(1 + random.IntN(1000))
			if day == 0 {
				n += 1 << 53 // more than a JSON reader in a browser could keep exactly
			}
			u := random.Int64N(min(n, 1000) + 1)
			total, uniques = total+n, uniques+u
			days = append(days, []any{id, date, n, u})
			for dimension, choices := range names {
				left := n
				for k, name := range choices {
					part := random.Int64N(left + 1)
					if k == len(choices)-1 {
						part = left
					}
					if left -= part; part > 0 {
						views = append(views, []any{id, date, dimension, name, part})
					}
				}
			}
		}
		starting := random.IntN(1_000_000_001)
		if _, err := db.owner.pool.Exec(t.Context(), `
			INSERT INTO sites (site_id, origin, state, own_site, refresh_seconds, window_minutes, analytics_public, created_at,
			                   total_views, unique_visitors, starting_views, starting_uniques, verify_code_hash, verify_code_created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, '2025-05-06 07:08:09.123456+05:30'::timestamptz + make_interval(secs => $8), $9, $10, $11, $12, 'code', now())`,
			id, fmt.Sprintf("https://%s.example:%d", id, 1000+i), []string{"active", "paused", "pending"}[i%3], i%2 == 0,
			[]int{0, 15, 300}[i%3], 15+random.IntN(1426), i%4 == 0, random.IntN(1e6), total, uniques, starting, random.IntN(starting+1)); err != nil {
			t.Fatal(err)
		}
	}
	for table, rows := range map[string][][]any{"daily_totals": days, "daily_breakdown": views} {
		columns := []string{"site_id", "day", "total_views", "unique_visitors"}
		if table == "daily_breakdown" {
			columns = []string{"site_id", "day", "dimension", "name", "total_views"}
		}
		if _, err := db.owner.pool.CopyFrom(t.Context(), pgx.Identifier{table}, columns, pgx.CopyFromRows(rows)); err != nil {
			t.Fatal(err)
		}
	}
}

// rows returns every column of a table as PostgreSQL writes it, so that nothing depends on the export's own code.
func (db testDB) rows(t *testing.T, table string) []string {
	t.Helper()
	found, err := db.owner.pool.Query(t.Context(), `
		SELECT (to_jsonb(r) - 'verify_code_hash' - 'verify_code_created_at')::text FROM `+table+` r ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := pgx.CollectRows(found, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestEveryColumnOfManySitesIsRestored(t *testing.T) {
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	old, restored := openEmptyDatabase(t), openEmptyDatabase(t)
	old.fillRandom(t, rand.New(rand.NewPCG(seed, 0)), 9)
	file, err := json.Marshal(old.export(t))
	if err != nil {
		t.Fatal(err)
	}
	var backup Backup
	if err := json.Unmarshal(file, &backup); err != nil {
		t.Fatal(err)
	}
	if err := restored.owner.Import(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"sites", "daily_totals", "daily_breakdown"} {
		want, got := old.rows(t, table), restored.rows(t, table)
		if len(want) < 9 || !slices.Equal(got, want) {
			t.Errorf("%s: %d rows differ from the %d before", table, len(got), len(want))
		}
	}
	if codes := restored.owner.count(t, `SELECT count(*) FROM sites WHERE verify_code_hash IS NOT NULL`); codes != 0 {
		t.Errorf("%d codes came back", codes)
	}
	// What an owner reads must not change either.
	for _, site := range backup.Sites {
		before, after := old.api.readStats(t, site.SiteID, "2025-01-02", "2026-01-01"), restored.api.readStats(t, site.SiteID, "2025-01-02", "2026-01-01")
		if len(before.Countries) == 0 || fmt.Sprint(before) != fmt.Sprint(after) {
			t.Errorf("%s: the analytics changed", site.SiteID)
		}
	}
}

// The database refuses a row, or goes away, in the middle of each list. Nothing may be kept, and the same file
// must work afterwards.
func TestRestoreThatStopsInTheMiddle(t *testing.T) {
	old, db := openEmptyDatabase(t), openEmptyDatabase(t)
	old.fillRandom(t, rand.New(rand.NewPCG(1, 2)), 4)
	backup := old.export(t)
	for _, sql := range []string{
		`CREATE SEQUENCE seen`,
		`CREATE FUNCTION stop() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
			IF nextval('seen') = TG_ARGV[1]::int THEN
				IF TG_ARGV[0] = 'refuse' THEN RAISE EXCEPTION 'refused'; END IF;
				PERFORM pg_terminate_backend(pg_backend_pid());
			END IF;
			RETURN NEW; END $$`,
	} {
		if _, err := db.owner.pool.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := db.owner.pool.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	for table, rows := range map[string]int{"sites": len(backup.Sites), "daily_totals": len(backup.DailyTotals), "daily_breakdown": len(backup.DailyBreakdown)} {
		for _, how := range []string{"refuse", "disconnect"} {
			exec(`ALTER SEQUENCE seen RESTART`)
			exec(fmt.Sprintf(`CREATE TRIGGER stop BEFORE INSERT ON %s FOR EACH ROW EXECUTE FUNCTION stop('%s', %d)`, table, how, rows/2+1))
			if err := db.owner.Import(t.Context(), backup); err == nil {
				t.Errorf("%s, %s: the restore worked", table, how)
			}
			exec(`DROP TRIGGER stop ON ` + table)
			for _, any := range []string{"sites", "daily_totals", "daily_breakdown"} {
				if left := db.owner.count(t, `SELECT count(*) FROM `+any); left != 0 {
					t.Errorf("%s, %s: %d rows are left in %s", table, how, left, any)
				}
			}
		}
	}
	if err := db.owner.Import(t.Context(), backup); err != nil {
		t.Errorf("the same file afterwards: %v", err)
	}
}
