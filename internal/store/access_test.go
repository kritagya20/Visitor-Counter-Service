package store

import (
	"errors"
	"testing"
	"time"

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
