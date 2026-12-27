package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"time"

	"github.com/w4jnl/trading-journal/internal/ai"
	"github.com/w4jnl/trading-journal/internal/auth"
	"github.com/w4jnl/trading-journal/internal/backup"
	"github.com/w4jnl/trading-journal/internal/config"
	"github.com/w4jnl/trading-journal/internal/db"
	"github.com/w4jnl/trading-journal/internal/excursion"
	"github.com/w4jnl/trading-journal/internal/gex"
	"github.com/w4jnl/trading-journal/internal/guardrail"
	"github.com/w4jnl/trading-journal/internal/handlers"
	"github.com/w4jnl/trading-journal/internal/ibkr"
	"github.com/w4jnl/trading-journal/internal/importer"
	"github.com/w4jnl/trading-journal/internal/livedata"
	"github.com/w4jnl/trading-journal/internal/marketdata"
	"github.com/w4jnl/trading-journal/internal/models"
	"github.com/w4jnl/trading-journal/internal/oauth"
	"github.com/w4jnl/trading-journal/internal/push"
	"github.com/w4jnl/trading-journal/internal/push/apns"
	"github.com/w4jnl/trading-journal/internal/secretbox"
	"github.com/w4jnl/trading-journal/internal/topstepx"
	"github.com/w4jnl/trading-journal/web"
)

// app is the running server: every service, built once by newApp in the
// order they depend on each other. A feature the config leaves off is nil,
// and its users treat nil as off.
type app struct {
	cfg        config.Config
	tz         *time.Location
	backupOpts backup.Options
	backupLast backup.Outcome

	conn     *sql.DB // the single writer connection
	rconn    *sql.DB // the read-only pool
	queries  *models.Queries
	rqueries *models.Queries

	live       *livedata.Notifier
	market     *marketdata.CachingSource
	prefetch   *marketdata.Prefetcher
	excursions *excursion.Service

	aiClient  ai.Client
	aiSecrets *secretbox.Box
	aiJobs    *ai.JobManager
	aiReviews *ai.Reviews
	aiTasks   *ai.Tasks
	gex       *gex.Client

	csrf            *auth.CSRF
	actAs           *auth.ActAs
	sessions        *auth.SessionStore
	authn           auth.Authenticator
	authMode        string
	bootstrapUserID int64
	oauth           *oauth.Server

	importer *importer.ImportService
	topstepx *topstepx.SyncService
	ibkr     *ibkr.SyncService
	guard    *guardrail.Service
	push     *push.Service

	h *handlers.Handlers
}

// newApp opens the database (migrating it) and builds the services. ctx is
// the app's life: background work derives from it. On an error the caller
// still closes what was opened.
func newApp(ctx context.Context, cfg config.Config, cfgPath, devUser string) (*app, error) {
	tz, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		return nil, fmt.Errorf("load timezone %q: %w", cfg.Timezone, err)
	}
	a := &app{cfg: cfg, tz: tz, live: livedata.NewNotifier()}
	for _, step := range []func() error{
		func() error { return a.openDatabase(cfgPath) },
		a.buildMarketData,
		func() error { return a.buildAI(ctx) },
		a.buildGEX,
		func() error { return a.buildAuth(devUser) },
		a.buildImport,
		a.buildTopstepx,
		a.buildIBKR,
		a.buildGuardrail,
		a.buildPush,
		a.buildHandlers,
	} {
		if err := step(); err != nil {
			a.close()
			return nil, err
		}
	}
	return a, nil
}

func (a *app) close() {
	for _, c := range []*sql.DB{a.rconn, a.conn} {
		if c != nil {
			_ = c.Close() // the process is ending; nothing left to do about it
		}
	}
}

