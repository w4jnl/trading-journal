# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Repository state

A released, public project (github.com/w4jnl/trading-journal, Apache-2.0): a Go server (`cmd/server`, `internal/`, `web/`), an iOS app (`app/ios`), Docker packaging (`Docker/`), the API reference (`API.md`) and user docs (`README.md`, `docs/`). `trading-journal-design.md` is the original design spec; its schema and page set still apply where this file does not override them, but its sync modules (Rithmic, CQG watcher) were never built. `exportData/` holds real export samples and is untracked: never commit, print or screenshot its contents, and never write to the real `./data/trading.db` (read it with `sqlite3 "file:data/trading.db?mode=ro"` when you must; `immutable=1` skips the WAL and shows stale rows). The user's own dev server runs on port 8080: scratch servers go on another port with a fresh database.

The server and the app share one version (`CHANGELOG.md`, tag `vX.Y.Z`, `MARKETING_VERSION` in `app/ios/project.yml`). Before a release: `go vet ./...`, `go test -race ./...`, `make smoke` (`RESULT: ALL PASS`). Never merge a PR or cut a release without the user's explicit go-ahead in the same conversation.

## Scope decisions

- **Data sources:** CSV import (MotiveWave, TopstepX orders and trades exports), MotiveWave fill e-mails on the embedded SMTP listener (`internal/mwmail`, provisional executions the CSV supersedes), the TopstepX/ProjectX API (`internal/topstepx`) and IBKR Client Portal Gateways (`internal/ibkr`). All four end in `ImportService`; two entry points for files, the upload at `/import` and the fsnotify watcher on `imports/inbox/[<user>/]`. Format is auto-detected from the CSV header row (`Account,Ticket,…` → MotiveWave, `Id,AccountName,…` → TopstepX). After processing, files always move out of `inbox/`: success → `imports/processed/<user>/<timestamp>_<filename>`, failure → `imports/failed/<user>/<filename>` with a sibling `<filename>.error.txt`. Rithmic and CQG have no connector and arrive through MotiveWave.
- **Refresh model:** near-real-time via version polling (superseding the original end-of-day design once live sources landed). Every mutation path bumps the per-user `internal/livedata` notifier POST-COMMIT; dashboard/calendar/trades/journal-day/analytics poll `GET /data/version` every 10s (`web/static/js/live_refresh.js`); on change they re-fetch the SAME URL with `fragment=1`, and the handler returns an hx-swap-oob bundle of the page's live region(s) plus a refreshed marker (shared named templates, `renderPageFragment` in internal/handlers/livedata.go) - no full reload. The client fetches the bundle first and diffs it: rows (`tr[data-trade-id]`) that merely changed are swapped in place with a brief flash even while the trade sheet is open; rows added/removed/reordered while the page is busy (open sheet, selection, open picker), or a region holding the trader's input (focus, unsaved edits, in-flight request), defer to a single click-to-refresh toast. Scripts inside live regions re-execute per swap: chart builders must register via `uplotHelpers.rebuildKey` (idempotent), never bare `onRebuild`. New mutation paths MUST bump the notifier after commit (via `ImportService.Versions` or `Handlers.LiveData`) or open pages will not learn about them - and the intraday guardrail (`internal/guardrail`), which re-reads a user's day only when their version moves, will not nudge on them either. The notifier is transport-agnostic: a future SSE upgrade replaces only the endpoint + JS, never the bump sites.
- **Auth:** multi-user. `auth.mode: local` (bcrypt, SQLite sessions, CSRF) or `proxy` (trusted headers from `trusted_proxies`). Per-user API keys (`tj_`, kinds `agent` and `device`) for `/api/v1` and `/mcp`; a built-in OAuth 2.1 server for MCP connectors (`internal/oauth`). No other auth scheme.
- **Deployment:** `go build` or the multi-arch image `ghcr.io/w4jnl/trading-journal` (`Docker/`, published by `.github/workflows/docker.yml` on a release).

## Stack choices

- Go, stdlib `net/http` with `http.ServeMux` (method-based routing). **No chi.**
- `modernc.org/sqlite` (pure Go, CGO-free).
- `dbmate`-format migrations in `internal/db/migrations/`, embedded and applied at start. **Not** golang-migrate or goose.
- `sqlc` for type-safe queries from raw SQL in `internal/db/queries/` (CI runs `sqlc diff`).
- `html/template` + HTMX, server-rendered. Charts: uPlot and Lightweight Charts, vendored under `web/static/vendor/`. No SPA framework, no CDN.
- One hand-written stylesheet, `web/static/css/app.css`, holds the design system (tokens, light and dark themes). No Tailwind, no build step.
- Templates and static assets embedded via `embed.FS` so the binary is self-contained.
- iOS: SwiftUI, Swift 6 strict concurrency, XcodeGen, no packages; `/Volumes/data/work/claude/ios-design-and-solution-guide.md` is the guide.
- Go style guide: `~/.claude/go-style.md`.

