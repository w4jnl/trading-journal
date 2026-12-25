package handlers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/w4jnl/trading-journal/internal/excursion"
	"github.com/w4jnl/trading-journal/internal/models"
	"github.com/w4jnl/trading-journal/internal/positions"
)

// ---- Trade projections (camelCase; we never serialize tradeRow / sqlc model
// structs directly - they're snake_case) ----

// apiTradeCore is what every trade object carries, in the list and in the
// detail; the two add their own fields around it.
type apiTradeCore struct {
	ID         int64      `json:"id"`
	AccountID  int64      `json:"accountId"`
	Account    string     `json:"account"`
	Firm       *string    `json:"firm"`
	Symbol     string     `json:"symbol"`
	SymbolRoot string     `json:"symbolRoot"`
	Direction  string     `json:"direction"`
	Qty        float64    `json:"qty"`
	EntryPrice float64    `json:"entryPrice"`
	ExitPrice  *float64   `json:"exitPrice"`
	TickSize   *float64   `json:"tickSize"` // the instrument's price step, for formatting; null on a stub
	EntryTime  time.Time  `json:"entryTime"`
	ExitTime   *time.Time `json:"exitTime"`
	GrossPnl   *float64   `json:"grossPnl"`
	Commission *float64   `json:"commission"`
	NetPnl     *float64   `json:"netPnl"`
	// The trade's plan and the R multiple it yields (net / planned risk);
	// null without a plan.
	PlannedStop   *float64 `json:"plannedStop"`
	PlannedRisk   *float64 `json:"plannedRisk"`
	PlannedTarget *float64 `json:"plannedTarget"`
	RMultiple     *float64 `json:"r"`
	// The price path while open (internal/excursion), null until measured
	// from cached bars: heat and best-seen in money and points, the share
	// of the best move the exit kept, and the bar size it was read from.
	Mae            *float64 `json:"mae"`
	Mfe            *float64 `json:"mfe"`
	MaePoints      *float64 `json:"maePoints"`
	MfePoints      *float64 `json:"mfePoints"`
	ExitEfficiency *float64 `json:"exitEfficiency"`
	ExcursionBars  *string  `json:"excursionBars"`
	// Copy set (internal/copyset): copies of one decision across accounts
	// share a setId; null for a decision of its own.
	SetID      *int64 `json:"setId"`
	SetSize    int64  `json:"setSize"`
	Status     string `json:"status"`
	HasJournal bool   `json:"hasJournal"`
	JournalTag string `json:"journalTag,omitempty"`
	GroupCount int64  `json:"groupCount"`
}

type apiTradeRow struct {
	apiTradeCore
	Retired bool `json:"retired"`
}

type apiExecution struct {
	Time  time.Time `json:"time"`
	Side  string    `json:"side"` // buy|sell
	Role  string    `json:"role"` // entry|exit
	Qty   float64   `json:"qty"`  // qty of this fill attributed to the trade
	Price float64   `json:"price"`
}

type apiTradeDetail struct {
	apiTradeCore
	BrokerTradeID  *string        `json:"brokerTradeId"`
	JournalEntryID *int64         `json:"journalEntryId"`
	Executions     []apiExecution `json:"executions"`
	Chart          *chartEnvelope `json:"chart,omitempty"`
	ChartPng       string         `json:"chartPng"`
}

// apiExitEfficiency is excursion.Efficiency over nullable columns.
func apiExitEfficiency(direction string, entry float64, exit, mfe *float64) *float64 {
	if exit == nil || mfe == nil {
		return nil
	}
	return excursion.Efficiency(direction, entry, *exit, *mfe)
}

