package main

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

func TestAddOwnSiteSavesSettings(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	t.Setenv("ADMIN_DATABASE_URL", databaseURL)
	conn, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })

	type saved struct {
		Origin, State   string
		Refresh, Window int
		Public          bool
		Views, Uniques  int64
	}
	tests := map[string]struct {
		options []string
		want    *saved // nil when the command must refuse
	}{
		"defaults":          {nil, &saved{"https://example.com", "active", 30, 60, false, 0, 0}},
		"smallest values":   {[]string{"-refresh", "15", "-window", "15"}, &saved{"https://example.com", "active", 15, 15, false, 0, 0}},
		"largest values":    {[]string{"-refresh", "300", "-window", "1440", "-public-analytics"}, &saved{"https://example.com", "active", 300, 1440, true, 0, 0}},
		"refresh off":       {[]string{"-refresh", "0"}, &saved{"https://example.com", "active", 0, 60, false, 0, 0}},
		"zeros in front":    {[]string{"-refresh", "0100", "-window", "0100"}, &saved{"https://example.com", "active", 100, 100, false, 0, 0}},
		"refresh too short": {[]string{"-refresh", "14"}, nil},
		"refresh too long":  {[]string{"-refresh", "301"}, nil},
		"negative refresh":  {[]string{"-refresh", "-1"}, nil},
		"window too short":  {[]string{"-window", "14"}, nil},
		"window too long":   {[]string{"-window", "1441"}, nil},
		"window off":        {[]string{"-window", "0"}, nil},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			id := "test-" + strings.ToLower(rand.Text())
			t.Cleanup(func() {
				_, _ = conn.Exec(context.Background(), `DELETE FROM sites WHERE site_id = $1`, id) // leftover test rows are harmless
			})
			args := append([]string{"add-own-site", "-id", id, "-origin", "https://example.com"}, tt.options...)
			if err := run(t.Context(), args, &strings.Builder{}); (err == nil) != (tt.want != nil) {
				t.Fatalf("error = %v, want success = %v", err, tt.want != nil)
			}

			rows, err := conn.Query(t.Context(), `
				SELECT origin, state, refresh_seconds, window_minutes, analytics_public, total_views, unique_visitors
				FROM sites WHERE site_id = $1`, id)
			if err != nil {
				t.Fatal(err)
			}
			got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[saved])
			if err != nil {
				t.Fatal(err)
			}
			if tt.want == nil {
				if len(got) != 0 {
					t.Errorf("refused site was saved as %+v", got)
				}
				return
			}
			if len(got) != 1 || got[0] != *tt.want {
				t.Errorf("saved %+v, want %+v", got, *tt.want)
			}
		})
	}
}

func TestSetStartingCounts(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	t.Setenv("ADMIN_DATABASE_URL", databaseURL)
	conn, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	id := "test-" + strings.ToLower(rand.Text())
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `DELETE FROM sites WHERE site_id = $1`, id) // leftover test rows are harmless
	})
	// A pending site can be prepared before it counts anything.
	if _, err := conn.Exec(t.Context(), `
		INSERT INTO sites (site_id, origin, state, total_views, unique_visitors)
		VALUES ($1, 'https://example.com', 'pending', 10, 4)`, id); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		views, uniques string
		ok             bool
		want           [4]int64 // starting views and uniques, then counted views and uniques
	}{
		{"1000", "200", true, [4]int64{1000, 200, 10, 4}},
		{"1000", "200", true, [4]int64{1000, 200, 10, 4}},
		{"1000", "1001", false, [4]int64{1000, 200, 10, 4}},
		{"-1", "0", false, [4]int64{1000, 200, 10, 4}},
		{"1000000001", "0", false, [4]int64{1000, 200, 10, 4}},
		{"1000000000", "1000000000", true, [4]int64{1000000000, 1000000000, 10, 4}},
		{"0", "0", true, [4]int64{0, 0, 10, 4}},
	} {
		var out strings.Builder
		err := run(t.Context(), []string{"set-starting-counts", "-id", id, "-views", tt.views, "-uniques", tt.uniques}, &out)
		if (err == nil) != tt.ok {
			t.Errorf("%s and %s: error = %v, want success = %v", tt.views, tt.uniques, err, tt.ok)
		}
		if want := "Set " + id + " to start from " + tt.views + " views and " + tt.uniques + " unique visitors.\n"; tt.ok && out.String() != want {
			t.Errorf("printed %q, want %q", &out, want)
		}
		var got [4]int64
		if err := conn.QueryRow(t.Context(), `SELECT starting_views, starting_uniques, total_views, unique_visitors FROM sites WHERE site_id = $1`, id).
			Scan(&got[0], &got[1], &got[2], &got[3]); err != nil {
			t.Fatal(err)
		}
		if got != tt.want {
			t.Errorf("after %s and %s the site has %v, want %v", tt.views, tt.uniques, got, tt.want)
		}
	}

	err = run(t.Context(), []string{"set-starting-counts", "-id", "test-missing", "-views", "1", "-uniques", "1"}, &strings.Builder{})
	if !errors.Is(err, visits.ErrUnknownSite) {
		t.Errorf("missing site: error = %v, want %v", err, visits.ErrUnknownSite)
	}
}

