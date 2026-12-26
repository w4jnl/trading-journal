package handlers

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	mcpgo "github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"

	"github.com/w4jnl/trading-journal/internal/aimethod"
	"github.com/w4jnl/trading-journal/internal/auth"
	"github.com/w4jnl/trading-journal/internal/journal"
	"github.com/w4jnl/trading-journal/internal/models"
)

// MCPHandler builds the Model Context Protocol server exposed at /mcp. It is a
// thin tool surface over the same user-scoped logic the REST API uses, so AI
// clients (Claude Code / Claude app via an MCP connector, ChatGPT via an MCP
// connector) can read trades + journal and create/append entries without the
// key ever appearing in a prompt - it lives in the connector config and is
// verified by the same auth.APIKeyAuth.Middleware that guards /api/* (which is
// why MCPHandler is mounted behind it in cmd/server). The middleware injects the
// resolved auth.User into the request context; WithHTTPContextFunc forwards that
// context to every tool handler, so the handlers below reuse userID(ctx)-scoped
// loaders unchanged.
//
// Stateless mode keeps each request self-contained (no session bookkeeping),
// which suits a small request/response tool server behind key auth.
func (h *Handlers) MCPHandler() http.Handler {
	s := mcpserver.NewMCPServer("trading-journal", "v1",
		mcpserver.WithToolCapabilities(true),
		mcpserver.WithPromptCapabilities(false),
		mcpserver.WithResourceCapabilities(false, false),
		mcpserver.WithInstructions(aimethod.Instructions()),
		mcpserver.WithToolHandlerMiddleware(h.mcpDebugMW),
	)
	mcpToolNames = nil
	h.registerMCPTools(s)
	h.registerMCPMethod(s)
	return mcpserver.NewStreamableHTTPServer(s,
		mcpserver.WithStateLess(true),
		// The library's own request bound is 4 MiB; a strategy's images need
		// what cmd/server already allows.
		mcpserver.WithMaxRequestBodyBytes(MCPMaxBody),
		// It also refuses a public Host name on a loopback connection, which
		// is what a proxy or tunnel on this machine sends. Its guard is for
		// servers that ask for no key; every request here needs one.
		mcpserver.WithDisableLocalhostProtection(true),
		mcpserver.WithHTTPContextFunc(func(ctx context.Context, r *http.Request) context.Context {
			return r.Context() // already carries auth.User from APIKeyAuth.Middleware
		}),
	)
}

// mcpDebugMW logs every tool call at debug level: tool name, the calling user,
// the raw arguments, whether the result was an error, and the duration. One hook
// for all tools (the tool name comes from the request). Near no-op when debug is
// off. Invaluable for tracing what an AI client actually sent and got back.
func (h *Handlers) mcpDebugMW(next mcpserver.ToolHandlerFunc) mcpserver.ToolHandlerFunc {
	return func(ctx context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
		if !slog.Default().Enabled(ctx, slog.LevelDebug) {
			return next(ctx, req)
		}
		start := time.Now()
		res, err := next(ctx, req)
		user := ""
		if u := auth.UserFrom(ctx); u != nil {
			user = u.Username
		}
		slog.Debug("mcp tool call",
			"tool", req.Params.Name,
			"user", user,
			"args", req.GetArguments(),
			"isError", err != nil || (res != nil && res.IsError),
			"dur", time.Since(start).String())
		return res, err
	}
}

