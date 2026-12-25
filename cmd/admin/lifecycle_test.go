//go:build standin

package main

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kritagya20/Visitor-Counter-Service/internal/access"
	"github.com/kritagya20/Visitor-Counter-Service/internal/api"
	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
)

// Someone else's site from its first command to its last, with the real commands, the real API and the API's
// own database account. Only the owner's web server is a folder.
func TestWholeLifeOfSomeoneElsesSite(t *testing.T) {
	conn := openDatabaseForCommands(t)
	// The API's tests hold this lock while visits clean up. It ends with the connection.
	if _, err := conn.Exec(t.Context(), `SELECT pg_advisory_lock(20260001)`); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if err := os.Mkdir("standin", 0o700); err != nil {
		t.Fatal(err)
	}
	publish := func(code string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join("standin", "visitor-counter-verification.txt"), []byte(code+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(t.Context(), os.Getenv("TEST_DATABASE_URL")+"&options=-c%20role%3Dcounter_api")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var logs, shown bytes.Buffer
	var handler http.Handler
	restart := func() { // a new copy knows every site at once, instead of within a minute
		handler = api.New(db, []byte(strings.Repeat("k", 32)), slog.New(slog.NewJSONHandler(&logs, nil)))
	}
	address := 0
	ask := func(method, id, endpoint, key string) *httptest.ResponseRecorder {
		t.Helper()
		address++
		r := httptest.NewRequest(method, "/v1/sites/"+id+"/"+endpoint, nil)
		r.Header.Set("Origin", "https://example.com")
		r.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0) Firefox/146.0")
		r.Header.Set("X-Vercel-IP-Country", "IN")
		r.Header.Set("X-Vercel-Forwarded-For", "2001:db8:ffff:"+string(rune('a'+address/26%6))+string(rune('0'+address%10))+string(rune('0'+address/10%10))+"::1")
		if key != "" {
			r.Header.Set("Authorization", "bearer "+key)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		return rec
	}
	want := func(step string, rec *httptest.ResponseRecorder, status int, part string) {
		t.Helper()
		if rec.Code != status || !strings.Contains(rec.Body.String(), part) {
			t.Errorf("%s = %d %s, want %d with %s", step, rec.Code, rec.Body, status, part)
		}
	}
	command := func(args ...string) string {
		t.Helper()
		out := runCommand(t, args...)
		shown.WriteString(out)
		return out
	}
	refused := func(step string, about error, args ...string) {
		t.Helper()
		var out strings.Builder
		err := run(t.Context(), args, &out)
		if !errors.Is(err, about) || keyPattern.MatchString(out.String()) {
			t.Errorf("%s: %v, printed %q, want %v", step, err, &out, about)
		}
	}

	id := newSiteID(t, conn)
	code := codePattern.FindString(command("add-site", "-id", id, "-origin", "https://example.com"))
	restart()
	want("visit before the check", ask("POST", id, "visits", ""), 404, "unknown_site")
	want("totals before the check", ask("GET", id, "summary", ""), 404, "unknown_site")
	want("analytics before the check", ask("GET", id, "stats", ""), 404, "unknown_site")
	publish(strings.Repeat("0", 64))
	refused("wrong code", access.ErrNoCode, "verify-site", "-id", id)
	publish(code)
	command("verify-site", "-id", id)
	restart()
	for range 6 {
		want("visit", ask("POST", id, "visits", ""), 200, `"siteId":"`+id+`"`)
	}
	want("totals", ask("GET", id, "summary", ""), 200, `"totalViews":6,"uniqueVisitors":6`)

	first := keyPattern.FindString(command("issue-key", "-id", id))
	if _, err := conn.Exec(t.Context(), `UPDATE daily_totals SET day = day - 1 WHERE site_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(t.Context(), `UPDATE daily_breakdown SET day = day - 1 WHERE site_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	const lists = `"countries":[{"name":"IN","totalViews":6}],"devices":[{"name":"desktop","totalViews":6}],"referrers":[{"name":"unknown","totalViews":6}]`
	want("analytics", ask("GET", id, "stats", first), 200, lists)
	want("analytics without the key", ask("GET", id, "stats", ""), 401, "unauthorized")

	// The old file is still on the site. It must not be worth another key, or another site.
	refused("used code", store.ErrCodeNotValid, "issue-key", "-id", id, "-replace")
	thief := newSiteID(t, conn)
	command("add-site", "-id", thief, "-origin", "https://example.com")
	refused("another site with the old file", access.ErrNoCode, "verify-site", "-id", thief)

	unpublished := codePattern.FindString(command("new-code", "-id", id))
	refused("unpublished code", access.ErrNoCode, "issue-key", "-id", id, "-replace")
	want("old key after a refusal", ask("GET", id, "stats", first), 200, lists)
	publish(unpublished)
	refused("second key", store.ErrKeyExists, "issue-key", "-id", id)
	second := keyPattern.FindString(command("issue-key", "-id", id, "-replace"))
	want("replaced key", ask("GET", id, "stats", first), 401, "unauthorized")
	want("new key", ask("GET", id, "stats", second), 200, lists)
	command("pause-site", "-id", id)
	want("paused", ask("GET", id, "stats", second), 200, lists)
	command("resume-site", "-id", id)
	command("cancel-key", "-id", id)
	want("cancelled key", ask("GET", id, "stats", second), 401, "unauthorized")
	command("set-site", "-id", id, "-public-analytics=true")
	want("public", ask("GET", id, "stats", ""), 200, lists)
	command("set-site", "-id", id, "-public-analytics=false")
	want("private again", ask("GET", id, "stats", ""), 401, "unauthorized")

	for _, secret := range []string{code, unpublished, first, second} {
		wantNotStored(t, conn, secret)
		for _, form := range secretForms(secret) {
			if strings.Contains(logs.String(), form) {
				t.Errorf("the log contains a secret as %q", form)
			}
		}
	}
	for _, key := range []string{first, second} {
		if n := strings.Count(shown.String(), key); n != 1 {
			t.Errorf("a key was shown %d times, want once", n)
		}
	}
	command("remove-site", "-id", id, "-confirm", id)
	want("visit after removal", ask("POST", id, "visits", ""), 404, "unknown_site")
	want("analytics after removal", ask("GET", id, "stats", second), 404, "unknown_site")
	if left := countKeys(t, conn, id); left != 0 {
		t.Errorf("%d keys are left", left)
	}
}
