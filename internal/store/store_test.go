package store

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPingReachesRealDatabase(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	s, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer s.Close()

	if err := s.Ping(ctx); err != nil {
		t.Errorf("ping: %v", err)
	}
}

func TestPingFailsWhenDatabaseIsDown(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Nothing listens on port 1.
	s, err := Open(ctx, "postgres://user:secret@127.0.0.1:1/test")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer s.Close()

	err = s.Ping(ctx)
	if err == nil {
		t.Fatal("ping succeeded without a database")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Error("error contains the password")
	}
}

func TestOpenHidesBadURL(t *testing.T) {
	_, err := Open(t.Context(), "postgres://user:secret@host:notaport/test")
	if !errors.Is(err, ErrBadURL) {
		t.Fatalf("error = %v, want %v", err, ErrBadURL)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Error("error contains the password")
	}
}
