// Command admin manages the sites that the service counts.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"time"

	"github.com/kritagya20/Visitor-Counter-Service/internal/config"
	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

const usage = `Manage the sites that the service counts. Needs ADMIN_DATABASE_URL.

Commands:
  add-own-site          Add a site that you own, without an ownership check
  add-site              Add someone else's site; it counts nothing until its owner is verified
  check-traffic         Fail if a site had unusual traffic yesterday
  export                Save all counts and settings in a file
  import                Restore an export into a database without sites
  new-code              Make a new verification code for a site, instead of the old one
  issue-key             Make the key that reads a site's analytics, and show it once
  cancel-key            Make a site's key useless
  remove-site           Delete a site with all its counts and keys, for good
  pause-site            Stop counting visits to a site; its totals stay readable
  resume-site           Count visits to a paused site again
  set-site              Change some of a site's settings
  set-starting-counts   Set the numbers that are added to a site's counts
  verify-site           Check that the owner published the code, and start counting

Run "admin <command> -h" to see a command's options.
`

// timeLimit stops a command that cannot reach the database. A busy year of one site is about 4 MB, and a restore
// sends it and reads it back. At 1 Mbit/s that took 51 seconds.
func timeLimit(args []string) time.Duration {
	if len(args) > 0 && (args[0] == "export" || args[0] == "import") {
		return 5 * time.Minute
	}
	return 30 * time.Second
}

// main runs one command and reports any error.
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, timeLimit(os.Args[1:]))
	defer cancel()

	err := run(ctx, os.Args[1:], os.Stdout)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "admin:", err)
		os.Exit(1)
	}
}

// run picks the command named by the first argument.
func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(out, usage)
		return nil
	}
	switch args[0] {
	case "add-own-site":
		return addOwnSite(ctx, args[1:], out)
	case "add-site":
		return addSite(ctx, args[1:], out)
	case "check-traffic":
		return checkTraffic(ctx, args[1:], out)
	case "export":
		return export(ctx, args[1:], out)
	case "import":
		return restore(ctx, args[1:], out)
	case "new-code":
		return newCode(ctx, args[1:], out)
	case "pause-site":
		return changeSite(ctx, args, out, (*store.Store).PauseSite, "Paused %s. Its totals stay readable.\n")
	case "resume-site":
		return changeSite(ctx, args, out, (*store.Store).ResumeSite, "Resumed %s. It starts counting within a minute.\n")
	case "set-site":
		return setSite(ctx, args[1:], out)
	case "set-starting-counts":
		return setStartingCounts(ctx, args[1:], out)
	case "verify-site":
		checker, err := newChecker(out)
		if err != nil {
			return err
		}
		return verifySite(ctx, args[1:], out, checker)
	case "issue-key":
		checker, err := newChecker(out)
		if err != nil {
			return err
		}
		return issueKey(ctx, args[1:], out, checker)
	case "remove-site":
		return removeSite(ctx, args[1:], out)
	case "cancel-key":
		return changeSite(ctx, args, out, (*store.Store).CancelKey, "Cancelled the key of %s. It no longer works.\n")
	}
	return fmt.Errorf("unknown command %q; run with -h for help", args[0])
}

// addOwnSite checks the options and creates an active site.
func addOwnSite(ctx context.Context, args []string, out io.Writer) error {
	id, origin, settings, err := parseNewSite("add-own-site", args, out)
	if err != nil {
		return err
	}
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.AddOwnSite(ctx, id, origin, settings); err != nil {
		return err
	}
	fmt.Fprintf(out, "Added %s for %s. It starts counting within a minute.\n", id, origin)
	return nil
}

// parseNewSite reads and checks the options that every new site needs.
func parseNewSite(command string, args []string, out io.Writer) (id, origin string, settings visits.Settings, err error) {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(out)
	flags.StringVar(&id, "id", "", "site ID: lower-case letters, digits and dashes")
	rawOrigin := flags.String("origin", "", "scheme and host of the site, like https://example.com")
	settings = visits.DefaultSettings
	addSettings(flags, &settings,
		fmt.Sprintf(" (default %d)", settings.RefreshSeconds), fmt.Sprintf(" (default %d)", settings.WindowMinutes))
	if err := parseOptions(flags, args, &id); err != nil {
		return "", "", settings, err
	}
	origin, err = visits.ParseOrigin(*rawOrigin)
	if err != nil {
		return "", "", settings, err
	}
	return id, origin, settings, settings.Check()
}

// addSettings defines the options for a site's settings. The notes tell what happens when one is left out.
func addSettings(flags *flag.FlagSet, settings *visits.Settings, refreshNote, windowNote string) {
	flags.Func("refresh", "refresh interval in `seconds`: 0 for off, or 15 to 300"+refreshNote, decimal(&settings.RefreshSeconds))
	flags.Func("window", "counting window in `minutes`: 15 to 1440"+windowNote, decimal(&settings.WindowMinutes))
	flags.BoolVar(&settings.AnalyticsPublic, "public-analytics", false, "let anyone read the site's analytics; =false stops that")
}

