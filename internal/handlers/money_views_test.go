package handlers

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/w4jnl/trading-journal/internal/auth"
	"github.com/w4jnl/trading-journal/internal/db/dbtest"
	"github.com/w4jnl/trading-journal/internal/importer"
	"github.com/w4jnl/trading-journal/internal/livedata"
	"github.com/w4jnl/trading-journal/internal/models"
	"github.com/w4jnl/trading-journal/web"
)

// moneyFixture is one account in Chicago with a closed trade per listed
// session day (negative: days ago) and net, and daily_stats built from them.
func moneyFixture(t *testing.T, nets map[int]float64) (*Handlers, context.Context, int64, time.Time) {
	t.Helper()
	tz, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	conn := dbtest.Open(t, "test")
	q := models.New(conn)
	uid := dbtest.BootstrapUserID(t, conn, "test")
	ctx := auth.WithUser(context.Background(), &auth.User{ID: uid, Username: "test", DisplayName: "Test", IsAdmin: true})
	typ := "live"
	acct, err := q.CreateAccount(ctx, models.CreateAccountParams{UserID: uid, Name: "money", Type: &typ, ImportSource: "motivewave_csv", AccountRef: "M-1", Currency: "USD", CommissionSource: "rate"})
	if err != nil {
		t.Fatal(err)
	}
	today := todayLocal(tz)
	i := 0
	for off, net := range nets {
		i++
		at := today.AddDate(0, 0, off).Add(9 * time.Hour).UTC()
		exit, price, v, id := at.Add(5*time.Minute), 7001.0, net, "T"+strconv.Itoa(i)
		if _, err := q.CreateImportedTrade(ctx, models.CreateImportedTradeParams{AccountID: acct.ID, Symbol: "ESZ6", SymbolRoot: "ES", Direction: "long", Qty: 1,
			EntryPrice: 7000, ExitPrice: &price, EntryTime: at, ExitTime: &exit, GrossPnl: &v, NetPnl: &v, BrokerTradeID: &id}); err != nil {
			t.Fatal(err)
		}
	}
	if err := importer.RefreshDailyStatsForAccount(ctx, q, acct.ID, tz); err != nil {
		t.Fatal(err)
	}
	return &Handlers{DB: conn, Queries: q, Templates: web.TemplatesFS, Timezone: tz, LiveData: livedata.NewNotifier()}, ctx, acct.ID, today
}

func near(a, b float64) bool { return math.Abs(a-b) < 0.005 }

// An anchor inside the range restates the balance: the end of the curve is
// what /accounts shows, and the per-trade balances agree with both.
func TestEquityCurveHonoursAnchorsInRange(t *testing.T) {
	h, ctx, acct, today := moneyFixture(t, map[int]float64{-9: 100, -6: -40, -3: 60})
	anchor := func(off int, bal float64) {
		if err := h.Queries.UpsertBalanceAnchor(ctx, models.UpsertBalanceAnchorParams{AccountID: acct, AnchorDate: today.AddDate(0, 0, off), Balance: bal}); err != nil {
			t.Fatal(err)
		}
	}
	anchor(-10, 0)    // the automatic opening balance
	anchor(-8, 25000) // the real one, entered later
	anchor(-3, 20000) // a payout; that day's trade comes on top
	xs, ys, now, byType, _, _, err := h.balanceSeriesForFilter(ctx, accountFilter{}, nil, nil, h.Timezone)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]float64{-9: 100, -8: 25000, -6: 24960, -3: 20060}
	if len(xs) != len(want) {
		t.Fatalf("%d points, want %d: %v", len(xs), len(want), ys)
	}
	for i, x := range xs {
		off := int(math.Round(time.Unix(x, 0).Sub(today).Hours() / 24))
		if !near(ys[i], want[off]) {
			t.Errorf("day %d = %v, want %v", off, ys[i], want[off])
		}
	}
	bal, err := h.loadBalances(ctx, time.Now())
	if err != nil || !near(now, 20060) || !near(bal[acct].Balance, now) || len(byType) != 1 || !near(byType[0].Total, now) {
		t.Errorf("equity now %v, /accounts %v, by type %v (%v), want 20060 everywhere", now, bal[acct].Balance, byType, err)
	}
	perTrade, err := h.loadTradeBalances(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[float64]bool{}
	for _, v := range perTrade {
		got[math.Round(*v)] = true
	}
	if !got[100] || !got[24960] || !got[20060] {
		t.Errorf("balances after each trade = %v, want 100, 24960, 20060", got)
	}
}

