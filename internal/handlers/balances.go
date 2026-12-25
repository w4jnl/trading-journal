package handlers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/w4jnl/trading-journal/internal/auth"
	"github.com/w4jnl/trading-journal/internal/models"
)

// BalanceAnchor is a user-stated balance at a specific date. Running balance
// at any later date = anchor.Balance + sum(net_pnl) over trades exited after
// the anchor up to that date.
type BalanceAnchor struct {
	ID         int64
	AccountID  int64
	AnchorDate time.Time
	Balance    float64
	Note       string
}

// AccountBalance is the computed running balance for an account, returned to
// the template. Known is false when the account has no anchors yet.
type AccountBalance struct {
	Known       bool
	Balance     float64
	AsOf        time.Time // the "today" date the balance was computed for
	LatestDate  time.Time // the latest anchor's anchor_date that drove the result
	HasNoChange bool      // true when no closed trades have exited since the anchor
	Anchors     []BalanceAnchor
}

// tradeDelta is one closed trade's effect on its account.
type tradeDelta struct {
	ExitTime time.Time // raw UTC timestamp; compared directly so the result is tz-independent
	NetPnL   float64
}

// balanceInputs is what every balance is computed from: each account's
// anchors and closed trades, both oldest first.
type balanceInputs struct {
	anchors map[int64][]BalanceAnchor
	deltas  map[int64][]tradeDelta
}

func (h *Handlers) loadBalanceInputs(ctx context.Context) (balanceInputs, error) {
	in := balanceInputs{anchors: map[int64][]BalanceAnchor{}, deltas: map[int64][]tradeDelta{}}
	anchorRows, err := h.Queries.ListBalanceAnchors(ctx, auth.MustUser(ctx).ID)
	if err != nil {
		return in, fmt.Errorf("list balance_anchors: %w", err)
	}
	for _, r := range anchorRows {
		in.anchors[r.AccountID] = append(in.anchors[r.AccountID], BalanceAnchor{
			ID: r.ID, AccountID: r.AccountID, AnchorDate: r.AnchorDate, Balance: r.Balance, Note: r.Note,
		})
	}
	tradeRows, err := h.Queries.ListClosedTradeDeltasOrdered(ctx, auth.MustUser(ctx).ID)
	if err != nil {
		return in, fmt.Errorf("list trades: %w", err)
	}
	for _, r := range tradeRows {
		if r.ExitTime == nil {
			continue
		}
		in.deltas[r.AccountID] = append(in.deltas[r.AccountID], tradeDelta{ExitTime: *r.ExitTime, NetPnL: r.NetPnl})
	}
	return in, nil
}

// loadBalances is the running balance of every anchored account at the
// moment today.
func (h *Handlers) loadBalances(ctx context.Context, today time.Time) (map[int64]AccountBalance, error) {
	in, err := h.loadBalanceInputs(ctx)
	if err != nil {
		return nil, err
	}
	return in.at(today, h.localTZ()), nil
}

// at computes the balances at one moment. An anchor is the balance at the
// start of its day: the trades closed that day come on top.
func (in balanceInputs) at(today time.Time, tz *time.Location) map[int64]AccountBalance {
	// We pick "most recent anchor at or before now" without rounding to a
	// calendar day. anchor_date was originally stored as midnight in the
	// creator's tz, so a viewer in a different tz would round it to a
	// different day and silently skip otherwise-valid trades on the
	// boundary.
	out := map[int64]AccountBalance{}
	for accountID, anchors := range in.anchors {
		var anchor BalanceAnchor
		forward := true
		found := false
		for _, a := range anchors {
			if !a.AnchorDate.After(today) {
				anchor = a
				found = true
			}
		}
		if !found {
			anchor = anchors[0]
			forward = false
		}

		var delta float64
		for _, td := range in.deltas[accountID] {
			if forward {
				// Sum every closed trade whose exit happened after the
				// anchor's stored moment and not after the asked moment:
				// the balance "as of" a day in the past must not carry
				// the trades since (the equity curve starts from it and
				// adds those days itself). Timestamp comparison only - no
				// dayStart() round-trip, so the result is the same whether
				// the viewer's tz is Chicago, Amsterdam, or UTC.
				if td.ExitTime.After(anchor.AnchorDate) && !td.ExitTime.After(today) {
					delta += td.NetPnL
				}
			} else {
				// Anchor is in the future. Subtract trades whose exit time
				// falls between now and the anchor's stored moment - this
				// branch only matters if such trades exist (system clock
				// vs stored exit_time), so in normal data it's a no-op.
				if td.ExitTime.After(today) && !td.ExitTime.After(anchor.AnchorDate) {
					delta -= td.NetPnL
				}
			}
		}

		out[accountID] = AccountBalance{
			Known:       true,
			Balance:     anchor.Balance + delta,
			AsOf:        dayStart(today, tz),
			LatestDate:  dayStart(anchor.AnchorDate, tz),
			HasNoChange: delta == 0,
			Anchors:     anchors,
		}
	}
	return out
}

