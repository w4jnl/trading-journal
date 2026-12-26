package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/w4jnl/trading-journal/internal/backup"
	"github.com/w4jnl/trading-journal/internal/config"
)

const restoreHelp = `Usage: trading-journal restore [-check] [-config PATH] <backup-....tar.gz>

Puts the database and the attachments of a backup in place of the current
ones. Stop the server first. The current files are moved to a before-restore
folder next to the database, not deleted. config.yaml is never replaced.

  -check   Only verify that the archive can be restored; changes nothing and
           works while the server runs.
`

// runRestoreCommand is `trading-journal restore`.
func runRestoreCommand(args []string, cfgPath string, out io.Writer) error {
	fl := flag.NewFlagSet("restore", flag.ContinueOnError)
	fl.SetOutput(io.Discard) // the error and the help text say it better
	checkOnly := fl.Bool("check", false, "")
	err := fl.Parse(args)
	if errors.Is(err, flag.ErrHelp) || (err == nil && fl.NArg() == 0) {
		fmt.Fprint(out, restoreHelp)
		return nil
	}
	if err != nil {
		return err
	}
	if fl.NArg() != 1 {
		return errors.New("name one archive, after the flags")
	}
	archive := fl.Arg(0)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	o := backup.Options{DBPath: cfg.Database.Path, ConfigPath: cfgPath, ImportsRoot: cfg.Imports.Root}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	fmt.Fprintf(out, "Archive:  %s\nDatabase: %s\n", archive, cfg.Database.Path)
	if *checkOnly {
		c, err := backup.Check(ctx, archive, o)
		if err != nil {
			return err
		}
		printChecked(out, c)
		fmt.Fprintln(out, "The archive is good. Nothing was changed.")
		return nil
	}
	// The lock on the database does not reach across every kind of container
	// mount; a server that answers on the configured port is running for sure.
	if runHealthcheck(cfgPath) == nil {
		return backup.ErrInUse
	}
	r, err := backup.Restore(ctx, archive, o)
	if err != nil {
		return err
	}
	printChecked(out, r.Checked)
	if r.ImportsAdded > 0 {
		fmt.Fprintf(out, "Import files that were missing: %d added.\n", r.ImportsAdded)
	}
	if r.Kept != "" {
		fmt.Fprintf(out, "The files from before are in %s; delete that folder once all is well.\n", r.Kept)
	}
	if r.ConfigSaved != "" {
		fmt.Fprintf(out, "The backup was made with another config.yaml, saved as %s. If encryption_key\ndiffers from yours, stored broker and AI keys only open with the old one.\n", r.ConfigSaved)
	}
	fmt.Fprintln(out, "Restored. Start the server.")
	return nil
}

func printChecked(out io.Writer, c backup.Checked) {
	last := ""
	if c.LastTrade != "" {
		last = ", the newest from " + c.LastTrade
	}
	fmt.Fprintf(out, "Holds:    %d trades%s; %d journal entries; %d attachments; %d import files\n",
		c.Trades, last, c.Entries, c.Attachments, c.Imports)
}