// Tool annotations matter for the Claude app's connector page: it groups
// tools by readOnlyHint, and un-annotated tools all land under "Write/delete
// tools". Reads carry readOnlyHint so a user can always-allow them (the
// "how am I doing today" flow never prompts) while keeping the writes on
// ask; the writes carry destructiveHint=false because every one of them is
// additive or fill-a-blank - nothing here deletes, and the one tool that
// overwrites, update_strategy (the trader's own reference material, driven
// by the trader in a chat), says so with destructiveHint=true.
func (h *Handlers) registerMCPTools(s *mcpserver.MCPServer) {
	addTool(s, mcpgo.NewTool("prepare_day",
		mcpgo.WithDestructiveHintAnnotation(false),
		mcpgo.WithDescription("Prepare a trading day for review: clusters copytrader fan-out into group entries and solos into trade entries, CREATES the missing journal entries (idempotent - reuses existing), and returns them. You then analyze each returned entry by its entryId (get_chart_image + append_note) and NEVER handle raw trade ids yourself. This is the entry point for the daily review. Defaults to the last trading day before today. The result also carries 'checks': the day's rule-based coach checks with trade ids and suggested labels - cite them as evidence in each entry's review and add the suggested labels you agree with. When the trader wrote a pre-market plan, checks.plan holds it with one check per rule (held or not)."),
		mcpgo.WithString("date", mcpgo.Description("YYYY-MM-DD; default = the last trading day before today (skips weekends/holidays/no-trade days).")),
	), h.mcpPrepareDay)

	addTool(s, mcpgo.NewTool("server_info",
		mcpgo.WithReadOnlyHintAnnotation(true),
		mcpgo.WithDescription("Identify this server instance: service name, instance label (e.g. prod/dev), and the authenticated user. Call this first if multiple trading-journal connectors might be configured, and use only ONE instance for a whole run."),
	), h.mcpServerInfo)

	addTool(s, mcpgo.NewTool("list_trades",
		mcpgo.WithReadOnlyHintAnnotation(true),
		mcpgo.WithDescription("List the caller's closed trades for a day or date range. Each row carries hasJournal and groupCount (use them to skip trades already journaled) and setId / setSize: copies of one decision across accounts (a copy set) share a setId, so group by it instead of guessing from timestamps. Page size 50. Dates are trading-timezone days; the keywords today, yesterday and last (last trading day) are resolved server-side - use day=\"today\" for today's trades, never compute the date yourself. Accounts hidden in Settings are left out unless accountId names one."),
		mcpgo.WithString("day", mcpgo.Description("Single trading day: YYYY-MM-DD or today|yesterday|last; sets from=to=day.")),
		mcpgo.WithString("from", mcpgo.Description("Range start YYYY-MM-DD or today|yesterday|last (inclusive).")),
		mcpgo.WithString("to", mcpgo.Description("Range end YYYY-MM-DD or today|yesterday|last (inclusive).")),
		mcpgo.WithBoolean("refresh", mcpgo.Description("Pull the latest fills from the brokers first and wait for them (up to ~15s) before listing. Use for intraday 'today' questions.")),
		mcpgo.WithString("symbolRoot", mcpgo.Description("Filter by root, e.g. MES.")),
		mcpgo.WithString("direction", mcpgo.Enum("long", "short")),
		mcpgo.WithString("outcome", mcpgo.Enum("win", "loss", "breakeven")),
		mcpgo.WithString("risk", mcpgo.Enum("planned", "past-stop"), mcpgo.Description("planned: trades with a stop or risk set; past-stop: planned trades whose measured heat (mae) exceeded the planned risk.")),
		mcpgo.WithNumber("accountId", mcpgo.Description("Filter to one account id.")),
		mcpgo.WithNumber("page", mcpgo.Description("1-based page; default 1."), mcpgo.DefaultNumber(1)),
		mcpgo.WithBoolean("includeRetired", mcpgo.Description("Include trades on retired accounts.")),
	), h.mcpListTrades)

	addTool(s, mcpgo.NewTool("list_positions",
		mcpgo.WithReadOnlyHintAnnotation(true),
		mcpgo.WithDescription("The caller's OPEN positions right now (an account's fills on a contract that do not net flat): direction, size, average entry, last price and unrealized P&L, and the plan recorded on each (stop, risk, target, thesis; planSource says who set it, 'set' means inherited from the copied decision). setLegs lists the other accounts of the same copied decision. A position is not a trade yet: it becomes one, carrying its plan, when it closes."),
		mcpgo.WithBoolean("refresh", mcpgo.Description("Pull the latest fills from the brokers first and wait for them (up to ~15s).")),
	), h.mcpListPositions)

	addTool(s, mcpgo.NewTool("set_position_plan",
		mcpgo.WithDestructiveHintAnnotation(false),
		mcpgo.WithDescription("Record the plan on an OPEN position (from list_positions): stop price, money at risk, target price and a one-line thesis. The whole plan is replaced: pass every field you want kept. A stop alone derives the risk at the position's size; a risk alone derives the stop (snapped to tick). On a leg of a copied decision the plan goes on every leg unless allLegs=false. Write only what the trader stated: the plan shows as set through the API until they save it, and it follows the position into its trade. Never invent a stop the trader did not give."),
		mcpgo.WithNumber("accountId", mcpgo.Required(), mcpgo.Description("Account id of the position.")),
		mcpgo.WithString("symbol", mcpgo.Required(), mcpgo.Description("Contract symbol of the position, e.g. MESZ6.")),
		mcpgo.WithNumber("stop", mcpgo.Description("Stop price.")),
		mcpgo.WithNumber("risk", mcpgo.Description("Money at risk at the current size.")),
		mcpgo.WithNumber("target", mcpgo.Description("Profit target price.")),
		mcpgo.WithString("thesis", mcpgo.Description("Why the trade, and what would prove it wrong.")),
		mcpgo.WithBoolean("allLegs", mcpgo.Description("On a copied decision, write the plan on every leg (default true).")),
	), h.mcpSetPositionPlan)

	addTool(s, mcpgo.NewTool("get_trade",
		mcpgo.WithReadOnlyHintAnnotation(true),
		mcpgo.WithDescription("Get one trade in detail: fills (executions), linked trade-scope journal entry id, group count, and cached chart data."),
		mcpgo.WithNumber("id", mcpgo.Required(), mcpgo.Description("Trade id.")),
	), h.mcpGetTrade)

	addTool(s, mcpgo.NewTool("list_journal",
		mcpgo.WithReadOnlyHintAnnotation(true),
		mcpgo.WithDescription("List the caller's journal entries (summary rows) for a day or range, optionally filtered by text (q), scope, tag, or a review label (mistake / emotion key; mistake=none means no mistake logged). Rows carry their labels. Newest first."),
		mcpgo.WithString("day", mcpgo.Description("Single day: YYYY-MM-DD or today|yesterday|last; sets from=to=day.")),
		mcpgo.WithString("from", mcpgo.Description("Range start YYYY-MM-DD or today|yesterday|last (inclusive).")),
		mcpgo.WithString("to", mcpgo.Description("Range end YYYY-MM-DD or today|yesterday|last (inclusive).")),
		mcpgo.WithString("q", mcpgo.Description("Only entries containing every word (or \"quoted phrase\") in their notes, strategy, symbol or account; case does not matter.")),
		mcpgo.WithString("scope", mcpgo.Enum("day", "week", "trade", "group")),
		mcpgo.WithString("tag", mcpgo.Enum("good", "neutral", "bad", "untagged")),
		mcpgo.WithString("mistake", mcpgo.Description("Only entries carrying this mistake key, or none.")),
		mcpgo.WithString("emotion", mcpgo.Description("Only entries carrying this emotion key.")),
		mcpgo.WithNumber("limit", mcpgo.Description("Rows per call; default 100, at most 500."), mcpgo.DefaultNumber(100)),
		mcpgo.WithNumber("offset", mcpgo.Description("Rows to skip, to read on after a full page (page.count equal to page.limit); default 0.")),
	), h.mcpListJournal)

	addTool(s, mcpgo.NewTool("get_journal_entry",
		mcpgo.WithReadOnlyHintAnnotation(true),
		mcpgo.WithDescription("Get one journal entry in detail: raw notes markdown (check it for the analysis marker before re-analyzing), trades overview + list, assigned strategy (id+name only - fetch get_strategy for the playbook), summary, and cached chart data."),
		mcpgo.WithNumber("id", mcpgo.Required(), mcpgo.Description("Journal entry id.")),
	), h.mcpGetJournalEntry)

	addTool(s, mcpgo.NewTool("list_strategies",
		mcpgo.WithReadOnlyHintAnnotation(true),
		mcpgo.WithDescription("List the caller's strategies (id, short name, full markdown playbook)."),
	), h.mcpListStrategies)

	addTool(s, mcpgo.NewTool("get_strategy",
		mcpgo.WithReadOnlyHintAnnotation(true),
		mcpgo.WithDescription("Get one strategy: short name + full markdown playbook. Use to judge whether trades followed the assigned strategy."),
		mcpgo.WithNumber("id", mcpgo.Required(), mcpgo.Description("Strategy id.")),
	), h.mcpGetStrategy)

	addTool(s, mcpgo.NewTool("create_strategy",
		mcpgo.WithDestructiveHintAnnotation(false),
		mcpgo.WithDescription("Create a strategy in the trader's library: a short name, the playbook as markdown (what the setup is, when it is traded, the entry, the exit, the risk), the checklist rules it is held to, and drawings or chart images. An image goes in 'images' as base64; refer to it in the body as ![caption](name) to put it where it belongs, or leave it unreferenced and it lands at the end. Names are unique per trader. Use when the trader asks to add a strategy or to save a setup you worked out together; the result returns the strategy with the stored image URLs."),
		mcpgo.WithString("name", mcpgo.Required(), mcpgo.Description("Short name, unique among the trader's strategies.")),
		mcpgo.WithString("body", mcpgo.Description("The playbook, markdown.")),
		mcpgo.WithArray("checklist", mcpgo.Description("The rules a trade of this strategy is checked against, one per item, in order."), mcpgo.WithStringItems()),
		mcpgo.WithArray("images", mcpgo.Description("Drawings or chart images to embed: at most "+strconv.Itoa(maxStrategyImages)+", PNG, JPEG, GIF, WebP or SVG, "+strconv.Itoa(maxAttachmentBytes>>20)+" MiB each. For a drawing you make yourself send an SVG: author the markup as text and base64 it (a data: URL works too), it is exact and small; the server keeps the static drawing and drops scripts, external references and anything else that is not a shape, a gradient or text. A raster image is decoded whole before it is stored: a corrupt one is refused by name, so resend only that one."),
			mcpgo.Items(mcpImageSchema)),
	), h.mcpCreateStrategy)

	addTool(s, mcpgo.NewTool("update_strategy",
		mcpgo.WithDestructiveHintAnnotation(true),
		mcpgo.WithDescription("Change a strategy of the trader's. REPLACES what you pass: 'name' renames it, 'body' replaces the whole playbook, 'checklist' replaces all the rules (pass [] to clear them); what you leave out stays. To add to the playbook without rewriting it pass 'append' (a paragraph added at the end) and/or 'images' (stored and placed where the body refers to them by name, else appended). Read the strategy first (get_strategy) and keep what the trader wrote; this is the trader's reference material, so change it only when they ask."),
		mcpgo.WithNumber("id", mcpgo.Required(), mcpgo.Description("Strategy id.")),
		mcpgo.WithString("name", mcpgo.Description("New short name.")),
		mcpgo.WithString("body", mcpgo.Description("The whole playbook, markdown: replaces the current one.")),
		mcpgo.WithString("append", mcpgo.Description("Markdown added at the end of the playbook.")),
		mcpgo.WithArray("checklist", mcpgo.Description("The complete list of rules, in order: replaces the current one."), mcpgo.WithStringItems()),
		mcpgo.WithArray("images", mcpgo.Description("Drawings or chart images to add, as on create_strategy."),
			mcpgo.Items(mcpImageSchema)),
	), h.mcpUpdateStrategy)

	addTool(s, mcpgo.NewTool("get_chart_image",
		mcpgo.WithReadOnlyHintAnnotation(true),
		mcpgo.WithDescription("Render a candlestick PNG (entry/exit markers + avg lines) for a trade or journal entry so you can read the price action. Cached bars only; returns an error if none are cached."),
		mcpgo.WithNumber("tradeId", mcpgo.Description("Render this trade's chart.")),
		mcpgo.WithNumber("entryId", mcpgo.Description("Render this journal entry's chart (alternative to tradeId).")),
		mcpgo.WithString("contract", mcpgo.Description("Pick a contract/root when several; defaults to the first with data.")),
	), h.mcpGetChartImage)

	addTool(s, mcpgo.NewTool("create_journal_entry",
		mcpgo.WithDestructiveHintAnnotation(false),
		mcpgo.WithDescription("Create one journal entry. scope=group takes tradeIds[] (copytrader cluster); scope=trade takes tradeId; scope=day takes date (YYYY-MM-DD); scope=week takes week (YYYY-Www). Put your analysis in body (markdown). Day/week/trade are singletons: if one exists you get {alreadyExists:true, entryId} - then use append_note instead. Group always creates."),
		mcpgo.WithString("scope", mcpgo.Required(), mcpgo.Enum("day", "week", "trade", "group")),
		mcpgo.WithString("body", mcpgo.Description("Markdown body / analysis. Required for day/week/trade; optional for group.")),
		mcpgo.WithString("tag", mcpgo.Enum("good", "neutral", "bad")),
		mcpgo.WithNumber("mood", mcpgo.Description("1-5, day scope only.")),
		mcpgo.WithNumber("strategyId", mcpgo.Description("Assign a strategy (must be owned).")),
		mcpgo.WithString("date", mcpgo.Description("scope=day: YYYY-MM-DD (not future).")),
		mcpgo.WithString("week", mcpgo.Description("scope=week: YYYY-Www.")),
		mcpgo.WithNumber("tradeId", mcpgo.Description("scope=trade.")),
		mcpgo.WithArray("tradeIds", mcpgo.Description("scope=group: trade ids (>=1)."), mcpgo.WithNumberItems()),
		mcpgo.WithArray("mistakes", mcpgo.Description("Mistake labels, fixed keys: "+strings.Join(journal.LabelKeys(journal.KindMistake), ", ")+"."), mcpgo.WithStringItems()),
		mcpgo.WithArray("emotions", mcpgo.Description("Emotion labels, fixed keys: "+strings.Join(journal.LabelKeys(journal.KindEmotion), ", ")+"."), mcpgo.WithStringItems()),
	), h.mcpCreateJournalEntry)

	addTool(s, mcpgo.NewTool("append_note",
		mcpgo.WithDestructiveHintAnnotation(false),
		mcpgo.WithDescription("Append a dated note to an existing entry's body. Append-only - never overwrites. Include your analysis marker in the note text so a re-run can detect it."),
		mcpgo.WithNumber("entryId", mcpgo.Required(), mcpgo.Description("Journal entry id.")),
		mcpgo.WithString("note", mcpgo.Required(), mcpgo.Description("Markdown to append.")),
	), h.mcpAppendNote)

	addTool(s, mcpgo.NewTool("assign_strategy",
		mcpgo.WithDestructiveHintAnnotation(false),
		mcpgo.WithDescription("Assign a strategy to a journal entry, but ONLY if it has none yet - an existing assignment is never changed (assigned=false then). Call it for ANY entry (newly created or pre-existing) that has no strategy when one of the caller's strategies clearly fits the trade: the trade meets the playbook's hard conditions (its market, its session window against the entry time, its entry trigger; the strategy's checklist lists them). A trade outside a playbook's window or market is not that strategy however alike the mechanics look, and a playbook that calls itself dormant, automated or an overlay never fits a hand-placed trade; if nothing clearly fits, skip it - never pick one by elimination. Only trade and group entries take a strategy (a day/week spans mixed setups and is rejected)."),
		mcpgo.WithNumber("entryId", mcpgo.Required(), mcpgo.Description("Journal entry id.")),
		mcpgo.WithNumber("strategyId", mcpgo.Required(), mcpgo.Description("Strategy id to assign (must be owned).")),
	), h.mcpAssignStrategy)

	addTool(s, mcpgo.NewTool("set_tag",
		mcpgo.WithDestructiveHintAnnotation(false),
		mcpgo.WithDescription("Set an entry's tag (good|neutral|bad), but ONLY if it has none yet - an existing tag is never changed (assigned=false then). Call it for ANY entry (newly created or pre-existing) that is untagged when your analysis warrants a clear verdict; if it's ambiguous, leave it untagged - don't force one."),
		mcpgo.WithNumber("entryId", mcpgo.Required(), mcpgo.Description("Journal entry id.")),
		mcpgo.WithString("tag", mcpgo.Required(), mcpgo.Enum("good", "neutral", "bad")),
	), h.mcpSetTag)

	addTool(s, mcpgo.NewTool("add_labels",
		mcpgo.WithDestructiveHintAnnotation(false),
		mcpgo.WithDescription("Add mistake and/or emotion labels to a journal entry from a FIXED vocabulary (unknown keys are rejected). Additive: existing labels stay, duplicates are ignored, nothing is ever removed. Label only what the trades and the trader's own notes clearly show (e.g. an exit before the planned target = early-exit; adding to a loser past the stop = moved-stop; no-stop only when the trader's notes say so, since the data holds the fills, never the working orders, and a missing planned stop only means no plan was recorded); don't guess emotions the notes don't mention. Mistakes: "+strings.Join(journal.LabelKeys(journal.KindMistake), ", ")+". Emotions: "+strings.Join(journal.LabelKeys(journal.KindEmotion), ", ")+"."),
		mcpgo.WithNumber("entryId", mcpgo.Required(), mcpgo.Description("Journal entry id.")),
		mcpgo.WithArray("mistakes", mcpgo.Description("Mistake keys to add."), mcpgo.WithStringItems()),
		mcpgo.WithArray("emotions", mcpgo.Description("Emotion keys to add."), mcpgo.WithStringItems()),
	), h.mcpAddLabels)

	addTool(s, mcpgo.NewTool("get_coach_checks",
		mcpgo.WithReadOnlyHintAnnotation(true),
		mcpgo.WithDescription("Deterministic coach checks for a trading day: re-entry within a minute of a loss, size up after a loss, heat past the planned stop, a winner that kept under a quarter of its best move, a loser held several times longer than a usual winner, more decisions than the trader's usual day, entries past the usual hour. Each finding carries the numbers, the trade ids and, where one fits, the review label it suggests (add it with add_labels on the entry that covers those trades). Rule-based and objective: cite them in a review as evidence, not as verdicts. prepare_day returns the same checks under 'checks'."),
		mcpgo.WithString("day", mcpgo.Description("Trading day: YYYY-MM-DD or today|yesterday|last; default = the last trading day.")),
	), h.mcpGetCoachChecks)

	addTool(s, mcpgo.NewTool("get_day_plan",
		mcpgo.WithReadOnlyHintAnnotation(true),
		mcpgo.WithDescription("The trader's pre-market plan for a day (bias long|short|neutral|flat, levels, max decisions, stop time, max loss per account, notes) and how the day measured against it: one check per rule with what the plan said, what the day did and whether it held, plus flags when the plan was written or edited after the first trade. Read it before reviewing a day; the same outcome rides along in get_coach_checks and prepare_day under checks.plan."),
		mcpgo.WithString("day", mcpgo.Description("YYYY-MM-DD or today|yesterday|last; default today.")),
	), h.mcpGetDayPlan)

	addTool(s, mcpgo.NewTool("set_day_plan",
		mcpgo.WithDestructiveHintAnnotation(false),
		mcpgo.WithDescription("Write or amend the trader's pre-market plan for today or a future day (past days are refused). Only the fields you pass change; the rest stay. Use it when the trader states their plan for the session in conversation; do not invent rules they did not state. A decision counts a copy set once; max loss is per account."),
		mcpgo.WithString("day", mcpgo.Description("YYYY-MM-DD or today; default today.")),
		mcpgo.WithString("bias", mcpgo.Enum("long", "short", "neutral", "flat", ""), mcpgo.Description("long | short | neutral (both ways) | flat (stay out); empty clears.")),
		mcpgo.WithString("levels", mcpgo.Description("Key levels, one per line.")),
		mcpgo.WithNumber("maxTrades", mcpgo.Description("At most this many decisions; 0 clears.")),
		mcpgo.WithString("stopTime", mcpgo.Description("HH:MM in the trading timezone after which no new entries; empty clears.")),
		mcpgo.WithNumber("maxLoss", mcpgo.Description("Stop trading at this loss per account (positive money); 0 clears.")),
		mcpgo.WithString("notes", mcpgo.Description("Free-form plan notes (markdown).")),
	), h.mcpSetDayPlan)

	addTool(s, mcpgo.NewTool("get_weekly_digest",
		mcpgo.WithReadOnlyHintAnnotation(true),
		mcpgo.WithDescription("The weekly edge digest for an ISO week, counted per decision (a copy set once, money summed): headline numbers against the week before (net, decisions, win rate, profit factor, avg R, exit kept), what to keep and what to fix in one sentence each, the best and worst decision, the coach's findings tallied across the days, how the day plans held, and the analytics breakdowns. The starting point for a weekly review; write the week entry from it."),
		mcpgo.WithString("week", mcpgo.Description("YYYY-Www, e.g. 2026-W41; default the week of the last trading day.")),
	), h.mcpGetWeeklyDigest)

	addTool(s, mcpgo.NewTool("get_daily_stats",
		mcpgo.WithReadOnlyHintAnnotation(true),
		mcpgo.WithDescription("Daily P&L + trade stats per trading day (trades, wins, losses, net, gross, commission, winRate, largestWin/largestLoss) with totals over the range - the same numbers as the journal's Calendar. Use it for overview figures instead of summing trades yourself; for 'how am I doing today' call it with day=\"today\", refresh=true. A trade belongs to the day of its exit (trading tz); the keywords today, yesterday and last (last trading day) are resolved server-side - never compute the date yourself. Retired accounts never count and excluded-from-stats accounts are dropped unless accountId is given. Days without closed trades are omitted."),
		mcpgo.WithString("day", mcpgo.Description("Single trading day: YYYY-MM-DD or today|yesterday|last; sets from=to=day.")),
		mcpgo.WithString("from", mcpgo.Description("Range start YYYY-MM-DD or today|yesterday|last (inclusive, trading tz); default = to minus 29 days.")),
		mcpgo.WithString("to", mcpgo.Description("Range end YYYY-MM-DD or today|yesterday|last (inclusive); default = today. Span at most 400 days.")),
		mcpgo.WithNumber("accountId", mcpgo.Description("Restrict to one account id.")),
		mcpgo.WithBoolean("refresh", mcpgo.Description("Pull the latest fills from the brokers first and wait for them (up to ~15s) before computing. Use for intraday 'today' questions.")),
	), h.mcpGetDailyStats)
	addTool(s, mcpgo.NewTool("get_levels",
		mcpgo.WithReadOnlyHintAnnotation(true),
		mcpgo.WithDescription("The day map of one market for a trading day: the reference levels (prior day high/low/close, overnight range, opening range, VWAP, volume profile when a chart posted it, daily ATR bands from the session anchor, floor and Camarilla pivots, prior week and month extremes, swing highs and lows on 30m to weekly, unfilled gaps, round numbers, gamma walls), each with its source (bars, chart, gex), the zones they fold into ranked by score, the expected range, and the day type (inside/outside/NR7/wide day, strong or weak close, gap, overnight against the prior range) with a lean and its reasons. Use it when planning a session or judging where a trade sat; scores rank, they do not forecast."),
		mcpgo.WithString("market", mcpgo.Required(), mcpgo.Description("ES, NQ, YM, RTY, CL or GC; a micro root (MES, MNQ) is folded into its market.")),
		mcpgo.WithString("day", mcpgo.Description("Trading day YYYY-MM-DD or today (default).")),
	), h.mcpGetLevels)
	addTool(s, mcpgo.NewTool("get_analytics_summary",
		mcpgo.WithReadOnlyHintAnnotation(true),
		mcpgo.WithDescription("The /analytics page as one JSON object for a date range: totals (trades, win rate, net/gross/commission, avg win/loss, payoff ratio, profit factor, expectancy), R (over trades that carry a planned risk), excursion (MAE/MFE off cached bars: exit efficiency, heat on winners, profit losers gave back), compliance (playbook checklist per strategy: rules ticked, net with all rules vs rules missed), drawdown (max peak-to-trough, dates, days to recover, current), streaks (trades and days), and breakdowns by symbol, direction, strategy, tag, mistake label, emotion label, weekday and entry hour. Use it for 'how is my edge / where do I lose' questions instead of summing trade lists. Same date keywords and account rules as get_daily_stats; default range = last 30 days."),
		mcpgo.WithString("day", mcpgo.Description("Single trading day: YYYY-MM-DD or today|yesterday|last; sets from=to=day.")),
		mcpgo.WithString("from", mcpgo.Description("Range start YYYY-MM-DD or today|yesterday|last (inclusive, trading tz); default = to minus 29 days.")),
		mcpgo.WithString("to", mcpgo.Description("Range end YYYY-MM-DD or today|yesterday|last (inclusive); default = today. Span at most 400 days.")),
		mcpgo.WithNumber("accountId", mcpgo.Description("Restrict to one account id (also lifts the excluded-from-stats rule for it).")),
		mcpgo.WithString("unit", mcpgo.Enum("trades", "sets"), mcpgo.Description("What one count means: trades (default), or sets, where a copy set (the same decision fanned across accounts) counts once with its money summed. Use sets for win rate, streaks and 'how many setups' questions on a copytrader book.")),
		mcpgo.WithBoolean("refresh", mcpgo.Description("Pull the latest fills from the brokers first and wait for them (up to ~15s).")),
	), h.mcpGetAnalyticsSummary)
}

