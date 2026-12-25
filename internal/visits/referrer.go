package visits

import (
	"net/url"
	"strings"
	"unicode"
)

// Direct is stored when a visitor came without a link, or from another page of the same site.
const Direct = "direct"

// maxDomain is the longest name that DNS allows.
const maxDomain = 253

// Referrer returns the domain that a visitor came from. Only the domain is kept, because the rest of an address
// can be private. A page or a script can send any text here, so nothing else may get through.
func Referrer(raw, siteOrigin string) string {
	if raw == "" {
		return Direct
	}
	if strings.ContainsFunc(raw, func(c rune) bool {
		return unicode.IsSpace(c) || unicode.IsControl(c) || strings.ContainsRune("<>\"'`", c)
	}) {
		return Unknown
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return Unknown
	}
	domain := shortDomain(u)
	if own, err := url.Parse(siteOrigin); err == nil && domain == shortDomain(own) {
		return Direct
	}
	// This check comes last: www.other would otherwise be stored as "other", which has its own meaning.
	if len(domain) > maxDomain || !strings.Contains(domain, ".") || !domainPattern.MatchString(domain) {
		return Unknown
	}
	return domain
}

// shortDomain gives the different ways to write a site's address one name.
func shortDomain(u *url.URL) string {
	return strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(u.Hostname()), "."), "www.")
}
