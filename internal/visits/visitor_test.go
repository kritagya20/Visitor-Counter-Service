package visits

import (
	"bytes"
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
