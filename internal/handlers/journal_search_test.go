package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/w4jnl/trading-journal/internal/models"
)

func TestSearchTerms(t *testing.T) {
	for in, want := range map[string][]string{
		"":                   nil,
		"  Late   ENTRY ":    {"late", "entry"},
		`"Late  entry" stop`: {"late entry", "stop"},
		`moved "the stop`:    {"moved", "the stop"},
		`""`:                 nil,
		"Überzeugung":        {"überzeugung"},
	} {
		if got := searchTerms(in); !reflect.DeepEqual(got, want) {
			t.Errorf("%q = %q, want %q", in, got, want)
		}
	}
}

func TestSearchSnippet(t *testing.T) {
	long := strings.Repeat("filler words here ", 40) + "then I moved the <b>Stop</b> too soon " + strings.Repeat("and more ", 40)
	got := string(searchSnippet(long, []string{"stop"}, 90))
	if !strings.Contains(got, "&lt;b&gt;<mark>Stop</mark>&lt;/b&gt;") || !strings.HasPrefix(got, "…") || !strings.HasSuffix(got, "…") {
		t.Errorf("snippet = %q", got)
	}
	if got := string(searchSnippet("short & sweet", []string{"absent"}, 90)); got != "short &amp; sweet" {
		t.Errorf("no match = %q", got)
	}
	if got := string(searchSnippet("ÉCLAIR first", []string{"éclair"}, 90)); got != "<mark>ÉCLAIR</mark> first" {
		t.Errorf("accents = %q", got)
	}
}

func TestJournalSearch(t *testing.T) {
	fx := newPositionFixture(t)
	add := func(day int, body string) {
		t.Helper()
		if _, err := fx.q.CreateJournalEntry(fx.ctx, models.CreateJournalEntryParams{UserID: &fx.uid, Scope: "day", Body: body,
			EntryDate: time.Date(2026, 3, day, 0, 0, 0, 0, time.UTC)}); err != nil {
			t.Fatal(err)
		}
	}
	add(1, "Chased the open.\nMoved the\nstop twice.")
	add(2, "Patient today. <!-- tj-ai:lesson key=chased | x -->")
	add(3, "The STOP held, 100% calm")
	var other int64
	if err := fx.h.DB.QueryRow(`INSERT INTO users (username) VALUES ('other') RETURNING id`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.q.CreateJournalEntry(fx.ctx, models.CreateJournalEntryParams{UserID: &other, Scope: "day", Body: "their stop",
		EntryDate: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}

	days := func(query string, limit int) string {
		t.Helper()
		f := parseJournalFilters(httptest.NewRequest(http.MethodGet, "/journal?"+query, nil), time.UTC)
		rows, err := listJournalFeedFiltered(fx.ctx, fx.h.DB, f, limit)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, r.EntryDate.Format("2"))
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct {
		q, want string
		limit   int
	}{
		{"stop", "3 1", 10},
		{"stop", "3", 1},              // the limit counts matches, not rows read
		{"stop chased", "1", 10},      // every word
		{`"moved the stop"`, "1", 10}, // over a line break
		{"chased", "1", 10},           // not the hidden comment on the 2nd
		{"100%", "3", 10},             // no wildcard
		{"_", "", 10},
		{"nothing", "", 10},
	} {
		if got := days("q="+url.QueryEscape(c.q), c.limit); got != c.want {
			t.Errorf("%q = %q, want %q", c.q, got, c.want)
		}
	}
	if got := days("q=stop&to=2026-03-02", 10); got != "1" {
		t.Errorf("with a date filter = %q", got)
	}

	rec := httptest.NewRecorder()
	fx.h.JournalFeed(rec, httptest.NewRequest(http.MethodGet, "/journal?q=stop&scope=day", nil).WithContext(fx.ctx))
	body := rec.Body.String()
	for _, want := range []string{
		`name="q" value="stop"`, `type="hidden" name="scope" value="day"`,
		"The <mark>STOP</mark> held", `href="/journal/export.md?q=stop&amp;scope=day"`, `href="/journal?scope=day" title="Remove filter"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("feed misses %q", want)
		}
	}
	if strings.Contains(body, "Patient today") {
		t.Error("feed lists a note without the word")
	}
}