## Schema additions beyond §4

The design doc's tables stand, but these are required for correctness:

- **`accounts` two-axis broker split.** Replace the original single `broker` field with:
  - `firm` — `apex`/`lucid`/`topstep`/`amp`/`ibkr`. Drives commission lookup. May be NULL until user confirms via the accounts UI.
  - `import_source` — `motivewave_csv`/`topstepx_csv`: the id space an account's refs and fills live in, shared by every path that feeds it (the broker APIs and the fill e-mails use the CSV's). How one fill arrived is `executions.import_method` (`topstepx_api`, `ibkr_api`, `mw_email`, or the CSV format).
  - `account_ref` — raw account string from the CSV (e.g. `APEX-100001-28`, `LFE050-…`, `EXPRESS-V2-…`).
  - Unique constraint: `(import_source, account_ref)`.
- **`instruments`** — `symbol_root PK, exchange?, tick_size?, tick_value?, multiplier?, currency, needs_setup`. Tick specs are **nullable** so the importer can auto-create a stub row for any unknown `symbol_root` (e.g. a new MGC/GC) and continue ingesting executions. Stubs have `needs_setup=1` and NULL tick specs; user fills them via the instruments UI later. Seeded via migration with full specs for ES, MES, NQ, MNQ, CL, MCL.
- **`instrument_aliases`** — `broker, broker_symbol, instrument_id`. Empty in v1 (MotiveWave/TopstepX symbols are uniform), but the indirection means CQG/Rithmic/IBKR symbol-format differences are a data change, not a schema change, when live sync arrives.
- **`commission_rates`** — `(asset_class, firm, size_class) -> per_contract_per_side`. Per-side rate (what the broker charges per contract, per leg). Position builder charges both legs of the round-turn at trade close: `commission = per_contract_per_side × qty × 2`. Seeded with user-provided per-side rates for Apex / Lucid / TopStep / AMP / IBKR. The column was originally misnamed `per_contract_rt`; renamed in migration `20260515130000`.

### Firm guessing rules (used by importer when auto-creating accounts)

- `APEX-…` → apex
- `LFE…` / `LFF…` → lucid
- TopstepX export (always, regardless of `AccountName` shape) → topstep
- `U######` (IBKR convention) → ibkr
- MotiveWave Source column contains "AMP" (e.g. `AMP Global Clearing - CQG`) → amp. AMP account_refs in MotiveWave exports are bare numeric IDs like `120042` with no prefix, so the Source field is the only reliable hint.
- Anything else: NULL + `needs_setup=1`.

### Symbol aliasing

CQG (and the AMP-CQG MotiveWave feed) uses `EP` for the E-mini S&P 500; everywhere else uses `ES`. The MotiveWave parser canonicalizes `EP` → `ES` at parse time when the Source column contains "CQG" or "AMP" (see `CanonicalizeSymbolRoot` in `internal/importer/types.go`). The contract code in `Symbol` (e.g. `EPM26` vs `ESM26`) is left as-is — only the root used for joins to `instruments` and `commission_rates` is normalized. If a second alias case appears, move this to the `instrument_aliases` DB table.

## Import format facts (verified against samples)

### MotiveWave CSV
- Columns: `Account, Ticket, Underlying, Symbol, Exchange, Time, Action, Quantity, Price, Source`
- One row = one fill (execution-level).
- **One file contains multiple accounts** (`APEX-100001-28`, `LFE050-…`, `LFF050-…`). Importer must route each row to the matching internal account.
- Dedup key: `(account_id, Ticket)` — `INSERT OR IGNORE`.
- `Action`: `BOT` = buy, `SLD` = sell.
- Time format: `MM/DD/YYYY HH:MM:SS.fff±HHMM` (offset present, parse to UTC).
- `Source` field (`Rithmic` vs `Rithmic WS`) does not produce duplicate rows — ignore for dedup.
- **No commission column.**