// ---- tool handlers (reuse the same ctx-based logic as the REST API) ----

func (h *Handlers) mcpPrepareDay(ctx context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	if h.aiJobRunning(ctx) {
		return mcpgo.NewToolResultError(aiDayRunMessage), nil
	}
	resp, err := h.prepareDayEntries(ctx, req.GetString("date", ""))
	if err != nil {
		return mcpgo.NewToolResultError(err.Error()), nil
	}
	resp.Note = aimethod.PrepareNote()
	return mcpJSON(resp)
}

func (h *Handlers) mcpServerInfo(ctx context.Context, _ mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	u := auth.MustUser(ctx)
	out := map[string]any{
		"service":         "trading-journal",
		"instanceLabel":   h.MCPInstanceLabel,
		"authenticatedAs": map[string]any{"id": u.ID, "username": u.Username},
	}
	for k, v := range h.mcpServerFacts(ctx) {
		out[k] = v
	}
	return mcpJSON(out)
}

func (h *Handlers) mcpListTrades(ctx context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	f := tradeFilters{Page: max(req.GetInt("page", 1), 1), SymbolRoot: mcpOptString(req, "symbolRoot")}
	for _, e := range []struct {
		key     string
		into    **string
		allowed []string
	}{
		{"direction", &f.Direction, []string{"long", "short"}},
		{"outcome", &f.Outcome, []string{"win", "loss", "breakeven"}},
		{"risk", &f.Risk, []string{"planned", "past-stop"}},
	} {
		v, err := mcpEnum(req, e.key, e.allowed...)
		if err != nil {
			return mcpgo.NewToolResultError(err.Error()), nil
		}
		if v != "" {
			*e.into = &v
		}
	}
	from, to, err := h.mcpDays(ctx, req)
	if err != nil {
		return mcpgo.NewToolResultError(err.Error()), nil
	}
	if from != nil {
		u := from.UTC()
		f.From = &u
	}
	if to != nil {
		u := to.UTC()
		f.To = &u
	}
	h.syncForAPIRead(ctx, req.GetBool("refresh", false))
	if v := mcpOptInt(req, "accountId"); v != nil {
		f.Account = accountFilter{Active: true, AccountIDs: []int64{*v}}
	}
	f.IncludeRetired = req.GetBool("includeRetired", false)

	out, err := h.tradesPage(ctx, f)
	if err != nil {
		return mcpgo.NewToolResultError("could not list trades"), nil
	}
	return mcpJSON(out)
}