// setSite checks the options and changes only the settings that were given.
func setSite(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("set-site", flag.ContinueOnError)
	flags.SetOutput(out)
	id := flags.String("id", "", "site ID")
	settings := visits.DefaultSettings
	addSettings(flags, &settings, "; unchanged if left out", "; unchanged if left out")
	if err := parseOptions(flags, args, id); err != nil {
		return err
	}
	if err := settings.Check(); err != nil {
		return err
	}
	var change visits.SettingsChange
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "refresh":
			change.RefreshSeconds = &settings.RefreshSeconds
		case "window":
			change.WindowMinutes = &settings.WindowMinutes
		case "public-analytics":
			change.AnalyticsPublic = &settings.AnalyticsPublic
		}
	})
	if change == (visits.SettingsChange{}) {
		return errors.New("give at least one of -refresh, -window and -public-analytics")
	}

	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	saved, err := db.ChangeSettings(ctx, *id, change)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s now has: refresh %d seconds (0 is off), window %d minutes, public analytics %t. The API follows within a minute.\n",
		*id, saved.RefreshSeconds, saved.WindowMinutes, saved.AnalyticsPublic)
	if change.AnalyticsPublic != nil && !saved.AnalyticsPublic {
		fmt.Fprintln(out, "The analytics now need a key. Answers that are already cached can be read for about 20 more seconds.")
	}
	return nil
}

// changeSite runs a command that needs only a site ID, and then prints the message.
func changeSite(ctx context.Context, args []string, out io.Writer,
	change func(*store.Store, context.Context, string) error, message string) error {
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(out)
	id := flags.String("id", "", "site ID")
	if err := parseOptions(flags, args[1:], id); err != nil {
		return err
	}
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := change(db, ctx, *id); err != nil {
		return err
	}
	fmt.Fprintf(out, message, *id)
	return nil
}

// removeSite deletes a site if its ID was typed twice, because the counts cannot be brought back.
func removeSite(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("remove-site", flag.ContinueOnError)
	flags.SetOutput(out)
	id := flags.String("id", "", "site ID")
	confirm := flags.String("confirm", "", "the same site ID again; the site's counts cannot be brought back")
	if err := parseOptions(flags, args, id); err != nil {
		return err
	}
	if *confirm != *id {
		return errors.New("-confirm must repeat the site ID, because the counts cannot be brought back")
	}
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.RemoveSite(ctx, *id); err != nil {
		return err
	}
	fmt.Fprintf(out, "Removed %s with all its counts and keys.\n", *id)
	return nil
}

// setStartingCounts checks the options and replaces a site's starting counts.
func setStartingCounts(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("set-starting-counts", flag.ContinueOnError)
	flags.SetOutput(out)
	id := flags.String("id", "", "site ID")
	var counts visits.StartingCounts
	flags.Func("views", "`number` of views to start from; required, 0 for none", decimal(&counts.Views))
	flags.Func("uniques", "`number` of unique visitors to start from; required, not more than the views", decimal(&counts.Uniques))
	if err := parseOptions(flags, args, id); err != nil {
		return err
	}
	// A forgotten option must not silently reset its number to 0.
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if !given["views"] || !given["uniques"] {
		return errors.New("-views and -uniques are both required")
	}
	if err := counts.Check(); err != nil {
		return err
	}

	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.SetStartingCounts(ctx, *id, counts); err != nil {
		return err
	}
	fmt.Fprintf(out, "Set %s to start from %d views and %d unique visitors.\n", *id, counts.Views, counts.Uniques)
	return nil
}

// decimal reads an option as an ordinary number. The flag package itself would read 0100 as 64.
func decimal[T int | int64](target *T) func(string) error {
	return func(value string) error {
		number, err := strconv.ParseInt(value, 10, 64)
		// The second check matters where int has only 32 bits.
		if err != nil || int64(T(number)) != number {
			return errors.New("must be a whole number, written with digits only, and not too large")
		}
		*target = T(number)
		return nil
	}
}

// parseOptions reads a command's options and checks the site ID, which every command needs.
func parseOptions(flags *flag.FlagSet, args []string, id *string) error {
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if !visits.ValidSiteID(*id) {
		return fmt.Errorf("-id %q must be 1 to 63 lower-case letters, digits or dashes, and not start with a dash", *id)
	}
	return nil
}

// openDatabase uses the operator's account, which may change sites.
func openDatabase(ctx context.Context) (*store.Store, error) {
	databaseURL, err := config.LoadAdminDatabaseURL()
	if err != nil {
		return nil, err
	}
	return store.Open(ctx, databaseURL)
}
