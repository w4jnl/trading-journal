package gexview

import (
	"math"
	"time"

	"github.com/w4jnl/trading-journal/internal/gex"
)

// HistoryView feeds the Gamma page's net GEX history chart (the GEXHistory
// handler): the engine's stored series (update 013) trimmed to the last N
// sessions, plus the live, repriced value as the last point so the line
// ends at "now". Points are compact on purpose - five sessions of grid rows
// is about 400 of them.
type HistoryView struct {
	Market   string         `json:"market"`
	Step     string         `json:"step"`
	Unit     string         `json:"unit"`
	Sessions int            `json:"sessions"` // distinct sessions among Points
	Points   []HistoryPoint `json:"points"`
	Breaks   []HistoryBreak `json:"breaks"`
}

// HistoryPoint is one chart point. T is unix seconds: the row's as_of, or
// the request time for the live point. Session is the New York day.
type HistoryPoint struct {
	T        int64   `json:"t"`
	V        float64 `json:"v"`
	Session  string  `json:"s"`
	Degraded bool    `json:"d,omitempty"`
	Kind     string  `json:"k,omitempty"`
	Vendor   string  `json:"vendor,omitempty"`
	Live     bool    `json:"live,omitempty"`
}

// HistoryBreak is a vertical marker: the series is not comparable across
// the boundary before Session. T is the first kept point of that session
// or a later one, 0 when no kept point follows the break (the chart then
// lists the reason without a marker).
type HistoryBreak struct {
	T       int64  `json:"t"`
	Session string `json:"s"`
	Reason  string `json:"reason"`
}

// BuildHistory shapes an engine History for the chart. It drops rows with
// no value, keeps the last `sessions` sessions (0 = all), appends live
// (nil = none) stamped at now unless it merely repeats the last stored row
// (same as_of and value: the closed-session case), and places each break
// on the first kept point at or after its session; breaks the kept window
// no longer crosses are dropped.
func BuildHistory(h *gex.History, live *gex.Snapshot, sessions int, now time.Time) HistoryView {
	v := HistoryView{Market: h.Market, Step: h.Step, Unit: h.Unit, Points: []HistoryPoint{}, Breaks: []HistoryBreak{}}

	pts := make([]HistoryPoint, 0, len(h.Points)+1)
	var last *gex.HistoryPoint // the newest stored row with a value
	for i := range h.Points {
		p := h.Points[i]
		if p.NetGexTotal == nil {
			continue
		}
		last = &h.Points[i]
		pts = append(pts, HistoryPoint{
			T: p.AsOf.Unix(), V: *p.NetGexTotal, Session: p.SessionDate,
			Degraded: p.Degraded, Kind: p.Kind, Vendor: p.Vendor,
		})
	}
	if sessions > 0 {
		// Rows arrive in as_of order, so the sessions are contiguous: walk
		// back from the end until the Nth distinct date begins.
		seen := 0
		cut := 0
		for i := len(pts) - 1; i >= 0; i-- {
			if i == len(pts)-1 || pts[i].Session != pts[i+1].Session {
				seen++
				if seen > sessions {
					cut = i + 1
					break
				}
			}
		}
		pts = pts[cut:]
	}

	if live != nil {
		if lv, ok := live.Regime.Total(); ok {
			dup := last != nil && last.AsOf.Equal(live.AsOf) && math.Abs(*last.NetGexTotal-lv) < 1e-6
			if !dup {
				pts = append(pts, HistoryPoint{
					T: now.Unix(), V: lv, Live: true,
					Session: live.AsOf.In(Eastern()).Format("2006-01-02"),
				})
			}
		}
	}

	seenSess := map[string]bool{}
	for _, p := range pts {
		seenSess[p.Session] = true
	}
	v.Sessions = len(seenSess)
	v.Points = pts

	for _, b := range h.Breaks {
		var t int64
		for _, p := range pts {
			if p.Session >= b.SessionDate {
				t = p.T
				break
			}
		}
		if t == 0 {
			continue
		}
		// A break at or before the first kept point sits on no boundary the
		// chart shows; the window starts after it.
		if len(pts) > 0 && pts[0].Session >= b.SessionDate {
			continue
		}
		v.Breaks = append(v.Breaks, HistoryBreak{T: t, Session: b.SessionDate, Reason: b.Reason})
	}
	return v
}
