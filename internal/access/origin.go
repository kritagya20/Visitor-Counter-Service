package access

import (
	"fmt"
	"strings"
)

// HostToCheck returns the host of an origin whose owner can be checked. It refuses plain HTTP and ports,
// because the check uses only HTTPS on its usual port.
func HostToCheck(origin string) (string, error) {
	host, secure := strings.CutPrefix(origin, "https://")
	if !secure || strings.Contains(host, ":") {
		return "", fmt.Errorf("origin %q must start with https:// and have no port, because its owner must be verified", origin)
	}
	return host, nil
}

// RecordPrefix comes before the code in a DNS record, because a name can have records for other services too.
const RecordPrefix = "visitor-counter-verification="

// FileURL is where a site's owner can publish the code as a file.
func FileURL(host string) string { return "https://" + host + "/visitor-counter-verification.txt" }

// RecordName is where a site's owner can publish the code in a DNS record.
func RecordName(host string) string { return "_visitor-counter." + host }
