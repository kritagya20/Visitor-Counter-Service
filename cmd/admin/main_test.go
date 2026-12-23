package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/kritagya20/Visitor-Counter-Service/internal/config"
)

func TestRunRefusesBadInput(t *testing.T) {
	t.Setenv("ADMIN_DATABASE_URL", "")
	valid := []string{"add-own-site", "-id", "portfolio", "-origin", "https://example.com"}
	tests := map[string]struct {
		args []string
		want string
	}{
		"unknown command": {[]string{"remove-everything"}, "unknown command"},
		"no ID":           {[]string{"add-own-site", "-origin", "https://example.com"}, "-id"},
		"bad origin":      {[]string{"add-own-site", "-id", "a", "-origin", "https://example.com/page"}, "origin"},
		"short refresh":   {append(valid[:5:5], "-refresh", "14"), "refresh interval"},
		"long window":     {append(valid[:5:5], "-window", "1441"), "counting window"},
		"extra argument":  {append(valid[:5:5], "extra"), "unexpected argument"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			var out strings.Builder
			if err := run(t.Context(), tt.args, &out); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want one about %q", err, tt.want)
			}
		})
	}
	// Valid options get as far as the missing setting.
	if err := run(t.Context(), valid, &strings.Builder{}); !errors.Is(err, config.ErrNoAdminDatabaseURL) {
		t.Errorf("error = %v, want %v", err, config.ErrNoAdminDatabaseURL)
	}
}