func (h *Handlers) mcpGetDailyStats(ctx context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	tz := h.localTZ()
	fromStr, toStr := req.GetString("from", ""), req.GetString("to", "")
	if day := req.GetString("day", ""); day != "" {
		fromStr, toStr = day, day
	}
	rng, err := parseAPIDateRange(h.resolveDayKeyword(ctx, fromStr, tz), h.resolveDayKeyword(ctx, toStr, tz), tz, todayLocal(tz))
	if err != nil {
		return mcpgo.NewToolResultError(err.Error()), nil
	}
	var af accountFilter
	if v := mcpOptInt(req, "accountId"); v != nil {
		af = accountFilter{Active: true, AccountIDs: []int64{*v}}
	}
	h.syncForAPIRead(ctx, req.GetBool("refresh", false)) // after validation: a bad date must not nudge
	out, err := h.dailyStats(ctx, af, rng)
	if err != nil {
		return mcpgo.NewToolResultError("could not load daily stats"), nil
	}
	return mcpJSON(out)
}

func (h *Handlers) mcpGetAnalyticsSummary(ctx context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	tz := h.localTZ()
	fromStr, toStr := req.GetString("from", ""), req.GetString("to", "")
	if day := req.GetString("day", ""); day != "" {
		fromStr, toStr = day, day
	}
	rng, err := parseAPIDateRange(h.resolveDayKeyword(ctx, fromStr, tz), h.resolveDayKeyword(ctx, toStr, tz), tz, todayLocal(tz))
	if err != nil {
		return mcpgo.NewToolResultError(err.Error()), nil
	}
	var af accountFilter
	if v := mcpOptInt(req, "accountId"); v != nil {
		af = accountFilter{Active: true, AccountIDs: []int64{*v}}
	}
	h.syncForAPIRead(ctx, req.GetBool("refresh", false))
	out, err := h.analyticsSummaryFor(ctx, af, rng, req.GetString("unit", "trades"))
	if err != nil {
		return mcpgo.NewToolResultError("could not load analytics"), nil
	}
	return mcpJSON(out)
}

