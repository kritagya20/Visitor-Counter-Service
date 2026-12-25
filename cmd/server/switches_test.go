package main

import (
	"context"
	"crypto/rand"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/kritagya20/Visitor-Counter-Service/internal/config"
	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// testLock must match the one in the store package, which uses the same database.
const testLock = 20260001

// Both pause switches, in every combination, on every endpoint, with a real database.
func TestSwitchesInEveryCombination(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	conn, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(t.Context(), `SELECT pg_advisory_lock($1)`, testLock); err != nil {
		t.Fatal(err)
	}
	admin, err := store.Open(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	api, err := store.Open(t.Context(), databaseURL+"&options=-c%20role%3Dcounter_api")
	if err != nil {
		t.Fatal(err)
	}
	defer api.Close()

	const visit, summary = "POST visits", "GET summary"
	for _, tt := range []struct {
		servicePaused, sitePaused bool
		want                      map[string]int
		counted                   int
	}{
		{false, false, map[string]int{visit: 200, summary: 200, "GET health": 200, "GET nothing": 404}, 1},
		{false, true, map[string]int{visit: 200, summary: 200, "GET health": 200, "GET nothing": 404}, 0},
		{true, false, map[string]int{visit: 503, summary: 503, "GET health": 503, "GET nothing": 503}, 0},
		{true, true, map[string]int{visit: 503, summary: 503, "GET health": 503, "GET nothing": 503}, 0},
	} {
		id := "test-" + strings.ToLower(rand.Text())
		if err := admin.AddOwnSite(t.Context(), id, "https://example.com", visits.DefaultSettings); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = conn.Exec(context.Background(), `DELETE FROM sites WHERE site_id = $1`, id) // leftover test rows are harmless
		})
		if tt.sitePaused {
			if err := admin.PauseSite(t.Context(), id); err != nil {
				t.Fatal(err)
			}
		}
		cfg := config.Config{VisitorHashKey: []byte(rand.Text()), ServicePaused: tt.servicePaused}
		server := httptest.NewServer(newServer(cfg, api, slog.New(slog.DiscardHandler)).Handler)
		for _, origin := range []string{"https://example.com", "https://evil.example"} {
			for request, want := range tt.want {
				method, name, _ := strings.Cut(request, " ")
				path := "/" + name
				if name == "visits" || name == "summary" {
					path = "/v1/sites/" + id + "/" + name
				}
				if (request == visit || request == summary) && origin != "https://example.com" && !tt.servicePaused {
					want = 403
				}
				r, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				r.Header.Set("Origin", origin)
				r.Header.Set("X-Vercel-Forwarded-For", "203.0.113.7")
				r.Header.Set("User-Agent", "Firefox")
				response, err := server.Client().Do(r)
				if err != nil {
					t.Fatal(err)
				}
				body, _ := io.ReadAll(response.Body)
				_ = response.Body.Close()
				if response.StatusCode != want {
					t.Errorf("service paused %v, site paused %v: %s from %s = %d %s, want %d",
						tt.servicePaused, tt.sitePaused, request, origin, response.StatusCode, body, want)
				}
				if want == 503 && (response.Header.Get("Access-Control-Allow-Origin") != "*" || strings.TrimSpace(string(body)) != `{"error":"paused"}`) {
					t.Errorf("%s: a page cannot tell that the service is paused: %s %v", request, body, response.Header)
				}
			}
		}
		server.Close()
		var views, days int
		if err := conn.QueryRow(t.Context(), `SELECT total_views, (SELECT count(*) FROM daily_totals d WHERE d.site_id = s.site_id) FROM sites s WHERE site_id = $1`, id).
			Scan(&views, &days); err != nil {
			t.Fatal(err)
		}
		if views != tt.counted || days != tt.counted {
			t.Errorf("service paused %v, site paused %v: %d views on %d days, want %d", tt.servicePaused, tt.sitePaused, views, days, tt.counted)
		}
	}
}
