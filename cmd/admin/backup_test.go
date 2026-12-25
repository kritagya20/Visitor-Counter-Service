package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
)

// openBackupSchema gives the commands their own tables, because an export holds every site.
func openBackupSchema(t *testing.T) *pgx.Conn {
	t.Helper()
	conn := openDatabaseForCommands(t)
	schema := "test_" + strings.ToLower(rand.Text())
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) // a leftover schema is harmless
	})
	statements := []string{`CREATE SCHEMA ` + schema, `SET search_path = ` + schema}
	for _, table := range []string{"sites", "daily_totals", "daily_breakdown", "site_keys"} {
		statements = append(statements, `CREATE TABLE `+table+` (LIKE public.`+table+` INCLUDING ALL)`)
	}
	for _, sql := range statements {
		if _, err := conn.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	t.Setenv("ADMIN_DATABASE_URL", conn.Config().ConnString()+"&options=-c%20search_path%3D"+schema)
	return conn
}

// fillBackup adds a site with counts, and hashes that no export may hold.
func fillBackup(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	for _, sql := range []string{
		`INSERT INTO sites (site_id, origin, state, total_views, unique_visitors, verify_code_hash, verify_code_created_at)
		 VALUES ('secret-site', 'https://secret.example', 'active', 987654, 4321, 'code-hash', now())`,
		`INSERT INTO daily_totals VALUES ('secret-site', '2026-01-01', 987654, 4321)`,
		`INSERT INTO daily_breakdown VALUES ('secret-site', '2026-01-01', 'country', 'IN', 987654)`,
		`INSERT INTO site_keys VALUES ('key-hash', 'secret-site')`,
	} {
		if _, err := conn.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
}

func TestExport(t *testing.T) {
	fillBackup(t, openBackupSchema(t))
	path := filepath.Join(t.TempDir(), "counts.json")
	if got := runCommand(t, "export", "-out", path); got != "Export written.\n" {
		t.Errorf("printed %q", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("the file has mode %v, want 0600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"totalViews":987654`) {
		t.Errorf("the export lacks the views: %s", raw)
	}
	for _, secret := range []string{"code-hash", "key-hash"} {
		for _, form := range append(secretForms(secret), base64.StdEncoding.EncodeToString([]byte(secret))) {
			if strings.Contains(string(raw), form) {
				t.Errorf("the export holds %s", secret)
			}
		}
	}

	if err := run(t.Context(), []string{"export", "-out", path}, &strings.Builder{}); !errors.Is(err, fs.ErrExist) {
		t.Errorf("second export: error %v, want that the file exists", err)
	}
	if again, err := os.ReadFile(path); err != nil || string(again) != string(raw) {
		t.Errorf("the second export changed the file: %v", err)
	}
}

func TestExportLeavesNoHalfFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "counts.json")
	if err := writeNewFile(path, make(chan int)); err == nil {
		t.Error("wrote something that is not JSON")
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the unfinished file is still there: %v", err)
	}
}

// The log of the scheduled job can be public.
func TestExportKeepsSecrets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "counts.json")
	for name, databaseURL := range map[string]string{
		"no database":     "postgres://secret-user:secret-word@127.0.0.1:1/secret-name",
		"unreadable URL":  "postgres://secret-user:secret-word@secret-host:port/secret-name",
		"missing setting": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ADMIN_DATABASE_URL", databaseURL)
			var out strings.Builder
			if err := run(t.Context(), []string{"export", "-out", path}, &out); err == nil || err.Error() != errExportFailed.Error() || out.Len() > 0 {
				t.Errorf("printed %q, error %v, want only %q", &out, err, errExportFailed)
			}
			if err := run(t.Context(), []string{"export", "-out", path, "-details"}, &out); err == nil || errors.Is(err, errExportFailed) || strings.Contains(err.Error(), "secret-word") {
				t.Errorf("with details: error %v, want the reason without the password", err)
			}
			if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a failed export left a file: %v", err)
			}
		})
	}
}

func TestImportRestoresAnExport(t *testing.T) {
	fillBackup(t, openBackupSchema(t))
	dir := t.TempDir()
	first, second := filepath.Join(dir, "first.json"), filepath.Join(dir, "second.json")
	runCommand(t, "export", "-out", first)
	if err := run(t.Context(), []string{"import", "-in", first}, &strings.Builder{}); !errors.Is(err, store.ErrNotEmpty) {
		t.Errorf("import into the full database: error %v, want %v", err, store.ErrNotEmpty)
	}

	openBackupSchema(t)
	want := "Restored 1 sites with 1 days. Their owners need new keys, and pending sites need new codes.\n"
	if got := runCommand(t, "import", "-in", first); got != want {
		t.Errorf("printed %q, want %q", got, want)
	}
	runCommand(t, "export", "-out", second)
	var files [2]string
	for i, path := range []string{first, second} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		files[i] = exportedAt.ReplaceAllString(string(raw), "")
	}
	if files[0] != files[1] {
		t.Errorf("the restored database exports\n%s, want\n%s", files[1], files[0])
	}
}

