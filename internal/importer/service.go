package importer

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/w4jnl/trading-journal/internal/copyset"
	"github.com/w4jnl/trading-journal/internal/models"
	"github.com/w4jnl/trading-journal/internal/positions"
)

// ImportService ingests CSV exports into the database.
//
// One ImportFile call:
//  1. Reads the file fully into memory.
//  2. Detects format from the header row.
//  3. Parses to []Fill.
//  4. In a single transaction: upserts the necessary accounts and instrument
//     stubs, inserts executions with INSERT-OR-IGNORE.
//  5. Writes a sync_log row.
//  6. Moves the source file out of inbox/: success → ProcessedDir, failure →
//     FailedDir (with a .error.txt sidecar). The move always happens so files
//     never silently vanish.
type ImportService struct {
	DB           *sql.DB
	Queries      *models.Queries
	ProcessedDir string
	FailedDir    string
	Timezone     *time.Location // used by the position builder for daily_stats date bucketing
	Logger       *slog.Logger

	// UserID owns any account auto-created during import and is recorded
	// on sync_log rows. Phase 1b: all imports are attributed to a single
	// user (the stub authenticator's bootstrap user). Phase 1c will thread
	// per-request / per-inbox-subdir ownership through Import* methods.
	UserID int64

	// MWStrictAddresses refuses a fill mail sent to one user's fill address
	// for an account another user owns (mw_email.strict_addresses). Off, the
	// owner keeps the fill and the mismatch is noted in mismatches.
	MWStrictAddresses bool
	mismatchMu        sync.Mutex
	mismatches        map[string]*EmailAddressMismatch

	// Prefetch warms the market-data bar cache for accounts touched by an
	// import, so trade-replay charts render instantly on first view. Nil
	// disables prefetch (charts then fall back to their on-view load button).
	Prefetch BarPrefetcher

	// Versions receives a post-commit "this user's data changed" signal for
	// every ingest path, powering the pages' live refresh. Nil disables the
	// signal (pages then only refresh manually).
	Versions DataVersionBumper
}

// BarPrefetcher warms the historical-bar cache for an account's recent trades
// after an import. Implemented by internal/marketdata.Prefetcher; defined here
// (rather than imported) so the importer takes no dependency on marketdata.
type BarPrefetcher interface {
	EnqueueAccount(ctx context.Context, accountID int64)
}

// DataVersionBumper records that a user's trading data changed, AFTER the
// change committed. Implemented by internal/livedata.Notifier; defined here
// so the importer takes no dependency on the web layer's notifier package.
type DataVersionBumper interface {
	Bump(userID int64)
}

// bumpVersion publishes a post-commit change signal; a no-op when no
// notifier is wired. Must only be called after the mutating transaction has
// committed - a bump for a rolled-back tx would trigger a phantom refresh.
func (s *ImportService) bumpVersion(userID int64) {
	if s.Versions != nil {
		s.Versions.Bump(userID)
	}
}

// enqueuePrefetch fires a best-effort, non-blocking prefetch for each distinct
// account. A no-op when no prefetcher is wired.
func (s *ImportService) enqueuePrefetch(ctx context.Context, accountIDs ...int64) {
	if s.Prefetch == nil {
		return
	}
	seen := make(map[int64]bool, len(accountIDs))
	for _, id := range accountIDs {
		if id == 0 || seen[id] {
			continue
		}
		seen[id] = true
		s.Prefetch.EnqueueAccount(ctx, id)
	}
}

// Outcome summarizes what an ImportFile call did.
type Outcome struct {
	SourcePath         string // original path that was passed in (no longer exists after move)
	Format             Format // detected format; FormatUnknown means dispatch failed
	FillsParsed        int    // rows successfully parsed (for TopstepX, only Filled rows)
	FillsFiltered      int    // CSV rows skipped because the account is live-synced (cutover filter)
	ExecsInserted      int    // affected-row count from INSERT
	Superseded         int    // provisional mw_email rows replaced by authoritative rows in this import
	AccountsCreated    int    // new accounts auto-created during this import
	InstrumentsStubbed int    // unknown symbol roots auto-created with needs_setup=1
	TradesCreated      int    // closed trades materialized by the position builder
	SyncLogID          int64  // id of the sync_log row written
	DestinationPath    string // post-move location of the file
	RowsSkipped        int    // rows the parser left out on purpose (see SkipReason)
	SkipReason         string // why those rows were left out, for people
	ErrorMessage       string // empty on success
}

// userScopeKey threads the per-import user identity through the importer's
// internal helpers (move-to-processed/failed need the username for the
// per-user subdir, the ingest path needs the user id to attribute auto-
// created accounts). Set by ImportFileForUser, read by helpers; falls back
// to s.effectiveUserID(ctx) when absent so callers that haven't been multiuser-converted
// keep working.
type userScopeKey struct{}

type userScope struct {
	UserID   int64
	Username string
}

func withUserScope(ctx context.Context, uid int64, name string) context.Context {
	return context.WithValue(ctx, userScopeKey{}, userScope{UserID: uid, Username: name})
}

func (s *ImportService) effectiveUserID(ctx context.Context) int64 {
	if sc, ok := ctx.Value(userScopeKey{}).(userScope); ok && sc.UserID != 0 {
		return sc.UserID
	}
	return s.UserID
}

func (s *ImportService) effectiveUsername(ctx context.Context) string {
	if sc, ok := ctx.Value(userScopeKey{}).(userScope); ok {
		return sc.Username
	}
	return ""
}

// ImportFile reads, parses, ingests, and relocates a single CSV file.
// Account discovery for trade-shaped formats happens from the filename.
// Falls back to s.effectiveUserID(ctx) for any auto-created accounts; for per-user
// inbox routing see ImportFileForUser.
func (s *ImportService) ImportFile(ctx context.Context, path string) (Outcome, error) {
	return s.importFile(ctx, path, 0)
}

// ImportFileForUser is the per-user-subdir variant. The watcher calls it
// with the user resolved from the inbox subdir name; UI uploads call it
// with the request's authenticated user. username is purely for naming
// the processed/<username>/ and failed/<username>/ move destinations -
// the actual ownership of auto-created accounts comes from userID.
func (s *ImportService) ImportFileForUser(ctx context.Context, path string, userID int64, username string) (Outcome, error) {
	return s.importFile(withUserScope(ctx, userID, username), path, 0)
}

// ImportFileToAccount is the explicit-account variant used by the /import
// UI's account picker — caller supplies the target account_id, bypassing
// filename-based resolution. Used only for trade-shaped formats; for
// fill-shaped formats (MotiveWave, TopstepX orders) the account ID is
// embedded per-row and this parameter is ignored.
func (s *ImportService) ImportFileToAccount(ctx context.Context, path string, accountID int64) (Outcome, error) {
	return s.importFile(ctx, path, accountID)
}

