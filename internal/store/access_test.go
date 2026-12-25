package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// codeMade is just before clocks change in the test's time zone, where the next 7 days have only 167 hours.
var codeMade = time.Date(2030, 3, 9, 12, 0, 0, 0, time.UTC)

// addPending adds a site whose code has this hash and was made at codeMade.
func (db clockDB) addPending(t *testing.T, id, codeHash string) {
	t.Helper()
	db.setClock(t, codeMade)
	if err := db.owner.AddPendingSite(t.Context(), id, "https://example.com", visits.DefaultSettings, []byte(codeHash)); err != nil {
		t.Fatal(err)
	}
}

// Reading the site and activating it each check the code, because a code can run out between the two.
func TestCodesLastSevenDays(t *testing.T) {
	db := openClockDB(t)
	const week = 7 * 24 * time.Hour
	for id, tt := range map[string]struct {
		age   time.Duration
		valid bool
	}{
		"new": {0, true}, "last-moment": {week - time.Microsecond, true}, "over": {week, false},
	} {
		db.addPending(t, id, "code")
		db.setClock(t, codeMade.Add(tt.age))
		site, err := db.owner.SiteOwnership(t.Context(), id)
		if err != nil || (site.CodeHash != nil) != tt.valid || site.Origin != "https://example.com" || site.State != "pending" || site.Own {
			t.Errorf("%s: site = %+v, %v, want a valid code: %t", id, site, err, tt.valid)
		}
		err = db.owner.ActivateSite(t.Context(), id, []byte("code"))
		if tt.valid && err != nil || !tt.valid && !errors.Is(err, ErrCodeNotValid) {
			t.Errorf("%s: activate: %v, want it to work: %t", id, err, tt.valid)
		}
		if active := db.owner.count(t, `SELECT count(*) FROM sites WHERE site_id = $1 AND state = 'active'`, id); (active == 1) != tt.valid {
			t.Errorf("%s: active sites = %d", id, active)
		}
	}
}

func TestActivateSiteOnlyWithCurrentCode(t *testing.T) {
	db := openClockDB(t)
	db.addPending(t, "mine", "old")
	if _, err := db.owner.ReplaceCode(t.Context(), "mine", []byte("new")); err != nil {
		t.Fatal(err)
	}
	if err := db.owner.ActivateSite(t.Context(), "mine", []byte("old")); !errors.Is(err, ErrCodeNotValid) {
		t.Errorf("replaced code: %v, want %v", err, ErrCodeNotValid)
	}
	if _, err := db.owner.pool.Exec(t.Context(), `UPDATE sites SET state = 'paused'`); err != nil {
		t.Fatal(err)
	}
	if err := db.owner.ActivateSite(t.Context(), "mine", []byte("new")); !errors.Is(err, ErrCodeNotValid) {
		t.Errorf("paused site: %v, want %v", err, ErrCodeNotValid)
	}
	if _, err := db.owner.SiteOwnership(t.Context(), "missing"); !errors.Is(err, visits.ErrUnknownSite) {
		t.Errorf("missing site: %v, want %v", err, visits.ErrUnknownSite)
	}
}

// addVerified adds someone else's site that counts, and whose current code has the hash "code".
func (db testDB) addVerified(t *testing.T) visits.Site {
	t.Helper()
	site := db.addSite(t)
	if _, err := db.owner.ReplaceCode(t.Context(), site.ID, []byte("code")); err != nil {
		t.Fatal(err)
	}
	return site
}

// wantKeys checks the hashes of a site's keys that work, and that a hash is no longer among them.
func (s *Store) wantKeys(t *testing.T, siteID, want string) {
	t.Helper()
	var got string
	if err := s.pool.QueryRow(t.Context(), `
		SELECT coalesce(string_agg(convert_from(key_hash, 'UTF8'), ' '), '') FROM site_keys
		WHERE site_id = $1 AND cancelled_at IS NULL`, siteID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("keys that work = %q, want %q", got, want)
	}
}

