package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/w4jnl/trading-journal/internal/copyset"
	"github.com/w4jnl/trading-journal/internal/livedata"
	"github.com/w4jnl/trading-journal/internal/models"
)

// Every web form that writes data an open page, the phone or the guardrail
// shows must move the live-data version (CLAUDE.md, refresh model).
func TestWebFormsBumpLiveData(t *testing.T) {
	fx := newPositionFixture(t)
	fx.h.LiveData = livedata.NewNotifier()
	uid := fx.uid
	do := func(name string, handler http.HandlerFunc, path map[string]string, form url.Values) {
		t.Helper()
		before := fx.h.LiveData.Version(uid)
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(form.Encode())).WithContext(fx.ctx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for k, v := range path {
			req.SetPathValue(k, v)
		}
		rec := httptest.NewRecorder()
		handler(rec, req)
		loc := rec.Header().Get("Location")
		if rec.Code != http.StatusSeeOther || strings.Contains(loc, "err=") {
			t.Fatalf("%s = %d %s %s", name, rec.Code, loc, rec.Body.String())
		}
		if fx.h.LiveData.Version(uid) == before {
			t.Errorf("%s wrote without bumping the version", name)
		}
	}
	acct := map[string]string{"id": strconv.FormatInt(fx.acct.ID, 10)}
	do("add balance", fx.h.AccountsAddBalance, acct, url.Values{"balance": {"50,000"}, "anchor_date": {"2026-05-01"}})
	anchors, err := fx.q.ListBalanceAnchors(fx.ctx, uid)
	if err != nil || len(anchors) == 0 {
		t.Fatalf("anchors = %v %v", anchors, err)
	}
	do("delete balance", fx.h.BalanceDelete, map[string]string{"anchor_id": strconv.FormatInt(anchors[0].ID, 10)}, nil)

	do("create strategy", fx.h.StrategyCreate, nil, url.Values{"name": {"Opening drive"}, "checklist": {"trend up"}})
	sts, err := fx.q.ListStrategies(fx.ctx, uid)
	if err != nil || len(sts) == 0 {
		t.Fatalf("strategies = %v %v", sts, err)
	}
	st := map[string]string{"id": strconv.FormatInt(sts[0].ID, 10)}
	do("update strategy", fx.h.StrategyUpdate, st, url.Values{"name": {"Opening drive 2"}})
	do("archive strategy", fx.h.StrategyArchive, st, nil)
	do("unarchive strategy", fx.h.StrategyUnarchive, st, nil)

	draft, _ := json.Marshal(strategyDraftData{Checklist: []string{"rule"}})
	if err := fx.q.UpsertAIOutput(fx.ctx, models.UpsertAIOutputParams{UserID: uid, Kind: aiKindStrategyDraft, Ref: st["id"], Body: "playbook", Data: string(draft), Model: "m"}); err != nil {
		t.Fatal(err)
	}
	do("apply draft", fx.h.StrategyDraftApply, st, nil)
	groups, _ := json.Marshal([]discoveryGroup{{ID: "g1", Name: "Found one", Rules: []string{"r"}}})
	if err := fx.q.UpsertAIOutput(fx.ctx, models.UpsertAIOutputParams{UserID: uid, Kind: aiKindDiscovery, Ref: "all", Data: string(groups), Model: "m"}); err != nil {
		t.Fatal(err)
	}
	do("create found strategy", fx.h.StrategyDiscoverCreate, nil, url.Values{"id": {"g1"}})
	do("delete strategy", fx.h.StrategyDelete, st, nil)
	do("dismiss suggestion", fx.h.PositionSuggestDismiss, map[string]string{"account": acct["id"], "symbol": "ESM6"}, nil)

	// A balance that is no number is refused before anything is written.
	for _, bad := range []string{"", "NaN", "Inf", "abc"} {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(url.Values{"balance": {bad}}.Encode())).WithContext(fx.ctx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetPathValue("id", acct["id"])
		rec := httptest.NewRecorder()
		fx.h.AccountsAddBalance(rec, req)
		if !strings.Contains(rec.Header().Get("Location"), "err=") {
			t.Errorf("balance %q accepted: %s", bad, rec.Header().Get("Location"))
		}
	}
}

// Deleting an account takes its legs out of the copy sets: a two-account set
// is no set any more.
func TestAccountsDeleteRebuildsCopySets(t *testing.T) {
	fx := newPositionFixture(t)
	ctx := context.Background()
	u := strconv.FormatInt(fx.uid, 10)
	for _, stmt := range []string{
		`INSERT INTO accounts (id, user_id, name, import_source, account_ref) VALUES (901, ` + u + `, 'lead', 'motivewave_csv', 'L1'), (902, ` + u + `, 'follow', 'motivewave_csv', 'F1')`,
		`INSERT INTO trades (account_id, symbol, symbol_root, direction, qty, entry_price, exit_price, entry_time, exit_time, status, gross_pnl, commission, net_pnl) VALUES
			(901, 'MESZ6', 'MES', 'short', 1, 7863.25, 7862.25, '2026-10-09 14:00:00 +0000 UTC', '2026-10-09 14:01:00 +0000 UTC', 'closed', 5, 1, 4),
			(902, 'MESZ6', 'MES', 'short', 1, 7863.25, 7862.25, '2026-10-09 14:00:01 +0000 UTC', '2026-10-09 14:01:01 +0000 UTC', 'closed', 5, 1, 4)`,
	} {
		if _, err := fx.h.DB.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := copyset.Rebuild(ctx, fx.q, fx.uid); err != nil || n != 1 {
		t.Fatalf("sets before = %d %v, want 1", n, err)
	}
	req := httptest.NewRequest(http.MethodPost, "/accounts/902/delete", nil).WithContext(fx.ctx)
	req.SetPathValue("id", "902")
	rec := httptest.NewRecorder()
	fx.h.AccountsDelete(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	var sets int
	if err := fx.h.DB.QueryRow(`SELECT COUNT(*) FROM trade_sets`).Scan(&sets); err != nil || sets != 0 {
		t.Errorf("sets after the delete = %d %v, want 0", sets, err)
	}
}