func (h *Handlers) mcpGetTrade(ctx context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	id, err := mcpID(req, "id", "tradeId", "a trade id, from list_trades")
	if err != nil {
		return mcpgo.NewToolResultError(err.Error()), nil
	}
	d, err := h.tradeDetail(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return mcpgo.NewToolResultError("trade not found"), nil
	}
	if err != nil {
		return mcpgo.NewToolResultError("could not load trade"), nil
	}
	return mcpJSON(d)
}

func (h *Handlers) mcpListJournal(ctx context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	tz := h.localTZ()
	f := newJournalFilters()
	fail := func(err error) (*mcpgo.CallToolResult, error) { return mcpgo.NewToolResultError(err.Error()), nil }
	var err error
	if f.from, f.to, err = h.mcpDays(ctx, req); err != nil {
		return fail(err)
	}
	f.setSearch(req.GetString("q", ""))
	for _, l := range []struct{ kind, key string }{{journal.KindMistake, "mistake"}, {journal.KindEmotion, "emotion"}} {
		v := strings.ToLower(strings.TrimSpace(req.GetString(l.key, "")))
		if v == "" {
			continue
		}
		if !(l.key == "mistake" && v == "none") && !journal.ValidLabel(l.kind, v) {
			return fail(badInput("unknown %s %q; add_labels lists the keys", l.key, v))
		}
		f.addLabelFilter(l.kind, v)
	}
	scope, err := mcpEnum(req, "scope", "day", "week", "trade", "group")
	if err != nil {
		return fail(err)
	}
	if scope != "" {
		f.scopes, f.scopeSet[scope] = []string{scope}, true
	}
	tag, err := mcpEnum(req, "tag", "good", "neutral", "bad", "untagged")
	if err != nil {
		return fail(err)
	}
	if tag != "" {
		f.tags, f.tagSet[tag] = []string{tag}, true
	}
	limit := min(max(req.GetInt("limit", 100), 1), 500)
	offset := max(req.GetInt("offset", 0), 0)
	items, err := h.journalListItems(ctx, f, offset, limit, tz)
	if err != nil {
		return mcpgo.NewToolResultError("could not list journal"), nil
	}
	return mcpJSON(map[string]any{"items": items, "page": map[string]int{"limit": limit, "offset": offset, "count": len(items)}})
}

