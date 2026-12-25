//go:build !standin

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kritagya20/Visitor-Counter-Service/internal/access"
)

// The usual build must use the safe checker. Go's own client would report a refused connection instead, and the
// stand-in would find the code in its folder.
func TestCommandsUseTheSafeChecker(t *testing.T) {
	conn := openDatabaseForCommands(t)
	id := newSiteID(t, conn)
	code := codePattern.FindString(runCommand(t, "add-site", "-id", id, "-origin", "https://localhost"))
	t.Chdir(t.TempDir())
	if err := os.Mkdir("standin", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("standin", "visitor-counter-verification.txt"), []byte(code), 0o600); err != nil {
		t.Fatal(err)
	}
	err := run(t.Context(), []string{"verify-site", "-id", id, "-method", "file"}, &strings.Builder{})
	if !errors.Is(err, access.ErrPrivateAddress) || stateOf(t, conn, id) != "pending" {
		t.Errorf("error = %v, site %s, want %v and a pending site", err, stateOf(t, conn, id), access.ErrPrivateAddress)
	}
}
