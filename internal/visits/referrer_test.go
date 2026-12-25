package visits

import (
	"strings"
	"testing"
)

func TestReferrer(t *testing.T) {
	const own = "https://www.example.com"
	name := func(length int) string {
		return strings.Repeat("a.", (length-3)/2) + strings.Repeat("a", 1+(length-3)%2) + ".b"
	}
	if len(name(253)) != 253 || len(name(254)) != 254 {
		t.Fatalf("test names have %d and %d letters", len(name(253)), len(name(254)))
	}
	for raw, want := range map[string]string{
		"":                         Direct,
		"https://www.linkedin.com": "linkedin.com",
		"http://linkedin.com":      "linkedin.com",
		"HTTPS://WWW.LinkedIn.COM": "linkedin.com",
		"https://linkedin.com.":    "linkedin.com",
		"https://news.example.org:8443/secret/path?token=1#x": "news.example.org",
		"https://user:pass@example.org/":                      "example.org",
		"https://www.www.other":                               "www.other",
		"https://xn--bcher-kva.example":                       "xn--bcher-kva.example",
		"https://my_site.example":                             "my_site.example",
		"https://" + name(253):                                name(253),

		"https://example.com":          Direct,
		"https://www.example.com:8443": Direct,
		"http://EXAMPLE.com./page":     Direct,
		"https://example.com.evil.org": "example.com.evil.org",
		"https://sub.example.com":      "sub.example.com",

		"https://" + name(254):        Unknown,
		"https://www.other":           Unknown,
		"https://www.direct":          Unknown,
		"https://www.unknown":         Unknown,
		"https://www.com":             Unknown,
		"https://other":               Unknown,
		"https://localhost":           Unknown,
		"https://127.0.0.1":           Unknown,
		"https://127.1":               Unknown,
		"https://0x7f.1":              Unknown,
		"https://1.2.3":               Unknown,
		"https://[2001:db8::1]":       Unknown,
		"https://[2001:db8::1]:443":   Unknown,
		"https://a..b":                Unknown,
		"https://example.com..":       Unknown,
		"https://bücher.example":      Unknown,
		"https://":                    Unknown,
		"https:":                      Unknown,
		"https:example.org":           Unknown,
		`https:\\example.org`:         Unknown,
		"//example.org":               Unknown,
		"example.org":                 Unknown,
		"direct":                      Unknown,
		"ftp://example.org":           Unknown,
		"javascript:alert(1)":         Unknown,
		"data:text/html,x":            Unknown,
		"android-app://com.app":       Unknown,
		"https://example.org/<b>":     Unknown,
		`https://example.org/"`:       Unknown,
		"https://example.org/'":       Unknown,
		"https://example.org/`":       Unknown,
		"https://example.org/a b":     Unknown,
		" https://example.org":        Unknown,
		"https://example.org\n":       Unknown,
		"https://example.org/\x00":    Unknown,
		"https://exam\x00ple.org":     Unknown,
		"https://example.org/\x7f":    Unknown,
		"https://example.org/\u00a0":  Unknown,
		"https://exam\xffple.org":     Unknown,
		"https://<script>.example":    Unknown,
		"https://example.org:port":    Unknown,
		"https://example.org%2Fx.com": Unknown,
	} {
		if got := Referrer(raw, own); got != want {
			t.Errorf("Referrer(%q) = %q, want %q", raw, got, want)
		}
	}
	// A local site has no dot in its name.
	if got := Referrer("http://localhost:5173/page", "http://localhost:5173"); got != Direct {
		t.Errorf("local site = %q, want %q", got, Direct)
	}
}

// Whatever a script sends, the stored text must be harmless and unable to pass for one of the fixed names.
func FuzzReferrer(f *testing.F) {
	for _, raw := range []string{"", "https://www.other", "https://www.direct", "https://example.com", "http://a.b:1/c", "https://[::1]"} {
		f.Add(raw)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		switch got := Referrer(raw, "https://example.com"); got {
		case Unknown:
		case Direct:
			if raw != "" && !strings.Contains(strings.ToLower(raw), "example.com") {
				t.Errorf("Referrer(%q) = %q", raw, got)
			}
		default:
			if !strings.Contains(got, ".") || len(got) > 253 || strings.Trim(got, "abcdefghijklmnopqrstuvwxyz0123456789.-_") != "" {
				t.Errorf("Referrer(%q) = %q, want a plain name with a dot", raw, got)
			}
		}
	})
}
