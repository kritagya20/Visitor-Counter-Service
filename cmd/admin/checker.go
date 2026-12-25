//go:build !standin

package main

import (
	"io"

	"github.com/kritagya20/Visitor-Counter-Service/internal/access"
)

// newChecker returns the real ownership check.
func newChecker(io.Writer) (*access.Checker, error) {
	return access.NewChecker(), nil
}