// apiTradeCoreFrom projects a trade; ticks holds each symbol root's tick
// size. Numbers are rounded here, at the boundary: an average price or a sum
// carries binary dust (29663.416666666668) that a client would show and a
// model would quote.
func apiTradeCoreFrom(t tradeRow, ticks map[string]*float64) apiTradeCore {
	return apiTradeCore{
		ID: t.ID, AccountID: t.AccountID, Account: t.AccountName, Firm: t.AccountFirm,
		Symbol: t.Symbol, SymbolRoot: t.SymbolRoot, Direction: t.Direction, Qty: t.Qty,
		EntryPrice: roundPrice(t.EntryPrice), ExitPrice: roundPtr(t.ExitPrice, roundPrice), TickSize: ticks[t.SymbolRoot],
		EntryTime: t.EntryTime, ExitTime: t.ExitTime, Status: t.Status,
		GrossPnl: roundPtr(t.GrossPnl, roundMoney), Commission: roundPtr(t.Commission, roundMoney), NetPnl: roundPtr(t.NetPnl, roundMoney),
		PlannedStop: t.PlannedStop, PlannedRisk: roundPtr(t.PlannedRisk, roundMoney), PlannedTarget: t.PlannedTarget,
		RMultiple: roundPtr(positions.RMultiple(t.NetPnl, t.PlannedRisk), roundRatio),
		Mae:       roundPtr(t.MaePnl, roundMoney), Mfe: roundPtr(t.MfePnl, roundMoney),
		MaePoints: roundPtr(t.MaePoints, roundPrice), MfePoints: roundPtr(t.MfePoints, roundPrice), ExcursionBars: t.ExcursionTf,
		ExitEfficiency: roundPtr(apiExitEfficiency(t.Direction, t.EntryPrice, t.ExitPrice, t.MfePoints), roundRatio),
		SetID:          t.SetID, SetSize: t.SetSize,
		HasJournal: t.HasJournal, JournalTag: t.JournalTag, GroupCount: t.GroupCount,
	}
}

func apiTradeRowFrom(t tradeRow, ticks map[string]*float64) apiTradeRow {
	return apiTradeRow{apiTradeCore: apiTradeCoreFrom(t, ticks), Retired: t.AccountRetired}
}

// instrumentTicks maps each symbol root to its tick size (nil on a stub).
func (h *Handlers) instrumentTicks(ctx context.Context) (map[string]*float64, error) {
	rows, err := h.rq().ListInstruments(ctx)
	if err != nil {
		return nil, fmt.Errorf("list instruments: %w", err)
	}
	out := make(map[string]*float64, len(rows))
	for _, r := range rows {
		out[r.SymbolRoot] = r.TickSize
	}
	return out, nil
}

// tradesPage is one page of the trade list, the shape GET /trades and the
// MCP list_trades share. limit, offset and count say the same as page in the
// journal list's terms, so one paging loop can read both.
func (h *Handlers) tradesPage(ctx context.Context, f tradeFilters) (map[string]any, error) {
	rows, err := listTradesFiltered(ctx, h.rdb(), f)
	if err != nil {
		return nil, fmt.Errorf("list trades: %w", err)
	}
	total, err := countTradesFiltered(ctx, h.rdb(), f)
	if err != nil {
		return nil, fmt.Errorf("count trades: %w", err)
	}
	ticks, err := h.instrumentTicks(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]apiTradeRow, 0, len(rows))
	for _, t := range rows {
		items = append(items, apiTradeRowFrom(t, ticks))
	}
	pages := max(int((total+tradesPageSize-1)/tradesPageSize), 1)
	return map[string]any{
		"items": items,
		"page": map[string]any{"page": f.Page, "pageSize": tradesPageSize, "pages": pages, "total": total,
			"limit": tradesPageSize, "offset": (f.Page - 1) * tradesPageSize, "count": len(items)},
	}, nil
}