// The day metrics cover the same trades as the trade metrics: all of them
// without bounds, and with bounds exactly the named days, also west of UTC.
func TestDayMetricsCoverTheTradeRange(t *testing.T) {
	h, ctx, acct, today := moneyFixture(t, map[int]float64{-90: 10, -50: 20, -5: 30, -4: 40, -3: 50})
	sum := func(ps []dailyPoint) (s float64) {
		for _, p := range ps {
			s += p.NetPnl
		}
		return s
	}
	if ps := h.dailyRollupForFilter(ctx, accountFilter{}, nil, nil, h.Timezone); len(ps) != 5 || !near(sum(ps), 150) {
		t.Errorf("unbounded = %d days %v, want all five", len(ps), sum(ps))
	}
	from, to := today.AddDate(0, 0, -5).UTC(), today.AddDate(0, 0, -3).UTC() // [day -5, day -4]
	if ps := h.dailyRollupForFilter(ctx, accountFilter{}, &from, &to, h.Timezone); len(ps) != 2 || !near(sum(ps), 70) {
		t.Errorf("two named days = %d days %v, want 30 + 40", len(ps), sum(ps))
	}
	if err := h.Queries.UpsertBalanceAnchor(ctx, models.UpsertBalanceAnchorParams{AccountID: acct, AnchorDate: today.AddDate(0, 0, -100), Balance: 1000}); err != nil {
		t.Fatal(err)
	}
	if _, ys, now, _, _, _, err := h.balanceSeriesForFilter(ctx, accountFilter{}, &from, &to, h.Timezone); err != nil || len(ys) != 2 || !near(now, 1100) {
		t.Errorf("bounded equity = %v now %v (%v), want two points ending at 1100", ys, now, err)
	}
}

// After a long break the dashboard draws the 60 days up to the last trade
// and says so; the import hint is for an empty journal only.
func TestDashboardCurveAfterABreak(t *testing.T) {
	page := func(h *Handlers, ctx context.Context) string {
		t.Helper()
		rec := httptest.NewRecorder()
		h.DashboardPage(rec, httptest.NewRequest(http.MethodGet, "/dashboard", nil).WithContext(WithNonce(ctx, "n")))
		if rec.Code != http.StatusOK {
			t.Fatalf("dashboard = %d", rec.Code)
		}
		return rec.Body.String()
	}
	h, ctx, _, today := moneyFixture(t, map[int]float64{-90: 10, -88: 20})
	body := page(h, ctx)
	if label := "60 days to " + today.AddDate(0, 0, -88).Format("2 Jan 2006"); !strings.Contains(body, label) || !strings.Contains(body, `id="dash-curve"`) || strings.Contains(body, "Drop a CSV") {
		t.Errorf("after a break the page must draw the curve labelled %q", label)
	}
	h, ctx, _, _ = moneyFixture(t, map[int]float64{-2: 10})
	if body := page(h, ctx); strings.Contains(body, "60 days to ") {
		t.Error("a recent trade needs no end date on the curve")
	}
	h, ctx, _, _ = moneyFixture(t, nil)
	if body := page(h, ctx); !strings.Contains(body, "Drop a CSV") {
		t.Error("an empty journal must say how to import")
	}
}

// A stop beyond the entry is kept but sets no risk, so R stays unknown until
// a real stop is typed; a risk already on record survives a trailed stop.
func TestPlanStopOnTheProfitSide(t *testing.T) {
	fx := newTradesFixture(t)
	var long models.Trade
	for _, tr := range fx.trades {
		if tr.Direction == "long" {
			long = tr
		}
	}
	save := func(form url.Values) string {
		t.Helper()
		id := strconv.FormatInt(long.ID, 10)
		req := httptest.NewRequest(http.MethodPost, "/trades/"+id+"/plan", strings.NewReader(form.Encode())).WithContext(WithNonce(fx.ctx, "n"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		req.SetPathValue("id", id)
		rec := httptest.NewRecorder()
		fx.h.TradePlanSave(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("plan %v = %d %s", form, rec.Code, rec.Body.String())
		}
		return rec.Header().Get("HX-Trigger")
	}
	risk := func() *float64 {
		tr, err := fx.q.GetTradeByID(fx.ctx, models.GetTradeByIDParams{ID: long.ID, UserID: fx.uid})
		if err != nil {
			t.Fatal(err)
		}
		return tr.PlannedRisk
	}
	above := strconv.FormatFloat(long.EntryPrice+5, 'f', -1, 64)
	below := strconv.FormatFloat(long.EntryPrice-5, 'f', -1, 64)
	if msg := save(url.Values{"stop": {above}}); risk() != nil || !strings.Contains(msg, "profit side") {
		t.Errorf("stop above a long: risk %v, message %s", risk(), msg)
	}
	if msg := save(url.Values{"stop": {below}}); risk() == nil || strings.Contains(msg, "side of the entry") {
		t.Errorf("stop below a long: risk %v, message %s", risk(), msg)
	}
	kept := *risk()
	save(url.Values{"stop": {above}, "risk": {strconv.FormatFloat(kept, 'f', 2, 64)}})
	if r := risk(); r == nil || !near(*r, kept) {
		t.Errorf("risk after trailing the stop = %v, want the %v on record", r, kept)
	}
	if msg := save(url.Values{"stop": {below}, "target": {below}}); !strings.Contains(msg, "losing side") {
		t.Errorf("target below a long: %s", msg)
	}
}
