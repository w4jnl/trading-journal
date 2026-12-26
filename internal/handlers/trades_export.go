package handlers

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// TradesExportCSV: GET /trades/export.csv - every closed trade the filters of
// /trades select, in the order the page lists them, one row per trade (also
// from the sets view; "Copy set" tells the copies of one decision apart from
// separate trades). Times are in the trading timezone.
func (h *Handlers) TradesExportCSV(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	filters, err := h.parseTradeFilters(r)
	if err != nil {
		h.serverError(w, fmt.Errorf("parse filters: %w", err))
		return
	}
	if _, err := h.showTargetedRetired(ctx, &filters); err != nil {
		h.serverError(w, err)
		return
	}
	where, args := buildWhere(filters, userID(ctx))
	rows, err := scanTradeRows(ctx, h.rdb(), tradeRowSelect+` WHERE `+where+` ORDER BY `+orderBySQL(filters), args...)
	if err != nil {
		h.serverError(w, fmt.Errorf("export trades: %w", err))
		return
	}
	strategies, err := h.tradeStrategyNames(ctx)
	if err != nil {
		h.serverError(w, fmt.Errorf("export strategies: %w", err))
		return
	}

	tz := h.localTZ()
	var buf bytes.Buffer
	c := csv.NewWriter(&buf)
	// Write errors stick to the writer; the Error check below sees them.
	_ = c.Write([]string{"Trade", "Account", "Firm", "Symbol", "Root", "Direction", "Qty",
		"Entry time", "Entry price", "Exit time", "Exit price", "Minutes held",
		"Gross P&L", "Commission", "Net P&L", "Planned stop", "Planned target", "Planned risk", "R",
		"MAE points", "MFE points", "Tag", "Strategy", "Copy set"})
	const stamp = "2006-01-02 15:04:05"
	for _, t := range rows {
		exit, held := "", ""
		if t.ExitTime != nil {
			exit = t.ExitTime.In(tz).Format(stamp)
			held = csvNum(t.ExitTime.Sub(t.EntryTime).Minutes(), 1e1)
		}
		ratio := ""
		if t.NetPnl != nil && t.PlannedRisk != nil && *t.PlannedRisk > 0 {
			ratio = csvNum(*t.NetPnl / *t.PlannedRisk, 1e2)
		}
		set := ""
		if t.SetID != nil {
			set = strconv.FormatInt(*t.SetID, 10)
		}
		_ = c.Write([]string{strconv.FormatInt(t.ID, 10), csvText(t.AccountName), csvText(derefStr(t.AccountFirm)), csvText(t.Symbol), csvText(t.SymbolRoot),
			t.Direction, csvNum(t.Qty, 1e8),
			t.EntryTime.In(tz).Format(stamp), csvNum(t.EntryPrice, 1e8), exit, csvPtr(t.ExitPrice, 1e8), held,
			csvPtr(t.GrossPnl, 1e2), csvPtr(t.Commission, 1e2), csvPtr(t.NetPnl, 1e2),
			csvPtr(t.PlannedStop, 1e8), csvPtr(t.PlannedTarget, 1e8), csvPtr(t.PlannedRisk, 1e2), ratio,
			csvPtr(t.MaePoints, 1e4), csvPtr(t.MfePoints, 1e4),
			t.JournalTag, csvText(strategies[t.ID]), set})
	}
	c.Flush()
	if err := c.Error(); err != nil {
		h.serverError(w, fmt.Errorf("write csv: %w", err))
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+tradesExportName(filters, h.now().In(tz))+`"`)
	if _, err := w.Write(buf.Bytes()); err != nil {
		h.logger().Debug("trades export: client gone", "err", err)
	}
}

func tradesExportName(f tradeFilters, now time.Time) string {
	switch {
	case f.FromDay != "" && f.ToDay != "":
		return "trades-" + f.FromDay + "_to_" + f.ToDay + ".csv"
	case f.FromDay != "":
		return "trades-from-" + f.FromDay + ".csv"
	case f.ToDay != "":
		return "trades-to-" + f.ToDay + ".csv"
	}
	return "trades-" + now.Format("2006-01-02") + ".csv"
}

// tradeStrategyNames maps the user's journaled trades to their strategy.
func (h *Handlers) tradeStrategyNames(ctx context.Context) (map[int64]string, error) {
	rows, err := h.rdb().QueryContext(ctx, `SELECT je.trade_id, s.name FROM journal_entries je
		JOIN strategies s ON s.id = je.strategy_id
		WHERE je.user_id = ? AND je.trade_id IS NOT NULL`, userID(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

func csvNum(v, scale float64) string { return strconv.FormatFloat(roundTo(v, scale), 'f', -1, 64) }

func csvPtr(v *float64, scale float64) string {
	if v == nil {
		return ""
	}
	return csvNum(*v, scale)
}

// csvText keeps a spreadsheet from running a name as a formula.
func csvText(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

// exportQuery is the page's query without what only the page needs.
func exportQuery(r *http.Request) string {
	q := r.URL.Query()
	for _, k := range []string{"view", "page", "fragment", "back"} {
		q.Del(k)
	}
	return q.Encode()
}
