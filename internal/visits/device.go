package visits

import "strings"

// Unknown is stored when a visit does not say, or not in a form that can be trusted.
const Unknown = "unknown"

// Device names the kind of device behind a browser signature. A recent iPad says that it is a Mac.
func Device(userAgent string) string {
	has := func(words ...string) bool {
		for _, word := range words {
			if strings.Contains(userAgent, word) {
				return true
			}
		}
		return false
	}
	switch {
	case has("iPad", "Tablet"), has("Android") && !has("Mobile"): // Android phones say "Mobile"
		return "tablet"
	case has("Mobi"):
		return "mobile"
	case has("Windows NT", "Macintosh", "X11", "CrOS"):
		return "desktop"
	}
	return Unknown
}
