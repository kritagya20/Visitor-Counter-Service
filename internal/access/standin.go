//go:build standin

package access

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// NewStandIn returns a checker that reads files in a folder instead of the internet, to try the commands
// without a real site. A DNS record is one line of dns.txt.
func NewStandIn(folder string) *Checker {
	c := NewChecker()
	c.client.Transport = http.NewFileTransport(http.Dir(folder))
	c.lookupTXT = func(context.Context, string) ([]string, error) {
		text, err := os.ReadFile(filepath.Join(folder, "dns.txt"))
		return strings.Split(string(text), "\n"), err
	}
	return c
}
