package handlers

import (
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/w4jnl/trading-journal/internal/auth"
	"github.com/w4jnl/trading-journal/internal/models"
)

func TestTradesExportCSV(t *testing.T) {
	conn, q := newAuthzTestDB(t)
	bg := context.Background()
	user := func(name string) (context.Context, models.Account) {
		u, err := q.CreateUser(bg, models.CreateUserParams{Username: name})
		if err != nil {
			t.Fatal(err)
		}
		a, err := q.CreateAccount(bg, models.CreateAccountParams{UserID: u.ID, Name: "=" + name, ImportSource: "motivewave_csv",
			AccountRef: name, Currency: "USD", CommissionSource: "rate"})
		if err != nil {
			t.Fatal(err)
		}
		return auth.WithUser(bg, &auth.User{ID: u.ID, Username: name, DisplayName: name}), a
	}
	ctx, mine := user("mine")
	_, theirs := user("theirs")
	at := time.Date(2026, 7, 1, 13, 30, 0, 0, time.UTC)
	add := func(acct int64, dir string, n int, net *float64) {
		t.Helper()
		in := at.Add(time.Duration(n) * time.Minute)
		out := in.Add(90 * time.Second)
		if _, err := q.CreateTrade(bg, models.CreateTradeParams{AccountID: acct, Symbol: "MESU6", SymbolRoot: "MES", Direction: dir, Qty: 1,
			EntryPrice: 5000.25, ExitPrice: ptrF(5010), EntryTime: in, ExitTime: &out, NetPnl: net, Status: "closed"}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range tradesPageSize + 5 {
		add(mine.ID, "long", i, ptrF(0.1+0.2))
	}
	add(mine.ID, "short", 500, nil) // a stub instrument: no P&L
	add(theirs.ID, "long", 1, ptrF(1))

	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	h := &Handlers{DB: conn, Queries: q, Timezone: ny}
	get := func(query string) ([][]string, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.TradesExportCSV(rec, httptest.NewRequest(http.MethodGet, "/trades/export.csv"+query, nil).WithContext(ctx))
		rows, err := csv.NewReader(rec.Body).ReadAll()
		if rec.Code != http.StatusOK || err != nil {
			t.Fatalf("%s: %d %v", query, rec.Code, err)
		}
		return rows, rec.Header().Get("Content-Disposition")
	}

	// Every page, only the caller's, whatever page was open.
	rows, _ := get("?page=2")
	if want := 1 + tradesPageSize + 6; len(rows) != want {
		t.Errorf("rows = %d, want %d", len(rows), want)
	}
	rows, name := get("?direction=long&from=2026-07-01&to=2026-07-01&sort=entry&dir=asc")
	if len(rows) != 1+tradesPageSize+5 || name != `attachment; filename="trades-2026-07-01_to_2026-07-01.csv"` {
		t.Errorf("filtered = %d rows, %s", len(rows), name)
	}
	first := map[string]string{}
	for i, col := range rows[0] {
		first[col] = rows[1][i]
	}
	for col, want := range map[string]string{"Account": "'=mine", "Entry time": "2026-07-01 09:30:00", "Entry price": "5000.25",
		"Minutes held": "1.5", "Net P&L": "0.3", "Gross P&L": "", "R": "", "Direction": "long"} {
		if first[col] != want {
			t.Errorf("%s = %q, want %q", col, first[col], want)
		}
	}
	rows, _ = get("?direction=short")
	if len(rows) != 2 || rows[1][14] != "" {
		t.Errorf("no P&L = %v, want an empty cell", rows)
	}
	// Retired: hidden as on the page, there when the filter names it.
	if _, err := conn.Exec(`UPDATE accounts SET active = 0 WHERE id = ?`, mine.ID); err != nil {
		t.Fatal(err)
	}
	if rows, _ := get(""); len(rows) != 1 {
		t.Errorf("retired account exported by default: %d rows", len(rows))
	}
	if rows, _ := get(fmt.Sprintf("?filter=acc:%d", mine.ID)); len(rows) == 1 {
		t.Error("a retired account named by the filter exports nothing")
	}
}