// ImportFileToAccountForUser is ImportFileToAccount + per-user move dirs.
func (s *ImportService) ImportFileToAccountForUser(ctx context.Context, path string, accountID, userID int64, username string) (Outcome, error) {
	return s.importFile(withUserScope(ctx, userID, username), path, accountID)
}

// ImportAPIFills ingests fills fetched from a live broker API for one user.
// It reuses the entire CSV ingest pipeline (same tx, account auto-creation,
// claim guard, instrument stubbing, FIFO rebuild, prefetch warm-up) under
// the given format, so API-sourced executions converge on the same
// (user_id, import_source, account_ref) account rows and the same
// (account_id, broker_exec_id) dedup space as that format's CSV path
// (TopstepX sync passes FormatTopstepX; IBKR gateway sync passes
// FormatMotiveWave, whose CSVs carry the IBKR accounts). Unlike the file
// entry points it writes no sync_log row and moves no files - the calling
// sync service owns per-account logging, and it is exempt from the
// live-sync cutover filter (the caller pre-filters).
func (s *ImportService) ImportAPIFills(ctx context.Context, userID int64, username string, fills []Fill, format Format) (Outcome, error) {
	ctx = withUserScope(ctx, userID, username)
	out := Outcome{Format: format, FillsParsed: len(fills)}
	if err := s.ingest(ctx, fills, format, &out, true); err != nil {
		out.ErrorMessage = err.Error()
		return out, err
	}
	return out, nil
}

// importFile is the shared body. forceAccountID=0 means "use the filename-
// based resolver"; >0 means "ingest into this exact account".
func (s *ImportService) importFile(ctx context.Context, path string, forceAccountID int64) (Outcome, error) {
	out := Outcome{SourcePath: path}

	content, err := os.ReadFile(path)
	if err != nil {
		return out, fmt.Errorf("read %s: %w", path, err)
	}

	out.Format = DetectFormat(content)
	if out.Format == FormatUnknown {
		out.ErrorMessage = "unrecognized CSV header (neither MotiveWave nor TopstepX orders/trades)"
		return s.finalizeFailure(ctx, path, out)
	}

	// Branch by shape: fill-based formats go through FIFO; trade-based formats
	// write trades directly because the source already aggregated them.
	switch out.Format {
	case FormatMotiveWave, FormatTopstepX:
		fills, report, err := dispatchParse(out.Format, bytes.NewReader(content))
		if err != nil {
			out.ErrorMessage = fmt.Sprintf("parse: %v", err)
			return s.finalizeFailure(ctx, path, out)
		}
		out.FillsParsed = len(fills)
		out.RowsSkipped, out.SkipReason = report.RowsSkipped, report.SkipReason
		if err := s.ingest(ctx, fills, out.Format, &out, false); err != nil {
			out.ErrorMessage = fmt.Sprintf("ingest: %v", err)
			return s.finalizeFailure(ctx, path, out)
		}
	case FormatTopstepXTrades:
		records, err := ParseTopstepXTrades(bytes.NewReader(content))
		if err != nil {
			out.ErrorMessage = fmt.Sprintf("parse: %v", err)
			return s.finalizeFailure(ctx, path, out)
		}
		out.FillsParsed = len(records)
		if err := s.ingestTrades(ctx, records, path, &out, forceAccountID); err != nil {
			out.ErrorMessage = fmt.Sprintf("ingest: %v", err)
			return s.finalizeFailure(ctx, path, out)
		}
	}

	return s.finalizeSuccess(ctx, path, out)
}

func dispatchParse(format Format, r io.Reader) ([]Fill, ParseReport, error) {
	switch format {
	case FormatMotiveWave:
		return ParseMotiveWaveReport(r)
	case FormatTopstepX:
		fills, err := ParseTopstepX(r)
		return fills, ParseReport{}, err
	default:
		return nil, ParseReport{}, fmt.Errorf("no parser for format %q", format)
	}
}

// ensureClaimCompatible aborts the import if the destination account has
// already been claimed by the other TopStep CSV format. The two TopStep
// CSVs (orders + trades) share import_source = "topstepx_csv" and are
// dedup'd by separate id namespaces, so mixing them on one account would
// double-count. The lock keys off accounts.commission_source ('inline' =
// trades-CSV has run) and the existence of FIFO trades (broker_trade_id
// IS NULL = orders-CSV has run); see GetAccountImportClaim. The guard
// only applies to the TopStep orders/trades pair - MotiveWave accounts
// live in their own (import_source, account_ref) namespace and have no
// equivalent collision risk, so MotiveWave imports skip the check.
func ensureClaimCompatible(ctx context.Context, q *models.Queries, userID, accountID int64, accountName string, incoming Format) error {
	claim, err := q.GetAccountImportClaim(ctx, models.GetAccountImportClaimParams{
		ID:     accountID,
		UserID: userID,
	})
	if err != nil {
		return fmt.Errorf("read import claim: %w", err)
	}
	switch {
	case incoming == FormatTopstepXTrades && claim == "orders":
		return fmt.Errorf("account %q is already orders-imported; delete it from /accounts and re-import to switch to trades-CSV", accountName)
	case incoming == FormatTopstepX && claim == "trades":
		return fmt.Errorf("account %q is already trades-imported; delete it from /accounts and re-import to switch to orders-CSV", accountName)
	}
	return nil
}

// DetectFormat inspects the first line to identify the CSV source. A leading
// UTF-8 BOM is tolerated (TopstepX exports include one).
//
// TopstepX ships two distinct shapes — the legacy orders export and the
// newer per-trade export. We tell them apart by the second header column:
//
//	Id,AccountName,…  → orders export
//	Id,ContractName,… → trades export
func DetectFormat(content []byte) Format {
	content = stripBOMBytes(content)
	end := bytes.IndexByte(content, '\n')
	if end < 0 {
		end = len(content)
	}
	header := strings.TrimSpace(string(content[:end]))
	if header == "" {
		return FormatUnknown
	}
	cols := strings.Split(header, ",")
	first := strings.TrimSpace(cols[0])
	second := ""
	if len(cols) > 1 {
		second = strings.TrimSpace(cols[1])
	}
	switch first {
	case "Account":
		return FormatMotiveWave
	case "Id":
		switch second {
		case "AccountName":
			return FormatTopstepX
		case "ContractName":
			return FormatTopstepXTrades
		}
	}
	return FormatUnknown
}