// APITradesList: GET /api/v1/trades - filtered, paged (page size 50). Reuses the
// same filter parsing + dynamic-WHERE path as the HTML /trades page, so the API
// honors symbol_root / direction / outcome / from / to / account_id / page.
func (h *Handlers) APITradesList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// Refused before the sync: a caller with a typo should not wait for the
	// brokers to hear about it.
	if err := h.checkTradeQuery(r); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	h.syncForAPIRead(ctx, apiWantsRefresh(r))
	f, err := h.parseTradeFilters(r)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not resolve the filters")
		return
	}
	out, err := h.tradesPage(ctx, f)
	if err != nil {
		h.logger().Error("api trades", "err", err)
		writeJSONError(w, http.StatusInternalServerError, "could not list trades")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// APITradeDetail: GET /api/v1/trades/{id} - one trade with its fills, linked
// journal entry id (if any), group count, and cached chart data.
func (h *Handlers) APITradeDetail(w http.ResponseWriter, r *http.Request) {
	h.nudgeSyncFromAPI(r.Context())
	id, ok := apiPathID(r)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "bad id")
		return
	}
	d, err := h.tradeDetail(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSONError(w, http.StatusNotFound, "trade not found")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not load trade")
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// tradeDetail assembles the full trade projection (fills, linked journal entry,
// group count, cached chart). Shared by the REST detail endpoint and the MCP
// get_trade tool. Returns sql.ErrNoRows when the trade isn't owned/found.
func (h *Handlers) tradeDetail(ctx context.Context, id int64) (apiTradeDetail, error) {
	t, err := h.rq().GetTradeByID(ctx, models.GetTradeByIDParams{ID: id, UserID: userID(ctx)})
	if err != nil {
		return apiTradeDetail{}, err
	}
	ticks, err := h.instrumentTicks(ctx)
	if err != nil {
		return apiTradeDetail{}, err
	}
	d := apiTradeDetail{
		apiTradeCore: apiTradeCoreFrom(tradeRow{
			ID: t.ID, AccountID: t.AccountID, AccountName: t.AccountName, AccountFirm: t.AccountFirm,
			Symbol: t.Symbol, SymbolRoot: t.SymbolRoot, Direction: t.Direction, Qty: t.Qty,
			EntryPrice: t.EntryPrice, ExitPrice: t.ExitPrice, EntryTime: t.EntryTime, ExitTime: t.ExitTime,
			GrossPnl: t.GrossPnl, Commission: t.Commission, NetPnl: t.NetPnl, Status: t.Status,
			PlannedStop: t.PlannedStop, PlannedRisk: t.PlannedRisk, PlannedTarget: t.PlannedTarget,
			MaePnl: t.MaePnl, MfePnl: t.MfePnl, MaePoints: t.MaePoints, MfePoints: t.MfePoints, ExcursionTf: t.ExcursionTf,
		}, ticks),
		BrokerTradeID: t.BrokerTradeID,
		ChartPng:      fmt.Sprintf("/api/v1/trades/%d/chart.png", id),
	}
	if ms, err := h.rq().GetTradeSetMembership(ctx, id); err == nil {
		sid := ms.SetID
		d.SetID, d.SetSize = &sid, ms.SetSize
	}
	if e, err := h.rq().GetJournalEntryByTradeID(ctx, &id); err == nil {
		d.HasJournal = true
		eid := e.ID
		d.JournalEntryID = &eid
		if e.Tag != nil {
			d.JournalTag = *e.Tag
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return apiTradeDetail{}, err
	}
	_ = h.rdb().QueryRowContext(ctx, "SELECT COUNT(*) FROM journal_entry_trades WHERE trade_id = ?", id).Scan(&d.GroupCount)
	execs, err := h.rq().ListExecutionsForTrade(ctx, id)
	if err != nil {
		return apiTradeDetail{}, err
	}
	d.Executions = make([]apiExecution, 0, len(execs))
	for _, e := range execs {
		d.Executions = append(d.Executions, apiExecution{Time: e.ExecTime, Side: e.Side, Role: e.Role, Qty: e.QtyUsed, Price: e.Price})
	}
	if h.MarketData != nil {
		if trades, err := loadOneTrade(ctx, h.rdb(), id); err == nil {
			env := h.buildChartEnvelope(ctx, trades, false) // cached bars only; no network
			d.Chart = &env
		}
	}
	return d, nil
}

// APITradeChartPNG: GET /api/v1/trades/{id}/chart.png - rendered candlestick PNG
// of the trade's chart (cached data only).
func (h *Handlers) APITradeChartPNG(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tz := h.localTZ()
	id, ok := apiPathID(r)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "bad id")
		return
	}
	if _, err := h.rq().GetTradeByID(ctx, models.GetTradeByIDParams{ID: id, UserID: userID(ctx)}); err != nil {
		writeJSONError(w, http.StatusNotFound, "trade not found")
		return
	}
	if h.MarketData == nil {
		writeJSONError(w, http.StatusNotFound, "charting is disabled")
		return
	}
	trades, err := loadOneTrade(ctx, h.rdb(), id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not load trade")
		return
	}
	env := h.buildChartEnvelope(ctx, trades, false) // cached bars only; never hits the network
	h.writeChartPNG(w, r, env, tz)
}
