package main

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"path/filepath"
	"time"

	"github.com/w4jnl/trading-journal/internal/auth"
	"github.com/w4jnl/trading-journal/internal/backup"
	"github.com/w4jnl/trading-journal/internal/copyset"
	"github.com/w4jnl/trading-journal/internal/excursion"
	"github.com/w4jnl/trading-journal/internal/handlers"
	"github.com/w4jnl/trading-journal/internal/importer"
	"github.com/w4jnl/trading-journal/internal/marketdata"
	"github.com/w4jnl/trading-journal/internal/mwmail"
	"github.com/w4jnl/trading-journal/web"
)

// routes is the whole HTTP surface.
func (a *app) routes(ctx context.Context) (http.Handler, error) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", a.healthz)
	a.h.Register(mux)
	staticSub, err := fs.Sub(web.StaticFS, "static")
	if err != nil {
		return nil, fmt.Errorf("static sub-fs: %w", err)
	}
	if handlers.AssetVersion(a.h.Version) == "" {
		a.h.DevAssetHash = handlers.StaticHash(staticSub)
	}
	// Embedded assets: long-lived cache keyed to the build (templates append
	// ?v=<build> so a new release is fetched at once); every asset request
	// otherwise pays the reverse proxy's forward-auth round trip.
	mux.Handle("GET /static/", staticCacheHeaders(handlers.AssetVersion(a.h.Version),
		http.StripPrefix("/static/", http.FileServer(http.FS(staticSub)))))
	a.authn.Routes(mux)

	// Top-level split: /api/* is a stateless, key-authenticated API that bypasses
	// CSRF + session entirely; everything else keeps the HTML app's chain
	// (CSRF -> RequireUser -> mux). http.ServeMux subtree dispatch on "/api/"
	// does not strip the prefix, so the API mux registers full /api/v1/... paths.
	apiKeyAuth := &auth.APIKeyAuth{Queries: a.queries}
	root := http.NewServeMux()
	root.Handle("/api/", apiKeyAuth.Middleware(debugHTTP(a.h.APIMux())))
	// The one API route without a key: the phone's pairing-code exchange
	// (throttled per address). A more specific pattern than "/api/".
	root.Handle("POST /api/v1/pair", debugHTTP(http.HandlerFunc(a.h.APIPair)))
	// The event stream outlives the write timeout, like /mcp.
	root.Handle("GET /api/v1/events", endStreamsAt(ctx, noWriteDeadline(apiKeyAuth.Middleware(http.HandlerFunc(a.h.APIEvents)))))
	// MCP server for AI clients - same per-user key auth as /api, no CSRF/session.
	if a.cfg.MCP.Enabled == nil || *a.cfg.MCP.Enabled {
		// /mcp accepts tj_ API keys; with mcp.oauth on, MCPAuth also accepts
		// the tjo_ tokens the built-in authorization server issues and turns
		// every 401 into an RFC 9728 challenge so OAuth-capable connectors can
		// discover how to sign in. The machine-facing OAuth endpoints and the
		// discovery documents are public (the reverse proxy must route them
		// straight to the app, like /mcp); /oauth/authorize is on the mux above.
		mcpMW := apiKeyAuth.Middleware
		if a.oauth != nil {
			mcpAuth := &auth.MCPAuth{
				Keys: apiKeyAuth, Queries: a.queries,
				Resource: a.oauth.Resource(), ResourceMetadataURL: a.oauth.ProtectedResourceMetadataURL(),
			}
			mcpMW = mcpAuth.Middleware
			root.Handle("/.well-known/oauth-authorization-server", a.oauth.ASMetadataHandler())
			root.Handle("/.well-known/oauth-protected-resource", a.oauth.PRMHandler())
			root.Handle("/.well-known/oauth-protected-resource/mcp", a.oauth.PRMHandler())
			root.Handle("/oauth/register", debugHTTP(a.oauth.RegisterHandler()))
			root.Handle("/oauth/token", debugHTTP(a.oauth.TokenHandler()))
			slog.Info("MCP OAuth enabled", "issuer", a.oauth.Issuer(), "resource", a.oauth.Resource(), "consent", a.oauth.Cfg.Consent)
		}
		root.Handle("/mcp", endStreamsAt(ctx, noWriteDeadline(mcpMW(maxBody(handlers.MCPMaxBody, debugHTTP(a.h.MCPHandler()))))))
		slog.Info("MCP server enabled", "path", "/mcp")
	}
	root.Handle("/", noMachinePaths(a.csrf.Middleware(auth.RequireUser(a.authn, a.actAs, a.h.ErrorPages(mux)))))

	// Allow the SSO logout redirect (proxy mode) through form-action, so the
	// sign-out form's 303 to the identity provider isn't blocked by CSP.
	logoutOrigin := cspOrigin(a.cfg.Auth.Proxy.LogoutURL)
	return securityHeaders(logoutOrigin, recoverAndLog(root)), nil
}

