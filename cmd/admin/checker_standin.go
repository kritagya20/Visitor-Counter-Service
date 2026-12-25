//go:build standin

package main

import (
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/kritagya20/Visitor-Counter-Service/internal/access"
	"github.com/kritagya20/Visitor-Counter-Service/internal/config"
)

// errNotLocal stops the stand-in from activating sites on a live database.
var errNotLocal = errors.New("this build does not check who owns a site, so it works only with a database on this computer")

// newChecker returns the stand-in for the ownership check. The build tag alone is not enough protection,
// because an environment variable can set it too.
func newChecker(out io.Writer) (*access.Checker, error) {
	databaseURL, err := config.LoadAdminDatabaseURL()
	if err != nil {
		return nil, err
	}
	// pgx reads the address, because it can also name several hosts or take them from other variables.
	cfg, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return nil, errNotLocal // the original error can quote parts of the URL, which is a secret
	}
	hosts := []string{cfg.Host}
	for _, fallback := range cfg.Fallbacks {
		hosts = append(hosts, fallback.Host)
	}
	for _, host := range hosts {
		if !slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, host) {
			return nil, errNotLocal
		}
	}
	fmt.Fprintln(out, "WARNING: ownership is NOT checked. This build reads the folder standin/ instead of the site.")
	return access.NewStandIn("standin"), nil
}
