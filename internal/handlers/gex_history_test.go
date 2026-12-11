package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/w4jnl/trading-journal/internal/auth"
	"github.com/w4jnl/trading-journal/internal/gex"
	"github.com/w4jnl/trading-journal/internal/models"
	"github.com/w4jnl/trading-journal/web"
)

const gexHistoryJSON = `{
  "market": "ES", "view": "blend", "unit": "usd_per_1pct", "step": "%s",
  "from": "2026-12-01T05:00:00Z", "to": "2026-12-11T05:00:00Z",
  "points": [
    {"as_of": "2026-12-08T14:40:00.010000Z", "session_date": "2026-12-08", "net_gex_total": -1e9, "spot_index": 7200.0, "degraded": false, "kind": "measured", "vendor": null},
    {"as_of": "2026-12-09T14:40:00.010000Z", "session_date": "2026-12-09", "net_gex_total": -2e9, "spot_index": 7210.0, "degraded": true, "kind": "measured", "vendor": null},
    {"as_of": "2026-12-10T14:40:00.010000Z", "session_date": "2026-12-10", "net_gex_total": -3e9, "spot_index": 7220.0, "degraded": false, "kind": "recomputed", "vendor": "databento"}
  ],
  "breaks": [{"session_date": "2026-12-09", "reason": "feed switch"}]
}`

