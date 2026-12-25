package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kritagya20/Visitor-Counter-Service/internal/config"
)

func TestRunRefusesBadInput(t *testing.T) {
	t.Setenv("ADMIN_DATABASE_URL", "")
	valid := []string{"add-own-site", "-id", "portfolio", "-origin", "https://example.com"}
	start := []string{"set-starting-counts", "-id", "my-site"}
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

		"refresh in hexadecimal": {append(valid[:5:5], "-refresh", "0x1E"), "must be a whole number"},
		"window in hexadecimal":  {append(valid[:5:5], "-window", "0x3C"), "must be a whole number"},
		"window not whole":       {append(valid[:5:5], "-window", "60.5"), "must be a whole number"},
		"window too large":       {append(valid[:5:5], "-window", "99999999999999999999"), "must be a whole number"},
		"starting views as text": {append(start[:3:3], "-views", "many", "-uniques", "0"), "must be a whole number"},

		"export without file":            {[]string{"export"}, "name the file"},
		"import without file":            {[]string{"import"}, "name the file"},
		"argument for the export":        {[]string{"export", "-out", "a", "b"}, "unexpected argument"},
		"argument for the traffic check": {[]string{"check-traffic", "extra"}, "unexpected argument"},

		"new site without ID":     {[]string{"add-site", "-origin", "https://example.com"}, "-id"},
		"new site, bad origin":    {[]string{"add-site", "-id", "a", "-origin", "https://example.com/page"}, "origin"},
		"new site, short refresh": {[]string{"add-site", "-id", "a", "-origin", "https://example.com", "-refresh", "14"}, "refresh interval"},
		"code without ID":         {[]string{"new-code"}, "-id"},

		"cancel key without ID": {[]string{"cancel-key"}, "-id"},
		"remove without ID":     {[]string{"remove-site", "-confirm", "a"}, "-id"},
		"remove unconfirmed":    {[]string{"remove-site", "-id", "my-site"}, "-confirm"},
		"remove, other ID":      {[]string{"remove-site", "-id", "my-site", "-confirm", "my-sit"}, "-confirm"},

		"pause without ID":  {[]string{"pause-site"}, "-id"},
		"resume without ID": {[]string{"resume-site"}, "-id"},

		"settings without ID":          {[]string{"set-site", "-refresh", "30"}, "-id"},
		"no setting":                   {[]string{"set-site", "-id", "my-site"}, "at least one"},
		"setting out of range":         {[]string{"set-site", "-id", "my-site", "-window", "1441"}, "counting window"},
		"setting in hexadecimal":       {[]string{"set-site", "-id", "my-site", "-window", "0x3C"}, "must be a whole number"},
		"analytics without equal sign": {[]string{"set-site", "-id", "my-site", "-public-analytics", "false"}, "unexpected argument"},

		"starting counts without ID":      {[]string{"set-starting-counts", "-views", "10", "-uniques", "5"}, "-id"},
		"starting counts without numbers": {start, "-views and -uniques"},
		"starting counts without views":   {append(start[:3:3], "-uniques", "0"), "-views and -uniques"},
		"starting counts without uniques": {append(start[:3:3], "-views", "10"), "-views and -uniques"},
		"negative starting views":         {append(start[:3:3], "-views", "-1", "-uniques", "0"), "starting views"},
		"negative starting uniques":       {append(start[:3:3], "-views", "10", "-uniques", "-1"), "starting unique visitors"},
		"starting uniques above views":    {append(start[:3:3], "-views", "10", "-uniques", "11"), "starting unique visitors"},
		"starting views over the limit":   {append(start[:3:3], "-views", "1000000001", "-uniques", "0"), "starting views"},
		"starting views not whole":        {append(start[:3:3], "-views", "1.5", "-uniques", "0"), "invalid value"},
		"starting views in hexadecimal":   {append(start[:3:3], "-views", "0x10", "-uniques", "0"), "invalid value"},
		"starting views with underscores": {append(start[:3:3], "-views", "1_000", "-uniques", "0"), "invalid value"},
		"starting uniques in hexadecimal": {append(start[:3:3], "-views", "100", "-uniques", "0x10"), "invalid value"},
		"starting uniques in binary":      {append(start[:3:3], "-views", "100", "-uniques", "0b1"), "invalid value"},
		// Read as octal, 0100 would be 64 and allow only 64 visitors.
		"starting views with a zero in front": {append(start[:3:3], "-views", "0100", "-uniques", "101"), "0 to 100,"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			var out strings.Builder
			err := run(t.Context(), tt.args, &out)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want one about %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "strconv") {
				t.Errorf("error = %v, want plain words", err)
			}
		})
	}
	// Valid options get as far as the missing setting.
	if err := run(t.Context(), valid, &strings.Builder{}); !errors.Is(err, config.ErrNoAdminDatabaseURL) {
		t.Errorf("error = %v, want %v", err, config.ErrNoAdminDatabaseURL)
	}
}

// Moving all counts over a slow line takes longer than any other command.
func TestTimeLimits(t *testing.T) {
	for command, want := range map[string]time.Duration{
		"export": 5 * time.Minute, "import": 5 * time.Minute, "set-site": 30 * time.Second, "check-traffic": 30 * time.Second,
	} {
		if got := timeLimit([]string{command, "-h"}); got != want {
			t.Errorf("%s may take %v, want %v", command, got, want)
		}
	}
	if got := timeLimit(nil); got != 30*time.Second {
		t.Errorf("without a command: %v", got)
	}
}
