package main

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// openTrafficSchema gives the command an empty daily_totals and a clock that the test sets. The session time
// zone is far from India, because the day must not depend on it.
func openTrafficSchema(t *testing.T) (conn *pgx.Conn, schema string) {
	t.Helper()
	conn = openDatabaseForCommands(t)
	schema = "test_" + strings.ToLower(rand.Text())
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) // a leftover schema is harmless
	})
	for _, sql := range []string{
		`CREATE SCHEMA ` + schema,
		`CREATE TABLE ` + schema + `.daily_totals (LIKE public.daily_totals INCLUDING ALL)`,
		`CREATE TABLE ` + schema + `.clock (at timestamptz)`,
		`CREATE FUNCTION ` + schema + `.now() RETURNS timestamptz LANGUAGE sql STABLE AS 'SELECT at FROM ` + schema + `.clock'`,
		`SET search_path = ` + schema + `, pg_catalog`,
	} {
		if _, err := conn.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	t.Setenv("ADMIN_DATABASE_URL", conn.Config().ConnString()+"&options=-c%20search_path%3D"+schema+"%2Cpg_catalog%20-c%20timezone%3DAmerica%2FLos_Angeles")
	return conn, schema
}

func TestCheckTraffic(t *testing.T) {
	conn, _ := openTrafficSchema(t)
	const large = 1_000_000
	lastMoment := time.Date(2030, 1, 10, 18, 29, 59, 999999000, time.UTC) // of 10 January in India
	for name, tt := range map[string]struct {
		now     time.Time
		views   map[string]int // by day
		unusual string         // the line with -details, or empty
	}{
		"nothing counted yet":      {lastMoment, nil, ""},
		"new site, 200 views":      {lastMoment, map[string]int{"2030-01-09": 200}, ""},
		"new site, 201 views":      {lastMoment, map[string]int{"2030-01-09": 201}, "secret-site had 201 views yesterday, and 0.0 a day in the week before.\n"},
		"exactly 5 times":          {lastMoment, map[string]int{"2030-01-09": 205, "2030-01-08": 200, "2030-01-02": 87}, ""},
		"just over 5 times":        {lastMoment, map[string]int{"2030-01-09": 206, "2030-01-08": 200, "2030-01-02": 87}, "secret-site had 206 views yesterday, and 41.0 a day in the week before.\n"},
		"other days do not matter": {lastMoment, map[string]int{"2030-01-10": large, "2030-01-09": 201, "2030-01-01": large}, "secret-site had 201 views yesterday, and 0.0 a day in the week before.\n"},
		"today is not over":        {lastMoment, map[string]int{"2030-01-10": large}, ""},
		"midnight in India":        {lastMoment.Add(time.Microsecond), map[string]int{"2030-01-10": 201}, "secret-site had 201 views yesterday, and 0.0 a day in the week before.\n"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := conn.Exec(t.Context(), `TRUNCATE daily_totals, clock`); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Exec(t.Context(), `INSERT INTO clock VALUES ($1)`, tt.now); err != nil {
				t.Fatal(err)
			}
			for day, views := range tt.views {
				if _, err := conn.Exec(t.Context(), `INSERT INTO daily_totals VALUES ('secret-site', $1::text::date, $2, 0)`, day, views); err != nil {
					t.Fatal(err)
				}
			}
			wantOut, wantDetails, wantErr := "No unusual traffic yesterday.\n", "No unusual traffic yesterday.\n", error(nil)
			if tt.unusual != "" {
				wantOut, wantDetails, wantErr = "", tt.unusual, errUnusualTraffic
			}
			var out, details strings.Builder
			if err := run(t.Context(), []string{"check-traffic"}, &out); !errors.Is(err, wantErr) || out.String() != wantOut {
				t.Errorf("printed %q, error %v, want %q and %v", &out, err, wantOut, wantErr)
			}
			if err := run(t.Context(), []string{"check-traffic", "-details"}, &details); !errors.Is(err, wantErr) || details.String() != wantDetails {
				t.Errorf("with details: printed %q, error %v, want %q and %v", &details, err, wantDetails, wantErr)
			}
		})
	}
}

// The log of the scheduled job can be public.
func TestCheckTrafficKeepsSecrets(t *testing.T) {
	for _, text := range []string{errUnusualTraffic.Error(), errCheckFailed.Error()} {
		if strings.ContainsAny(text, "0123456789") {
			t.Errorf("%q contains a number", text)
		}
	}
	for name, databaseURL := range map[string]string{
		"no database":     "postgres://secret-user:secret-word@127.0.0.1:1/secret-name",
		"unreadable URL":  "postgres://secret-user:secret-word@secret-host:port/secret-name",
		"missing setting": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ADMIN_DATABASE_URL", databaseURL)
			var out strings.Builder
			if err := run(t.Context(), []string{"check-traffic"}, &out); err == nil || err.Error() != errCheckFailed.Error() || out.Len() > 0 {
				t.Errorf("printed %q, error %v, want only %q", &out, err, errCheckFailed)
			}
			if err := run(t.Context(), []string{"check-traffic", "-details"}, &out); err == nil || errors.Is(err, errCheckFailed) || strings.Contains(err.Error(), "secret-word") {
				t.Errorf("with details: error %v, want the reason without the password", err)
			}
		})
	}

	conn, schema := openTrafficSchema(t)
	if _, err := conn.Exec(t.Context(), `DROP TABLE `+schema+`.daily_totals`); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), []string{"check-traffic"}, &strings.Builder{}); err == nil || err.Error() != errCheckFailed.Error() {
		t.Errorf("failed query: error %v, want %q", err, errCheckFailed)
	}
}
