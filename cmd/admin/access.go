package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/kritagya20/Visitor-Counter-Service/internal/access"
	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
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
	fmt.Fprintf(out, "\nThen run verify-site -id %s -method %s, or with -method %s.\n", id, access.MethodFile, access.MethodDNS)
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

// ownerChecker looks for a code where only a site's owner can publish it.
type ownerChecker interface {
	Check(ctx context.Context, method, host string, codeHash []byte) error
}

// addMethod defines the option that says where the owner published the code.
func addMethod(flags *flag.FlagSet) *string {
	return flags.String("method", access.MethodFile, "where the owner published the code: "+access.MethodFile+" or "+access.MethodDNS)
}

// verifySite activates a pending site if its owner published the code.
func verifySite(ctx context.Context, args []string, out io.Writer, checker ownerChecker) error {
	flags := flag.NewFlagSet("verify-site", flag.ContinueOnError)
	flags.SetOutput(out)
	id := flags.String("id", "", "site ID")
	method := addMethod(flags)
	if err := parseOptions(flags, args, id); err != nil {
		return err
	}
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	site, err := db.SiteOwnership(ctx, *id)
	if err != nil {
		return err
	}
	if site.State != "pending" {
		return fmt.Errorf("the site is %s, not pending", site.State)
	}
	if err := checkOwner(ctx, checker, *method, site); err != nil {
		return err
	}
	if err := db.ActivateSite(ctx, *id, site.CodeHash); err != nil {
		return err
	}
	fmt.Fprintf(out, "Verified %s. It starts counting within a minute.\n", *id)
	return nil
}

// checkOwner asks the site itself. No transaction is open meanwhile, because a site can answer slowly.
func checkOwner(ctx context.Context, checker ownerChecker, method string, site store.Ownership) error {
	if site.CodeHash == nil {
		return store.ErrCodeNotValid
	}
	host, err := access.HostToCheck(site.Origin)
	if err != nil {
		return err
	}
	return checker.Check(ctx, method, host, site.CodeHash)
}

// issueKey makes the key that reads a site's analytics. For someone else's site, the owner must publish a code
// first, so that nobody else can ask for the key.
func issueKey(ctx context.Context, args []string, out io.Writer, checker ownerChecker) error {
	flags := flag.NewFlagSet("issue-key", flag.ContinueOnError)
	flags.SetOutput(out)
	id := flags.String("id", "", "site ID")
	method := addMethod(flags)
	replace := flags.Bool("replace", false, "cancel the site's current key")
	if err := parseOptions(flags, args, id); err != nil {
		return err
	}
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	site, err := db.SiteOwnership(ctx, *id)
	if err != nil {
		return err
	}
	if site.State == "pending" {
		return errors.New("the site is pending; run verify-site first")
	}
	if !site.Own {
		if err := checkOwner(ctx, checker, *method, site); err != nil {
			return err
		}
	}
	key := access.NewKey()
	if err := db.IssueKey(ctx, *id, site.CodeHash, access.Hash(key), *replace); err != nil {
		return err
	}
	fmt.Fprintf(out, "The key for %s is shown only now. Keep it secret, and never put it in a web page:\n\n%s\n", *id, key)
	return nil
}