// openDatabase opens both pools and brings the schema up to date, with a snapshot
// first when a migration is pending.
func (a *app) openDatabase(cfgPath string) error {
	conn, err := db.Open(a.cfg.Database.Path)
	if err != nil {
		return fmt.Errorf("open db: %w", err)
	}
	a.conn = conn
	a.backupOpts = backup.Options{
		Dir:         a.cfg.Backup.Dir,
		Hour:        a.cfg.Backup.Hour,
		Loc:         a.tz,
		DBPath:      a.cfg.Database.Path,
		ConfigPath:  cfgPath,
		ImportsRoot: a.cfg.Imports.Root,
		DB:          a.conn,
		Report:      a.backupLast.Record,
	}
	// A schema change is the one moment a rollback needs the exact prior
	// state, and the daily archive may already be hours old (or taken after
	// the migration, on a restart). Snapshot first when anything is pending.
	pending, err := db.PendingMigrations(a.conn)
	if err != nil {
		return fmt.Errorf("check migrations: %w", err)
	}
	if len(pending) > 0 && a.cfg.Backup.Enabled {
		preCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		if err := backup.RunPreMigration(preCtx, a.backupOpts, pending[len(pending)-1]); err != nil {
			slog.Error("pre-migration backup failed; continuing with the migration", "err", err)
		} else {
			slog.Info("pre-migration backup written", "pending", len(pending), "through", pending[len(pending)-1])
		}
		cancel()
	}
	if err := db.RunMigrations(a.conn, db.MigrationVars{BootstrapUsername: a.cfg.Auth.BootstrapUser}); err != nil {
		return fmt.Errorf("run migrations: %w", err)
	}
	a.queries = models.New(a.conn)
	// Second pool, read-only, for page renders and API reads: WAL lets them
	// run alongside the writer instead of queueing behind imports and syncs.
	if a.rconn, err = db.OpenReader(a.cfg.Database.Path); err != nil {
		return fmt.Errorf("open reader: %w", err)
	}
	a.rqueries = models.New(a.rconn)
	return nil
}

// buildMarketData builds the bar cache behind the charts, its warm-on-import worker
// and the MAE/MFE reader. Disabled: no charts; prefetch off: charts load on
// demand.
func (a *app) buildMarketData() error {
	if a.cfg.MarketData.Enabled == nil || *a.cfg.MarketData.Enabled {
		timeout := time.Duration(a.cfg.MarketData.HTTPTimeoutSec) * time.Second
		if timeout <= 0 {
			timeout = 10 * time.Second
		}
		a.market = &marketdata.CachingSource{
			DB:          a.conn,
			Source:      &marketdata.Yahoo{BaseURL: a.cfg.MarketData.YahooBaseURL, Client: &http.Client{Timeout: timeout}},
			Loc:         a.tz,
			IntradayTTL: time.Duration(a.cfg.MarketData.IntradayRefreshMin) * time.Minute,
		}
		if a.cfg.MarketData.Prefetch == nil || *a.cfg.MarketData.Prefetch {
			a.prefetch = marketdata.NewPrefetcher(a.market, a.conn, a.tz)
		}
	}
	// MAE/MFE off the bar cache: filled after each prefetch pass, on sheet
	// view, and once over the whole cache at boot (nothing fetches).
	if a.market != nil {
		a.excursions = &excursion.Service{DB: a.conn, Q: a.queries, Bars: a.market, Changed: a.live.Bump}
		if a.prefetch != nil {
			a.prefetch.AfterAccount = func(ctx context.Context, accountID int64) {
				if _, err := a.excursions.FillAccount(ctx, accountID); err != nil && ctx.Err() == nil {
					slog.Warn("excursion fill after prefetch", "account_id", accountID, "err", err)
				}
			}
		}
	}
	return nil
}

