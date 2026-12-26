package handlers

import (
	"net/http"

	"github.com/w4jnl/trading-journal/internal/auth"
)

// Register mounts every page, partial and form of the web app, one function
// per area. The mux sits behind sign-in and CSRF (cmd/server); /api/v1 has
// its own mux (APIMux) and /mcp its own handler.
func (h *Handlers) Register(mux *http.ServeMux) {
	h.registerTrading(mux)
	h.registerLibrary(mux)
	h.registerSettings(mux)
	h.registerJournal(mux)
	h.registerStats(mux)
	h.registerMarket(mux)
	h.registerAdmin(mux)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/dashboard", http.StatusFound)
	})
}

// admin gates one handler: 403 for everyone else, also by a guessed URL.
func admin(f http.HandlerFunc) http.Handler { return auth.RequireAdmin(f) }

// registerTrading: the import, the trade log with its sheets, the charts, accounts and commissions.
func (h *Handlers) registerTrading(mux *http.ServeMux) {
	mux.HandleFunc("GET /import", h.ImportPage)
	mux.HandleFunc("POST /import/upload", h.ImportUpload)
	mux.HandleFunc("POST /import/assign", h.ImportAssign)
	mux.HandleFunc("GET /trades", h.TradesPage)
	mux.HandleFunc("GET /trades/export.csv", h.TradesExportCSV)
	mux.HandleFunc("GET /trades/{id}", h.TradeDetail)
	mux.HandleFunc("GET /trades/sets/{id}", h.TradeSetDetail)
	mux.HandleFunc("POST /trades/sets/{id}/journal", h.TradeSetJournal)
	mux.HandleFunc("POST /trades/sets/{id}/plan", h.TradeSetPlanSave)
	mux.HandleFunc("POST /trades/{id}/journal", h.TradeJournalSave)
	mux.HandleFunc("POST /trades/{id}/plan", h.TradePlanSave)
	// An open position (no trade row yet) as a sheet, with its plan.
	mux.HandleFunc("GET /positions/{account}/{symbol}", h.PositionSheet)
	mux.HandleFunc("POST /positions/{account}/{symbol}/plan", h.PositionPlanSave)
	// The AI's stop and target on the open position: a background task the
	// sheet polls; nothing is written until the trader applies it.
	mux.HandleFunc("POST /positions/{account}/{symbol}/suggest", h.PositionSuggestStart)
	mux.HandleFunc("POST /positions/{account}/{symbol}/suggest/apply", h.PositionSuggestApply)
	mux.HandleFunc("POST /positions/{account}/{symbol}/suggest/dismiss", h.PositionSuggestDismiss)
	// Trade-replay charts (JSON) for the trade-detail + journal views.
	mux.HandleFunc("GET /charts/trade/{id}", h.ChartTrade)
	mux.HandleFunc("GET /charts/group/{id}", h.ChartGroup)
	mux.HandleFunc("GET /charts/set/{id}", h.ChartSet)
	mux.HandleFunc("GET /charts/day/{date}", h.ChartDay)
	mux.HandleFunc("GET /charts/week/{week}", h.ChartWeek)
	mux.HandleFunc("GET /accounts", h.AccountsPage)
	mux.HandleFunc("GET /reconcile/copy", h.CopyReconcilePage)
	mux.HandleFunc("POST /accounts/save", h.AccountsBulkSave)
	mux.HandleFunc("POST /accounts/new", h.AccountsCreate)
	// Admin-only: the alert card's catch-up for captured email fills whose
	// account exists but whose orders were never booked (it writes into other
	// users' accounts). Claiming an unowned ref creates the claimant's own
	// account, so every user may.
	mux.Handle("POST /accounts/email-fills/retry", admin(h.AccountsRetryEmailFills))
	mux.HandleFunc("POST /accounts/email-fills/claim", h.AccountsClaimEmailRef)
	mux.HandleFunc("POST /accounts/recompute", h.AccountsRecomputeAll)
	mux.HandleFunc("POST /accounts/{id}/reassign", h.AccountsReassign)
	mux.HandleFunc("POST /accounts/{id}/delete", h.AccountsDelete)
	mux.HandleFunc("POST /accounts/{id}/balances", h.AccountsAddBalance)
	mux.HandleFunc("POST /accounts/{id}/clone", h.AccountsClone)
	mux.HandleFunc("POST /accounts/{id}/confirm", h.AccountsConfirm)
	mux.HandleFunc("POST /accounts/confirm-all", h.AccountsConfirmAll)
	mux.HandleFunc("POST /accounts/{id}/refetch", h.AccountsRefetch)
	mux.HandleFunc("POST /accounts/{id}/livesync-reset", h.AccountsLivesyncReset)
	mux.HandleFunc("POST /balances/{anchor_id}/delete", h.BalanceDelete)
	mux.HandleFunc("POST /accounts/{id}", h.AccountUpdate)
	// Commissions + instruments: everyone can view, only admins can modify.
	mux.HandleFunc("GET /commissions", h.CommissionsPage)
	mux.Handle("POST /commissions/save", admin(h.CommissionsBulkSave))
	mux.Handle("POST /commissions/rates/new", admin(h.CommissionsRateCreate))
	mux.Handle("POST /commissions/rates/delete", admin(h.CommissionsRateDelete))
	mux.Handle("POST /commissions/classes/new", admin(h.CommissionsClassCreate))
}

