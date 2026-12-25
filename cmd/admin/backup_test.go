package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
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