func (h *Handlers) mcpGetJournalEntry(ctx context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	id, err := mcpID(req, "id", "entryId", "a journal entry id, from list_journal or prepare_day")
	if err != nil {
		return mcpgo.NewToolResultError(err.Error()), nil
	}
	e, err := h.rq().GetJournalEntryByID(ctx, models.GetJournalEntryByIDParams{ID: id, UserID: userIDPtr(ctx)})
	if errors.Is(err, sql.ErrNoRows) {
		return mcpgo.NewToolResultError("entry not found"), nil
	}
	if err != nil {
		return mcpgo.NewToolResultError("could not load entry"), nil
	}
	resp, err := h.journalDetailJSON(ctx, e, h.localTZ())
	if err != nil {
		return mcpgo.NewToolResultError("could not load entry trades"), nil
	}
	return mcpJSON(resp)
}

func (h *Handlers) mcpListStrategies(ctx context.Context, _ mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	rows, err := h.rq().ListActiveStrategies(ctx, userID(ctx))
	if err != nil {
		return mcpgo.NewToolResultError("could not list strategies"), nil
	}
	items := make([]apiStrategy, 0, len(rows))
	for _, s := range rows {
		items = append(items, h.apiStrategyObj(ctx, s))
	}
	return mcpJSON(map[string]any{"items": items})
}

