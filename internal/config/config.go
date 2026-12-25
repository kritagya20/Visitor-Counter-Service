// Package config reads and checks the API's settings from environment variables.
package config

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strconv"
)

const defaultPort = 8080

// ErrNoDatabaseURL means DATABASE_URL was missing or empty.
var ErrNoDatabaseURL = errors.New("DATABASE_URL must be set")

// ErrNoAdminDatabaseURL means ADMIN_DATABASE_URL was missing or empty.
var ErrNoAdminDatabaseURL = errors.New("ADMIN_DATABASE_URL must be set")

// ErrBadHashKey means VISITOR_HASH_KEY was missing, too short or not hexadecimal.
var ErrBadHashKey = errors.New("VISITOR_HASH_KEY must be at least 64 hexadecimal characters")

// ErrBadServicePaused means SERVICE_PAUSED had an unknown value, which could leave the service running by mistake.
var ErrBadServicePaused = errors.New("SERVICE_PAUSED must be true, false or empty")

// minHashKeyBytes matches the size of the SHA-256 output.
const minHashKeyBytes = 32

// Config holds every setting the API needs.
type Config struct {
	Port           int
	DatabaseURL    string
	VisitorHashKey []byte
	ServicePaused  bool
}

// Load reads the environment and refuses missing or invalid values.
func Load() (Config, error) {
	return load(os.Getenv)
}

// load does the work of Load, with a lookup function that tests can fake.
func load(getenv func(string) string) (Config, error) {
	port, err := parsePort(getenv("PORT"))
	if err != nil {
		return Config{}, err
	}

	databaseURL := getenv("DATABASE_URL")
	if databaseURL == "" {
		return Config{}, ErrNoDatabaseURL
	}

	hashKey, err := hex.DecodeString(getenv("VISITOR_HASH_KEY"))
	if err != nil || len(hashKey) < minHashKeyBytes {
		return Config{}, ErrBadHashKey
	}

	paused := getenv("SERVICE_PAUSED")
	if paused != "" && paused != "true" && paused != "false" {
		return Config{}, ErrBadServicePaused
	}

	return Config{Port: port, DatabaseURL: databaseURL, VisitorHashKey: hashKey, ServicePaused: paused == "true"}, nil
}

// LoadAdminDatabaseURL reads the only setting the admin command needs.
func LoadAdminDatabaseURL() (string, error) {
	databaseURL := os.Getenv("ADMIN_DATABASE_URL")
	if databaseURL == "" {
		return "", ErrNoAdminDatabaseURL
	}
	return databaseURL, nil
}

// parsePort returns the port, or the default when unset.
func parsePort(raw string) (int, error) {
	if raw == "" {
		return defaultPort, nil
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("PORT must be a number from 1 to 65535, got %q", raw)
	}
	return port, nil
}
