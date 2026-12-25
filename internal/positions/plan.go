package positions

import (
	"math"

	"github.com/w4jnl/trading-journal/internal/models"
)

// PlannedRisk is the money at risk between the entry and a planned stop
// for qty contracts: the price distance times the instrument's value per
// point (tick_value / tick_size, else the multiplier). nil when the
// instrument has no specs yet (a stub awaiting setup), when the stop sits
// on the entry, or when either price is not positive. The sign of the
// distance is ignored; a caller that knows the direction asks StopProtects
// first, because a stop beyond the entry puts nothing at risk.
func PlannedRisk(entry, stop, qty float64, inst models.Instrument) *float64 {
	mult, ok := PointValue(inst)
	if !ok || entry <= 0 || stop <= 0 || qty <= 0 {
		return nil
	}
	risk := math.Abs(entry-stop) * mult * qty
	if risk == 0 {
		return nil
	}
	return &risk
}

// StopProtects reports whether a stop sits on the losing side of the entry.
// One on the other side is the trader's to record (trailed into profit, or
// a typo), but the distance to it is no risk, and R must not divide by it.
func StopProtects(direction string, entry, stop float64) bool {
	if direction == "short" {
		return stop > entry
	}
	return stop < entry
}

// PlannedStop is the stop price that puts the given money at risk for qty
// contracts: the risk over the point value, taken off the entry on the
// losing side (below for a long, above for a short) and snapped to the
// instrument's tick. nil on a stub instrument or non-positive inputs.
func PlannedStop(entry, risk, qty float64, direction string, inst models.Instrument) *float64 {
	mult, ok := PointValue(inst)
	if !ok || entry <= 0 || risk <= 0 || qty <= 0 {
		return nil
	}
	dist := risk / (mult * qty)
	if inst.TickSize != nil && *inst.TickSize > 0 {
		dist = math.Round(dist / *inst.TickSize) * *inst.TickSize
	}
	if dist <= 0 {
		return nil
	}
	stop := entry - dist
	if direction == "short" {
		stop = entry + dist
	}
	if stop <= 0 {
		return nil
	}
	return &stop
}

// PointValue is the money one contract makes per one point of price: the
// tick value over the tick size, else the bare multiplier. ok is false on
// a stub instrument (no specs yet) or a non-positive value.
func PointValue(inst models.Instrument) (float64, bool) {
	var mult float64
	switch {
	case inst.TickSize != nil && inst.TickValue != nil && *inst.TickSize > 0:
		mult = *inst.TickValue / *inst.TickSize
	case inst.Multiplier != nil:
		mult = *inst.Multiplier
	default:
		return 0, false
	}
	if mult <= 0 {
		return 0, false
	}
	return mult, true
}

// RMultiple is net P&L over planned risk, nil when either is missing or
// the risk is not positive.
func RMultiple(net, risk *float64) *float64 {
	if net == nil || risk == nil || *risk <= 0 {
		return nil
	}
	r := *net / *risk
	return &r
}