func (h *Handlers) mcpGetStrategy(ctx context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	id, err := mcpID(req, "id", "strategyId", "a strategy id, from list_strategies")
	if err != nil {
		return mcpgo.NewToolResultError(err.Error()), nil
	}
	s, err := h.rq().GetStrategy(ctx, models.GetStrategyParams{ID: id, UserID: userID(ctx)})
	if err != nil {
		return mcpgo.NewToolResultError("strategy not found"), nil
	}
	return mcpJSON(h.apiStrategyObj(ctx, s))
}

func (h *Handlers) mcpGetChartImage(ctx context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	if h.MarketData == nil {
		return mcpgo.NewToolResultError("charting is disabled on the server"), nil
	}
	tz := h.localTZ()
	var trades []linkedTrade
	var label string
	switch {
	case mcpOptInt(req, "tradeId") != nil:
		id := *mcpOptInt(req, "tradeId")
		if _, err := h.rq().GetTradeByID(ctx, models.GetTradeByIDParams{ID: id, UserID: userID(ctx)}); err != nil {
			return mcpgo.NewToolResultError("trade not found"), nil
		}
		t, err := loadOneTrade(ctx, h.DB, id)
		if err != nil {
			return mcpgo.NewToolResultError("could not load trade"), nil
		}
		trades, label = t, fmt.Sprintf("trade %d", id)
	case mcpOptInt(req, "entryId") != nil:
		id := *mcpOptInt(req, "entryId")
		e, err := h.rq().GetJournalEntryByID(ctx, models.GetJournalEntryByIDParams{ID: id, UserID: userIDPtr(ctx)})
		if err != nil {
			return mcpgo.NewToolResultError("entry not found"), nil
		}
		t, err := h.apiTradesForEntry(ctx, e, tz)
		if err != nil {
			return mcpgo.NewToolResultError("could not load entry trades"), nil
		}
		trades, label = t, fmt.Sprintf("entry %d", id)
	default:
		return mcpgo.NewToolResultError("pass tradeId or entryId"), nil
	}
	env := h.buildChartEnvelope(ctx, trades, false)
	png, err := h.chartEnvelopePNG(env, req.GetString("contract", ""), tz)
	if errors.Is(err, errNoChartData) {
		return mcpgo.NewToolResultError("no cached chart data for " + label + "; warm bars by opening the chart in the UI first"), nil
	}
	if err != nil {
		return mcpgo.NewToolResultError("could not render chart"), nil
	}
	return mcpgo.NewToolResultImage("Chart for "+label, base64.StdEncoding.EncodeToString(png), "image/png"), nil
}

func (h *Handlers) mcpCreateJournalEntry(ctx context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	in := apiCreateInput{
		Scope:      req.GetString("scope", ""),
		Body:       req.GetString("body", ""),
		Tag:        mcpOptString(req, "tag"),
		Mood:       mcpOptInt(req, "mood"),
		StrategyID: mcpOptInt(req, "strategyId"),
		Date:       req.GetString("date", ""),
		Week:       req.GetString("week", ""),
		TradeID:    mcpOptInt(req, "tradeId"),
		TradeIDs:   mcpInt64Slice(req, "tradeIds"),
		Mistakes:   mcpStringSlice(req, "mistakes"),
		Emotions:   mcpStringSlice(req, "emotions"),
	}
	e, conflict, err := h.createJournalEntry(ctx, in)
	if conflict != nil {
		return mcpJSON(map[string]any{"alreadyExists": true, "entryId": conflict.EntryID, "message": conflict.Message})
	}
	if err != nil {
		return mcpgo.NewToolResultError(err.Error()), nil
	}
	resp, err := h.journalDetailJSON(ctx, e, h.localTZ())
	if err != nil {
		return mcpJSON(map[string]any{"id": e.ID, "scope": e.Scope})
	}
	return mcpJSON(resp)
}

func (h *Handlers) mcpAssignStrategy(ctx context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	eid, err := req.RequireInt("entryId")
	if err != nil {
		return mcpgo.NewToolResultError("entryId is required: a journal entry id, from list_journal or prepare_day (not a trade id)"), nil
	}
	sid, err := req.RequireInt("strategyId")
	if err != nil {
		return mcpgo.NewToolResultError("strategyId is required"), nil
	}
	assigned, err := h.assignStrategyIfUnset(ctx, int64(eid), int64(sid))
	if err != nil {
		return mcpgo.NewToolResultError(err.Error()), nil
	}
	return mcpJSON(map[string]any{"entryId": eid, "strategyId": sid, "assigned": assigned})
}

func (h *Handlers) mcpSetTag(ctx context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	eid, err := req.RequireInt("entryId")
	if err != nil {
		return mcpgo.NewToolResultError("entryId is required: a journal entry id, from list_journal or prepare_day (not a trade id)"), nil
	}
	tag, err := req.RequireString("tag")
	if err != nil {
		return mcpgo.NewToolResultError("tag is required"), nil
	}
	assigned, err := h.assignTagIfUnset(ctx, int64(eid), tag)
	if err != nil {
		return mcpgo.NewToolResultError(err.Error()), nil
	}
	return mcpJSON(map[string]any{"entryId": eid, "tag": tag, "assigned": assigned})
}

func (h *Handlers) mcpAddLabels(ctx context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	eid, err := req.RequireInt("entryId")
	if err != nil {
		return mcpgo.NewToolResultError("entryId is required: a journal entry id, from list_journal or prepare_day (not a trade id)"), nil
	}
	mistakes, emotions := mcpStringSlice(req, "mistakes"), mcpStringSlice(req, "emotions")
	if len(mistakes) == 0 && len(emotions) == 0 {
		return mcpgo.NewToolResultError("nothing to add: pass mistakes and/or emotions"), nil
	}
	labels, err := h.addLabels(ctx, int64(eid), mistakes, emotions)
	if errors.Is(err, journal.ErrNotFound) {
		return mcpgo.NewToolResultError("entry not found"), nil
	}
	if err != nil {
		return mcpgo.NewToolResultError(err.Error()), nil
	}
	return mcpJSON(map[string]any{"entryId": eid, "labels": labelsOut(labels)})
}