func dayStart(t time.Time, tz *time.Location) time.Time {
	y, m, d := t.In(tz).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, tz)
}

// loadTradeBalances returns map[trade_id] → balance-after-this-trade for every
// closed trade on an account that has at least one balance anchor. Trades on
// anchorless accounts are absent from the map; the template renders "—" for
// those rows.
//
// An anchor means the same as in loadBalances: the balance at the start of
// its day. Each trade counts from the latest anchor before its exit; a trade
// older than every anchor is worked back from the first one.
func (h *Handlers) loadTradeBalances(ctx context.Context) (map[int64]*float64, error) {
	type tradeRow struct {
		ID       int64
		ExitTime time.Time
		NetPnl   float64
	}
	uid := auth.MustUser(ctx).ID
	anchorRows, err := h.Queries.ListBalanceAnchors(ctx, uid)
	if err != nil {
		return nil, fmt.Errorf("anchors: %w", err)
	}
	anchorsByAccount := map[int64][]models.ListBalanceAnchorsRow{}
	for _, a := range anchorRows {
		anchorsByAccount[a.AccountID] = append(anchorsByAccount[a.AccountID], a)
	}
	if len(anchorsByAccount) == 0 {
		return map[int64]*float64{}, nil
	}
	tradeRows, err := h.Queries.ListClosedTradeDeltasOrdered(ctx, uid)
	if err != nil {
		return nil, fmt.Errorf("trades: %w", err)
	}
	tradesByAccount := map[int64][]tradeRow{}
	for _, r := range tradeRows {
		if r.ExitTime == nil || anchorsByAccount[r.AccountID] == nil {
			continue
		}
		tradesByAccount[r.AccountID] = append(tradesByAccount[r.AccountID], tradeRow{ID: r.ID, ExitTime: *r.ExitTime, NetPnl: r.NetPnl})
	}

	out := make(map[int64]*float64, len(tradeRows))
	for aid, trades := range tradesByAccount {
		anchors := anchorsByAccount[aid]
		next := 0 // the first anchor not yet passed
		// Before the first anchor the balance is worked back from it: start
		// from the anchor less everything closed up to it.
		bal := anchors[0].Balance
		for _, t := range trades {
			if !t.ExitTime.After(anchors[0].AnchorDate) {
				bal -= t.NetPnl
			}
		}
		for _, t := range trades {
			for next < len(anchors) && t.ExitTime.After(anchors[next].AnchorDate) {
				bal = anchors[next].Balance
				next++
			}
			bal += t.NetPnl
			v := bal
			out[t.ID] = &v
		}
	}
	return out, nil
}