// registerLibrary: the per-user journal templates and strategies.
func (h *Handlers) registerLibrary(mux *http.ServeMux) {
	// Library: per-user journal templates + trading strategies.
	mux.HandleFunc("GET /library", h.LibraryPage)
	mux.HandleFunc("POST /library/templates", h.TemplateCreate)
	mux.HandleFunc("POST /library/templates/{id}", h.TemplateUpdate)
	mux.HandleFunc("POST /library/templates/{id}/clone", h.TemplateClone)
	mux.HandleFunc("POST /library/templates/{id}/delete", h.TemplateDelete)
	mux.HandleFunc("POST /library/strategies", h.StrategyCreate)
	mux.HandleFunc("POST /library/strategies/{id}", h.StrategyUpdate)
	mux.HandleFunc("POST /library/strategies/{id}/delete", h.StrategyDelete)
	mux.HandleFunc("POST /library/strategies/{id}/archive", h.StrategyArchive)
	mux.HandleFunc("POST /library/strategies/{id}/unarchive", h.StrategyUnarchive)
	mux.HandleFunc("POST /library/strategies/{id}/draft", h.StrategyDraftStart)
	mux.HandleFunc("POST /library/strategies/{id}/draft/apply", h.StrategyDraftApply)
	mux.HandleFunc("POST /library/strategies/{id}/draft/discard", h.StrategyDraftDiscard)
	mux.HandleFunc("POST /library/strategies/discover", h.StrategyDiscoverStart)
	mux.HandleFunc("POST /library/strategies/discover/create", h.StrategyDiscoverCreate)
	mux.HandleFunc("POST /library/strategies/discover/discard", h.StrategyDiscoverDiscard)
	mux.HandleFunc("GET /ai/tasks/status", h.AITaskStatus)
	mux.HandleFunc("POST /library/playbook", h.PlaybookSave)
}

