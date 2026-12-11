package gexview

import (
	"testing"
	"time"

	"github.com/w4jnl/trading-journal/internal/gex"
)

func histPt(day string, hhmm string, v float64, degraded bool) gex.HistoryPoint {
	t, _ := time.Parse("2006-01-02 15:04", day+" "+hhmm)
	return gex.HistoryPoint{AsOf: t, SessionDate: day, NetGexTotal: &v, Degraded: degraded, Kind: "measured"}
}

func TestBuildHistory(t *testing.T) {
	h := &gex.History{
		Market: "ES", Step: "grid", Unit: "usd_per_1pct",
		Points: []gex.HistoryPoint{
			histPt("2026-12-08", "14:40", -1e9, false),
			histPt("2026-12-08", "14:45", -2e9, false),
			histPt("2026-12-09", "14:40", -3e9, true),
			histPt("2026-12-09", "14:45", -4e9, false),
			histPt("2026-12-10", "14:40", -5e9, false),
			{AsOf: time.Date(2026, 12, 10, 14, 45, 0, 0, time.UTC), SessionDate: "2026-12-10"}, // no value: dropped
		},
		Breaks: []gex.HistoryBreak{
			{SessionDate: "2026-12-08", Reason: "before the window"},
			{SessionDate: "2026-12-09", Reason: "inside"},
		},
	}
	now := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	lv := -6e9
	live := &gex.Snapshot{AsOf: time.Date(2026, 12, 10, 14, 58, 0, 0, time.UTC), Regime: gex.Regime{NetGexTotal: &lv}}

	// All sessions, the live point appended at now.
	v := BuildHistory(h, live, 0, now)
	if v.Sessions != 3 || len(v.Points) != 6 {
		t.Fatalf("all: sessions %d points %d", v.Sessions, len(v.Points))
	}
	last := v.Points[5]
	if !last.Live || last.V != -6e9 || last.T != now.Unix() || last.Session != "2026-12-10" {
		t.Errorf("live point = %+v", last)
	}
	if !v.Points[2].Degraded || v.Points[2].V != -3e9 {
		t.Errorf("degraded flag lost: %+v", v.Points[2])
	}
	// The 12-08 break sits at or before the first kept point: no boundary
	// to mark. The 12-09 one lands on that session's first point.
	if len(v.Breaks) != 1 || v.Breaks[0].Session != "2026-12-09" || v.Breaks[0].T != v.Points[2].T {
		t.Errorf("breaks = %+v", v.Breaks)
	}

	// Keep the last two sessions: 12-08 goes, and with it nothing else.
	v = BuildHistory(h, nil, 2, now)
	if v.Sessions != 2 || len(v.Points) != 3 || v.Points[0].Session != "2026-12-09" {
		t.Fatalf("last 2: sessions %d points %+v", v.Sessions, v.Points)
	}
	if len(v.Breaks) != 0 {
		t.Errorf("a break on the window's first session is no boundary: %+v", v.Breaks)
	}
	// Keep more sessions than exist: everything stays.
	if v := BuildHistory(h, nil, 9, now); len(v.Points) != 5 {
		t.Errorf("last 9: points %d", len(v.Points))
	}

	// A live read that merely repeats the last stored row (closed session)
	// adds no point; a different value at the same as_of does.
	same := -5e9
	dup := &gex.Snapshot{AsOf: time.Date(2026, 12, 10, 14, 40, 0, 0, time.UTC), Regime: gex.Regime{NetGexTotal: &same}}
	if v := BuildHistory(h, dup, 0, now); len(v.Points) != 5 {
		t.Errorf("duplicate live appended: %d points", len(v.Points))
	}
	repriced := -5.5e9
	dup.Regime.NetGexTotal = &repriced
	if v := BuildHistory(h, dup, 0, now); len(v.Points) != 6 || !v.Points[5].Live {
		t.Errorf("repriced live missing: %+v", v.Points)
	}

	// Empty engine answer: empty arrays, never null, so the JS can index.
	if v := BuildHistory(&gex.History{Market: "ES"}, nil, 5, now); v.Points == nil || v.Breaks == nil || v.Sessions != 0 {
		t.Errorf("empty = %+v", v)
	}
}