func TestIssueKeyUsesCodeUp(t *testing.T) {
	db := openTestDB(t)
	site := db.addVerified(t)
	key := func(name string) []byte { return []byte(site.ID + name) } // a hash belongs to one site only
	if err := db.owner.IssueKey(t.Context(), site.ID, []byte("wrong"), key("0"), false); !errors.Is(err, ErrCodeNotValid) {
		t.Errorf("wrong code: %v, want %v", err, ErrCodeNotValid)
	}
	if err := db.owner.IssueKey(t.Context(), site.ID, nil, key("0"), false); !errors.Is(err, ErrCodeNotValid) {
		t.Errorf("no code: %v, want %v", err, ErrCodeNotValid)
	}
	if err := db.owner.IssueKey(t.Context(), site.ID, []byte("code"), key("1"), false); err != nil {
		t.Fatal(err)
	}
	for _, replace := range []bool{false, true} {
		if err := db.owner.IssueKey(t.Context(), site.ID, []byte("code"), key("2"), replace); !errors.Is(err, ErrCodeNotValid) {
			t.Errorf("same code again, replace %t: %v, want %v", replace, err, ErrCodeNotValid)
		}
	}
	db.owner.wantKeys(t, site.ID, site.ID+"1")

	// A refused second key leaves the code usable.
	if _, err := db.owner.ReplaceCode(t.Context(), site.ID, []byte("code")); err != nil {
		t.Fatal(err)
	}
	if err := db.owner.IssueKey(t.Context(), site.ID, []byte("code"), key("2"), false); !errors.Is(err, ErrKeyExists) {
		t.Errorf("second key: %v, want %v", err, ErrKeyExists)
	}
	if err := db.owner.IssueKey(t.Context(), site.ID, []byte("code"), key("3"), true); err != nil {
		t.Errorf("replace: %v", err)
	}
	db.owner.wantKeys(t, site.ID, site.ID+"3")
	if err := db.owner.CancelKey(t.Context(), site.ID); err != nil {
		t.Error(err)
	}
	db.owner.wantKeys(t, site.ID, "")
	if err := db.owner.CancelKey(t.Context(), site.ID); !errors.Is(err, ErrNoKey) {
		t.Errorf("cancel again: %v, want %v", err, ErrNoKey)
	}
}

func TestIssueKeyRefusesPendingSites(t *testing.T) {
	db := openTestDB(t)
	site := db.addVerified(t)
	db.setState(t, site, "pending")
	if err := db.owner.IssueKey(t.Context(), site.ID, []byte("code"), []byte(site.ID), false); !errors.Is(err, ErrCodeNotValid) {
		t.Errorf("error = %v, want %v", err, ErrCodeNotValid)
	}
}

func TestIssueKeyChecksCodeAge(t *testing.T) {
	db := openClockDB(t)
	const week = 7 * 24 * time.Hour
	for id, tt := range map[string]struct {
		age  time.Duration
		want error
	}{
		"last-moment": {week - time.Microsecond, nil}, "over": {week, ErrCodeNotValid},
	} {
		db.addPending(t, id, "code")
		if err := db.owner.ActivateSite(t.Context(), id, []byte("code")); err != nil {
			t.Fatal(err)
		}
		db.setClock(t, codeMade.Add(tt.age))
		if err := db.owner.IssueKey(t.Context(), id, []byte("code"), []byte(id), false); !errors.Is(err, tt.want) {
			t.Errorf("%s: %v, want %v", id, err, tt.want)
		}
	}
}

func TestOnlyOneKeyIsIssued(t *testing.T) {
	db := openTestDB(t)
	for name, tt := range map[string]struct {
		own, replace bool
		refused      error
	}{
		"one code":                {false, true, ErrCodeNotValid}, // with replace, only the code stops the others
		"one code, no replace":    {false, false, ErrCodeNotValid},
		"own site, without codes": {true, false, ErrKeyExists},
	} {
		t.Run(name, func(t *testing.T) {
			site := db.addVerified(t)
			if tt.own {
				if _, err := db.owner.pool.Exec(t.Context(), `UPDATE sites SET own_site = true WHERE site_id = $1`, site.ID); err != nil {
					t.Fatal(err)
				}
			}
			var issued atomic.Int64
			var wg sync.WaitGroup
			for i := range 20 {
				wg.Go(func() {
					switch err := db.owner.IssueKey(t.Context(), site.ID, []byte("code"), fmt.Append(nil, site.ID, i), tt.replace); {
					case err == nil:
						issued.Add(1)
					case !errors.Is(err, tt.refused):
						t.Errorf("error = %v, want %v", err, tt.refused)
					}
				})
			}
			wg.Wait()
			keys := db.owner.count(t, `SELECT count(*) FROM site_keys WHERE site_id = $1 AND cancelled_at IS NULL`, site.ID)
			if issued.Load() != 1 || keys != 1 {
				t.Errorf("%d commands worked and %d keys work, want 1 and 1", issued.Load(), keys)
			}
		})
	}
}

