package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/kritagya20/Visitor-Counter-Service/internal/access"
	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

var codePattern = regexp.MustCompile(`\b[0-9a-f]{64}\b`)

var keyPattern = regexp.MustCompile(`vck_[0-9A-Za-z_-]*`)

// runCommand runs a command that must work, and returns what it printed.
func runCommand(t *testing.T, args ...string) string {
	t.Helper()
	var out strings.Builder
	if err := run(t.Context(), args, &out); err != nil {
		t.Fatalf("%s: %v", strings.Join(args, " "), err)
	}
	return out.String()
}

// newSiteID returns an unused ID, and removes the site after the test.
func newSiteID(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	id := "test-" + strings.ToLower(rand.Text())
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `DELETE FROM sites WHERE site_id = $1`, id) // leftover test rows are harmless
	})
	return id
}

// addPendingSite adds a site through the command, and returns its code.
func addPendingSite(t *testing.T, conn *pgx.Conn) (id, code string) {
	t.Helper()
	id = newSiteID(t, conn)
	return id, codePattern.FindString(runCommand(t, "add-site", "-id", id, "-origin", "https://example.com"))
}

// secretForms lists every way in which a code or key could end up in a table or a log.
func secretForms(secret string) []string {
	forms := []string{secret, hex.EncodeToString([]byte(secret))}
	random, isKey := strings.CutPrefix(secret, "vck_")
	if !isKey {
		return forms // a code is already the hexadecimal form of its bytes
	}
	raw, _ := base64.RawURLEncoding.DecodeString(random)
	withoutPrefix := sha256.Sum256([]byte(random))
	return append(forms, random, hex.EncodeToString(raw), hex.EncodeToString(withoutPrefix[:]))
}