// buildAI sets up the server-wide model and the users' own keys. The runners
// exist when either is possible; every AI route and button gates on them.
func (a *app) buildAI(ctx context.Context) error {
	if a.cfg.AI.Enabled {
		c, err := ai.New(ai.Options{
			Provider:    a.cfg.AI.Provider,
			BaseURL:     a.cfg.AI.BaseURL,
			Model:       a.cfg.AI.Model,
			APIKey:      a.cfg.AI.APIKey,
			Timeout:     time.Duration(a.cfg.AI.TimeoutSec) * time.Second,
			MaxTokens:   a.cfg.AI.MaxTokens,
			Temperature: a.cfg.AI.Temperature,
			Headers:     a.cfg.AI.Headers,
			Effort:      a.cfg.AI.Effort,
		})
		if err != nil {
			return fmt.Errorf("ai: %w", err)
		}
		a.aiClient = c
		slog.Info("AI analysis enabled", "provider", a.cfg.AI.Provider, "base_url", a.cfg.AI.BaseURL, "model", a.cfg.AI.Model, "effort", a.cfg.AI.Effort)
	}
	if a.cfg.AIUserKeys() {
		keyBytes, _ := a.cfg.SecretsKeyBytes()
		box, err := secretbox.New(keyBytes)
		if err != nil {
			return fmt.Errorf("ai secret box: %w", err) // key length pre-validated; unexpected
		}
		a.aiSecrets = box
		slog.Info("AI: users may bring their own provider key (Settings > AI)")
	}
	if a.aiClient != nil || a.aiSecrets != nil {
		a.aiJobs = ai.NewJobManager(ctx)
		a.aiReviews = ai.NewReviews(ctx, 2)
		a.aiTasks = ai.NewTasks(ctx, 1)
	}
	if a.aiReviews != nil {
		// A review starting or ending redraws the open lists (row spinners).
		a.aiReviews.OnChange = a.live.Bump
		a.aiTasks.OnChange = a.live.Bump
	}
	return nil
}

// buildGEX connects gex-engine, whose readings annotate reviews and draw the
// Gamma pages.
func (a *app) buildGEX() error {
	if a.cfg.GEX.Enabled {
		c, err := gex.New(gex.Options{
			BaseURL: a.cfg.GEX.BaseURL,
			APIKey:  a.cfg.GEX.APIKey,
			Timeout: time.Duration(a.cfg.GEX.TimeoutSec) * time.Second,
		})
		if err != nil {
			return fmt.Errorf("gex: %w", err)
		}
		a.gex = c
		slog.Info("GEX annotations enabled", "base_url", a.cfg.GEX.BaseURL)
	}
	return nil
}