func TestGEXHistory(t *testing.T) {
	db := gexTestDB(t)
	var lastPath, lastQuery string
	historyStatus := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/history/"):
			lastPath, lastQuery = r.URL.Path, r.URL.RawQuery
			if historyStatus != http.StatusOK {
				w.WriteHeader(historyStatus)
				fmt.Fprint(w, `{"detail":"nope"}`)
				return
			}
			fmt.Fprintf(w, gexHistoryJSON, r.URL.Query().Get("step"))
		case strings.HasPrefix(r.URL.Path, "/v1/levels/"):
			fmt.Fprint(w, gexSnapshotJSON("2026-12-10T20:00:00Z"))
		default:
			t.Errorf("unexpected engine call %s", r.URL.Path)
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	defer srv.Close()
	c, _ := gex.New(gex.Options{BaseURL: srv.URL})
	h := &Handlers{DB: db, Queries: models.New(db), Templates: web.TemplatesFS, Timezone: time.UTC, GEX: c}

	get := func(target string) *httptest.ResponseRecorder {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /gex/history/{market}", h.GEXHistory)
		ctx := auth.WithUser(context.Background(), &auth.User{ID: 7, Username: "tester", DisplayName: "Tester"})
		req := httptest.NewRequest("GET", target, nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	type point struct {
		T      int64   `json:"t"`
		V      float64 `json:"v"`
		S      string  `json:"s"`
		D      bool    `json:"d"`
		K      string  `json:"k"`
		Vendor string  `json:"vendor"`
		Live   bool    `json:"live"`
	}
	type payload struct {
		Market   string  `json:"market"`
		Step     string  `json:"step"`
		Unit     string  `json:"unit"`
		Sessions int     `json:"sessions"`
		Points   []point `json:"points"`
		Breaks   []struct {
			T      int64  `json:"t"`
			S      string `json:"s"`
			Reason string `json:"reason"`
		} `json:"breaks"`
	}
	decode := func(rec *httptest.ResponseRecorder) payload {
		t.Helper()
		var p payload
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			t.Fatalf("decode: %v: %s", err, rec.Body.String())
		}
		return p
	}

	// 5 sessions: a bounded grid query; the stored rows come back with
	// their flags, the live value is the last point, the break sits on the
	// first point of its session.
	before := time.Now().Unix()
	rec := get("/gex/history/ES?range=5")
	if rec.Code != http.StatusOK {
		t.Fatalf("range=5 = %d: %s", rec.Code, rec.Body.String())
	}
	if lastPath != "/v1/history/ES" || !strings.Contains(lastQuery, "step=grid") || !strings.Contains(lastQuery, "from=") || !strings.Contains(lastQuery, "to=") {
		t.Errorf("engine query = %s?%s", lastPath, lastQuery)
	}
	p := decode(rec)
	if p.Market != "ES" || p.Step != "grid" || p.Unit != "usd_per_1pct" || p.Sessions != 3 || len(p.Points) != 4 {
		t.Fatalf("payload = %+v", p)
	}
	if !p.Points[1].D || p.Points[2].K != "recomputed" || p.Points[2].Vendor != "databento" {
		t.Errorf("flags lost: %+v", p.Points)
	}
	last := p.Points[3]
	if !last.Live || last.V != 7.4486642363e10 || last.T < before || last.S != "2026-12-10" {
		t.Errorf("live point = %+v", last)
	}
	if len(p.Breaks) != 1 || p.Breaks[0].T != p.Points[1].T || p.Breaks[0].Reason != "feed switch" {
		t.Errorf("breaks = %+v", p.Breaks)
	}

	// today: the engine's own default range, no from/to on the wire.
	if rec := get("/gex/history/ES?range=today"); rec.Code != http.StatusOK || strings.Contains(lastQuery, "from=") || !strings.Contains(lastQuery, "step=grid") {
		t.Errorf("today = %d query %q", rec.Code, lastQuery)
	}
	// 20 and 60: one point per session.
	if rec := get("/gex/history/NQ?range=60"); rec.Code != http.StatusOK || lastPath != "/v1/history/NQ" || !strings.Contains(lastQuery, "step=session") {
		t.Errorf("60 = %d %s?%s", rec.Code, lastPath, lastQuery)
	}
	if p := decode(get("/gex/history/ES?range=20")); p.Step != "session" {
		t.Errorf("20 step = %q", p.Step)
	}
	// 250 and all: long session series; all has no session cap and asks
	// for the engine's whole history (just under its 1100-day cap).
	if p := decode(get("/gex/history/ES?range=250")); p.Step != "session" || p.Sessions != 3 {
		t.Errorf("250 = %+v", p)
	}
	rec = get("/gex/history/ES?range=all")
	if rec.Code != http.StatusOK || !strings.Contains(lastQuery, "step=session") || !strings.Contains(lastQuery, "from=") {
		t.Errorf("all = %d %q", rec.Code, lastQuery)
	}
	if p := decode(rec); p.Sessions != 3 || len(p.Points) != 4 {
		t.Errorf("all = %+v", p)
	}
	// No range: the 5-session default.
	if rec := get("/gex/history/ES"); rec.Code != http.StatusOK || !strings.Contains(lastQuery, "step=grid") {
		t.Errorf("default = %d %q", rec.Code, lastQuery)
	}

	// Bad inputs fail locally.
	if rec := get("/gex/history/ES?range=7"); rec.Code != http.StatusBadRequest {
		t.Errorf("range=7 = %d", rec.Code)
	}
	if rec := get("/gex/history/CL?range=5"); rec.Code != http.StatusNotFound {
		t.Errorf("CL = %d", rec.Code)
	}

	// An engine without the endpoint: 404 through to the page, which hides
	// the chart. Other engine trouble is a 502.
	historyStatus = http.StatusNotFound
	if rec := get("/gex/history/ES?range=5"); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "history") {
		t.Errorf("engine 404 = %d %s", rec.Code, rec.Body.String())
	}
	historyStatus = http.StatusInternalServerError
	if rec := get("/gex/history/ES?range=5"); rec.Code != http.StatusBadGateway {
		t.Errorf("engine 500 = %d", rec.Code)
	}

	// No engine configured: the route does not exist.
	h.GEX = nil
	if rec := get("/gex/history/ES?range=5"); rec.Code != http.StatusNotFound {
		t.Errorf("no engine = %d", rec.Code)
	}
}