// wantNotStored looks for a secret in every row of every table.
func wantNotStored(t *testing.T, conn *pgx.Conn, secret string) {
	t.Helper()
	if len(secret) < 40 {
		t.Fatalf("%q is no secret, so nothing would be checked", secret)
	}
	rows, err := conn.Query(t.Context(), `SELECT tablename FROM pg_tables WHERE schemaname = 'public'`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(tables) < 5 {
		t.Fatalf("tables = %v, %v", tables, err)
	}
	for _, table := range tables {
		var text string
		if err := conn.QueryRow(t.Context(), `SELECT coalesce(string_agg(r::text, E'\n'), '') FROM `+pgx.Identifier{table}.Sanitize()+` r`).Scan(&text); err != nil {
			t.Fatal(err)
		}
		for _, form := range secretForms(secret) {
			if strings.Contains(text, form) {
				t.Errorf("%s contains a secret as %q", table, form)
			}
		}
	}
}

func TestAddSiteWaitsForItsOwner(t *testing.T) {
	conn := openDatabaseForCommands(t)
	id := newSiteID(t, conn)
	printed := runCommand(t, "add-site", "-id", id, "-origin", "https://Example.com:443", "-window", "90")
	code := codePattern.FindString(printed)
	for _, want := range []string{
		"https://example.com/visitor-counter-verification.txt", "_visitor-counter.example.com", "visitor-counter-verification=" + code, "within 7 days",
	} {
		if !strings.Contains(printed, want) {
			t.Errorf("the output does not name %q:\n%s", want, printed)
		}
	}
	var got string
	if err := conn.QueryRow(t.Context(), `
		SELECT concat_ws(' ', origin, state, own_site, analytics_public, refresh_seconds, window_minutes, verify_code_hash = sha256(convert_to($2, 'UTF8')),
			now() - verify_code_created_at < interval '1 minute')
		FROM sites WHERE site_id = $1`, id, code).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "https://example.com pending f f 30 90 t t"; got != want {
		t.Errorf("site = %q, want %q", got, want)
	}
	wantNotStored(t, conn, code)

	db, err := openDatabase(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	site := visits.Site{ID: id, Origin: "https://example.com", WindowMinutes: 90}
	if _, err := db.RecordVisit(t.Context(), site, visits.Visitor{Hash: []byte(id), NetworkHash: []byte(id), Country: "IN", Device: "mobile", Referrer: "direct"}); !errors.Is(err, visits.ErrUnknownSite) {
		t.Errorf("visit to a pending site: %v, want %v", err, visits.ErrUnknownSite)
	}
	if _, err := db.SiteTotals(t.Context(), id); !errors.Is(err, visits.ErrUnknownSite) {
		t.Errorf("totals of a pending site: %v, want %v", err, visits.ErrUnknownSite)
	}

	var out strings.Builder
	if err := run(t.Context(), []string{"add-site", "-id", id, "-origin", "https://example.com"}, &out); !errors.Is(err, store.ErrSiteExists) {
		t.Errorf("same ID again: %v, want %v", err, store.ErrSiteExists)
	}
	if codePattern.MatchString(out.String()) {
		t.Error("a refused command printed a code")
	}
}

func TestNewCodeReplacesTheOld(t *testing.T) {
	conn := openDatabaseForCommands(t)
	id, old := addPendingSite(t, conn)
	if _, err := conn.Exec(t.Context(), `UPDATE sites SET verify_code_created_at = now() - interval '30 days' WHERE site_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"pending", "active", "paused"} {
		if _, err := conn.Exec(t.Context(), `UPDATE sites SET state = $2 WHERE site_id = $1`, id, state); err != nil {
			t.Fatal(err)
		}
		code := codePattern.FindString(runCommand(t, "new-code", "-id", id))
		if code == old {
			t.Error("the code did not change")
		}
		var ok bool
		if err := conn.QueryRow(t.Context(), `
			SELECT state = $2 AND verify_code_hash = sha256(convert_to($3, 'UTF8')) AND now() - verify_code_created_at < interval '1 minute'
			FROM sites WHERE site_id = $1`, id, state, code).Scan(&ok); err != nil || !ok {
			t.Errorf("%s site: the new code was not saved, or the state changed: %v", state, err)
		}
		wantNotStored(t, conn, code)
		old = code
	}
}

func TestOwnSitesNeedNoCode(t *testing.T) {
	conn := openDatabaseForCommands(t)
	id := newSiteID(t, conn)
	runCommand(t, "add-own-site", "-id", id, "-origin", "https://example.com")
	var out strings.Builder
	if err := run(t.Context(), []string{"new-code", "-id", id}, &out); !errors.Is(err, store.ErrOwnSite) || out.Len() > 0 {
		t.Errorf("printed %q, %v, want %v", &out, err, store.ErrOwnSite)
	}
	var got string
	if err := conn.QueryRow(t.Context(), `SELECT concat_ws(' ', state, own_site, verify_code_hash IS NULL) FROM sites WHERE site_id = $1`, id).Scan(&got); err != nil || got != "active t t" {
		t.Errorf("own site = %q, %v", got, err)
	}
	if err := run(t.Context(), []string{"new-code", "-id", "test-missing"}, &out); !errors.Is(err, visits.ErrUnknownSite) {
		t.Errorf("missing site: %v, want %v", err, visits.ErrUnknownSite)
	}
}

func TestAddSiteRefusesUncheckableOrigins(t *testing.T) {
	t.Setenv("ADMIN_DATABASE_URL", "")
	for _, origin := range []string{"http://localhost", "http://localhost:5173", "https://example.com:8443"} {
		err := run(t.Context(), []string{"add-site", "-id", "my-site", "-origin", origin}, &strings.Builder{})
		if err == nil || !strings.Contains(err.Error(), "no port") {
			t.Errorf("%s: %v, want a refusal", origin, err)
		}
	}
}

// checkerFunc stands in for the network, with a rule that the test chooses.
type checkerFunc func(method, host string, codeHash []byte) error

func (f checkerFunc) Check(_ context.Context, method, host string, codeHash []byte) error {
	return f(method, host, codeHash)
}

func stateOf(t *testing.T, conn *pgx.Conn, id string) (state string) {
	t.Helper()
	if err := conn.QueryRow(t.Context(), `SELECT state FROM sites WHERE site_id = $1`, id).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestVerifySite(t *testing.T) {
	conn := openDatabaseForCommands(t)
	id, code := addPendingSite(t, conn)
	verify := func(checker checkerFunc, more ...string) error {
		return verifySite(t.Context(), append([]string{"-id", id}, more...), &strings.Builder{}, checker)
	}
	published := func(want string) checkerFunc {
		return func(method, host string, codeHash []byte) error {
			sum := sha256.Sum256([]byte(code))
			if method != want || host != "example.com" || string(codeHash) != string(sum[:]) {
				return fmt.Errorf("asked for %s of %s", method, host)
			}
			return nil
		}
	}

	if err := verify(func(string, string, []byte) error { return access.ErrNoCode }); !errors.Is(err, access.ErrNoCode) {
		t.Errorf("code not published: %v, want %v", err, access.ErrNoCode)
	}
	// The code changes while the site is asked for it.
	err := verify(func(string, string, []byte) error {
		code = codePattern.FindString(runCommand(t, "new-code", "-id", id))
		return nil
	})
	if !errors.Is(err, store.ErrCodeNotValid) || stateOf(t, conn, id) != "pending" {
		t.Errorf("replaced meanwhile: %v, site %s", err, stateOf(t, conn, id))
	}
	if err := verify(published("dns"), "-method", "dns"); err != nil || stateOf(t, conn, id) != "active" {
		t.Errorf("right code: %v, site %s", err, stateOf(t, conn, id))
	}

	never := func(string, string, []byte) error {
		t.Error("the site was asked, although the answer could not help")
		return nil
	}
	if err := verify(never); err == nil || !strings.Contains(err.Error(), "active, not pending") {
		t.Errorf("active site: %v", err)
	}
	if _, err := conn.Exec(t.Context(), `UPDATE sites SET state = 'pending', verify_code_created_at = now() - interval '168 hours' WHERE site_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if err := verify(never); !errors.Is(err, store.ErrCodeNotValid) {
		t.Errorf("old code: %v, want %v", err, store.ErrCodeNotValid)
	}
	if err := verifySite(t.Context(), nil, &strings.Builder{}, checkerFunc(never)); err == nil || !strings.Contains(err.Error(), "-id") {
		t.Errorf("without ID: %v, want an error about -id", err)
	}
	id = "test-missing"
	if err := verify(never); !errors.Is(err, visits.ErrUnknownSite) {
		t.Errorf("missing site: %v, want %v", err, visits.ErrUnknownSite)
	}
}

func TestIssueKeyShowsItOnce(t *testing.T) {
	conn := openDatabaseForCommands(t)
	id, code := addPendingSite(t, conn)
	issue := func(options ...string) (string, error) {
		var out strings.Builder
		err := issueKey(t.Context(), append([]string{"-id", id}, options...), &out, checkerFunc(func(_, _ string, codeHash []byte) error {
			if sum := sha256.Sum256([]byte(code)); string(codeHash) != string(sum[:]) {
				return access.ErrNoCode
			}
			return nil
		}))
		return out.String(), err
	}
	wantRefused := func(name, about string, options ...string) {
		t.Helper()
		out, err := issue(options...)
		if err == nil || !strings.Contains(err.Error(), about) {
			t.Errorf("%s: %v, want an error about %q", name, err, about)
		}
		if strings.Contains(out+fmt.Sprint(err), "vck_") {
			t.Errorf("%s: a key was shown: %s %v", name, out, err)
		}
	}
	wantIssued := func(options ...string) string {
		t.Helper()
		out, err := issue(options...)
		if err != nil {
			t.Fatal(err)
		}
		keys := keyPattern.FindAllString(out, -1)
		if len(keys) != 1 {
			t.Fatalf("output shows %d keys, want 1:\n%s", len(keys), out)
		}
		wantNotStored(t, conn, keys[0])
		sum := sha256.Sum256([]byte(keys[0]))
		var active bool
		if err := conn.QueryRow(t.Context(), `SELECT cancelled_at IS NULL FROM site_keys WHERE site_id = $1 AND key_hash = $2`, id, sum[:]).Scan(&active); err != nil || !active {
			t.Errorf("the key's own hash is not saved: %v", err)
		}
		return keys[0]
	}

	wantRefused("pending site", "verify-site")
	if _, err := conn.Exec(t.Context(), `UPDATE sites SET state = 'active' WHERE site_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	right := code
	code = "another"
	wantRefused("code not published", access.ErrNoCode.Error())
	code = right
	first := wantIssued()
	wantRefused("used code", "new-code", "-replace")

	code = codePattern.FindString(runCommand(t, "new-code", "-id", id))
	wantRefused("second key", "-replace")
	if second := wantIssued("-replace"); second == first {
		t.Error("the new key is the old one")
	}
	runCommand(t, "cancel-key", "-id", id)
	if n := countKeys(t, conn, id); n != 0 {
		t.Errorf("%d keys work after cancelling", n)
	}
}

func countKeys(t *testing.T, conn *pgx.Conn, id string) (n int) {
	t.Helper()
	if err := conn.QueryRow(t.Context(), `SELECT count(*) FROM site_keys WHERE site_id = $1 AND cancelled_at IS NULL`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestIssueKeyForOwnSite(t *testing.T) {
	conn := openDatabaseForCommands(t)
	id := newSiteID(t, conn)
	runCommand(t, "add-own-site", "-id", id, "-origin", "http://localhost:5173")
	never := checkerFunc(func(string, string, []byte) error {
		t.Error("an own site was asked for a code")
		return nil
	})
	var out strings.Builder
	if err := issueKey(t.Context(), []string{"-id", id}, &out, never); err != nil || len(keyPattern.FindAllString(out.String(), -1)) != 1 {
		t.Errorf("issue-key printed %q, %v", &out, err)
	}
	out.Reset()
	if err := issueKey(t.Context(), []string{"-id", id}, &out, never); !errors.Is(err, store.ErrKeyExists) || out.Len() > 0 {
		t.Errorf("second key printed %q, %v, want %v", &out, err, store.ErrKeyExists)
	}
	if n := countKeys(t, conn, id); n != 1 {
		t.Errorf("%d keys work, want 1", n)
	}
	if err := issueKey(t.Context(), []string{"-id", "test-missing"}, &out, never); !errors.Is(err, visits.ErrUnknownSite) {
		t.Errorf("missing site: %v, want %v", err, visits.ErrUnknownSite)
	}
}

func TestRemoveSite(t *testing.T) {
	conn := openDatabaseForCommands(t)
	id, _ := addPendingSite(t, conn)
	runCommand(t, "remove-site", "-id", id, "-confirm", id)
	var out strings.Builder
	if err := run(t.Context(), []string{"remove-site", "-id", id, "-confirm", id}, &out); !errors.Is(err, visits.ErrUnknownSite) || out.Len() > 0 {
		t.Errorf("again: printed %q, %v, want %v", &out, err, visits.ErrUnknownSite)
	}
}

func TestGoingPrivateNamesTheDelay(t *testing.T) {
	conn := openDatabaseForCommands(t)
	id := newSiteID(t, conn)
	runCommand(t, "add-own-site", "-id", id, "-origin", "https://example.com", "-public-analytics")
	for option, want := range map[string]bool{"-refresh=60": false, "-public-analytics=true": false, "-public-analytics=false": true} {
		if got := strings.Contains(runCommand(t, "set-site", "-id", id, option), "about 20 more seconds"); got != want {
			t.Errorf("%s: the delay is named: %t, want %t", option, got, want)
		}
	}
}
