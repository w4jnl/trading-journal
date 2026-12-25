package positions

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/w4jnl/trading-journal/internal/models"
)

// One Rebuild over several keys keeps each (account, contract) queue to
// itself: interleaved fills never match across symbols or accounts, and the
// trade ids survive a second run.
func TestRebuild_KeysAreIsolated(t *testing.T) {
	b, q, conn, acctA := setupBuilder(t)
	ctx := context.Background()
	apex := "apex"
	other, err := q.CreateAccount(ctx, models.CreateAccountParams{UserID: b.UserID, Name: "other", Firm: &apex,
		ImportSource: "motivewave_csv", AccountRef: "OTHER", Currency: "USD", CommissionSource: "rate"})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 5, 12, 14, 30, 0, 0, time.UTC)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	insertSynthExecutions(t, q, acctA, "ESM6", "ES", []synthFill{{side: "buy", qty: 2, price: 7000, when: at(0)}, {side: "sell", qty: 2, price: 7004, when: at(6)}})
	insertSynthExecutions(t, q, acctA, "NQM6", "NQ", []synthFill{{side: "sell", qty: 1, price: 25000, when: at(1)}, {side: "buy", qty: 1, price: 24990, when: at(5)}})
	insertSynthExecutions(t, q, other.ID, "ESM6", "ES", []synthFill{{side: "sell", qty: 3, price: 7001, when: at(2)}, {side: "buy", qty: 3, price: 7003, when: at(4)}})
	keys := []Key{{acctA, "ESM6"}, {acctA, "NQM6"}, {other.ID, "ESM6"}}

	type row struct {
		id    int64
		dir   string
		qty   float64
		gross float64
	}
	read := func() map[Key]row {
		t.Helper()
		if res, err := b.Rebuild(ctx, keys); err != nil || res.TradesCreated != 3 || res.AccountsTouched != 2 {
			t.Fatalf("rebuild = %+v %v", res, err)
		}
		rows, err := conn.Query(`SELECT id, account_id, symbol, direction, qty, gross_pnl FROM trades`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[Key]row{}
		for rows.Next() {
			var k Key
			var r row
			if err := rows.Scan(&r.id, &k.AccountID, &k.Symbol, &r.dir, &r.qty, &r.gross); err != nil {
				t.Fatal(err)
			}
			out[k] = r
		}
		return out
	}
	first := read()
	want := map[Key]row{
		{acctA, "ESM6"}:    {dir: "long", qty: 2, gross: 400},
		{acctA, "NQM6"}:    {dir: "short", qty: 1, gross: 200},
		{other.ID, "ESM6"}: {dir: "short", qty: 3, gross: -300},
	}
	for k, w := range want {
		g := first[k]
		if g.dir != w.dir || g.qty != w.qty || g.gross != w.gross {
			t.Errorf("%v = %+v, want %+v", k, g, w)
		}
	}
	var foreign int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM trade_executions te JOIN trades t ON t.id = te.trade_id JOIN executions e ON e.id = te.execution_id
		WHERE e.account_id != t.account_id OR e.symbol != t.symbol`).Scan(&foreign); err != nil || foreign != 0 {
		t.Errorf("%d fills linked to another key's trade (%v)", foreign, err)
	}
	for k, r := range read() {
		if r.id != first[k].id {
			t.Errorf("%v changed id %d -> %d on a second rebuild", k, first[k].id, r.id)
		}
	}
}

// A flip whose remainder is closed in parts: long 2, sell 5 opens a short 3,
// which two buys close.
func TestRebuild_FlipRemainderClosedInParts(t *testing.T) {
	b, q, conn, acct := setupBuilder(t)
	t0 := time.Date(2026, 5, 12, 14, 30, 0, 0, time.UTC)
	insertSynthExecutions(t, q, acct, "ESM6", "ES", []synthFill{
		{side: "buy", qty: 2, price: 7000, when: t0},
		{side: "sell", qty: 5, price: 7004, when: t0.Add(time.Minute)},
		{side: "buy", qty: 1, price: 7002, when: t0.Add(2 * time.Minute)},
		{side: "buy", qty: 2, price: 7001, when: t0.Add(3 * time.Minute)},
	})
	if res, err := b.Rebuild(context.Background(), []Key{{acct, "ESM6"}}); err != nil || res.TradesCreated != 2 {
		t.Fatalf("rebuild = %+v %v, want 2 trades", res, err)
	}
	for _, w := range []struct {
		dir        string
		qty, gross float64
	}{{"long", 2, 400}, {"short", 3, 100 + 300}} {
		var qty, gross float64
		var status string
		if err := conn.QueryRow(`SELECT qty, gross_pnl, status FROM trades WHERE direction = ?`, w.dir).Scan(&qty, &gross, &status); err != nil {
			t.Fatal(err)
		}
		if qty != w.qty || math.Abs(gross-w.gross) > 0.001 || status != "closed" {
			t.Errorf("%s = qty %v gross %v %s, want %v %v closed", w.dir, qty, gross, status, w.qty, w.gross)
		}
	}
}
