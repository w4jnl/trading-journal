package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/w4jnl/trading-journal/internal/models"
)

// Only the trader closes a lesson: one from last year is still open.
func TestOldLessonStaysOpen(t *testing.T) {
	fx := newPositionFixture(t)
	key := "chased"
	if err := fx.h.Queries.InsertLesson(fx.ctx, models.InsertLessonParams{
		UserID: userID(fx.ctx), Day: "2025-01-02", Scope: "trade", MistakeKey: &key, Text: "Wait for the retest.",
	}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	fx.h.LessonsPage(rec, httptest.NewRequest(http.MethodGet, "/journal/lessons", nil).WithContext(fx.ctx))
	if page := rec.Body.String(); !strings.Contains(page, "Wait for the retest.") || strings.Contains(page, "No open lessons") {
		t.Errorf("an old unlearned lesson is not listed as open:\n%s", page)
	}
	if top := fx.h.topOpenLessons(fx.ctx, 3); len(top) != 1 {
		t.Errorf("the plan leads with %+v", top)
	}
	if _, err := fx.h.Queries.MarkLessonKeyLearned(fx.ctx, models.MarkLessonKeyLearnedParams{UserID: userID(fx.ctx), MistakeKey: &key}); err != nil {
		t.Fatal(err)
	}
	if open := fx.h.openLessons(fx.ctx); len(open) != 0 {
		t.Errorf("learned, yet open: %+v", open)
	}
}

func TestTradeCommission(t *testing.T) {
	v, zero := 4.5, 0.0
	for name, c := range map[string]struct {
		comm, gross *float64
		want        string
	}{
		"charged":      {&v, &v, "4.50"},
		"a zero rate":  {&zero, &v, "0.00"},
		"no rate":      {nil, &v, "no rate"},
		"no tick size": {nil, nil, "—"},
	} {
		if got := string(tradeCommission(c.comm, c.gross)); !strings.Contains(got, c.want) || (c.comm != nil) != (got == c.want) && c.want != "—" {
			t.Errorf("%s = %q, want %q", name, got, c.want)
		}
	}
}

// The day page's links out (the open lessons show on a day still ahead) carry the whole page, so Back keeps the chain.
func TestDayPageBackLinks(t *testing.T) {
	fx := newPositionFixture(t)
	if err := fx.h.Queries.InsertLesson(fx.ctx, models.InsertLessonParams{UserID: userID(fx.ctx), Day: "2026-10-08", Scope: "day", Text: "Stop after two losers."}); err != nil {
		t.Fatal(err)
	}
	day := time.Now().In(fx.h.localTZ()).Format("2006-01-02")
	req := httptest.NewRequest(http.MethodGet, "/journal/"+day+"?back=%2Fjournal%3Ftag%3Dbad", nil).WithContext(fx.ctx)
	req.SetPathValue("date", day)
	rec := httptest.NewRecorder()
	fx.h.JournalPage(rec, req)
	page := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("day page = %d", rec.Code)
	}
	if want := "/journal/lessons?back=%2fjournal%2f" + day + "%3fback%3d"; !strings.Contains(page, want) {
		i := strings.Index(page, "/journal/lessons?back=")
		t.Errorf("no %q; the lessons link is %q", want, page[max(i, 0):min(max(i, 0)+120, len(page))])
	}
}
