package store

import (
	"testing"
	"time"
)

// A visit that began before midnight still means the old day. If a clean-up had already removed that day's
// row, the visit would start a new one and count beyond the cap.
func TestCleanupKeepsDayForVisitsThatBeganBeforeMidnight(t *testing.T) {
	db := openClockDB(t)
	site := db.addSite(t)
	midnight := time.Date(2029, 12, 31, 18, 30, 0, 0, time.UTC) // 00:00 on 1 January in India
	db.setClock(t, midnight.Add(-time.Second))
	db.useUp(t, "views_day", 500, midnight)

	for _, tt := range []struct {
		after time.Duration
		left  int
	}{
		{0, 1},
		{time.Minute - time.Microsecond, 1}, // no request lasts this long
		{time.Minute, 0},
	} {
		db.setClock(t, midnight.Add(tt.after))
		db.visit(t, site, "bob") // another address, whose visit cleans up
		if left := db.owner.count(t, `SELECT count(*) FROM traffic_limits WHERE address_hash = 'office'`); left != tt.left {
			t.Errorf("%v after midnight: %d rows for the old day, want %d", tt.after, left, tt.left)
		}
		if tt.left == 0 {
			continue
		}
		db.setClock(t, midnight.Add(-time.Second))
		before := db.owner.count(t, `SELECT count(*) FROM visitor_windows`)
		if _, err := db.api.RecordVisit(t.Context(), site, fromOffice("ann")); err != nil {
			t.Fatal(err)
		}
		if after := db.owner.count(t, `SELECT count(*) FROM visitor_windows`); after != before {
			t.Error("a visit over the cap was counted on the old day")
		}
	}
	if views := db.owner.count(t, `SELECT coalesce(sum(total_views), 0) FROM daily_totals WHERE day = '2029-12-31'`); views != 0 {
		t.Errorf("%d views were added to the full day", views)
	}
}
