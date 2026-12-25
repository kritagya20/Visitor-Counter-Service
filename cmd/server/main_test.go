package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kritagya20/Visitor-Counter-Service/internal/api"
	"github.com/kritagya20/Visitor-Counter-Service/internal/config"
	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
)

func TestServerLogsAsJSONWithoutAddresses(t *testing.T) {
	var logs bytes.Buffer
	srv := newServer(config.Config{Port: 8080}, &store.Store{}, slog.New(slog.NewJSONHandler(&logs, nil)))
	if srv.ErrorLog == nil {
		t.Fatal("net/http would write plain text with the client's address")
	}
	srv.ErrorLog.Print("http: panic serving 203.0.113.7:5555: failed")
	if !json.Valid(logs.Bytes()) || strings.Contains(logs.String(), "203.0.113.7") {
		t.Errorf("log = %s, want JSON without the address", &logs)
	}
}

// noDatabase panics as soon as anything asks it.
type noDatabase struct{ api.Database }

func TestPausedServiceRefusesEverything(t *testing.T) {
	var logs bytes.Buffer
	srv := newServer(config.Config{ServicePaused: true}, noDatabase{}, slog.New(slog.NewJSONHandler(&logs, nil)))
	server := httptest.NewServer(srv.Handler)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	requests := 0
	for _, request := range []string{
		"GET /health", "GET //health", "GET /", "GET /nothing", "OPTIONS /health",
		"GET /v1/sites/portfolio/summary", "HEAD /v1/sites/portfolio/summary", "GET /v1/sites/portfolio/summary?a=1",
		"GET /v1/sites/portfoli%6F/summary", "GET /v1/sites/../summary",
		"POST /v1/sites/portfolio/visits", "DELETE /v1/sites/portfolio/visits", "POST /v1/sites/Bad_ID/visits",
	} {
		method, path, _ := strings.Cut(request, " ")
		r, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, strings.NewReader(strings.Repeat("a", 5000)))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Origin", "https://evil.example")
		response, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		requests++
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		wantBody := `{"error":"paused"}`
		if method == "HEAD" {
			wantBody = ""
		}
		if response.StatusCode != http.StatusServiceUnavailable || strings.TrimSpace(string(body)) != wantBody {
			t.Errorf("%s = %d %s, want 503 %s", request, response.StatusCode, body, wantBody)
		}
		for name, want := range map[string]string{
			"Content-Type": "application/json", "Cache-Control": "no-store", "Access-Control-Allow-Origin": "*",
		} {
			if got := response.Header.Get(name); got != want {
				t.Errorf("%s: %s = %q, want %q", request, name, got, want)
			}
		}
	}
	server.Close() // waits for the log lines
	if lines := strings.Count(logs.String(), "\n"); lines != requests || strings.Contains(logs.String(), "127.0.0.1") {
		t.Errorf("%d log lines for %d requests: %s", lines, requests, &logs)
	}
}

func TestServerLimitsEveryWait(t *testing.T) {
	srv := newServer(config.Config{}, &store.Store{}, slog.New(slog.DiscardHandler))
	for name, limit := range map[string][2]time.Duration{
		"reading the headers":  {srv.ReadHeaderTimeout, 5 * time.Second},
		"reading the request":  {srv.ReadTimeout, 10 * time.Second},
		"writing the answer":   {srv.WriteTimeout, 10 * time.Second},
		"an unused connection": {srv.IdleTimeout, 60 * time.Second},
	} {
		if limit[0] != limit[1] {
			t.Errorf("limit for %s = %v, want %v", name, limit[0], limit[1])
		}
	}
}