// ingest runs all DB writes for one import inside a single transaction.
// After inserting executions, it invokes the position builder to rebuild
// trades and daily_stats for any (account, symbol) pair that got new fills.
// ingest writes fills into executions (one tx) and rebuilds affected FIFO
// keys. apiSource distinguishes live-API ingests (which pre-filter against
// the live-sync cutover themselves) from CSV files (which get the cutover
// filter applied here).
func (s *ImportService) ingest(ctx context.Context, fills []Fill, format Format, out *Outcome, apiSource bool) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	q := s.Queries.WithTx(tx)
	method := importMethod(format, apiSource)

	accounts := map[string]int64{}
	inlineAccounts := map[int64]bool{} // commission_source = 'inline' -> skip FIFO rebuild
	cutovers := map[int64]*time.Time{} // accounts.live_sync_since -> CSV rows at/after it are API-owned
	instruments := map[string]bool{}
	rebuildKeys := map[positions.Key]bool{}
	firstFill := map[string]time.Time{} // ref -> earliest exec time in this file, for a new account's opening balance
	for _, f := range fills {
		if t, ok := firstFill[f.AccountRef]; !ok || f.ExecTime.Before(t) {
			firstFill[f.AccountRef] = f.ExecTime
		}
	}

	for _, f := range fills {
		if _, seen := instruments[f.SymbolRoot]; !seen {
			created, err := upsertInstrumentStub(ctx, tx, q, f)
			if err != nil {
				return fmt.Errorf("instrument %s: %w", f.SymbolRoot, err)
			}
			if created {
				out.InstrumentsStubbed++
			}
			instruments[f.SymbolRoot] = true
		}

		accountID, ok := accounts[f.AccountRef]
		if !ok {
			acct, created, err := s.findOrCreateAccount(ctx, q, format, f.AccountRef, f.Source)
			if err != nil {
				return fmt.Errorf("account %s: %w", f.AccountRef, err)
			}
			if created {
				out.AccountsCreated++
				if err := SeedOpeningBalance(ctx, q, s.Timezone, acct, firstFill[f.AccountRef]); err != nil {
					return fmt.Errorf("opening balance %s: %w", f.AccountRef, err)
				}
			}
			if err := ensureClaimCompatible(ctx, q, s.effectiveUserID(ctx), acct.ID, acct.Name, format); err != nil {
				return err
			}
			accounts[f.AccountRef] = acct.ID
			// commission_source='inline' is only meaningful on TopStep
			// accounts (set by the trades-CSV path to preserve per-trade
			// commissions). On any other account it's a stale-state
			// artifact - e.g., the migration backfill flipped the account
			// after trades were reassigned in from a TopStep account. Don't
			// let that artifact suppress FIFO rebuilds for non-TopStep
			// accounts, or new fills would land with zero trades built.
			if acct.CommissionSource == "inline" && acct.ImportSource == string(FormatTopstepX) {
				inlineAccounts[acct.ID] = true
			}
			cutovers[acct.ID] = acct.LiveSyncSince
			accountID = acct.ID
			if !apiSource {
				if err := refuseUnorderedOverlap(ctx, q, acct, fills); err != nil {
					return err
				}
			}
		}

		// Live-synced accounts (IBKR gateway polling): CSV rows at/after the
		// cutover belong to the API's era and would double-count - the two
		// exec-id namespaces cannot dedup each other. API-sourced ingests skip
		// this check; the sync service applies the mirror filter (< cutover)
		// before calling ImportAPIFills.
		if !apiSource {
			if cut := cutovers[accountID]; cut != nil && !f.ExecTime.Before(*cut) {
				out.FillsFiltered++
				continue
			}
		}

		// Supersede: this fill is the authoritative record for its order, so
		// any provisional row ingested from a MW fill email for the same
		// (account, order id) goes away. Runs before the insert; the returned
		// symbols force a rebuild even when the insert itself dedups to a
		// no-op (re-import after a previous supersede-less partial run).
		if f.OrderID != "" {
			oid := f.OrderID
			symbols, err := q.DeleteProvisionalByOrderID(ctx, models.DeleteProvisionalByOrderIDParams{
				AccountID: accountID,
				OrderID:   &oid,
			})
			if err != nil {
				return fmt.Errorf("supersede order %s/%s: %w", f.AccountRef, f.OrderID, err)
			}
			out.Superseded += len(symbols)
			for _, sym := range symbols {
				rebuildKeys[positions.Key{AccountID: accountID, Symbol: sym}] = true
			}
		}

		var raw *string
		if f.RawData != "" {
			r := f.RawData
			raw = &r
		}
		n, err := q.InsertExecution(ctx, models.InsertExecutionParams{
			AccountID:    accountID,
			BrokerExecID: f.BrokerExecID,
			OrderID:      strPtrOrNil(f.OrderID),
			ImportMethod: method,
			Symbol:       f.Symbol,
			SymbolRoot:   f.SymbolRoot,
			Side:         f.Side,
			Qty:          f.Qty,
			Price:        f.Price,
			Commission:   f.Commission,
			ExecTime:     f.ExecTime,
			RawData:      raw,
		})
		if err != nil {
			return fmt.Errorf("insert execution %s/%s: %w", f.AccountRef, f.BrokerExecID, err)
		}
		out.ExecsInserted += int(n)
		if n > 0 {
			rebuildKeys[positions.Key{AccountID: accountID, Symbol: f.Symbol}] = true
		}
	}

	if len(rebuildKeys) > 0 {
		tz := s.Timezone
		if tz == nil {
			tz = time.UTC
		}
		builder := &positions.Builder{Queries: q, Timezone: tz, UserID: s.effectiveUserID(ctx)}
		keys := make([]positions.Key, 0, len(rebuildKeys))
		for k := range rebuildKeys {
			// Inline accounts (TopstepX trades CSV) are the source of truth for
			// their trades; running FIFO over the synthetic execs would replace
			// the CSV-provided commissions with rate-table values.
			if inlineAccounts[k.AccountID] {
				continue
			}
			keys = append(keys, k)
		}
		if len(keys) > 0 {
			res, err := builder.Rebuild(ctx, keys)
			if err != nil {
				return fmt.Errorf("position builder: %w", err)
			}
			out.TradesCreated = res.TradesCreated
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}

	// Warm the bar cache for every account that got new fills (best-effort).
	accountIDs := make([]int64, 0, len(rebuildKeys))
	for k := range rebuildKeys {
		accountIDs = append(accountIDs, k.AccountID)
	}
	s.enqueuePrefetch(ctx, accountIDs...)
	// Only a real change is news. The broker polls re-send their overlap
	// window every time; bumping on those no-ops would push every phone,
	// which refetches and so asks for the next poll.
	if out.ExecsInserted > 0 || out.Superseded > 0 || out.AccountsCreated > 0 || out.InstrumentsStubbed > 0 {
		s.bumpVersion(s.effectiveUserID(ctx))
	}
	return nil
}

// refuseUnorderedOverlap stops a CSV without order ids from landing on top of
// fills that already came in by e-mail. The order id is the only join between
// the two (a mail carries the order's running total, the CSV its single
// fills), so without it both would stay and every quantity would double.
func refuseUnorderedOverlap(ctx context.Context, q *models.Queries, acct models.Account, fills []Fill) error {
	type span struct{ from, to time.Time }
	spans := map[string]span{}
	for _, f := range fills {
		if f.AccountRef != acct.AccountRef || f.OrderID != "" {
			continue
		}
		sp, ok := spans[f.Symbol]
		if !ok || f.ExecTime.Before(sp.from) {
			sp.from = f.ExecTime
		}
		if !ok || f.ExecTime.After(sp.to) {
			sp.to = f.ExecTime
		}
		spans[f.Symbol] = sp
	}
	if len(spans) == 0 {
		return nil
	}
	mails, err := q.ListProvisionalExecsForAccount(ctx, acct.ID)
	if err != nil {
		return fmt.Errorf("list e-mail fills %s: %w", acct.AccountRef, err)
	}
	for _, m := range mails {
		sp, ok := spans[m.Symbol]
		if ok && !m.ExecTime.Before(sp.from.Add(-manualRowMatchWindow)) && !m.ExecTime.After(sp.to.Add(manualRowMatchWindow)) {
			return fmt.Errorf("account %q already holds %s fills from e-mail for this period, and the file has no Order ID column to match them by; export the Executions view with Order ID and import that", acct.Name, m.Symbol)
		}
	}
	return nil
}

