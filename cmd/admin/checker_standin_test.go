//go:build standin

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The stand-in proves nothing about ownership, so it must never reach a live database.
func TestStandInOnlyForLocalDatabases(t *testing.T) {
	for url, local := range map[string]bool{
		"postgres://admin@localhost/counter":                         true,
		"postgres://admin@127.0.0.1:5433/counter":                    true,
		"postgres://admin@[::1]/counter":                             true,
		"host=localhost user=admin":                                  true,
		"postgres://admin@db.example.com/counter":                    false,
		"postgres://admin@localhost,db.example.com/counter":          false,
		"postgres://admin@localhost/counter?host=db.example.com":     false,
		"postgres://admin@localhost.example.com/counter":             false,
		"host=/tmp user=admin":                                       false,
		"postgres://admin:s3cret@db.example.com:notaport/counter":    false,
		"postgres://admin@localhost/counter?host=localhost,10.0.0.1": false,
	} {
		t.Setenv("ADMIN_DATABASE_URL", url)
		var out strings.Builder
		checker, err := newChecker(&out)
		if local && (err != nil || checker == nil || !strings.Contains(out.String(), "NOT checked")) {
			t.Errorf("%s: %v, printed %q, want it to start with a warning", url, err, &out)
		}
		if !local && (!errors.Is(err, errNotLocal) || checker != nil || strings.Contains(err.Error(), "s3cret")) {
			t.Errorf("%s: %v, want %v", url, err, errNotLocal)
		}
	}
	// No query runs: with one, this would be a failed connection.
	t.Setenv("ADMIN_DATABASE_URL", "postgres://admin@db.invalid/counter")
	if err := run(t.Context(), []string{"verify-site", "-id", "my-site"}, &strings.Builder{}); !errors.Is(err, errNotLocal) {
		t.Errorf("error = %v, want %v", err, errNotLocal)
	}
}

func TestStandInReadsFolder(t *testing.T) {
	conn := openDatabaseForCommands(t)
	t.Chdir(t.TempDir())
	if err := os.Mkdir("standin", 0o700); err != nil {
		t.Fatal(err)
	}
	for method, file := range map[string]struct{ name, before string }{
		"file": {"visitor-counter-verification.txt", ""}, "dns": {"dns.txt", "v=spf1 -all\nvisitor-counter-verification="},
	} {
		id, code := addPendingSite(t, conn)
		verify := func() error {
			return run(t.Context(), []string{"verify-site", "-id", id, "-method", method}, &strings.Builder{})
		}
		if err := verify(); err == nil || stateOf(t, conn, id) != "pending" {
			t.Errorf("%s without the code: %v, site %s", method, err, stateOf(t, conn, id))
		}
		if err := os.WriteFile(filepath.Join("standin", file.name), []byte(file.before+code), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := verify(); err != nil || stateOf(t, conn, id) != "active" {
			t.Errorf("%s with the code: %v, site %s", method, err, stateOf(t, conn, id))
		}
	}
}