func TestPauseAndResumeSite(t *testing.T) {
	conn := openDatabaseForCommands(t)
	id := addTestSite(t, conn)
	for _, tt := range []struct{ command, want, state string }{
		{"pause-site", "Paused " + id + ". Its totals stay readable.\n", "paused"},
		{"resume-site", "Resumed " + id + ". It starts counting within a minute.\n", "active"},
	} {
		var out strings.Builder
		if err := run(t.Context(), []string{tt.command, "-id", id}, &out); err != nil || out.String() != tt.want {
			t.Errorf("%s printed %q, %v, want %q", tt.command, &out, err, tt.want)
		}
		var state string
		if err := conn.QueryRow(t.Context(), `SELECT state FROM sites WHERE site_id = $1`, id).Scan(&state); err != nil || state != tt.state {
			t.Errorf("after %s the site is %s, %v, want %s", tt.command, state, err, tt.state)
		}
		if err := run(t.Context(), []string{tt.command, "-id", id}, &strings.Builder{}); err == nil {
			t.Errorf("%s worked twice", tt.command)
		}
	}
}

// openDatabaseForCommands points the commands to the test database.
func openDatabaseForCommands(t *testing.T) *pgx.Conn {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	t.Setenv("ADMIN_DATABASE_URL", databaseURL)
	conn, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// addTestSite creates an active site with settings that are not the defaults.
func addTestSite(t *testing.T, conn *pgx.Conn) (id string) {
	t.Helper()
	id = "test-" + strings.ToLower(rand.Text())
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `DELETE FROM sites WHERE site_id = $1`, id) // leftover test rows are harmless
	})
	if _, err := conn.Exec(t.Context(), `
		INSERT INTO sites (site_id, origin, state, refresh_seconds, window_minutes, analytics_public, total_views, unique_visitors, starting_views, starting_uniques)
		VALUES ($1, 'https://example.com', 'active', 45, 90, true, 10, 4, 1000, 200)`, id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestSetSite(t *testing.T) {
	conn := openDatabaseForCommands(t)
	for _, tt := range []struct {
		options         string
		ok              bool
		refresh, window int
		public          bool
	}{
		{"-refresh 60", true, 60, 90, true},
		{"-refresh 0", true, 0, 90, true},
		{"-refresh 15", true, 15, 90, true},
		{"-refresh 300", true, 300, 90, true},
		{"-refresh 030", true, 30, 90, true},
		{"-refresh 14", false, 45, 90, true},
		{"-refresh 301", false, 45, 90, true},
		{"-refresh -1", false, 45, 90, true},
		{"-window 15", true, 45, 15, true},
		{"-window 1440", true, 45, 1440, true},
		{"-window 0100", true, 45, 100, true},
		{"-window 14", false, 45, 90, true},
		{"-window 1441", false, 45, 90, true},
		{"-window 0", false, 45, 90, true},
		{"-public-analytics=false", true, 45, 90, false},
		{"-public-analytics", true, 45, 90, true},
		{"-refresh 0 -window 20 -public-analytics=false", true, 0, 20, false},
		{"-refresh 60 -window 14", false, 45, 90, true}, // all or nothing
	} {
		t.Run(tt.options, func(t *testing.T) {
			id := addTestSite(t, conn)
			// Everything that the command must leave alone, as one text.
			rest := func() (text string) {
				if err := conn.QueryRow(t.Context(), `
					SELECT (to_jsonb(s) - 'refresh_seconds' - 'window_minutes' - 'analytics_public')::text FROM sites s WHERE site_id = $1`, id).Scan(&text); err != nil {
					t.Fatal(err)
				}
				return text
			}
			before := rest()
			err := run(t.Context(), append([]string{"set-site", "-id", id}, strings.Fields(tt.options)...), &strings.Builder{})
			if (err == nil) != tt.ok {
				t.Errorf("error = %v, want success = %v", err, tt.ok)
			}
			var got visits.Settings
			if err := conn.QueryRow(t.Context(), `SELECT refresh_seconds, window_minutes, analytics_public FROM sites WHERE site_id = $1`, id).
				Scan(&got.RefreshSeconds, &got.WindowMinutes, &got.AnalyticsPublic); err != nil {
				t.Fatal(err)
			}
			if want := (visits.Settings{RefreshSeconds: tt.refresh, WindowMinutes: tt.window, AnalyticsPublic: tt.public}); got != want {
				t.Errorf("settings = %+v, want %+v", got, want)
			}
			if after := rest(); after != before {
				t.Errorf("the rest of the site changed from %s to %s", before, after)
			}
		})
	}
	if err := run(t.Context(), []string{"set-site", "-id", "test-missing", "-refresh", "60"}, &strings.Builder{}); !errors.Is(err, visits.ErrUnknownSite) {
		t.Errorf("missing site: error = %v, want %v", err, visits.ErrUnknownSite)
	}
}
