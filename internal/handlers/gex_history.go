package handlers

import (
	"errors"
	"net/http"
	"time"

	"github.com/w4jnl/trading-journal/internal/gex"
	"github.com/w4jnl/trading-journal/internal/gexview"
)

// gexHistoryRange maps a range chip of the Gamma page's history chart to
// one engine query. Lookback is the calendar span asked for, generous for
// weekends and holidays; BuildHistory then keeps exactly Sessions sessions.
// Sessions 0 with no lookback is the engine's own default: the latest
// session's New York day.
type gexHistoryRange struct {
	Sessions int
	Step     string
	Lookback time.Duration
}

var gexHistoryRanges = map[string]gexHistoryRange{
	"today": {0, gex.HistoryStepGrid, 0},
	"5":     {5, gex.HistoryStepGrid, 12 * 24 * time.Hour},
	"20":    {20, gex.HistoryStepSession, 45 * 24 * time.Hour},
	"60":    {60, gex.HistoryStepSession, 110 * 24 * time.Hour},
	"120":   {120, gex.HistoryStepSession, 200 * 24 * time.Hour},
	"250":   {250, gex.HistoryStepSession, 400 * 24 * time.Hour},
	// Everything the engine holds: its session cap is 1100 days, and the
	// whole history (since 2026-07-30) is about 12 KB at one row a session.
	"all": {0, gex.HistoryStepSession, 1095 * 24 * time.Hour},
}

// GEXHistory serves GET /gex/history/{market}?range=today|5|20|60|120|250|all:
// the net
// GEX series for the history chart (engine update 013) with the live,
// repriced value from /v1/levels as its last point. An engine without the
// endpoint answers 404 and the page hides the chart; there is no
// per-point snapshot fallback. Other engine trouble is a 502 like the
// scrub data endpoint.
func (h *Handlers) GEXHistory(w http.ResponseWriter, r *http.Request) {
	if h.GEX == nil {
		http.NotFound(w, r)
		return
	}
	market, ok := gexMarketParam(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	key := r.URL.Query().Get("range")
	if key == "" {
		key = "5"
	}
	rng, ok := gexHistoryRanges[key]
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "range must be today, 5, 20, 60, 120, 250 or all")
		return
	}

	now := time.Now()
	q := gex.HistoryQuery{Step: rng.Step}
	if rng.Lookback > 0 {
		q.From = now.Add(-rng.Lookback)
		q.To = now.Add(time.Hour)
	}
	hist, err := h.GEX.History(r.Context(), market, q)
	switch {
	case errors.Is(err, gex.ErrNoHistory):
		writeJSONError(w, http.StatusNotFound, "the engine has no history endpoint (predates update 013)")
		return
	case err != nil:
		h.logger().Warn("gex history: fetch failed", "market", market, "range", key, "err", err)
		writeJSONError(w, http.StatusBadGateway, "gex-engine unreachable")
		return
	}
	// The live point is best effort: a chart of stored rows without a
	// "now" is still the chart.
	live, lerr := h.GEX.Levels(r.Context(), market)
	if lerr != nil {
		h.logger().Debug("gex history: live levels fetch failed", "market", market, "err", lerr)
		live = nil
	}
	writeJSON(w, http.StatusOK, gexview.BuildHistory(hist, live, rng.Sessions, now))
}