### TopStepX CSV
- **TopstepX exports include a UTF-8 BOM** (`EF BB BF`) at the start of the file; MotiveWave does not. `encoding/csv` doesn't strip it, so `stripBOMReader` in `internal/importer/types.go` does. Forget this and `DetectFormat` won't recognize the file and `ParseTopstepX` will report `missing column "Id"`.
- This is **order-level, not fill-level**. Importer must filter `Status = Filled` and treat each filled order as one execution.
- Columns of interest: `Id, AccountName, ContractName, Status, Size, Side, FilledAt, ExecutePrice, PositionDisposition`.
- Dedup key: `(account_id, Id)`.
- `Side` mapping: `Ask` = SELL, `Bid` = BUY. The field reflects which side of the position book the order participates in, not which side of the spread the trader crosses. Verified by joining the orders CSV against the trades CSV on (timestamp, price, contract): every `Limit|Ask|Opening|Trader` row matches a `Short` trade entry; every `Limit|Bid|Closing|TakeProfit` and `Stop|Bid|Closing|StopLoss` matches a short exit. An earlier `Ask=BUY` reading was based on a long-only assumption that didn't survive cross-reference - check `topstepxSide` if you ever doubt it.
- Use `ExecutePrice` as fill price and `FilledAt` as fill time. Ignore `LimitPrice`/`StopPrice`/`TriggeredPrice` for execution records.
- One file = one account.
- **No commission column.**
- TopStepX has its own API (not Rithmic-backed despite the prop firm using Rithmic for some plans). Future automation would use the TopstepX API directly.

## Project layout

`docs/development.md` has the package map. The parts that matter most when changing data flow:

```
internal/importer/      flat package: Fill types + firm guessing (types.go), parsers (motivewave.go,
                        topstepx.go, topstepx_trades.go), e-mail ingest (email.go), ImportService
                        (service.go: detect, dedup, account/instrument upsert, file move), the
                        fsnotify watcher (watcher.go: boot sweep, debounce, single-flight)
internal/positions/     FIFO fill grouping into trades, commission allocation, flips
internal/journal/       the single write path for entries; every surface (pages, API, MCP, AI) uses it
internal/handlers/      all HTTP routes (routes.go, api.go), including api_*.go, mcp.go and the GEX pages
cmd/server/             run() in main.go, services in wiring.go, background loops and shutdown in server.go
```

Importer is a flat package: sub-packages would force a `Fill`-types-only base package to avoid an import cycle. File-move semantics live in `ImportService` via a deferred outcome inspector: never silently lose a dropped file.

Position builder is correctness-critical: partial closes, position flips (long → short in one fill produces two trades), per-account per-symbol FIFO queues. `internal/positions` tests cover them; add a case there before changing the builder.

## Architectural constraints to preserve

These are easy to violate by accident:

