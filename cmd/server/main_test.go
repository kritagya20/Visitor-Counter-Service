package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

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
