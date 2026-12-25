package visits

import (
	"bytes"
	"encoding/hex"
	"net/netip"
	"testing"
)

func TestNetworkAddress(t *testing.T) {
	tests := map[string]string{
		"203.0.113.7":          "203.0.113.7",
		"::ffff:203.0.113.7":   "203.0.113.7",
		"2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff::1": "2001:db8:1:2::/64",
		"2001:db8:1:3::1":      "2001:db8:1:3::/64",
		"fe80::1%eth0":         "fe80::/64",
	}
	for in, want := range tests {
		if got := NetworkAddress(netip.MustParseAddr(in)); got != want {
			t.Errorf("NetworkAddress(%s) = %s, want %s", in, got, want)
		}
	}
}

// The expected values were calculated with another program, so a hash without the key or its parts would fail.
func TestNetworkHash(t *testing.T) {
	const (
		ipv4Everywhere = "f4560690cb80663ad906f65168d182cf9d31a3e9b1609f02804b2aa868c33bd8"
		ipv6Everywhere = "edec432854226503c5a6cdec370eb80ed86b4cfa94baf3e3aa36475b0d17851d"
		ipv4OnOneSite  = "3337e4a578485e95cddbb40c10438e23670e53cfce6462d45607e8c05e53c3cd"
	)
	for _, tt := range []struct{ siteID, ip, want string }{
		{"", "203.0.113.7", ipv4Everywhere},
		{"", "::ffff:203.0.113.7", ipv4Everywhere},
		{"", "::FFFF:CB00:7107", ipv4Everywhere},
		{"", "2001:db8:1:2::1", ipv6Everywhere},
		{"", "2001:DB8:1:2:ffff:ffff:ffff:ffff", ipv6Everywhere},
		{"portfolio", "203.0.113.7", ipv4OnOneSite},
	} {
		if got := hex.EncodeToString(NetworkHash(bytes.Repeat([]byte("k"), 32), tt.siteID, netip.MustParseAddr(tt.ip))); got != tt.want {
			t.Errorf("site %q, address %s: hash = %s, want %s", tt.siteID, tt.ip, got, tt.want)
		}
	}
}

func TestVisitorHash(t *testing.T) {
	ip := netip.MustParseAddr
	base := VisitorHash([]byte("key"), "site", ip("2001:db8::1"), "Firefox")

	if !bytes.Equal(base, VisitorHash([]byte("key"), "site", ip("2001:db8::2"), "Firefox")) {
		t.Error("another address in the same /64 block changed the visitor")
	}
	different := map[string][]byte{
		"key":        VisitorHash([]byte("other"), "site", ip("2001:db8::1"), "Firefox"),
		"site":       VisitorHash([]byte("key"), "other", ip("2001:db8::1"), "Firefox"),
		"network":    VisitorHash([]byte("key"), "site", ip("203.0.113.7"), "Firefox"),
		"user agent": VisitorHash([]byte("key"), "site", ip("2001:db8::1"), "Chrome"),
	}
	for part, hash := range different {
		if bytes.Equal(base, hash) {
			t.Errorf("changing the %s did not change the visitor", part)
		}
	}
}
