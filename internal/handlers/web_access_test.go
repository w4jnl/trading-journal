package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/w4jnl/trading-journal/internal/importer"
	"github.com/w4jnl/trading-journal/internal/models"
)

// A person who lands on an error gets a page with a way back; a script, htmx
// and a normal response are left alone.
func TestErrorPages(t *testing.T) {
	fx := newPositionFixture(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /gone", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	mux.HandleFunc("GET /bad", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad week id: expected YYYY-Www", http.StatusBadRequest)
	})
	mux.HandleFunc("GET /boom", func(w http.ResponseWriter, r *http.Request) { fx.h.serverError(w, http.ErrBodyNotAllowed) })
	mux.HandleFunc("GET /ok", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("fine")) })
	mux.HandleFunc("GET /json", func(w http.ResponseWriter, r *http.Request) { writeJSONError(w, http.StatusConflict, "busy") })
	h := fx.h.ErrorPages(mux)
	get := func(path string, header ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://journal.test"+path, nil).WithContext(WithNonce(fx.ctx, "n"))
		req.Header.Set("Accept", "text/html,application/xhtml+xml")
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	for path, want := range map[string]struct {
		code int
		text string
	}{"/gone": {404, "There is nothing at this address"}, "/nowhere": {404, "There is nothing at this address"},
		"/bad": {400, "Bad week id: expected YYYY-Www"}, "/boom": {500, "The log has the details"}} {
		rec := get(path, "Referer", "http://journal.test/trades?symbol_root=ES")
		body := rec.Body.String()
		if rec.Code != want.code || !strings.Contains(body, want.text) || !strings.Contains(body, `href="/dashboard"`) || !strings.Contains(body, `href="/trades?symbol_root=ES"`) {
			t.Errorf("%s = %d, want a %d page saying %q with a way back", path, rec.Code, want.code, want.text)
		}
		if strings.Contains(body, http.ErrBodyNotAllowed.Error()) {
			t.Errorf("%s shows the internal error", path)
		}
	}
	if rec := get("/bad", "Referer", "https://evil.example/journal.test/x"); strings.Contains(rec.Body.String(), "evil.example") || strings.Contains(rec.Body.String(), ">Back<") {
		t.Error("a foreign referer must not become the back link")
	}
	if rec := get("/bad", "HX-Request", "true"); rec.Body.String() != "bad week id: expected YYYY-Www\n" {
		t.Errorf("htmx got %q", rec.Body.String())
	}
	if rec := get("/bad", "Accept", "*/*"); strings.Contains(rec.Body.String(), "<html") {
		t.Error("a script must get the bare text")
	}
	if rec := get("/ok"); rec.Code != 200 || rec.Body.String() != "fine" {
		t.Errorf("ok = %d %q", rec.Code, rec.Body.String())
	}
	if rec := get("/json"); rec.Code != 409 || !strings.Contains(rec.Body.String(), `"busy"`) {
		t.Errorf("json error = %d %q", rec.Code, rec.Body.String())
	}
}

