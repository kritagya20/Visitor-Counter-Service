// Package store runs every SQL query. No other package talks to the database.
package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// maxConns stays small because several serverless instances share one free database.
const maxConns = 4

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

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}
	return &Store{pool: pool}, nil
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