// buildAuth builds sign-in: sessions, CSRF, act-as, the configured mode (or -dev)
// and the OAuth server for /mcp.
func (a *app) buildAuth(devUser string) error {
	// Session secret: HMAC key for CSRF tokens. Auto-generate (and warn)
	// when empty so the app still boots on a fresh deploy; production should
	// set this in config so tokens survive a restart.
	sessionSecret := a.cfg.Auth.SessionSecret
	if sessionSecret == "" {
		buf := make([]byte, 32)
		_, _ = rand.Read(buf)
		sessionSecret = "base64:" + base64.StdEncoding.EncodeToString(buf)
		slog.Warn("auth.session_secret not set; generated an ephemeral key — sessions will not survive restarts")
	}
	csrfSecret, err := auth.SecretFromString(sessionSecret)
	if err != nil {
		return fmt.Errorf("session secret: %w", err)
	}
	a.csrf = auth.NewCSRF(csrfSecret)
	a.csrf.ExternalURL = a.cfg.Server.ExternalURL
	a.actAs = &auth.ActAs{
		Queries: a.queries,
		Secret:  csrfSecret,
		Secure:  a.cfg.Auth.CookieSecure == nil || *a.cfg.Auth.CookieSecure,
	}

	ttlHours := a.cfg.Auth.SessionTTLHours
	if ttlHours <= 0 {
		ttlHours = 168 // 7 days
	}
	cookieSecure := true
	if a.cfg.Auth.CookieSecure != nil {
		cookieSecure = *a.cfg.Auth.CookieSecure
	}
	a.sessions = &auth.SessionStore{
		DB:      a.conn,
		Queries: a.queries,
		TTL:     time.Duration(ttlHours) * time.Hour,
		Secure:  cookieSecure,
	}
	if !cookieSecure {
		slog.Warn("auth.cookie_secure = false; session cookie will be sent over plain HTTP (only safe on a trusted private network)")
	}

	// Authenticator selection. The -dev flag short-circuits config.Auth.Mode: it
	// authenticates EVERY request as the given user (auth.Stub), so you can run
	// locally without a proxy or a login/password. It bypasses all authentication,
	// so it must never front a real deployment - hence the loud warning and the
	// "DEV ONLY" flag help.
	a.authMode = a.cfg.Auth.Mode
	if devUser != "" {
		a.authMode = "dev"
	}
	switch a.authMode {
	case "dev":
		stub, err := auth.NewStub(a.conn, devUser)
		if err != nil {
			return fmt.Errorf("dev auth: resolve user %q: %w", devUser, err)
		}
		a.authn = stub
		a.bootstrapUserID = stub.User.ID
		slog.Warn("DEV AUTH ENABLED - every request is authenticated as this user with no login; do NOT expose this instance to an untrusted network",
			"user", stub.User.Username, "admin", stub.User.IsAdmin)
	case "", "local":
		la := &auth.LocalAuth{
			DB:       a.conn,
			Queries:  a.queries,
			Sessions: a.sessions,
		}
		a.authn = la
		// Importer / watcher need a user id to own auto-created accounts.
		// In local mode we attribute filesystem-watcher imports to the
		// bootstrap user; UI uploads will get the request-context user
		// once that path is threaded (phase 4).
		stub, err := auth.NewStub(a.conn, a.cfg.Auth.BootstrapUser)
		if err != nil {
			return fmt.Errorf("resolve bootstrap user: %w", err)
		}
		a.bootstrapUserID = stub.User.ID
	case "proxy":
		pa, err := auth.NewProxyAuth(a.conn, a.queries, auth.ProxyAuthOptions{
			UserHeader:        a.cfg.Auth.Proxy.UserHeader,
			EmailHeader:       a.cfg.Auth.Proxy.EmailHeader,
			DisplayNameHeader: a.cfg.Auth.Proxy.DisplayNameHeader,
			GroupsHeader:      a.cfg.Auth.Proxy.GroupsHeader,
			AdminGroup:        a.cfg.Auth.Proxy.AdminGroup,
			TrustedProxies:    a.cfg.Auth.Proxy.TrustedProxies,
			Secret:            a.cfg.Auth.Proxy.Secret,
			SecretHeader:      a.cfg.Auth.Proxy.SecretHeader,
			AutoProvision:     a.cfg.Auth.Proxy.AutoProvision,
			LogoutURL:         a.cfg.Auth.Proxy.LogoutURL,
		})
		if err != nil {
			return fmt.Errorf("proxy auth: %w", err)
		}
		a.authn = pa
		// Bootstrap user remains the importer's default attribution for
		// watcher drops in the flat inbox/ root; per-user subdirs override
		// it as in local mode.
		stub, err := auth.NewStub(a.conn, a.cfg.Auth.BootstrapUser)
		if err != nil {
			return fmt.Errorf("resolve bootstrap user: %w", err)
		}
		a.bootstrapUserID = stub.User.ID
		slog.Info("proxy auth ready", "trusted", pa.DescribeTrustedProxies(),
			"requires_secret", pa.RequiresSecret(), "auto_provision", a.cfg.Auth.Proxy.AutoProvision)
	default:
		return fmt.Errorf("unknown auth.mode %q", a.cfg.Auth.Mode)
	}
	if (a.cfg.MCP.Enabled == nil || *a.cfg.MCP.Enabled) && a.cfg.MCP.OAuthEnabled() {
		a.oauth = &oauth.Server{Queries: a.queries, Cfg: oauthConfig(a.cfg.MCP.OAuth)}
	}
	return nil
}

// buildImport builds the one path every fill takes into the database.
func (a *app) buildImport() error {
	a.importer = &importer.ImportService{
		DB:           a.conn,
		Queries:      a.queries,
		ProcessedDir: filepath.Join(a.cfg.Imports.Root, "processed"),
		FailedDir:    filepath.Join(a.cfg.Imports.Root, "failed"),
		Timezone:     a.tz,
		UserID:       a.bootstrapUserID,
		Versions:     a.live,
	}
	// Assign the concrete prefetcher only when non-nil, so the interface field
	// doesn't end up holding a typed-nil (which would read as != nil).
	if a.prefetch != nil {
		a.importer.Prefetch = a.prefetch
	}
	return nil
}

