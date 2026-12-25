// Package visits holds the counting rules: who a visitor is and which sites accept visits.
package visits

import (
	"crypto/hmac"
	"crypto/sha256"
	"net/netip"
)

// ipv6SiteBits is the size of the block one IPv6 home or phone usually controls.
const ipv6SiteBits = 64

// NetworkAddress returns the IPv4 address or IPv6 /64 block that an address belongs to.
func NetworkAddress(ip netip.Addr) string {
	ip = ip.Unmap().WithZone("")
	if ip.Is4() {
		return ip.String()
	}
	// Prefix fails only for a bad bit count, and 64 is always valid here.
	block, _ := ip.Prefix(ipv6SiteBits)
	return block.String()
}

// Visitor is all that the service keeps of a person: hashes that hold for one site, and names for the lists,
// which are saved without the hashes.
type Visitor struct {
	Hash        []byte // the address and browser together
	NetworkHash []byte // the address alone, for the caps
	Country     string
	Device      string
	Referrer    string
}

// NewVisitor hashes a person's address and browser for one site.
func NewVisitor(key []byte, siteID string, ip netip.Addr, userAgent string) Visitor {
	return Visitor{Hash: VisitorHash(key, siteID, ip, userAgent), NetworkHash: NetworkHash(key, siteID, ip)}
}

// NetworkHash identifies a network address without revealing it. Limits that cover all sites use an empty site ID.
func NetworkHash(key []byte, siteID string, ip netip.Addr) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("network\x00" + siteID + "\x00" + NetworkAddress(ip)))
	return mac.Sum(nil)
}

// VisitorHash identifies a visitor to one site without revealing their address.
func VisitorHash(key []byte, siteID string, ip netip.Addr, userAgent string) []byte {
	mac := hmac.New(sha256.New, key)
	// Zero bytes separate the parts; neither a site ID nor an address can contain one.
	mac.Write([]byte("visitor\x00" + siteID + "\x00" + NetworkAddress(ip) + "\x00" + userAgent))
	return mac.Sum(nil)
}
