package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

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
