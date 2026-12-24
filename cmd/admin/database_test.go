package main

import (
	"context"
	"crypto/rand"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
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
