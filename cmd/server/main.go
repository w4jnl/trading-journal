package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/w4jnl/trading-journal/internal/config"
)

const topHelp = `Usage: trading-journal [flags]
       trading-journal users <subcommand> [args]
       trading-journal restore [-check] <backup.tar.gz>
       trading-journal mwmail parse <file.eml>

Run the server (default):
  -config PATH   Path to config.yaml (default: ./config.yaml).
                 If the file is missing the server boots with built-in
                 defaults; see config.example.yaml for the full schema.
  -d             Verbose debug logging: api/mcp requests and AI tool calls.

User management:
  trading-journal users -h
                 Print user-management subcommands (add, reset, delete,
                 list, activate, deactivate, promote, demote).

Restore a backup (server stopped):
  trading-journal restore <backup.tar.gz>
                 Put its database and attachments in place; the current ones
                 are set aside. -check only verifies the archive.

MotiveWave email capture:
  trading-journal mwmail parse <file.eml>
                 Run the provisional fill parser on an archived message
                 (from mw_email.archive_dir) and print the extraction.
`

func main() {
	// Top-level -h / --help / help shortcut before flag parsing so users
	// don't have to know which subcommand to run first.
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "-h", "--help", "help":
			fmt.Print(topHelp)
			return
		}
	}

	// Subcommands run before flag parsing so `./trading-journal users add ...`
	// doesn't try to interpret subcommand args as global flags. The config
	// flag may stand anywhere, before the subcommand or after it, and in
	// every spelling the server's own flag accepts.
	cfgPath, given, args := splitConfigFlag(os.Args[1:])
	if len(args) > 0 {
		var cmd func() error
		switch args[0] {
		case "users":
			cmd = func() error { return runUsersCommand(args[1:], cfgPath) }
		case "restore":
			cmd = func() error { return runRestoreCommand(args[1:], cfgPath, os.Stdout) }
		case "healthcheck":
			cmd = func() error { return runHealthcheck(cfgPath) }
		case "mwmail":
			cmd = func() error { return runMWMailCommand(args[1:]) }
		}
		if cmd != nil {
			err := configMustExist(cfgPath, given)
			if err == nil {
				err = cmd()
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, "error:", err)
				os.Exit(1)
			}
			return
		}
	}

	if err := run(); err != nil {
		slog.Error("server failed", "err", err)
		os.Exit(1)
	}
}

// run reads the config, builds the server and keeps it up until a signal.
func run() error {
	cfgPath := flag.String("config", defaultConfigPath, "path to config.yaml")
	debug := flag.Bool("d", false, "verbose debug logging (api/mcp requests + AI tool calls)")
	devUser := flag.String("dev", "", "DEV ONLY: authenticate every request as this username, bypassing login (mimics a proxy Remote-User header). For local development without a proxy - NEVER expose such an instance.")
	flag.Parse()
	if *debug {
		slog.SetLogLoggerLevel(slog.LevelDebug)
		slog.Debug("debug logging enabled")
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("config: %w", err)
	}

	// The app context: cancelled by SIGINT/SIGTERM, parent of every
	// background job (AI analyses, sync workers, retention loops).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a, err := newApp(ctx, cfg, *cfgPath, *devUser)
	if err != nil {
		return err
	}
	defer a.close()
	handler, err := a.routes(ctx)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.Server.Port),
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	a.startBackground(ctx)
	watcherDone := a.watchInbox(ctx, stop)
	go func() {
		slog.Info("server listening", "addr", srv.Addr, "auth_mode", a.authMode)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("listen", "err", err)
			stop()
		}
	}()

	<-ctx.Done()
	a.shutdown(srv, watcherDone)
	return nil
}