// registerSettings: settings, keys, connected apps and the OAuth consent.
func (h *Handlers) registerSettings(mux *http.ServeMux) {
	// Settings: per-user API key management (session + CSRF chain).
	mux.HandleFunc("GET /settings", h.SettingsPage)
	mux.HandleFunc("POST /settings/api-keys", h.APIKeyCreate)
	mux.HandleFunc("POST /settings/devices/pair", h.SettingsPairStart)
	mux.HandleFunc("POST /settings/api-keys/{id}/revoke", h.APIKeyRevoke)
	mux.HandleFunc("POST /settings/api-keys/{id}/delete", h.APIKeyDelete)
	// Connected apps (OAuth grants for /mcp): revoke cuts the app off at once.
	mux.HandleFunc("POST /settings/oauth/{id}/revoke", h.OAuthGrantRevoke)
	mux.HandleFunc("POST /settings/oauth/{id}/delete", h.OAuthGrantDelete)
	// In-app API reference (API.md rendered) + a session-auth alias for the
	// OpenAPI document so the page's link works in a browser; /api/v1/openapi.json
	// itself stays key-gated for machines.
	mux.HandleFunc("GET /settings/api-docs", h.APIDocsPage)
	// OAuth consent (mcp.oauth): on the session/proxy chain on purpose - the
	// human must be signed in (Authelia / local session) so the grant binds to
	// the right journal user. The reverse proxy must NOT bypass Authelia here.
	mux.HandleFunc("GET /oauth/authorize", h.OAuthAuthorizePage)
	mux.HandleFunc("POST /oauth/authorize", h.OAuthAuthorizeApprove)
	mux.HandleFunc("GET /settings/api-docs/openapi.json", h.APIOpenAPI)
	mux.HandleFunc("POST /settings/language", h.SettingsLanguageSave)
	mux.HandleFunc("POST /settings/opening-balance", h.SettingsOpeningBalanceSave)
	mux.HandleFunc("POST /settings/ai", h.SettingsAISave)
	mux.HandleFunc("POST /settings/ai/test", h.SettingsAITest)
	mux.HandleFunc("POST /settings/ai/delete", h.SettingsAIDelete)
	mux.HandleFunc("POST /settings/ai/models", h.SettingsAIModels)
	mux.HandleFunc("POST /settings/ai/tiers", h.SettingsAITiersSave)
	mux.HandleFunc("POST /settings/ai/chart", h.SettingsAIChartSave)
	mux.HandleFunc("POST /settings/ai/autoplan", h.SettingsAIAutoPlanSave)
	mux.HandleFunc("POST /settings/ai/profile", h.SettingsAIProfileSave)
	mux.HandleFunc("POST /settings/guardrail", h.SettingsGuardrailSave)
	mux.HandleFunc("POST /settings/mw-address", h.SettingsMWAddressSave)
	mux.HandleFunc("POST /settings/levels", h.SettingsLevelsSave)
	mux.HandleFunc("POST /settings/account-visibility", h.SettingsAccountVisibilitySave)
	mux.HandleFunc("POST /settings/topstepx", h.SettingsTopstepxSave)
	mux.HandleFunc("POST /settings/topstepx/test", h.SettingsTopstepxTest)
	mux.HandleFunc("POST /settings/topstepx/delete", h.SettingsTopstepxDelete)
	mux.HandleFunc("POST /settings/ibkr/gateways", h.SettingsIbkrGatewayCreate)
	mux.HandleFunc("POST /settings/ibkr/gateways/{id}/test", h.SettingsIbkrGatewayTest)
	mux.HandleFunc("POST /settings/ibkr/gateways/{id}/toggle", h.SettingsIbkrGatewayToggle)
	mux.HandleFunc("POST /settings/ibkr/gateways/{id}/delete", h.SettingsIbkrGatewayDelete)
}