- **Reads go to the read pool.** `h.rq()` (sqlc) and `h.rdb()` (hand-built SQL) are read-only connections that run beside the one writer and see every committed row, so a handler may read its own write through them. `h.Queries` / `h.DB` are the writer: for writes and inside a transaction only. A SELECT there waits behind imports, syncs and backups.
- **All times stored in UTC**, converted to the configured trading timezone at render time only.
- **Brokers/CSVs deliver executions, not trades.** `executions` is the system of record; `trades` is derived by the position builder.
- **Futures P&L** uses `tick_size × tick_value × qty`, not raw price difference. Always go through the `instruments` table. If `tick_size`/`tick_value` is NULL (stub instrument awaiting setup), leave `trades.gross_pnl` and `net_pnl` NULL — never silently substitute a price-difference calculation. Trades for stub instruments materialize for tracking but show "—" in P&L until the user configures the symbol; a recompute is triggered when the stub is filled in.
- **Importer auto-upserts instruments.** Before inserting executions, the importer does `INSERT INTO instruments (symbol_root, exchange, currency, needs_setup) VALUES (?, ?, 'USD', 1) ON CONFLICT(symbol_root) DO NOTHING` for each unique root in the file. This guarantees the FK never fails on unknown symbols.
- **Account auto-create:** when an importer sees an unknown `(import_source, account_ref)` pair, create an `accounts` row, guess `firm` from the account-string prefix, and mark `needs_setup=1` if anything is unresolved (firm couldn't be guessed, type unknown). User clears the flag via the accounts UI. The type is always a guess (`guessAccountType`: live for ibkr/amp, else prop_eval), so every account an import or a fill mail creates is flagged.
- **`daily_stats` is a cache**, rebuilt from `trades` after each import. Never the source of truth.
- **`trade_sets` / `trade_set_members` are a cache too** (copy sets, `internal/copyset`): rebuilt whole per user at the end of `positions.Builder.Rebuild`, after the imported-trades paths and account reassignment, and backfilled at boot for a user with trades but no sets. Trade ids are kept across rebuilds while the same fill opens the trade (`priorTradeIDs` in the builder), and a set keeps its id while its first member trade is the same; still nothing persistent may link to a set by id; journal entries link to the member trades (group entries).
- **Back links carry the whole page.** A cross-page link that should bring the user back (`?back=`) uses `pageURL(r)` (path + query minus `fragment`/`sheet`/`modal`) or, from an htmx partial, `hxPageURL(r, fallback)` (the `HX-Current-URL` header); never a bare `/trades` or `/journal`. In a template, pass the raw value when the `?` before it is literal template text (`href="/x/{{.ID}}?back={{.Back}}"`: html/template sees the query and escapes the value itself; a pre-escaped value comes out double-encoded as `%252F`). Pass the `url.QueryEscape`d value only when the `?` arrives inside a dynamic value (`href="{{.Base}}{{.Key}}&back={{.Back}}"`), where html/template merely normalises and the value's own `&` would split the query. The trade sheet owns browser history (`trade_sheet.js`): opening pushes an entry, a nested open (a set's leg) pushes another, j/k replace, close unwinds, so Back and Esc return to the parent sheet and then to the untouched page.
- **AI calls resolve the user's provider.** In-app AI work gets its client from `h.aiFor(ctx)` (internal/handlers/ai_provider.go): the user's own provider key (`user_ai_settings`, encrypted with `internal/secretbox` under `secrets.encryption_key`) wins over the server-wide default `h.AI`; never call `h.AI` directly. Hosted providers are fixed presets in `internal/ai/presets.go` (no user-typed URL); a free-form OpenAI-compatible URL is admin-only, checked at save and at use. The per-note reviews run in the background through `h.AIReviews` (`internal/ai/reviews.go`), never in the request: the button returns at once, views show the note as under review (`aiReviewingTrade` / `aiReviewingEntry`, `ai_analyze_button` with `Pending`) and poll `GET /ai/review/{entry}`, and the journal service refuses page saves and deletes of a note under review (`journal.Service.Locked`, `ErrReviewPending` -> 409); appends are unaffected. The day run ("AI: analyze this day") holds every note it will write from its start and releases each as its review lands, so it locks only those notes, never the whole journal; the one thing it refuses meanwhile is a second full-day review (`guardDayRun` on prepare-day). The in-app review never writes a tag, strategy or label: it records suggestions (`journal.Suggest`, `journal_suggestions`) the trader accepts or dismisses (`POST /journal/suggestions/{entry}`). Who set a value is recorded (`tag_source` / `strategy_source` on journal_entries, `source` on journal_entry_labels: 'trader' for page saves and accepted suggestions, 'api' for REST/MCP writes); a page save marks what the note holds as the trader's, and analytics' `src=confirmed` leaves out 'api' values. AI work that is not a note review (strategy drafts, finding strategies, and the later lab/plan helpers) runs on `h.AITasks` (`internal/ai/tasks.go`, keyed "<user>:<what>", polled by `GET /ai/tasks/status?k=`) and lands in `ai_outputs` until the trader applies or discards it; the numbers in it are the app's own (`measureDecisions`), the model only writes. Buttons gate on `aiEnabled` (the server can run AI at all) plus `<body data-ai="off">` from `renderPage` for a user with no provider, which hides `.ai-action` elements; routes answer 409 for such a user.
- **No inline script without the nonce.** The CSP script-src is `'self'` plus a per-request nonce (no `'unsafe-inline'`). An inline `<script>` in a page template must be `<script nonce="{{$.Nonce}}">`; scripts htmx swaps in get the nonce from `htmx.config.inlineScriptNonce` (base.html). Prefer a static file under `web/static/js/` with per-request facts in a `<script type="application/json">` data island (see gex-overview.js). Inline `on*=` attributes are banned: use the `data-confirm` / `data-autosubmit` / `data-goto` / `data-busy` / `data-reload` / `data-stop` / `data-prevent` / `data-goto-suffix` / `data-set-field` + `data-set-value` attributes served by `inline_handlers.js`. The route smoke test fails on any script tag the policy would block.

## sqlc gotcha: ASCII-only in `.sql` comments

sqlc 1.26 and 1.31 mis-account for multi-byte UTF-8 characters when computing query boundaries — a single em-dash (`—`, U+2014) inside a `--` comment in `internal/db/queries/*.sql` shifts the parser by 2 bytes, which silently truncates the *next* query in the file (last 1–2 chars get dropped, and the dropped bytes get prepended to the constant after that). Symptoms are runtime "incomplete input" / "syntax error" from modernc.org/sqlite.

Keep `.sql` comments ASCII-only. Use `--` (two hyphens) or `-` in place of em / en dashes, and avoid smart quotes / non-breaking spaces. The constraint is comments only — query bodies are fine, since they hit the SQLite parser directly. (Generated Go is unaffected for queries whose bodies and preceding comments are clean.)

## Migration tooling

Migration files use dbmate format (`-- migrate:up` / `-- migrate:down` markers) and live in `internal/db/migrations/*.sql`. They are embedded into the binary via `embed.FS` and applied at startup by a small runner in `internal/db/migrations.go` — no external `dbmate` binary required at runtime. The dbmate CLI (when installed) can be used as a dev tool for rollbacks since the file format matches.
