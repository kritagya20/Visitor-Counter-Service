package visits

import "strings"

// botWords appear in the browser signatures of crawlers, link previews, test tools and scripts.
var botWords = []string{
	"bot", "crawl", "spider", "slurp", "headless", "lighthouse", "preview", "facebookexternalhit",
	"curl/", "wget/", "python-requests", "go-http-client",
}

// IsBot reports whether a browser signature names a bot. It stops only honest bots; the caps slow the others.
func IsBot(userAgent string) bool {
	if strings.TrimSpace(userAgent) == "" {
		return true
	}
	// Cubot is a brand of phones. Only the word is removed, so it cannot hide a real bot's name.
	signature := strings.ReplaceAll(strings.ToLower(userAgent), "cubot", "")
	for _, word := range botWords {
		if strings.Contains(signature, word) {
			return true
		}
	}
	return false
}
