package config

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const testURL = "postgres://localhost/test"

// testKey is 32 bytes in hexadecimal, and not used anywhere else.
var testKey = strings.Repeat("ab", 32)

// fakeEnv returns a lookup function backed by a map instead of the real environment.
func fakeEnv(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestLoadReadsSettings(t *testing.T) {
	cfg, err := load(fakeEnv(map[string]string{"PORT": "3000", "DATABASE_URL": testURL, "VISITOR_HASH_KEY": testKey}))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	want := Config{Port: 3000, DatabaseURL: testURL, VisitorHashKey: bytes.Repeat([]byte{0xab}, 32)}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("config = %+v, want %+v", cfg, want)
	}
}

func TestLoadUsesDefaultPort(t *testing.T) {
	cfg, err := load(fakeEnv(map[string]string{"DATABASE_URL": testURL, "VISITOR_HASH_KEY": testKey}))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Port != defaultPort {
		t.Errorf("port = %d, want %d", cfg.Port, defaultPort)
	}
}

func TestLoadRefusesMissingDatabaseURL(t *testing.T) {
	_, err := load(fakeEnv(nil))
	if !errors.Is(err, ErrNoDatabaseURL) {
		t.Errorf("error = %v, want %v", err, ErrNoDatabaseURL)
	}
}

func TestLoadRefusesBadPort(t *testing.T) {
	for _, port := range []string{"abc", "0", "-1", "65536", "80.5"} {
		t.Run(port, func(t *testing.T) {
			if _, err := load(fakeEnv(map[string]string{"PORT": port, "DATABASE_URL": testURL, "VISITOR_HASH_KEY": testKey})); err == nil {
				t.Errorf("port %q was accepted", port)
			}
		})
	}
}

func TestLoadRefusesBadHashKey(t *testing.T) {
	for name, key := range map[string]string{
		"missing": "", "too short": testKey[2:], "not hexadecimal": strings.Repeat("zz", 32),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := load(fakeEnv(map[string]string{"DATABASE_URL": testURL, "VISITOR_HASH_KEY": key}))
			if !errors.Is(err, ErrBadHashKey) {
				t.Errorf("error = %v, want %v", err, ErrBadHashKey)
			}
		})
	}
}