func (h *Handlers) mcpAppendNote(ctx context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	id, err := req.RequireInt("entryId")
	if err != nil {
		return mcpgo.NewToolResultError("entryId is required: a journal entry id, from list_journal or prepare_day (not a trade id)"), nil
	}
	note := strings.TrimSpace(req.GetString("note", ""))
	if note == "" {
		return mcpgo.NewToolResultError("note is empty"), nil
	}
	e, err := h.rq().GetJournalEntryByID(ctx, models.GetJournalEntryByIDParams{ID: int64(id), UserID: userIDPtr(ctx)})
	if errors.Is(err, sql.ErrNoRows) {
		return mcpgo.NewToolResultError("entry not found"), nil
	}
	if err != nil {
		return mcpgo.NewToolResultError("could not load entry"), nil
	}
	note = h.mcpNoteLesson(ctx, e, note)
	if err := h.appendOrSeedJournalNote(ctx, e, note); err != nil {
		return mcpgo.NewToolResultError("could not append note"), nil
	}
	return mcpJSON(map[string]any{"id": e.ID, "appended": true})
}

// ---- small arg helpers (MCP args arrive as JSON: numbers are float64) ----

func mcpJSON(v any) (*mcpgo.CallToolResult, error) {
	res, err := mcpgo.NewToolResultJSON(v)
	if err != nil {
		return mcpgo.NewToolResultError("could not encode result"), nil
	}
	return res, nil
}

func mcpOptString(req mcpgo.CallToolRequest, key string) *string {
	v, ok := req.GetArguments()[key]
	if !ok {
		return nil
	}
	if s, ok := v.(string); ok {
		if s = strings.TrimSpace(s); s != "" {
			return &s
		}
	}
	return nil
}

func mcpOptInt(req mcpgo.CallToolRequest, key string) *int64 {
	v, ok := req.GetArguments()[key]
	if !ok || v == nil {
		return nil
	}
	if n, ok := toInt64(v); ok {
		return &n
	}
	return nil
}

func mcpInt64Slice(req mcpgo.CallToolRequest, key string) []int64 {
	raw, ok := req.GetArguments()[key].([]any)
	if !ok {
		return nil
	}
	out := make([]int64, 0, len(raw))
	for _, x := range raw {
		if n, ok := toInt64(x); ok {
			out = append(out, n)
		}
	}
	return out
}

// mcpStringSlice reads an array-of-strings argument; non-string items and
// blanks are dropped (the service validates the keys that remain).
func mcpStringSlice(req mcpgo.CallToolRequest, key string) []string {
	raw, ok := req.GetArguments()[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, x := range raw {
		if str, ok := x.(string); ok {
			if str = strings.TrimSpace(str); str != "" {
				out = append(out, str)
			}
		}
	}
	return out
}

// toInt64 coerces a JSON-decoded tool argument to int64. MCP args usually arrive
// as float64, but be tolerant of clients that encode numbers as json.Number, a
// plain int, or a numeric string, so e.g. an array of trade ids can't silently
// come back empty (which previously read as "no owned trades").
func toInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i, true
		}
	case string:
		if i, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64); err == nil {
			return i, true
		}
	}
	return 0, false
}

// mcpDays reads day / from / to as trading-timezone midnights, the end one
// day past the last. The keywords today, yesterday and last work everywhere;
// anything else that is no date is an error, not "no filter": a list of the
// whole log would read like the answer.
func (h *Handlers) mcpDays(ctx context.Context, req mcpgo.CallToolRequest) (from, toExclusive *time.Time, err error) {
	tz := h.localTZ()
	fromStr, toStr := req.GetString("from", ""), req.GetString("to", "")
	if day := req.GetString("day", ""); day != "" {
		fromStr, toStr = day, day
	}
	parse := func(name, v string) (*time.Time, error) {
		if strings.TrimSpace(v) == "" {
			return nil, nil
		}
		t, err := time.ParseInLocation("2006-01-02", h.resolveDayKeyword(ctx, v, tz), tz)
		if err != nil {
			return nil, badInput("bad %s %q; expected YYYY-MM-DD, today, yesterday or last", name, v)
		}
		return &t, nil
	}
	if from, err = parse("from", fromStr); err != nil {
		return nil, nil, err
	}
	to, err := parse("to", toStr)
	if err != nil {
		return nil, nil, err
	}
	if to != nil {
		if from != nil && to.Before(*from) {
			return nil, nil, badInput("to is before from")
		}
		end := to.AddDate(0, 0, 1)
		toExclusive = &end
	}
	return from, toExclusive, nil
}

// mcpEnum reads an optional argument that must be one of allowed.
func mcpEnum(req mcpgo.CallToolRequest, key string, allowed ...string) (string, error) {
	v := strings.TrimSpace(req.GetString(key, ""))
	if v == "" || slices.Contains(allowed, v) {
		return v, nil
	}
	return "", badInput("bad %s %q; expected %s", key, v, strings.Join(allowed, ", "))
}

// mcpID reads a required id. alias is the name the same id goes by in the
// other tools (get_trade takes id, get_chart_image takes tradeId); it is
// accepted because it names the namespace. A bare id is never accepted where
// a named one is asked for: it could belong to anything.
func mcpID(req mcpgo.CallToolRequest, name, alias, from string) (int64, error) {
	for _, key := range []string{name, alias} {
		if key == "" {
			continue
		}
		if v := mcpOptInt(req, key); v != nil {
			return *v, nil
		}
	}
	return 0, badInput("%s is required: %s", name, from)
}

// mcpImageSchema is one inline image of create_strategy / update_strategy.
var mcpImageSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"name": map[string]any{"type": "string", "description": "What the body calls it in ![caption](name); also the alt text when appended."},
		"data": map[string]any{"type": "string", "description": "The image, base64 (a data: URL is accepted): PNG, JPEG, GIF, WebP or SVG; the type is read from the bytes. server_info.imageTypes is the live list."},
	},
	"required": []string{"data"},
}
