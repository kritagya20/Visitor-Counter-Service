package store

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
)

// testLock is held by every package whose tests record visits. Each visit also cleans up
// other sites' expired windows, so two packages at once would disturb each other.
const testLock = 20260001

// TestMain keeps other packages out of the test database while this one uses it.
func TestMain(m *testing.M) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		os.Exit(m.Run())
	}
	conn, err := pgx.Connect(context.Background(), databaseURL)
	if err == nil {
		_, err = conn.Exec(context.Background(), `SELECT pg_advisory_lock($1)`, testLock)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "lock test database:", err)
		os.Exit(1)
	}
	code := m.Run()
	_ = conn.Close(context.Background()) // ending the process releases the lock too
	os.Exit(code)
}
