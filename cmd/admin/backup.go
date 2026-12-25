package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
)

// errExportFailed says nothing about sites or the database, because a scheduled job's log can be public.
var errExportFailed = errors.New("the counts could not be read; run export -details on your own computer to see why")

// export saves all counts in a new file.
func export(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("export", flag.ContinueOnError)
	flags.SetOutput(out)
	path := flags.String("out", "", "new `file` for the counts; an existing one is never overwritten")
	details := flags.Bool("details", false, "show full errors; never use it where others can read the output")
	if err := parseFile(flags, args, path); err != nil {
		return err
	}
	backup, err := readCounts(ctx)
	if err != nil {
		if *details {
			return err
		}
		return errExportFailed
	}
	if err := writeNewFile(*path, backup); err != nil {
		return err
	}
	fmt.Fprintln(out, "Export written.")
	return nil
}

func readCounts(ctx context.Context) (store.Backup, error) {
	db, err := openDatabase(ctx)
	if err != nil {
		return store.Backup{}, err
	}
	defer db.Close()
	return db.Export(ctx)
}

// parseFile reads the options of a command that needs a file.
func parseFile(flags *flag.FlagSet, args []string, path *string) error {
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if *path == "" {
		return errors.New("name the file; run with -h for help")
	}
	return nil
}

// writeNewFile saves a value as JSON in a file that only the current user can read. It never leaves half a file.
func writeNewFile(path string, value any) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = errors.Join(json.NewEncoder(file).Encode(value), file.Close())
	if err != nil {
		return errors.Join(fmt.Errorf("write the file: %w", err), os.Remove(path))
	}
	return nil
}
