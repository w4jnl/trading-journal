package dayplan

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/w4jnl/trading-journal/internal/db/dbtest"
	"github.com/w4jnl/trading-journal/internal/journal"
	"github.com/w4jnl/trading-journal/internal/models"
)

func ptr[T any](v T) *T { return &v }

func TestNormalize(t *testing.T) {
	p := Plan{Day: "2026-10-09", Bias: " Long ", StopTime: "9:30", MaxTrades: ptr(int64(0)), MaxLoss: ptr(0.0), Levels: " 7700 \n", Notes: " x "}
	if err := Normalize(&p); err != nil {
		t.Fatal(err)
	}
	if p.Bias != "long" || p.StopTime != "09:30" || p.MaxTrades != nil || p.MaxLoss != nil || p.Levels != "7700" || p.Notes != "x" {
		t.Errorf("normalized = %+v", p)
	}
	for name, bad := range map[string]Plan{
		"day":       {Day: "9 Oct"},
		"bias":      {Day: "2026-10-09", Bias: "up"},
		"stop time": {Day: "2026-10-09", StopTime: "25:00"},
		"cap":       {Day: "2026-10-09", MaxTrades: ptr(int64(-1))},
		"loss":      {Day: "2026-10-09", MaxLoss: ptr(-1.0)},
		"length":    {Day: "2026-10-09", Notes: strings.Repeat("x", maxText+1)},
	} {
		var ve journal.ValidationError
		if err := Normalize(&bad); !errors.As(err, &ve) {
			t.Errorf("%s: err = %v, want a validation error", name, err)
		}
	}
}

func TestStopMinutesAndNumbers(t *testing.T) {
	for in, want := range map[string]int{"09:30": 570, "00:00": 0, "23:59": 1439} {
		if m, ok := (Plan{StopTime: in}).StopMinutes(); !ok || m != want {
			t.Errorf("%s = %d %v, want %d", in, m, ok, want)
		}
	}
	for _, in := range []string{"", "soon"} {
		if _, ok := (Plan{StopTime: in}).StopMinutes(); ok {
			t.Errorf("%q has no minutes", in)
		}
	}
	if v, err := ParseInt(" 4 "); err != nil || v == nil || *v != 4 {
		t.Errorf("ParseInt = %v %v", v, err)
	}
	if v, err := ParseFloat("400,5"); err != nil || v == nil || *v != 400.5 {
		t.Errorf("a decimal comma = %v %v", v, err)
	}
	if v, err := ParseInt(""); v != nil || err != nil {
		t.Errorf("empty = %v %v, want none", v, err)
	}
	if _, err := ParseInt("4.5"); err == nil {
		t.Error("half a decision accepted")
	}
	if _, err := ParseFloat("lots"); err == nil {
		t.Error("a word accepted as money")
	}
}

// A second save replaces the plan and keeps when it was first written (the
// digest counts plans written late); an empty one deletes it.
func TestSaveReplacesAndDeletes(t *testing.T) {
	conn := dbtest.Open(t, "test")
	q := models.New(conn)
	uid := dbtest.BootstrapUserID(t, conn, "test")
	ctx := context.Background()
	first := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	if p, err := Save(ctx, q, uid, Plan{Day: "2026-10-09", Bias: "long"}, first); err != nil || p == nil || p.Bias != "long" {
		t.Fatalf("save = %+v %v", p, err)
	}
	p, err := Save(ctx, q, uid, Plan{Day: "2026-10-09", Bias: "short", MaxTrades: ptr(int64(3))}, first.Add(time.Hour))
	if err != nil || p.Bias != "short" || p.MaxTrades == nil || *p.MaxTrades != 3 || !p.CreatedAt.Equal(first) || !p.UpdatedAt.Equal(first.Add(time.Hour)) {
		t.Fatalf("second save = %+v %v", p, err)
	}
	if ps, err := List(ctx, q, uid, "2026-10-01", "2026-10-31"); err != nil || len(ps) != 1 {
		t.Errorf("list = %v %v", ps, err)
	}
	if p, err := Get(ctx, q, uid+1, "2026-10-09"); p != nil || err != nil {
		t.Errorf("another user sees %+v %v", p, err)
	}
	if p, err := Save(ctx, q, uid, Plan{Day: "2026-10-09"}, first); p != nil || err != nil {
		t.Errorf("empty save = %+v %v, want deleted", p, err)
	}
	if p, _ := Get(ctx, q, uid, "2026-10-09"); p != nil {
		t.Errorf("still there: %+v", p)
	}
}