// AccountsAddBalance handles POST /accounts/{id}/balances — inserts (or
// updates, on UNIQUE conflict) a balance anchor at the given date.
func (h *Handlers) AccountsAddBalance(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	idStr := r.PathValue("id")
	accountID, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}

	tz := h.localTZ()
	dateStr := strings.TrimSpace(r.FormValue("anchor_date"))
	if dateStr == "" {
		dateStr = time.Now().In(tz).Format("2006-01-02")
	}
	anchorDate, err := time.ParseInLocation("2006-01-02", dateStr, tz)
	if err != nil {
		http.Redirect(w, r, "/accounts?err="+url.QueryEscape("balance date must be YYYY-MM-DD"), http.StatusSeeOther)
		return
	}

	balance, typed, err := parseBalanceInput(r.FormValue("balance"))
	if err != nil || !typed {
		http.Redirect(w, r, "/accounts?err="+url.QueryEscape("balance must be a number"), http.StatusSeeOther)
		return
	}

	note := strings.TrimSpace(r.FormValue("note"))
	var notePtr *string
	if note != "" {
		notePtr = &note
	}

	// Ownership: the anchor's account must be the caller's. UpsertBalanceAnchor
	// is keyed on account_id alone and trusts this check.
	if _, err := h.Queries.GetAccountByID(ctx, models.GetAccountByIDParams{ID: accountID, UserID: auth.MustUser(ctx).ID}); err != nil {
		http.NotFound(w, r)
		return
	}

	// Upsert: if an anchor already exists for this (account, date) pair the
	// new value wins. Lets the user fix a same-day typo without first having
	// to delete the old row.
	if err := h.Queries.UpsertBalanceAnchor(ctx, models.UpsertBalanceAnchorParams{
		AccountID:  accountID,
		AnchorDate: anchorDate,
		Balance:    balance,
		Note:       notePtr,
	}); err != nil {
		h.serverError(w, fmt.Errorf("upsert anchor: %w", err))
		return
	}
	h.LiveData.Bump(userID(ctx))

	// HTMX clients get an in-place re-render of the cell + a toast. Plain
	// form submits (no JS, cURL) keep the 303 → flash redirect so the
	// no-JS path still works.
	if r.Header.Get("HX-Request") == "true" {
		h.renderBalanceCell(w, r, accountID, "Balance saved.")
		return
	}
	http.Redirect(w, r, "/accounts?flash=balanced", http.StatusSeeOther)
}

// BalanceDelete handles POST /balances/{anchor_id}/delete.
func (h *Handlers) BalanceDelete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	idStr := r.PathValue("anchor_id")
	anchorID, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}

	// For an HTMX response we need to know which account this anchor
	// belongs to so we can re-render that account's balance cell. Look
	// it up before deleting (the row is gone afterwards).
	var accountID int64
	scanErr := h.DB.QueryRowContext(ctx,
		`SELECT account_id FROM balance_anchors WHERE id = ?`, anchorID).Scan(&accountID)
	if scanErr != nil && !errors.Is(scanErr, sql.ErrNoRows) {
		h.serverError(w, fmt.Errorf("lookup anchor: %w", scanErr))
		return
	}

	if err := h.Queries.DeleteBalanceAnchor(ctx, models.DeleteBalanceAnchorParams{ID: anchorID, UserID: auth.MustUser(ctx).ID}); err != nil {
		h.serverError(w, fmt.Errorf("delete anchor: %w", err))
		return
	}
	h.LiveData.Bump(userID(ctx))

	if r.Header.Get("HX-Request") == "true" && accountID != 0 {
		h.renderBalanceCell(w, r, accountID, "Anchor deleted.")
		return
	}
	http.Redirect(w, r, "/accounts?flash=balanced", http.StatusSeeOther)
}

// renderBalanceCell is the HTMX response body for AccountsAddBalance and
// BalanceDelete. It re-renders the cell partial in place and emits a
// toast event via HX-Trigger so the page can flash a success banner
// without a full reload (which would wipe any unsaved dirty edits in
// the bulk-edit form on the rest of the page).
func (h *Handlers) renderBalanceCell(w http.ResponseWriter, r *http.Request, accountID int64, toastMsg string) {
	ctx := r.Context()
	acct, err := h.Queries.GetAccountByID(ctx, models.GetAccountByIDParams{ID: accountID, UserID: auth.MustUser(ctx).ID})
	if err != nil {
		h.serverError(w, fmt.Errorf("load account: %w", err))
		return
	}
	balances, err := h.loadBalances(ctx, time.Now())
	if err != nil {
		h.serverError(w, fmt.Errorf("load balances: %w", err))
		return
	}
	bal := balances[accountID] // zero-value AccountBalance is fine when no anchors

	// HX-Trigger payload: htmx fires a `toast` CustomEvent on document.body
	// with detail = the inner JSON value. The /accounts script bridges
	// that to window.toast().
	w.Header().Set("HX-Trigger", fmt.Sprintf(
		`{"toast":{"message":%q,"kind":"success"}}`, toastMsg))
	h.renderPartial(w, "_balance_cell.html", "balance_cell", map[string]any{
		"Account":  acct,
		"Balance":  bal,
		"Today":    time.Now().In(h.localTZ()).Format("2006-01-02"),
		"Currency": acct.Currency,
	})
}