// registerJournal: the digest, the journal in every scope, and the AI reviews.
func (h *Handlers) registerJournal(mux *http.ServeMux) {
	mux.HandleFunc("GET /digest", h.DigestPage)
	mux.HandleFunc("GET /digest.md", h.DigestMarkdown)
	mux.HandleFunc("GET /journal", h.JournalFeed)
	mux.HandleFunc("GET /journal/export.md", h.JournalExportMarkdown)
	mux.HandleFunc("GET /journal/export.pdf", h.JournalExportPDF)
	mux.HandleFunc("GET /journal/templates", h.JournalTemplatesList)
	mux.HandleFunc("GET /journal/recent", h.JournalRecentList)
	mux.HandleFunc("POST /journal/preview", h.JournalPreview)
	mux.HandleFunc("POST /journal/attachments", h.JournalAttachmentUpload)
	mux.HandleFunc("GET /journal/attachments/{id}", h.JournalAttachmentServe)
	mux.HandleFunc("POST /journal/plan/{date}", h.DayPlanSave)
	mux.HandleFunc("POST /journal/coach/{date}", h.JournalCoachLabel)
	mux.HandleFunc("POST /journal/plan/{date}/draft", h.DayPlanDraft)
	mux.HandleFunc("POST /journal/plan/{date}/draft/discard", h.DayPlanDraftDiscard)
	mux.HandleFunc("GET /journal/lessons", h.LessonsPage)
	mux.HandleFunc("POST /nudges/take", h.NudgesTake)
	mux.HandleFunc("POST /journal/lessons/learned", h.LessonsLearned)
	mux.HandleFunc("GET /journal/week/{week}", h.WeekJournalPage)
	mux.HandleFunc("POST /journal/week/{week}", h.WeekJournalSave)
	mux.HandleFunc("POST /journal/week/{week}/delete", h.WeekJournalDelete)
	mux.HandleFunc("GET /journal/trade/{id}", h.JournalTradePage)
	// Re-fetch a trade/group entry's gamma-context block (engine update 009:
	// outage gaps get backfilled with reconstructed rows after the fact).
	mux.HandleFunc("POST /journal/{id}/gex/refresh", h.JournalGexRefresh)
	mux.HandleFunc("POST /journal/group/new", h.GroupJournalCreate)
	mux.HandleFunc("GET /journal/group/{id}", h.GroupJournalPage)
	mux.HandleFunc("POST /journal/group/{id}", h.GroupJournalSave)
	mux.HandleFunc("POST /journal/group/{id}/delete", h.GroupJournalDelete)
	mux.HandleFunc("POST /journal/group/{id}/link", h.GroupJournalLink)
	mux.HandleFunc("POST /journal/group/{id}/unlink", h.GroupJournalUnlink)
	mux.HandleFunc("GET /journal/{date}", h.JournalPage)
	mux.HandleFunc("POST /journal/{date}", h.JournalSave)
	// In-app AI analysis (handlers 404 when ai.enabled is false).
	mux.HandleFunc("POST /ai/day/{date}", h.AIDayStart)
	mux.HandleFunc("GET /ai/day/{date}/status", h.AIDayStatus)
	mux.HandleFunc("POST /ai/day/{date}/cancel", h.AIDayCancel)
	mux.HandleFunc("POST /ai/entry/{id}", h.AIAnalyzeEntry)
	mux.HandleFunc("POST /ai/trade/{id}", h.AIAnalyzeTrade)
	mux.HandleFunc("POST /ai/set/{id}", h.AIAnalyzeSet)
	mux.HandleFunc("POST /ai/note/day/{date}", h.AIAnalyzeDayNote)
	mux.HandleFunc("POST /ai/note/week/{week}", h.AIAnalyzeWeekNote)
	mux.HandleFunc("GET /ai/review/{id}", h.AIReviewStatus)
	mux.HandleFunc("POST /entries/{id}/tag", h.EntryTagSave)
	mux.HandleFunc("POST /journal/suggestions/{id}", h.JournalSuggestion)
}

// registerStats: calendar, dashboard, analytics and the live-refresh poll.
func (h *Handlers) registerStats(mux *http.ServeMux) {
	mux.HandleFunc("GET /calendar", h.CalendarPage)
	mux.HandleFunc("GET /dashboard", h.DashboardPage)
	mux.HandleFunc("GET /analytics", h.AnalyticsPage)
	mux.HandleFunc("GET /analytics/lab", h.LabPage)
	mux.HandleFunc("POST /analytics/lab/explain", h.LabExplain)
	mux.HandleFunc("GET /data/version", h.DataVersion)
}