// buildTopstepx starts from an encryption key (credentials are stored under it);
// without one the settings card shows how to set it.
func (a *app) buildTopstepx() error {
	if keyBytes, ok := a.cfg.TopstepXKeyBytes(); ok &&
		(a.cfg.TopstepX.Enabled == nil || *a.cfg.TopstepX.Enabled) {
		box, err := topstepx.NewSecretBox(keyBytes)
		if err != nil {
			return fmt.Errorf("topstepx secret box: %w", err) // key length pre-validated; unexpected
		}
		client := &topstepx.Client{
			BaseURL: a.cfg.TopstepX.BaseURL,
			HTTP:    &http.Client{Timeout: time.Duration(a.cfg.TopstepX.HTTPTimeoutSec) * time.Second},
		}
		rthStart, rthEnd, _ := a.cfg.TopstepX.RTHWindowHM() // validated when rth_sync_min > 0
		a.topstepx = topstepx.NewSyncService(a.queries, a.importer, client, box, topstepx.SyncOptions{
			Throttle:     time.Duration(a.cfg.TopstepX.SyncThrottleMin) * time.Minute,
			APIThrottle:  time.Duration(a.cfg.TopstepX.APISyncThrottleSec) * time.Second,
			SessionEvery: time.Duration(a.cfg.TopstepX.SessionSyncMin) * time.Minute,
			RTHEvery:     time.Duration(a.cfg.TopstepX.RTHSyncMin) * time.Minute,
			RTHStartMin:  rthStart,
			RTHEndMin:    rthEnd,
		}, slog.Default())
		if a.market != nil {
			// The exchange feed behind the shared bar cache: the exact
			// contract for the recent days of the traded roots, and the
			// one-second bars around short trades.
			a.market.Exchange = &topstepx.BarFeed{Sync: a.topstepx, DB: a.conn}
		}
		slog.Info("topstepx api sync enabled",
			"base_url", a.cfg.TopstepX.BaseURL, "throttle_min", a.cfg.TopstepX.SyncThrottleMin,
			"api_sync_throttle_sec", a.cfg.TopstepX.APISyncThrottleSec,
			"session_sync_min", a.cfg.TopstepX.SessionSyncMin, "rth_sync_min", a.cfg.TopstepX.RTHSyncMin,
			"rth_window", a.cfg.TopstepX.RTHWindow)
	}
	return nil
}

// buildIBKR gates the feature and sets the cadences; the gateways are per-user
// rows managed in Settings.
func (a *app) buildIBKR() error {
	if a.cfg.IBKR.Enabled == nil || *a.cfg.IBKR.Enabled {
		ibkrRTHStart, ibkrRTHEnd, _ := a.cfg.IBKR.RTHWindowHM() // validated when rth_sync_min > 0
		a.ibkr = ibkr.NewSyncService(a.queries, a.importer, ibkr.SyncOptions{
			Throttle:     time.Duration(a.cfg.IBKR.SyncThrottleMin) * time.Minute,
			APIThrottle:  time.Duration(a.cfg.IBKR.APISyncThrottleSec) * time.Second,
			SessionEvery: time.Duration(a.cfg.IBKR.SessionSyncMin) * time.Minute,
			RTHEvery:     time.Duration(a.cfg.IBKR.RTHSyncMin) * time.Minute,
			RTHStartMin:  ibkrRTHStart,
			RTHEndMin:    ibkrRTHEnd,
			TickleEvery:  time.Duration(a.cfg.IBKR.TickleSec) * time.Second,
		}, slog.Default())
		slog.Info("ibkr live sync enabled",
			"session_sync_min", a.cfg.IBKR.SessionSyncMin, "rth_sync_min", a.cfg.IBKR.RTHSyncMin,
			"api_sync_throttle_sec", a.cfg.IBKR.APISyncThrottleSec,
			"rth_window", a.cfg.IBKR.RTHWindow, "tickle_sec", a.cfg.IBKR.TickleSec)
	}
	return nil
}

