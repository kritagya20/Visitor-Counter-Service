package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
)

// These say nothing about sites or the database, because a scheduled job's log can be public.
var (
	errUnusualTraffic = errors.New("unusual traffic yesterday; run check-traffic -details on your own computer to see it")
	errCheckFailed    = errors.New("the traffic could not be checked; run check-traffic -details on your own computer to see why")
)

// checkTraffic fails if a site had unusual traffic yesterday, so that a scheduled job fails and tells the operator.
func checkTraffic(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("check-traffic", flag.ContinueOnError)
	flags.SetOutput(out)
	details := flags.Bool("details", false, "show names, numbers and full errors; never use it where others can read the output")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}

	days, err := unusualDays(ctx)
	if err != nil {
		if *details {
			return err
		}
		return errCheckFailed
	}
	if len(days) == 0 {
		fmt.Fprintln(out, "No unusual traffic yesterday.")
		return nil
	}
	if *details {
		for _, day := range days {
			fmt.Fprintf(out, "%s had %d views yesterday, and %.1f a day in the week before.\n", day.SiteID, day.Views, day.Average)
		}
	}
	return errUnusualTraffic
}

func unusualDays(ctx context.Context) ([]store.UnusualDay, error) {
	db, err := openDatabase(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return db.UnusualDays(ctx)
}