// registerMarket: levels, open-interest dashboards and gamma.
func (h *Handlers) registerMarket(mux *http.ServeMux) {
	// The day map: reference levels per market and trading day.
	mux.HandleFunc("GET /levels", h.LevelsPage)
	mux.HandleFunc("GET /levels/data/{market}", h.LevelsData)
	mux.HandleFunc("GET /levels/version/{market}", h.LevelsVersion)
	mux.HandleFunc("POST /levels/view", h.LevelsViewSave)
	mux.HandleFunc("POST /levels/{market}/plan", h.LevelsToPlan)
	mux.HandleFunc("GET /levels/{market}", h.LevelsPage)
	mux.HandleFunc("GET /oi", h.OIDashboardPage)
	mux.HandleFunc("GET /oi/{date}", h.OIDashboardPage)
	mux.HandleFunc("GET /oi/file/{name}", h.OIDashboardFile)
	// Gamma-exposure view (handlers 404 when gex is disabled). /gex/data
	// feeds the page's scrub slider with per-moment JSON.
	mux.HandleFunc("GET /gex", h.GEXPage)
	mux.HandleFunc("GET /gex/exposure", h.GEXExposurePage)
	mux.HandleFunc("GET /gex/exposure/{market}", h.GEXExposurePage)
	mux.HandleFunc("GET /gex/exposure/data/{market}", h.GEXExposureData)
	mux.HandleFunc("POST /gex/viewstate", h.GEXViewStateSave)
	mux.HandleFunc("GET /gex/data/{market}", h.GEXData)
	mux.HandleFunc("GET /gex/history/{market}", h.GEXHistory)
	mux.HandleFunc("POST /gex/analyze/{market}", h.GEXAnalyze)
	mux.HandleFunc("GET /gex/{market}", h.GEXPage)
}

// registerAdmin: what only an admin may do; RequireAdmin wraps each handler.
func (h *Handlers) registerAdmin(mux *http.ServeMux) {
	// Admin user management. RequireAdmin wraps each handler so non-admins
	// get 403 even if they guess the URL. Act-as endpoints live in the
	// same admin namespace because they're scoped by admin privilege.
	mux.Handle("GET /admin/users", admin(h.AdminUsersPage))
	mux.Handle("POST /admin/users", admin(h.AdminUsersCreate))
	mux.Handle("POST /admin/users/{id}/reset", admin(h.AdminUsersResetPassword))
	mux.Handle("POST /admin/users/{id}/admin", admin(h.AdminUsersToggleAdmin))
	mux.Handle("POST /admin/users/{id}/active", admin(h.AdminUsersToggleActive))
	mux.Handle("POST /admin/users/{id}/delete", admin(h.AdminUsersDelete))
	mux.Handle("POST /admin/act-as/{id}", admin(h.AdminActAsStart))
	mux.HandleFunc("POST /admin/act-as/clear", h.AdminActAsClear)
	// Admin market-data: review chart-cache coverage and backfill gaps.
	mux.Handle("GET /admin/transactions", admin(h.AdminTransactionsPage))
	mux.Handle("POST /admin/transactions", admin(h.AdminTransactionCreate))
	mux.Handle("POST /admin/transactions/save", admin(h.AdminTransactionsBulkSave))
	mux.Handle("POST /admin/transactions/trades/save", admin(h.AdminTransactionsTradesSave))
	mux.Handle("GET /admin/status", admin(h.AdminStatusPage))
	mux.Handle("GET /admin/market-data", admin(h.AdminMarketDataPage))
	mux.Handle("POST /admin/market-data/backfill", admin(h.AdminMarketDataBackfill))
	// Bulk re-read of gamma-context blocks after the engine repairs or
	// backfills history (update 010 recomputed every session since 2026-09-29).
	mux.Handle("POST /admin/market-data/gex-refresh", admin(h.AdminGexRefresh))
}