// buildGuardrail builds the intraday guardrail: it re-reads the day of each user who
// turned it on as their fills arrive and records nudges the pages pick up.
func (a *app) buildGuardrail() error {
	a.guard = &guardrail.Service{DB: a.conn, RDB: a.rconn, Live: a.live, TZ: a.tz}
	if a.market != nil {
		// A chart's mark from the levels feed when a chart is posting, else
		// the newest cached bar; never a fetch: the warm-up keeps it fresh.
		chicago, _ := time.LoadLocation("America/Chicago")
		a.guard.LastClose = func(ctx context.Context, root string) (float64, time.Time, bool) {
			price, at, ok := handlers.FeedMark(ctx, models.New(a.rconn), root, time.Now(), chicago)
			if sym, mapped := marketdata.YahooSymbol(root); mapped {
				if b, cached := a.market.CachedLatest(ctx, sym); cached && (!ok || time.Unix(b.Time, 0).After(at)) {
					price, at, ok = b.Close, time.Unix(b.Time, 0), true
				}
			}
			return price, at, ok
		}
	}
	return nil
}

// buildPush pushes to the phone app when an APNs key is configured.
func (a *app) buildPush() error {
	if keyPEM, ok, err := a.cfg.APNS.KeyBytes(); err != nil {
		return err
	} else if ok {
		client, err := apns.New(apns.Config{Key: keyPEM, KeyID: a.cfg.APNS.KeyID, TeamID: a.cfg.APNS.TeamID, Topic: a.cfg.APNS.Topic})
		if err != nil {
			return err
		}
		a.push = &push.Service{DB: a.conn, Q: a.queries, APNs: client, Log: slog.Default(), Live: a.live, TZ: a.tz}
		a.guard.OnNudges = a.push.NudgeCreated
		slog.Info("push enabled", "topic", a.cfg.APNS.Topic, "key_id", a.cfg.APNS.KeyID)
	} else {
		// Phones still register (and keep their settings) so push starts
		// the moment a key is configured.
		a.push = &push.Service{DB: a.conn, Q: a.queries, Log: slog.Default()}
	}
	return nil
}

// buildHandlers hands the services to the web layer.
func (a *app) buildHandlers() error {
	a.h = &handlers.Handlers{
		LiveData:         a.live,
		Guardrail:        a.guard,
		Templates:        web.TemplatesFS,
		DB:               a.conn,
		ImportSvc:        a.importer,
		Queries:          a.queries,
		RDB:              a.rconn,
		RQ:               a.rqueries,
		UploadsDir:       filepath.Join(a.cfg.Imports.Root, "uploads"),                    // same-filesystem staging for UI uploads
		AttachmentsDir:   filepath.Join(filepath.Dir(a.cfg.Database.Path), "attachments"), // next to the database: one backup of data/ has both
		ExternalURL:      a.cfg.Server.ExternalURL,
		OIDashboardsDir:  a.cfg.OIDashboards.Root,
		Timezone:         a.tz,
		Version:          appVersion(),
		CSRF:             a.csrf,
		IbkrGatewayHosts: a.cfg.IBKR.AllowedGatewayHosts,
		ActAs:            a.actAs,
		MarketData:       a.market,
		Prefetch:         a.prefetch,
		Excursions:       a.excursions,
		MCPInstanceLabel: a.cfg.MCP.InstanceLabel,
		OAuth:            a.oauth,
		AI:               a.aiClient,
		AIJobs:           a.aiJobs,
		AIReviews:        a.aiReviews,
		AITasks:          a.aiTasks,
		AISecrets:        a.aiSecrets,
		AIModel:          a.cfg.AI.Model,
		AIEffort:         a.cfg.AI.Effort,
		GEX:              a.gex,
		TopstepxSync:     a.topstepx,
		IbkrSync:         a.ibkr,
		PairLimiter:      auth.NewAttemptLimiter(),
		Push:             a.push,
		InboxDir:         filepath.Join(a.cfg.Imports.Root, "inbox"),
		Backup:           handlers.BackupState{Enabled: a.cfg.Backup.Enabled, Dir: a.cfg.Backup.Dir, Last: a.backupLast.Last},
	}

	// LocalAuth's login template uses the existing renderPage pipeline so
	// base.html / nav / theme machinery is reused. The login page itself
	// also needs CSRF + CurrentUser=nil treatment; renderPage handles both.
	if la, ok := a.authn.(*auth.LocalAuth); ok {
		la.LoginTemplate = func(w http.ResponseWriter, r *http.Request, data map[string]any) {
			a.h.RenderLogin(w, r, data)
		}
	}
	return nil
}