// healthz is GET /healthz. A corrupt or unreadable database must not read as
// healthy; one trivial statement with a short deadline is the probe. On the
// reader pool: the single writer connection is busy for the length of an
// import or a backup, which is not ill health.
func (a *app) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	var one int
	if err := a.rconn.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
		slog.Warn("healthz: database probe failed", "err", err)
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

// startBackground starts every loop that lives as long as the server; all
// stop when ctx ends.
func (a *app) startBackground(ctx context.Context) {
	// Background session sweep — purge expired rows every hour.
	go a.sessions.StartJanitor(ctx, time.Hour)
	if a.cfg.SyncLogRetentionDays > 0 {
		// Bound the API polling history (one sync_log row per account per poll,
		// thousands a day); runs once at start so a backlog clears at once.
		go (&importer.SyncLogRetention{Queries: a.queries, NoOpDays: a.cfg.SyncLogRetentionDays}).Start(ctx, time.Hour)
	}
	if a.oauth != nil {
		go a.oauth.StartJanitor(ctx, time.Hour) // expired OAuth codes/tokens
	}

	// Periodic backup — one snapshot at startup (deduped per day) and one
	// daily at the configured hour. Failures are logged, never fatal.
	if a.cfg.Backup.Enabled {
		go backup.Schedule(ctx, a.backupOpts)
	}
	// Retention sweeps: intraday bar cache and the raw MotiveWave e-mail
	// archive, both of which otherwise grow without bound.
	if a.market != nil {
		go marketdata.Retention{Cache: a.market, Days: a.cfg.MarketData.BarRetentionDays}.Start(ctx)
		// The traded roots' recent sessions, kept complete and fresh for
		// what reads the session live (positions, guardrail, AI levels).
		warmer := &marketdata.Warmer{Cache: a.market, DB: a.conn, Every: a.cfg.MarketData.SessionWarmup()}
		if a.market.Exchange != nil {
			// One-second bars around the recent short trades, then the
			// excursions measured again from them.
			warmer.Fine = &marketdata.FineFetcher{Cache: a.market, DB: a.conn}
			if a.excursions != nil {
				warmer.Fine.AfterTrade = func(ctx context.Context, t marketdata.FineTrade) {
					if _, _, err := a.excursions.Fill(ctx, excursion.Trade{ID: t.ID, SymbolRoot: t.SymbolRoot, Direction: t.Direction, Qty: t.Qty,
						EntryPrice: t.EntryPrice, EntryTime: t.EntryTime, ExitTime: t.ExitTime}); err != nil {
						slog.Warn("excursion from fine bars", "trade", t.ID, "err", err)
					}
				}
			}
		}
		go warmer.Start(ctx)
	}
	if a.cfg.MWEmail.Enabled {
		go mwmail.RunArchiveRetention(ctx, a.cfg.MWEmail.ArchiveDir, a.cfg.MWEmail.ArchiveRetentionDays, nil)
	}

	// Background market-data prefetch worker - warms the chart bar cache for
	// accounts touched by imports. Stops on ctx cancellation like the others.
	if a.prefetch != nil {
		go a.prefetch.Run(ctx)
		if hour, minute, ok := a.cfg.MarketData.NightlyRefreshHM(); ok {
			go a.prefetch.ScheduleNightly(ctx, hour, minute)
			slog.Info("market-data nightly refresh scheduled", "at", a.cfg.MarketData.NightlyRefresh)
		}
	}
	if a.excursions != nil {
		go a.excursions.FillAll(ctx)
	}
	go a.guard.Run(ctx)
	a.push.State = a.h.SessionState // the Session Live Activity's content
	go a.push.Run(ctx)              // nothing without an APNs key
	if a.aiTasks != nil {
		// Stop and target on new positions for the users who asked for it.
		go a.h.RunAutoPlanner(ctx)
	}
	// Copy sets for databases from before the feature: one pass, fast.
	copyset.Backfill(ctx, a.queries, slog.Default())

	// TopstepX API sync worker + hourly CME-hours scheduler + session-token
	// maintainer (renews tokens via validate before they expire, so syncs and
	// restarts never need a fresh login). Page-visit hooks feed the same
	// queue; all stop on ctx cancellation.
	if a.topstepx != nil {
		go a.topstepx.Run(ctx)
		go a.topstepx.Schedule(ctx)
		go a.topstepx.MaintainTokens(ctx)
	}

	// IBKR gateway polling: worker + flat-cadence scheduler + session
	// keep-alive (tickle/reauthenticate).
	if a.ibkr != nil {
		go a.ibkr.Run(ctx)
		go a.ibkr.Schedule(ctx)
		go a.ibkr.KeepAlive(ctx)
	}

	// MotiveWave email capture: embedded SMTP listener archiving MW's
	// "order filled" notifications and (unless mw_email.ingest is false)
	// upserting them as provisional executions that the CSV import later
	// supersedes. Fills attribute to whichever user owns the account ref;
	// unknown refs stay archive-only until their first CSV import. Run logs
	// its own "listening" line; a startup failure (bad TLS files, port in
	// use) is fatal only to the module, not the app.
	if a.cfg.MWEmail.Enabled {
		a.h.MWEmailArchiveDir = a.cfg.MWEmail.ArchiveDir // alert card on /accounts
		a.h.MWFillDomain = a.cfg.MWEmail.AddressDomain   // per-user fill addresses on /settings
		a.importer.MWStrictAddresses = a.cfg.MWEmail.StrictAddresses
		mwSrv := &mwmail.Server{Cfg: a.cfg.MWEmail}
		a.h.MWEmailState = mwSrv.State
		if a.cfg.MWEmail.IngestEnabled() {
			a.h.MWIngest = true
			mwSrv.Ingest = mwmail.ImporterIngest(a.importer)
		}
		go func() {
			if err := mwSrv.Run(ctx); err != nil {
				slog.Error("mw email capture failed", "err", err)
			}
		}()
	}
}