// The sheet's g / n / b keys: the tag changes and nothing else does.
func TestEntryTagSave(t *testing.T) {
	fx := newPositionFixture(t)
	res, err := fx.h.DB.Exec(`INSERT INTO journal_entries (user_id, entry_date, body, scope, tag, tag_source) VALUES (?, '2026-05-01 00:00:00 +0000 UTC', 'note', 'day', 'good', 'api')`, fx.uid)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if _, err := fx.h.DB.Exec(`INSERT INTO journal_entry_labels (journal_entry_id, kind, label, source) VALUES (?, 'mistake', 'fomo', 'api')`, id); err != nil {
		t.Fatal(err)
	}
	post := func(entry int64, tag string) int {
		req := httptest.NewRequest(http.MethodPost, "/entries/x/tag", strings.NewReader(url.Values{"tag": {tag}}.Encode())).WithContext(fx.ctx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetPathValue("id", strconv.FormatInt(entry, 10))
		rec := httptest.NewRecorder()
		fx.h.EntryTagSave(rec, req)
		return rec.Code
	}
	before := fx.h.LiveData.Version(fx.uid)
	if c := post(id, "bad"); c != http.StatusNoContent {
		t.Fatalf("tag = %d", c)
	}
	var body, tag, tagSrc, labelSrc string
	if err := fx.h.DB.QueryRow(`SELECT e.body, e.tag, e.tag_source, l.source FROM journal_entries e JOIN journal_entry_labels l ON l.journal_entry_id = e.id WHERE e.id = ?`, id).Scan(&body, &tag, &tagSrc, &labelSrc); err != nil {
		t.Fatal(err)
	}
	if body != "note" || tag != "bad" || tagSrc != "trader" || labelSrc != "api" {
		t.Errorf("after the key: %q %s by %s, label by %s; want only the tag changed, by the trader", body, tag, tagSrc, labelSrc)
	}
	if fx.h.LiveData.Version(fx.uid) == before {
		t.Error("the tag must reach the open pages")
	}
	if c := post(id, "great"); c != http.StatusBadRequest {
		t.Errorf("unknown tag = %d, want 400", c)
	}
	other, err := fx.q.CreateUser(fx.ctx, models.CreateUserParams{Username: "other"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.h.DB.Exec(`UPDATE journal_entries SET user_id = ? WHERE id = ?`, other.ID, id); err != nil {
		t.Fatal(err)
	}
	if c := post(id, "good"); c != http.StatusNotFound {
		t.Errorf("another user's note = %d, want 404", c)
	}
}

// What the pages say: a day that has not started has no note editor, the
// import card names the next step, a taken ref is said in words.
func TestPagesSayWhatToDo(t *testing.T) {
	fx := newPositionFixture(t)
	day := func(d time.Time) string {
		req := httptest.NewRequest(http.MethodGet, "/journal/x", nil).WithContext(WithNonce(fx.ctx, "n"))
		req.SetPathValue("date", d.Format("2006-01-02"))
		rec := httptest.NewRecorder()
		fx.h.JournalPage(rec, req)
		return rec.Body.String()
	}
	now := time.Now().UTC()
	if b := day(now); !strings.Contains(b, `class="journal-form"`) {
		t.Error("today needs its editor")
	}
	if b := day(now.AddDate(0, 0, 3)); strings.Contains(b, `class="journal-form"`) || !strings.Contains(b, "has not started") {
		t.Error("a future day must say why there is no note editor")
	}

	card := func(o importer.Outcome) string {
		rec := httptest.NewRecorder()
		fx.h.renderPartial(rec, "_import_outcome.html", "import_outcome", o)
		return rec.Body.String()
	}
	if b := card(importer.Outcome{Format: "motivewave_csv", FillsParsed: 13, ExecsInserted: 13, AccountsCreated: 5, InstrumentsStubbed: 2, TradesCreated: 7}); !strings.Contains(b, "Confirm the accounts") || !strings.Contains(b, "Fill in the ticks") || !strings.Contains(b, "View trades") {
		t.Errorf("card without next steps: %s", b)
	}
	if b := card(importer.Outcome{ErrorMessage: `parse: row 2: unknown action "BUY"`}); !strings.Contains(b, "Row 2 could not be read") {
		t.Errorf("raw error on the card: %s", b)
	}

	form := url.Values{"name": {"x"}, "account_ref": {fx.acct.AccountRef}, "import_source": {fx.acct.ImportSource}, "firm": {"apex"}, "type": {"live"}, "currency": {"USD"}}
	req := httptest.NewRequest(http.MethodPost, "/accounts/new", strings.NewReader(form.Encode())).WithContext(fx.ctx)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	fx.h.AccountsCreate(rec, req)
	if loc, _ := url.QueryUnescape(rec.Header().Get("Location")); !strings.Contains(loc, "already have an account") || strings.Contains(loc, "constraint") {
		t.Errorf("taken ref -> %s", loc)
	}
}
