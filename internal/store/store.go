// Package store runs every SQL query. No other package talks to the database.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// maxConns stays small because several serverless instances share one free database.
const maxConns = 4

// A visit has 5 seconds in all. In the worst case it checks maxConns dead connections and then opens
// a new one, which takes 4 seconds and leaves 1 for counting.
const (
	pingTimeout    = 250 * time.Millisecond
	connectTimeout = 3 * time.Second // a sleeping Neon database needs a few hundred milliseconds
)

// ErrBadURL means the database URL could not be understood.
var ErrBadURL = errors.New("database URL is not valid")

// Store holds the database connections.
type Store struct {
	pool *pgxpool.Pool
}

// Open prepares the connection pool. It connects on first use, so a sleeping database does not stop start-up.
func Open(ctx context.Context, databaseURL string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		// The original error can quote parts of the URL, which is a secret.
		return nil, ErrBadURL
	}
	cfg.MaxConns = maxConns
	cfg.PingTimeout = pingTimeout
	cfg.AfterConnect = noteOpened
	cfg.ShouldPing = shouldPing
	cfg.ConnConfig.ConnectTimeout = connectTimeout
	cfg.BeforeClose = hangUp

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}
	return &Store{pool: pool}, nil
}

// openedAt is the key under which a connection remembers when it was opened, until its first use.
const openedAt = "opened at"

// justOpened is how long a new connection counts as working without a check.
const justOpened = 100 * time.Millisecond

// noteOpened stores the time on a new connection.
func noteOpened(_ context.Context, conn *pgx.Conn) error {
	conn.PgConn().CustomData()[openedAt] = time.Now()
	return nil
}

// shouldPing checks a connection before every use. By default pgxpool trusts one that was used within the last
// second, but a database can restart in less. Trying another connection is safe: no query was sent yet.
// Only a connection that was opened a moment ago skips the check. Otherwise a slow network, where every check
// fails, would allow no request at all.
func shouldPing(_ context.Context, params pgxpool.ShouldPingParams) bool {
	data := params.Conn.PgConn().CustomData()
	opened, isNew := data[openedAt].(time.Time)
	delete(data, openedAt)
	return !isNew || time.Since(opened) >= justOpened
}

// hangUp closes the socket of a connection that pgx has given up. Otherwise pgx waits up to 15 seconds
// for the other side to say goodbye, and the connection keeps its place in the pool until then.
func hangUp(conn *pgx.Conn) {
	if conn.IsClosed() {
		_ = conn.PgConn().Conn().Close() // it is broken already
	}
}

// Ping checks that the database answers.
func (s *Store) Ping(ctx context.Context) error {
	if err := s.pool.Ping(ctx); err != nil {
		return fmt.Errorf("ping database: %w", err)
	}
	return nil
}

// Close ends every connection.
func (s *Store) Close() {
	s.pool.Close()
}