// importMethod maps an ingest invocation to the executions.import_method
// provenance value. CSV files record their Format string directly; API syncs
// map through the format they reuse (TopstepX sync passes FormatTopstepX,
// the IBKR gateway sync passes FormatMotiveWave - see ImportAPIFills).
func importMethod(format Format, apiSource bool) string {
	if apiSource {
		switch format {
		case FormatTopstepX:
			return "topstepx_api"
		case FormatMotiveWave:
			return "ibkr_api"
		}
	}
	return string(format)
}

// ingestTrades writes pre-aggregated trade rows (TopstepX trades CSV) to
// `trades` directly, with two synthetic executions per trade for audit-trail
// continuity. The FIFO position builder is intentionally skipped — the source
// file already has the entry/exit price, gross P&L, and commission.
//
// Account resolution: TopstepX trades CSV files don't carry an account
// identifier, so we read the filename. Pattern: strip "topstep_" /
// "topstepx_" prefix and "_trades" suffix, then look up by the remainder.
// Fall back to the single existing TopStep account if there is exactly one,
// else create TOPSTEP-DEFAULT (needs_setup=1).
func (s *ImportService) ingestTrades(ctx context.Context, records []TradeRecord, srcPath string, out *Outcome, forceAccountID int64) error {
	if len(records) == 0 {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	q := s.Queries.WithTx(tx)

	var accountID int64
	if forceAccountID > 0 {
		// Explicit assignment from the UI picker — caller has validated the
		// account exists, so just use it.
		accountID = forceAccountID
	} else {
		var err error
		var created bool
		accountID, created, err = s.resolveTopstepAccount(ctx, q, srcPath)
		if err != nil {
			return fmt.Errorf("resolve account: %w", err)
		}
		if created {
			out.AccountsCreated++
		}
	}
	// Reject if the account is already orders-imported. Done before
	// SetAccountCommissionSource so a rejected import doesn't mutate state.
	acct, err := q.GetAccountByID(ctx, models.GetAccountByIDParams{
		ID:     accountID,
		UserID: s.effectiveUserID(ctx),
	})
	if err != nil {
		return fmt.Errorf("load account: %w", err)
	}
	if out.AccountsCreated > 0 && forceAccountID == 0 {
		// The account is new: give it the trader's default opening balance on
		// the day before its first trade, as the fill-level imports do.
		first := records[0].EntryTime
		for _, rec := range records[1:] {
			if rec.EntryTime.Before(first) {
				first = rec.EntryTime
			}
		}
		if err := SeedOpeningBalance(ctx, q, s.Timezone, acct, first); err != nil {
			return fmt.Errorf("opening balance: %w", err)
		}
	}
	if err := ensureClaimCompatible(ctx, q, s.effectiveUserID(ctx), accountID, acct.Name, FormatTopstepXTrades); err != nil {
		return err
	}
	// Trades CSV is the only source that carries per-trade commissions inline,
	// so the destination account must opt out of rate-based recompute. Idempotent.
	if err := q.SetAccountCommissionSource(ctx, models.SetAccountCommissionSourceParams{
		CommissionSource: "inline",
		ID:               accountID,
		UserID:           s.effectiveUserID(ctx),
	}); err != nil {
		return fmt.Errorf("mark account inline: %w", err)
	}

	instruments := map[string]bool{}
	for _, rec := range records {
		// Instrument stub upsert — only once per root.
		if _, seen := instruments[rec.SymbolRoot]; !seen {
			f := Fill{SymbolRoot: rec.SymbolRoot, Exchange: ""}
			stubCreated, err := upsertInstrumentStub(ctx, tx, q, f)
			if err != nil {
				return fmt.Errorf("instrument %s: %w", rec.SymbolRoot, err)
			}
			if stubCreated {
				out.InstrumentsStubbed++
			}
			instruments[rec.SymbolRoot] = true
		}

		// Skip if this trade is already imported.
		if _, err := q.GetTradeByBrokerID(ctx, models.GetTradeByBrokerIDParams{
			AccountID:     accountID,
			BrokerTradeID: ptrStr(rec.BrokerTradeID),
		}); err == nil {
			continue
		} else if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("dedup trade %s: %w", rec.BrokerTradeID, err)
		}

		entrySide, exitSide := sidesForDirection(rec.Direction)

		// Entry execution.
		entryExecID, err := upsertExecutionReturningID(ctx, q, models.InsertExecutionParams{
			AccountID:    accountID,
			BrokerExecID: rec.BrokerTradeID + "-entry",
			ImportMethod: string(FormatTopstepXTrades),
			Symbol:       rec.Symbol,
			SymbolRoot:   rec.SymbolRoot,
			Side:         entrySide,
			Qty:          rec.Qty,
			Price:        rec.EntryPrice,
			ExecTime:     rec.EntryTime,
			RawData:      strPtrOrNil(rec.RawData),
		})
		if err != nil {
			return fmt.Errorf("entry exec %s: %w", rec.BrokerTradeID, err)
		}

		// Exit execution.
		exitExecID, err := upsertExecutionReturningID(ctx, q, models.InsertExecutionParams{
			AccountID:    accountID,
			BrokerExecID: rec.BrokerTradeID + "-exit",
			ImportMethod: string(FormatTopstepXTrades),
			Symbol:       rec.Symbol,
			SymbolRoot:   rec.SymbolRoot,
			Side:         exitSide,
			Qty:          rec.Qty,
			Price:        rec.ExitPrice,
			ExecTime:     rec.ExitTime,
			RawData:      nil, // RawData already on the entry side
		})
		if err != nil {
			return fmt.Errorf("exit exec %s: %w", rec.BrokerTradeID, err)
		}

		// Trade row.
		exitPriceVal := rec.ExitPrice
		exitTimeVal := rec.ExitTime
		gross := rec.GrossPnL
		commission := rec.Commission
		net := rec.NetPnL
		trade, err := q.CreateImportedTrade(ctx, models.CreateImportedTradeParams{
			AccountID:     accountID,
			Symbol:        rec.Symbol,
			SymbolRoot:    rec.SymbolRoot,
			Direction:     rec.Direction,
			Qty:           rec.Qty,
			EntryPrice:    rec.EntryPrice,
			ExitPrice:     &exitPriceVal,
			EntryTime:     rec.EntryTime,
			ExitTime:      &exitTimeVal,
			GrossPnl:      &gross,
			Commission:    &commission,
			NetPnl:        &net,
			BrokerTradeID: ptrStr(rec.BrokerTradeID),
		})
		if err != nil {
			return fmt.Errorf("create trade %s: %w", rec.BrokerTradeID, err)
		}
		out.TradesCreated++
		out.ExecsInserted += 2 // approximate; some may have been pre-existing on retry

		// Junction rows.
		if err := q.LinkTradeExecution(ctx, models.LinkTradeExecutionParams{
			TradeID: trade.ID, ExecutionID: entryExecID, Role: "entry", QtyUsed: rec.Qty,
		}); err != nil {
			return fmt.Errorf("link entry: %w", err)
		}
		if err := q.LinkTradeExecution(ctx, models.LinkTradeExecutionParams{
			TradeID: trade.ID, ExecutionID: exitExecID, Role: "exit", QtyUsed: rec.Qty,
		}); err != nil {
			return fmt.Errorf("link exit: %w", err)
		}
	}

	// daily_stats has to refresh too so /calendar and /analytics pick up the
	// new trades. We call the position builder's rebuild path scoped to this
	// account — it rewrites trades for any (account, symbol) pair the user
	// has, INCLUDING those we just inserted. But that would clobber the
	// pre-aggregated trades. Instead, just refresh daily_stats from the
	// authoritative trades table — no FIFO rebuild for trade-imported
	// accounts.
	if err := RefreshDailyStatsForAccount(ctx, q, accountID, s.Timezone); err != nil {
		return fmt.Errorf("refresh daily_stats: %w", err)
	}
	if _, err := copyset.RebuildForAccount(ctx, q, accountID); err != nil {
		return fmt.Errorf("rebuild copy sets: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	s.enqueuePrefetch(ctx, accountID)
	if out.TradesCreated > 0 || out.AccountsCreated > 0 || out.InstrumentsStubbed > 0 {
		s.bumpVersion(s.effectiveUserID(ctx))
	}
	return nil
}

// sidesForDirection turns a trade direction into (entry side, exit side).
// A long trade is entered with a buy and exited with a sell; short, the
// other way around.
func sidesForDirection(direction string) (entry, exit string) {
	if direction == "short" {
		return "sell", "buy"
	}
	return "buy", "sell"
}

// upsertExecutionReturningID inserts the execution (idempotent via INSERT OR
// IGNORE) and returns the row's id by following up with a lookup. Two-step
// because the existing InsertExecution query returns affected rowcount, not
// LastInsertId.
func upsertExecutionReturningID(ctx context.Context, q *models.Queries, p models.InsertExecutionParams) (int64, error) {
	if _, err := q.InsertExecution(ctx, p); err != nil {
		return 0, fmt.Errorf("insert: %w", err)
	}
	row, err := q.GetExecutionByBrokerID(ctx, models.GetExecutionByBrokerIDParams{
		AccountID:    p.AccountID,
		BrokerExecID: p.BrokerExecID,
	})
	if err != nil {
		return 0, fmt.Errorf("lookup after insert: %w", err)
	}
	return row.ID, nil
}

// resolveTopstepAccount picks (or creates) the TopStep account a trades CSV
// belongs to. Order of preference:
//  1. Filename is a recognizable account ref → use it (create the account
//     on first sight). Recognized shapes:
//     - starts with "topstep_" / "topstepx_" (user-prefix convention)
//     - or starts with "EXPRESS-" (TopstepX's own ref shape)
//     In both cases the `_trades` suffix is also stripped.
//  2. No recognizable ref. If exactly one TopStep account exists → use it.
//  3. Else create TOPSTEP-DEFAULT with needs_setup=1.
//
// All TopstepX-sourced accounts share `import_source = "topstepx_csv"` so the
// trades export and the legacy orders export converge on the same row when
// they're for the same broker account.
func (s *ImportService) resolveTopstepAccount(ctx context.Context, q *models.Queries, srcPath string) (int64, bool, error) {
	ref := ExtractTopstepAccountRef(srcPath)

	// Pull the candidate set: any TopStep-import-sourced account, plus any
	// account whose firm is explicitly topstep (covers user-renamed cases).
	all, err := q.ListAccounts(ctx, s.effectiveUserID(ctx))
	if err != nil {
		return 0, false, err
	}
	var topsteppy []models.Account
	for _, a := range all {
		if a.ImportSource == string(FormatTopstepX) ||
			(a.Firm != nil && *a.Firm == "topstep") {
			topsteppy = append(topsteppy, a)
		}
	}

	firm := "topstep"
	defaultType := "prop_eval"

	// 1. Filename ref — find existing or create with that ref.
	if ref != "" {
		for _, a := range topsteppy {
			if a.AccountRef == ref {
				return a.ID, false, nil
			}
		}
		created, err := q.CreateAccount(ctx, models.CreateAccountParams{
			UserID:           s.effectiveUserID(ctx),
			Name:             ref,
			Firm:             &firm,
			ImportSource:     string(FormatTopstepX),
			AccountRef:       ref,
			Type:             &defaultType,
			Currency:         "USD",
			NeedsSetup:       1,
			CommissionSource: "inline",
		})
		if err != nil {
			return 0, false, err
		}
		return created.ID, true, nil
	}

	// 2. No ref. If exactly one TopStep account exists, use it.
	if len(topsteppy) == 1 {
		return topsteppy[0].ID, false, nil
	}

	// 3. Else find-or-create TOPSTEP-DEFAULT — a stable bucket for files the
	// user didn't tag with an account ref. (If we always tried CREATE, the
	// unique constraint on (import_source, account_ref) would fail on the
	// second generic drop.)
	for _, a := range topsteppy {
		if a.AccountRef == "TOPSTEP-DEFAULT" {
			return a.ID, false, nil
		}
	}
	created, err := q.CreateAccount(ctx, models.CreateAccountParams{
		UserID:           s.effectiveUserID(ctx),
		Name:             "TOPSTEP-DEFAULT",
		Firm:             &firm,
		ImportSource:     string(FormatTopstepX),
		AccountRef:       "TOPSTEP-DEFAULT",
		Type:             &defaultType,
		Currency:         "USD",
		NeedsSetup:       1,
		CommissionSource: "inline",
	})
	if err != nil {
		return 0, false, err
	}
	return created.ID, true, nil
}

// ExtractTopstepAccountRef recovers a TopstepX account_ref from a filename
// when the user explicitly signaled one. Two recognized conventions:
//
//  1. Prefix: "topstep_<ref>[_trades].csv" or "topstepx_<ref>[_trades].csv"
//     → ref is everything between the prefix and the optional suffix.
//  2. Native shape: "EXPRESS-<rest>[_trades].csv" — TopstepX's own account
//     naming convention as seen in their exports.
//
// Anything else returns "" — we don't try to guess so a generic filename
// like `topstepTrades.csv` doesn't accidentally invent a phantom account.
func ExtractTopstepAccountRef(srcPath string) string {
	base := filepath.Base(srcPath)
	base = strings.TrimSuffix(base, filepath.Ext(base))

	// Prefix convention.
	for _, prefix := range []string{"topstepx_", "topstep_"} {
		if strings.HasPrefix(base, prefix) {
			ref := strings.TrimPrefix(base, prefix)
			ref = strings.TrimSuffix(ref, "_trades")
			ref = strings.TrimSuffix(ref, "-trades")
			if ref != "" && isRefSafe(ref) {
				return ref
			}
			return ""
		}
	}

	// Native EXPRESS- shape.
	if strings.HasPrefix(base, "EXPRESS-") {
		ref := strings.TrimSuffix(base, "_trades")
		ref = strings.TrimSuffix(ref, "-trades")
		if isRefSafe(ref) {
			return ref
		}
	}
	return ""
}

// isRefSafe rejects anything that isn't pure alphanumeric/dash/underscore —
// guards against weird filename characters making it into the DB as an
// account_ref.
func isRefSafe(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r == '-' || r == '_' || (r >= '0' && r <= '9') ||
			(r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z')) {
			return false
		}
	}
	return true
}

// ptrStr returns a *string pointer, even for the empty string. (strPtrOrNil
// returns nil for empty; for broker_trade_id we want to persist whatever
// value we were given — an empty string would be a real bug we'd want to
// catch in the unique index, not silently turn into NULL.)
func ptrStr(s string) *string { return &s }

// RefreshDailyStatsForAccount rebuilds daily_stats for an account from its
// trades table. Standalone so trade-imported accounts can refresh stats
// without invoking the FIFO position builder, and so other packages
// (e.g. handlers) can refresh after a reassign.
func RefreshDailyStatsForAccount(ctx context.Context, q *models.Queries, accountID int64, tz *time.Location) error {
	if tz == nil {
		tz = time.UTC
	}
	if err := q.DeleteDailyStatsForAccount(ctx, accountID); err != nil {
		return err
	}
	trades, err := q.ListTradesByDate(ctx, accountID)
	if err != nil {
		return err
	}
	type bucket struct {
		count, wins, losses int64
		gross, net, comm    float64
		lw, ll              float64
		hasW, hasL          bool
	}
	groups := map[time.Time]*bucket{}
	var dates []time.Time
	for _, t := range trades {
		if t.ExitTime == nil {
			continue
		}
		y, m, d := t.ExitTime.In(tz).Date()
		key := time.Date(y, m, d, 0, 0, 0, 0, tz)
		b, ok := groups[key]
		if !ok {
			b = &bucket{}
			groups[key] = b
			dates = append(dates, key)
		}
		b.count++
		if t.GrossPnl != nil {
			b.gross += *t.GrossPnl
		}
		if t.Commission != nil {
			b.comm += *t.Commission
		}
		if t.NetPnl == nil {
			continue
		}
		b.net += *t.NetPnl
		switch {
		case *t.NetPnl > 0:
			b.wins++
			if !b.hasW || *t.NetPnl > b.lw {
				b.lw = *t.NetPnl
				b.hasW = true
			}
		case *t.NetPnl < 0:
			b.losses++
			if !b.hasL || *t.NetPnl < b.ll {
				b.ll = *t.NetPnl
				b.hasL = true
			}
		}
	}
	for _, d := range dates {
		b := groups[d]
		var lw, ll *float64
		if b.hasW {
			lw = &b.lw
		}
		if b.hasL {
			ll = &b.ll
		}
		if err := q.CreateDailyStat(ctx, models.CreateDailyStatParams{
			AccountID:   accountID,
			StatDate:    d,
			TradesCount: b.count,
			Wins:        b.wins,
			Losses:      b.losses,
			GrossPnl:    b.gross,
			NetPnl:      b.net,
			Commission:  b.comm,
			LargestWin:  lw,
			LargestLoss: ll,
		}); err != nil {
			return err
		}
	}
	return nil
}

// upsertInstrumentStub inserts a stub row for the instrument if missing. The
// returned bool reports whether a new row was created (we detect this with a
// pre-check since INSERT OR IGNORE doesn't return that information cleanly
// through database/sql).
func upsertInstrumentStub(ctx context.Context, tx *sql.Tx, q *models.Queries, f Fill) (bool, error) {
	if _, err := q.GetInstrument(ctx, f.SymbolRoot); err == nil {
		return false, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("lookup: %w", err)
	}
	exchange := strPtrOrNil(f.Exchange)
	if err := q.UpsertInstrumentStub(ctx, models.UpsertInstrumentStubParams{
		SymbolRoot: f.SymbolRoot,
		Exchange:   exchange,
	}); err != nil {
		return false, fmt.Errorf("upsert: %w", err)
	}
	return true, nil
}

func (s *ImportService) findOrCreateAccount(ctx context.Context, q *models.Queries, format Format, ref, source string) (models.Account, bool, error) {
	existing, err := q.GetAccountByRef(ctx, models.GetAccountByRefParams{
		UserID:       s.effectiveUserID(ctx),
		ImportSource: string(format),
		AccountRef:   ref,
	})
	if err == nil {
		return existing, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return models.Account{}, false, fmt.Errorf("lookup: %w", err)
	}

	firm := GuessFirm(format, ref, source)
	// The type is a guess whatever the firm (an export does not say eval,
	// funded or live), and it decides where the account's equity is counted:
	// every account made here waits for the trader's Confirm on /accounts.
	defaultType := guessAccountType(firm)
	created, err := q.CreateAccount(ctx, models.CreateAccountParams{
		UserID:           s.effectiveUserID(ctx),
		Name:             ref,
		Firm:             strPtrOrNil(firm),
		ImportSource:     string(format),
		AccountRef:       ref,
		Type:             &defaultType,
		Currency:         "USD",
		NeedsSetup:       1,
		CommissionSource: "rate",
	})
	if err != nil {
		return models.Account{}, false, fmt.Errorf("create: %w", err)
	}
	return created, true, nil
}

// guessAccountType is the starting type of an account an import or a fill
// mail creates: a broker account is the trader's own money, a prop firm's
// most often a fresh evaluation.
func guessAccountType(firm string) string {
	switch firm {
	case "ibkr", "amp":
		return "live"
	}
	return "prop_eval"
}

// OpeningBalancePref is the user_view_prefs page that holds the trader's
// default opening balance for accounts an import, a fill mail or the New
// account form creates (Settings > New accounts). Unset or unparsable means 0.
const OpeningBalancePref = "accounts.opening_balance"

// DefaultOpeningBalance returns the user's default opening balance for a new
// account, 0 when none is set.
func DefaultOpeningBalance(ctx context.Context, q *models.Queries, userID int64) float64 {
	v, err := q.GetViewPref(ctx, models.GetViewPrefParams{UserID: userID, Page: OpeningBalancePref})
	if err != nil {
		return 0
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

// SeedOpeningBalance gives a newly created account its owner's default
// opening balance (Settings > New accounts; 0 when none is set) on the day
// before its first known fill (or before today, for an account created by
// hand), so the running balance reads from the account's start instead of
// "unset" until the trader anchors it. The anchor is a normal anchor: the
// trader adjusts or deletes it on /accounts. A later import that backfills
// trades older than that day leaves them before the anchor, where they do
// not count; move the anchor back if that happens.
func SeedOpeningBalance(ctx context.Context, q *models.Queries, tz *time.Location, acct models.Account, firstFill time.Time) error {
	balance := DefaultOpeningBalance(ctx, q, acct.UserID)
	note := openingBalanceNote
	if balance != 0 {
		note = "opening balance (your default for new accounts), set when the account was created"
	}
	return seedOpeningBalance(ctx, q, tz, acct.ID, firstFill, balance, note)
}

// openingBalanceNote is the anchor note when the balance is the trader's own
// figure or there is no default: nothing to attribute it to.
const openingBalanceNote = "opening balance, set when the account was created"

// SeedOpeningBalanceOf is SeedOpeningBalance with the balance given, for the
// forms where the trader types one; the note then does not call it a default.
func SeedOpeningBalanceOf(ctx context.Context, q *models.Queries, tz *time.Location, accountID int64, firstFill time.Time, balance float64) error {
	return seedOpeningBalance(ctx, q, tz, accountID, firstFill, balance, openingBalanceNote)
}

func seedOpeningBalance(ctx context.Context, q *models.Queries, tz *time.Location, accountID int64, firstFill time.Time, balance float64, note string) error {
	if tz == nil {
		tz = time.UTC
	}
	y, m, d := firstFill.In(tz).Date()
	anchor := time.Date(y, m, d-1, 0, 0, 0, 0, tz)
	return q.UpsertBalanceAnchor(ctx, models.UpsertBalanceAnchorParams{
		AccountID:  accountID,
		AnchorDate: anchor,
		Balance:    balance,
		Note:       &note,
	})
}

func strPtrOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (s *ImportService) finalizeSuccess(ctx context.Context, srcPath string, out Outcome) (Outcome, error) {
	dest, err := s.moveToProcessed(srcPath, s.effectiveUsername(ctx))
	if err != nil {
		s.logger().Warn("import succeeded but move-to-processed failed",
			"source", srcPath, "err", err)
	}
	out.DestinationPath = dest

	// A file with rows left out is "partial": imported, but the trader has
	// something to fix, and the import page keeps the row in view.
	status := "success"
	if out.RowsSkipped > 0 {
		status = "partial"
	}
	id, err := s.writeSyncLog(ctx, out, status, out.errorOrSummary())
	if err != nil {
		s.logger().Error("write sync_log failed", "err", err)
	}
	out.SyncLogID = id

	s.logger().Info("import succeeded",
		"source", srcPath,
		"format", string(out.Format),
		"fills_parsed", out.FillsParsed,
		"rows_skipped", out.RowsSkipped,
		"execs_inserted", out.ExecsInserted,
		"accounts_created", out.AccountsCreated,
		"instruments_stubbed", out.InstrumentsStubbed,
		"destination", dest,
	)
	return out, nil
}

func (s *ImportService) finalizeFailure(ctx context.Context, srcPath string, out Outcome) (Outcome, error) {
	dest, err := s.moveToFailed(srcPath, out.ErrorMessage, s.effectiveUsername(ctx))
	if err != nil {
		s.logger().Warn("import failed and move-to-failed also failed",
			"source", srcPath, "err", err)
	}
	out.DestinationPath = dest

	id, err := s.writeSyncLog(ctx, out, "error", out.ErrorMessage)
	if err != nil {
		s.logger().Error("write sync_log failed", "err", err)
	}
	out.SyncLogID = id

	s.logger().Warn("import failed",
		"source", srcPath,
		"format", string(out.Format),
		"err", out.ErrorMessage,
		"destination", dest,
	)
	return out, nil
}

// userScopedDir returns dir/<username>/ when username is non-empty,
// otherwise the bare dir (backward-compat flat layout). Creates the
// destination dir as a side effect.
func userScopedDir(dir, username string) (string, error) {
	if dir == "" {
		return "", nil
	}
	if username != "" {
		// auth.ValidUsername keeps such names out; a row from before that
		// rule must still not steer a file out of the imports folder.
		if username == "." || username == ".." || strings.ContainsAny(username, `/\`) {
			return "", fmt.Errorf("username %q cannot be a folder name", username)
		}
		dir = filepath.Join(dir, username)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

// moveToProcessed moves srcPath into ProcessedDir[/username] with a
// timestamp prefix to avoid name collisions.
func (s *ImportService) moveToProcessed(srcPath, username string) (string, error) {
	dir, err := userScopedDir(s.ProcessedDir, username)
	if err != nil {
		return "", err
	}
	if dir == "" {
		return "", nil
	}
	dest := filepath.Join(dir, timestampPrefixed(filepath.Base(srcPath)))
	if err := moveFile(srcPath, dest); err != nil {
		return "", err
	}
	return dest, nil
}

// moveToFailed moves srcPath into FailedDir[/username] with a timestamp
// prefix and writes a sibling .error.txt file containing the import error.
func (s *ImportService) moveToFailed(srcPath, errMsg, username string) (string, error) {
	dir, err := userScopedDir(s.FailedDir, username)
	if err != nil {
		return "", err
	}
	if dir == "" {
		return "", nil
	}
	base := timestampPrefixed(filepath.Base(srcPath))
	dest := filepath.Join(dir, base)
	if err := moveFile(srcPath, dest); err != nil {
		return "", err
	}
	sidecar := dest + ".error.txt"
	if err := os.WriteFile(sidecar, []byte(errMsg+"\n"), 0o644); err != nil {
		return dest, fmt.Errorf("write sidecar: %w", err)
	}
	return dest, nil
}

// moveFile renames src → dst, falling back to copy + remove when src and dst
// are on different filesystems. macOS in particular places os.MkdirTemp("", …)
// on /private/var which is a different volume from project directories under
// /Volumes/data, so a naïve os.Rename fails with EXDEV.
func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	} else if !isCrossDevice(err) {
		return err
	}
	// Cross-device: copy + remove.
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return err
	}
	return os.Remove(src)
}

func isCrossDevice(err error) bool {
	// syscall.EXDEV on Unix; LinkError wraps it. errors.Is unwraps cleanly.
	return errors.Is(err, syscall.EXDEV)
}

func timestampPrefixed(base string) string {
	return time.Now().UTC().Format("2006-01-02T15-04-05Z") + "_" + base
}

func (s *ImportService) writeSyncLog(ctx context.Context, out Outcome, status, message string) (int64, error) {
	source := out.SourcePath
	uid := s.effectiveUserID(ctx)
	row, err := s.Queries.CreateSyncLog(ctx, models.CreateSyncLogParams{
		UserID:      &uid,
		AccountID:   nil,
		SyncType:    string(out.Format),
		Status:      status,
		SourceFile:  &source,
		TradesAdded: int64(out.TradesCreated),
		ExecsAdded:  int64(out.ExecsInserted),
		Message:     strPtrOrNil(message),
	})
	if err != nil {
		return 0, err
	}
	return row.ID, nil
}

func (s *ImportService) logger() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

// RebuildTradesForAccount re-runs the position builder for every (account_id,
// symbol) pair the account has executions for. Called from the accounts UI
// when the user changes firm - commissions need to refresh on existing trades.
//
// Inline-commission accounts (TopstepX trades CSV) skip the FIFO rebuild so
// the per-trade Fees+Commissions from the CSV are preserved; daily_stats is
// still refreshed because firm or other tags may have changed.
//
// userID is the account's owner, passed explicitly: a web request carries no
// importer scope, and falling back to the watch-folder owner would fail for
// every other user.
func (s *ImportService) RebuildTradesForAccount(ctx context.Context, userID, accountID int64) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	q := s.Queries.WithTx(tx)

	acct, err := q.GetAccountByID(ctx, models.GetAccountByIDParams{
		ID:     accountID,
		UserID: userID,
	})
	if err != nil {
		return fmt.Errorf("load account: %w", err)
	}
	if acct.CommissionSource == "inline" {
		if err := RefreshDailyStatsForAccount(ctx, q, accountID, s.Timezone); err != nil {
			return fmt.Errorf("refresh daily_stats: %w", err)
		}
		if _, err := copyset.RebuildForAccount(ctx, q, accountID); err != nil {
			return fmt.Errorf("rebuild copy sets: %w", err)
		}
		return tx.Commit()
	}

	symbols, err := q.ListDistinctSymbolsForAccount(ctx, accountID)
	if err != nil {
		return fmt.Errorf("list symbols: %w", err)
	}
	if len(symbols) == 0 {
		return nil
	}

	keys := make([]positions.Key, 0, len(symbols))
	for _, sym := range symbols {
		keys = append(keys, positions.Key{AccountID: accountID, Symbol: sym})
	}
	if err := s.runRebuild(ctx, q, userID, keys); err != nil {
		return err
	}
	return tx.Commit()
}

// RebuildTradesForSymbol re-runs the builder for every (account_id, symbol)
// pair that involves this symbol_root, whoever owns the account: instruments
// are shared reference data. Called from the /commissions UI when an admin
// fills in a stub's ticks or (re)categorizes an instrument.
func (s *ImportService) RebuildTradesForSymbol(ctx context.Context, symbolRoot string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	q := s.Queries.WithTx(tx)

	rows, err := q.ListAccountSymbolKeysForRoot(ctx, symbolRoot)
	if err != nil {
		return fmt.Errorf("list keys for root %s: %w", symbolRoot, err)
	}
	if len(rows) == 0 {
		return nil
	}
	byUser := map[int64][]positions.Key{}
	for _, r := range rows {
		byUser[r.UserID] = append(byUser[r.UserID], positions.Key{AccountID: r.AccountID, Symbol: r.Symbol})
	}
	for uid, keys := range byUser {
		if err := s.runRebuild(ctx, q, uid, keys); err != nil {
			return fmt.Errorf("user %d: %w", uid, err)
		}
	}
	return tx.Commit()
}

// RebuildTradesForCommissionCell re-runs the builder for every (account,
// symbol) pair where the account.firm matches and the instrument falls in the
// given (asset_class, size_class). Called from /commissions when a rate is
// added, edited, or deleted so the affected trades pick up the new rate. The
// rates are shared, so this covers every user's accounts too.
func (s *ImportService) RebuildTradesForCommissionCell(ctx context.Context, firm, assetClass, sizeClass string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	q := s.Queries.WithTx(tx)

	rows, err := q.ListAccountSymbolKeysForCell(ctx, models.ListAccountSymbolKeysForCellParams{
		Firm:       &firm,
		AssetClass: &assetClass,
		SizeClass:  &sizeClass,
	})
	if err != nil {
		return fmt.Errorf("list keys for cell (%s,%s,%s): %w", firm, assetClass, sizeClass, err)
	}
	if len(rows) == 0 {
		return nil
	}
	byUser := map[int64][]positions.Key{}
	for _, r := range rows {
		byUser[r.UserID] = append(byUser[r.UserID], positions.Key{AccountID: r.AccountID, Symbol: r.Symbol})
	}
	for uid, keys := range byUser {
		if err := s.runRebuild(ctx, q, uid, keys); err != nil {
			return fmt.Errorf("user %d: %w", uid, err)
		}
	}
	return tx.Commit()
}

// RebuildTradesForAccountSymbol re-runs the FIFO builder for a single (account, symbol)
// after a manual execution change in the /admin/transactions reconcile editor. userID is
// the acting web user, passed EXPLICITLY (not via effectiveUserID, which falls back to the
// watch-folder owner in the web layer). The Builder scopes its account lookup by this
// userID, so passing the wrong one just fails the rebuild rather than touching foreign data.
func (s *ImportService) RebuildTradesForAccountSymbol(ctx context.Context, userID, accountID int64, symbol string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	q := s.Queries.WithTx(tx)
	tz := s.Timezone
	if tz == nil {
		tz = time.UTC
	}
	builder := &positions.Builder{Queries: q, Timezone: tz, UserID: userID}
	if _, err := builder.Rebuild(ctx, []positions.Key{{AccountID: accountID, Symbol: symbol}}); err != nil {
		return fmt.Errorf("rebuild %d/%s: %w", accountID, symbol, err)
	}
	return tx.Commit()
}

// runRebuild is the shared "build a positions.Builder with the service
// timezone, replay these keys" body; every key must belong to userID.
func (s *ImportService) runRebuild(ctx context.Context, q *models.Queries, userID int64, keys []positions.Key) error {
	tz := s.Timezone
	if tz == nil {
		tz = time.UTC
	}
	builder := &positions.Builder{Queries: q, Timezone: tz, UserID: userID}
	if _, err := builder.Rebuild(ctx, keys); err != nil {
		return fmt.Errorf("rebuild: %w", err)
	}
	return nil
}

func (o Outcome) errorOrSummary() string {
	if o.ErrorMessage != "" {
		return o.ErrorMessage
	}
	msg := fmt.Sprintf("parsed=%d inserted=%d new_accounts=%d new_instruments=%d",
		o.FillsParsed, o.ExecsInserted, o.AccountsCreated, o.InstrumentsStubbed)
	if o.FillsFiltered > 0 {
		msg += fmt.Sprintf(" skipped_live_synced=%d", o.FillsFiltered)
	}
	if o.Superseded > 0 {
		msg += fmt.Sprintf(" superseded_email=%d", o.Superseded)
	}
	if o.RowsSkipped > 0 {
		msg += fmt.Sprintf(" skipped_rows=%d (%s)", o.RowsSkipped, o.SkipReason)
	}
	return msg
}