var exportedAt = regexp.MustCompile(`"exportedAt":"[^"]*",`)

const goodExport = `{"version":1,"exportedAt":"2026-01-02T00:00:00Z",` +
	`"rows":{"sites":1,"dailyTotals":2,"dailyBreakdown":1},"views":{"sites":7,"dailyTotals":7,"dailyBreakdown":7},` +
	`"uniques":{"sites":3,"dailyTotals":3,"dailyBreakdown":0},` +
	`"sites":[{"siteId":"a","origin":"https://a.example","state":"active","ownSite":true,"refreshSeconds":30,"windowMinutes":60,` +
	`"analyticsPublic":false,"createdAt":"2026-01-01T00:00:00Z","totalViews":7,"uniqueVisitors":3,"startingViews":0,"startingUniques":0}],` +
	`"dailyTotals":[{"siteId":"a","day":"2026-01-01","totalViews":6,"uniqueVisitors":2},{"siteId":"a","day":"2026-01-02","totalViews":1,"uniqueVisitors":1}],` +
	`"dailyBreakdown":[{"siteId":"a","day":"2026-01-01","dimension":"country","name":"IN","totalViews":7}]}` + "\n"

const emptyExport = `{"version":1,"rows":{},"views":{},"uniques":{},"sites":[],"dailyTotals":[],"dailyBreakdown":[]}`

// A bad file is refused before the command connects, so these need no database.
func TestImportRefusesDamagedFiles(t *testing.T) {
	if _, err := readBackup(strings.NewReader(goodExport)); err != nil {
		t.Fatalf("a good export: %v", err)
	}
	if _, err := readBackup(strings.NewReader(emptyExport)); err != nil {
		t.Fatalf("an export without sites: %v", err)
	}
	// Without its last line break the export is still complete.
	for length := range len(goodExport) - 1 {
		if _, err := readBackup(strings.NewReader(goodExport[:length])); err == nil {
			t.Errorf("an export cut off after %d bytes was accepted", length)
		}
	}
	for _, list := range []string{"sites", "dailyTotals", "dailyBreakdown"} {
		empty := strings.Replace(emptyExport, `"`+list+`":[]`, `"`+list+`":null`, 1)
		if _, err := readBackup(strings.NewReader(empty)); err == nil {
			t.Errorf("an export without the list %s was accepted", list)
		}
	}
	for name, change := range map[string][2]string{
		"other version":    {`"version":1`, `"version":2`},
		"unknown field":    {`"version":1`, `"version":1,"extra":true`},
		"list empty":       {`[{"siteId":"a","day":"2026-01-01","dimension":"country","name":"IN","totalViews":7}]`, `[]`},
		"day missing":      {`,{"siteId":"a","day":"2026-01-02","totalViews":1,"uniqueVisitors":1}`, ``},
		"site's views":     {`"totalViews":7,"uniqueVisitors":3,"s`, `"totalViews":8,"uniqueVisitors":3,"s`},
		"site's visitors":  {`"uniqueVisitors":3,"s`, `"uniqueVisitors":2,"s`},
		"day's views":      {`"totalViews":6`, `"totalViews":5`},
		"day's visitors":   {`"uniqueVisitors":2}`, `"uniqueVisitors":0}`},
		"country's views":  {`"IN","totalViews":7`, `"IN","totalViews":1`},
		"second export":    {"\n", goodExport},
		"text at the end":  {"\n", "x"},
		"number with dots": {`"totalViews":6`, `"totalViews":6.5`},
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(goodExport, change[0]) {
				t.Fatalf("nothing to change: %s", change[0])
			}
			path := filepath.Join(t.TempDir(), "counts.json")
			if err := os.WriteFile(path, []byte(strings.Replace(goodExport, change[0], change[1], 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("ADMIN_DATABASE_URL", "")
			if err := run(t.Context(), []string{"import", "-in", path}, &strings.Builder{}); err == nil || !strings.Contains(err.Error(), "damaged") {
				t.Errorf("error %v, want that the file is damaged", err)
			}
		})
	}
}