// watchInbox imports what is dropped in imports/inbox/. The channel closes
// when the watcher has finished the file it was on; a setup failure ends the
// server through stop.
func (a *app) watchInbox(ctx context.Context, stop func()) <-chan struct{} {
	// Start the inbox watcher. Errors during individual imports are logged
	// inside the watcher; only setup errors come back here.
	watcher := &importer.Watcher{
		InboxDir: filepath.Join(a.cfg.Imports.Root, "inbox"),
		Service:  a.importer,
		DB:       a.conn, // resolves imports/inbox/<username>/ subdirs to user_ids
	}
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		if err := watcher.Run(ctx); err != nil {
			slog.Error("watcher exited with error", "err", err)
			stop()
		}
	}()
	return watcherDone
}

// shutdown ends the server in order; ctx is already cancelled, so streams
// and loops are on their way out.
func (a *app) shutdown(srv *http.Server, watcherDone <-chan struct{}) {
	slog.Info("shutting down")
	// Requests first, then the background work, each with its own window: a
	// slow download must not eat the time an AI review needs to record how
	// it ended. Together they stay under Docker's ten-second stop grace.
	httpCtx, cancelHTTP := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancelHTTP()
	if err := srv.Shutdown(httpCtx); err != nil {
		slog.Warn("http shutdown", "err", err)
	}
	<-watcherDone
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// AI day analyses were cancelled with ctx; give the in-flight entry the
	// window to record its terminal state.
	if a.aiJobs != nil {
		if err := a.aiJobs.Wait(shutdownCtx); err != nil {
			slog.Warn("ai jobs did not finish before shutdown", "err", err)
		}
		if err := a.aiReviews.Wait(shutdownCtx); err != nil {
			slog.Warn("ai reviews did not finish before shutdown", "err", err)
		}
		if err := a.aiTasks.Wait(shutdownCtx); err != nil {
			slog.Warn("ai tasks did not finish before shutdown", "err", err)
		}
	}
	// Let SQLite refresh its planner statistics while nothing is writing;
	// cheap, and the only ANALYZE this database ever gets.
	if _, err := a.conn.ExecContext(shutdownCtx, "PRAGMA optimize"); err != nil {
		slog.Debug("pragma optimize", "err", err)
	}
}
