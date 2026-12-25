package main

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/kritagya20/Visitor-Counter-Service/internal/access"
)

// addSite creates a pending site and prints the code that its owner must publish.
func addSite(ctx context.Context, args []string, out io.Writer) error {
	id, origin, settings, err := parseNewSite("add-site", args, out)
	if err != nil {
		return err
	}
	host, err := access.HostToCheck(origin)
	if err != nil {
		return err
	}

	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	code := access.NewCode()
	if err := db.AddPendingSite(ctx, id, origin, settings, access.Hash(code)); err != nil {
		return err
	}
	fmt.Fprintf(out, "Added %s for %s. It counts nothing until its owner is verified.\n", id, origin)
	printCode(out, host, code)
	return nil
}

// newCode replaces a site's verification code.
func newCode(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("new-code", flag.ContinueOnError)
	flags.SetOutput(out)
	id := flags.String("id", "", "site ID")
	if err := parseOptions(flags, args, id); err != nil {
		return err
	}
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	code := access.NewCode()
	origin, err := db.ReplaceCode(ctx, *id, access.Hash(code))
	if err != nil {
		return err
	}
	host, err := access.HostToCheck(origin)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Made a new code for %s. The old one no longer works.\n", *id)
	printCode(out, host, code)
	return nil
}

// printCode tells the operator what to send to the site's owner. The code is shown only this once.
func printCode(out io.Writer, host, code string) {
	fmt.Fprintf(out, `
The owner must publish this code within 7 days, in one of two ways:

  As a file:       %s
  with this text:  %s

  As a DNS record: TXT at %s
  with this text:  %s%s
`, access.FileURL(host), code, access.RecordName(host), access.RecordPrefix, code)
}