// If saving the new key fails, the owner must keep the old one and need no new code.
func TestFailedReplacementKeepsOldKey(t *testing.T) {
	db := openClockDB(t)
	db.addPending(t, "mine", "first")
	if err := db.owner.ActivateSite(t.Context(), "mine", []byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := db.owner.IssueKey(t.Context(), "mine", []byte("first"), []byte("old"), false); err != nil {
		t.Fatal(err)
	}
	if _, err := db.owner.ReplaceCode(t.Context(), "mine", []byte("second")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.owner.pool.Exec(t.Context(), `
		CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RAISE EXCEPTION ''refused''; END';
		CREATE TRIGGER refuse BEFORE INSERT ON site_keys FOR EACH ROW EXECUTE FUNCTION refuse()`); err != nil {
		t.Fatal(err)
	}
	if err := db.owner.IssueKey(t.Context(), "mine", []byte("second"), []byte("new"), true); err == nil || errors.Is(err, ErrKeyLost) {
		t.Errorf("error = %v, want the refused insert", err)
	}
	db.owner.wantKeys(t, "mine", "old")
	if _, err := db.owner.pool.Exec(t.Context(), `DROP TRIGGER refuse ON site_keys`); err != nil {
		t.Fatal(err)
	}
	if err := db.owner.IssueKey(t.Context(), "mine", []byte("second"), []byte("new"), true); err != nil {
		t.Errorf("same code after the failure: %v", err)
	}
	db.owner.wantKeys(t, "mine", "new")
}

func TestLostKeyNamesTheWayOut(t *testing.T) {
	db := openTestDB(t)
	site := db.addVerified(t)
	err := openLosingCommits(t, "").IssueKey(t.Context(), site.ID, []byte("code"), []byte(site.ID), false)
	if !errors.Is(err, ErrKeyLost) || !strings.Contains(err.Error(), "new-code") || !strings.Contains(err.Error(), "issue-key -replace") {
		t.Errorf("error = %v, want one that says how to get another key", err)
	}
	db.owner.wantKeys(t, site.ID, site.ID) // it exists, but nobody saw it
}

// The operator's computer can lose its network in the middle. The site must not wait for it.
func TestSilentAdminDoesNotStopVisits(t *testing.T) {
	t.Parallel()
	db := openTestDB(t)
	site := db.addVerified(t)
	p, admin := openThroughSlowProxy(t, 0, "")

	release := db.holdSite(t, `SELECT FROM sites WHERE site_id = $1 FOR UPDATE`, site)
	ctx, cancel := context.WithCancel(t.Context())
	var command sync.WaitGroup
	command.Go(func() {
		if err := admin.IssueKey(ctx, site.ID, []byte("code"), []byte(site.ID), false); err == nil {
			t.Error("a key was issued without a connection")
		}
	})
	db.waitForStatement(t, "SET verify_code_hash = NULL", 1)
	p.cut()
	release() // the command's first change now locks the site, and nobody hears about it
	start := time.Now()
	defer command.Wait()
	defer cancel()

	for {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		_, err := db.api.RecordVisit(ctx, site, named(site, "ann"))
		cancel()
		if err == nil {
			break
		}
		if time.Since(start) > 9*time.Second {
			t.Fatalf("the site still cannot count: %v", err)
		}
	}
	if err := db.owner.IssueKey(t.Context(), site.ID, []byte("code"), []byte(site.ID), false); err != nil {
		t.Errorf("the code no longer works: %v", err)
	}
}

// Whoever controls the API must not be able to make keys. These are the real tables with their real rights.
func TestAPICannotChangeKeys(t *testing.T) {
	db := openTestDB(t)
	site := db.addVerified(t)
	if err := db.owner.IssueKey(t.Context(), site.ID, []byte("code"), []byte(site.ID), false); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]error{
		"issue":    db.api.IssueKey(t.Context(), site.ID, nil, []byte("other"), true),
		"cancel":   db.api.CancelKey(t.Context(), site.ID),
		"activate": db.api.ActivateSite(t.Context(), site.ID, []byte("code")),
	} {
		var pgErr *pgconn.PgError
		if !errors.As(change, &pgErr) || pgErr.Code != "42501" { // insufficient_privilege
			t.Errorf("%s: %v, want it refused", name, change)
		}
	}
	db.owner.wantKeys(t, site.ID, site.ID)
}
