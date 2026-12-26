package handlers

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/w4jnl/trading-journal/internal/ai"
	"github.com/w4jnl/trading-journal/internal/models"
	"github.com/w4jnl/trading-journal/internal/secretbox"
)

// useOwnProvider gives the fixture's user a Gemini key served by a fake
// provider that answers every review with reply.
func useOwnProvider(t *testing.T, h *Handlers, uid int64, reply string) *fakeProvider {
	t.Helper()
	const key = "sk-buttons-key-01"
	fp := newFakeProvider(t, key, reply)
	withPresetURL(t, "gemini", fp.URL)
	box, _ := secretbox.New(bytes.Repeat([]byte{0x22}, 32))
	h.AISecrets, h.AIJobs, h.AIReviews = box, ai.NewJobManager(nil), ai.NewReviews(nil, 2)
	enc, nonce, _ := box.Seal(key)
	if err := h.Queries.UpsertUserAISettings(context.Background(), models.UpsertUserAISettingsParams{
		UserID: uid, Provider: "gemini", Model: "gemini-pro", ApiKeyEnc: enc, ApiKeyNonce: nonce,
	}); err != nil {
		t.Fatal(err)
	}
	return fp
}

func aiButtonMux(h *Handlers) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /ai/entry/{id}", h.AIAnalyzeEntry)
	mux.HandleFunc("POST /ai/trade/{id}", h.AIAnalyzeTrade)
	mux.HandleFunc("POST /ai/set/{id}", h.AIAnalyzeSet)
	mux.HandleFunc("POST /ai/note/day/{date}", h.AIAnalyzeDayNote)
	mux.HandleFunc("POST /ai/note/week/{week}", h.AIAnalyzeWeekNote)
	mux.HandleFunc("GET /journal/week/{week}", h.WeekJournalPage)
	mux.HandleFunc("GET /trades/sets/{id}", h.TradeSetDetail)
	mux.HandleFunc("GET /trades/{id}", h.TradeDetail)
	mux.HandleFunc("POST /trades/{id}/journal", h.TradeJournalSave)
	mux.HandleFunc("GET /ai/review/{id}", h.AIReviewStatus)
	return mux
}

// settle waits for the background reviews to land.
func settle(t *testing.T, h *Handlers) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.AIReviews.Wait(ctx); err != nil {
		t.Fatalf("reviews did not finish: %v", err)
	}
}

func serve(ctx context.Context, mux *http.ServeMux, method, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil).WithContext(ctx)
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// A day or week with no note yet still offers Analyze: the click creates the
// note and writes the review; a second click on the reviewed note writes a
// fresh review below the first.
func TestAnalyzeNoteCreatesAndReanalyzes(t *testing.T) {
	h, ctx, uid := setsFixture(t)
	fp := useOwnProvider(t, h, uid, "- **Result:** steady.\n\n<!-- tj-ai:verdict tag=good -->")
	mux := aiButtonMux(h)

	// The empty week page already shows the button.
	page := serve(ctx, mux, http.MethodGet, "/journal/week/2026-W41").Body.String()
	if !strings.Contains(page, `hx-post="/ai/note/week/2026-W41"`) || !strings.Contains(page, "✨ Analyze") {
		t.Fatalf("empty week page lacks the Analyze button")
	}

	rec := serve(ctx, mux, http.MethodPost, "/ai/note/week/2026-W41")
	if rec.Code != http.StatusOK || rec.Header().Get("HX-Refresh") != "true" {
		t.Fatalf("week analyze = %d %q", rec.Code, rec.Body.String())
	}
	settle(t, h)
	if !strings.Contains(fp.system, "TRADING WEEK") {
		t.Errorf("week note got the wrong brief")
	}
	page = serve(ctx, mux, http.MethodGet, "/journal/week/2026-W41").Body.String()
	if !strings.Contains(page, "✨ Re-analyze") || !strings.Contains(page, "steady.") {
		t.Errorf("reviewed week page: no Re-analyze button or no review")
	}

	countReviews := func(scope string) int {
		var body string
		if err := h.DB.QueryRow(`SELECT body FROM journal_entries WHERE scope = ? AND user_id = ?`, scope, uid).Scan(&body); err != nil {
			t.Fatalf("%s entry: %v", scope, err)
		}
		return strings.Count(body, "### AI review")
	}
	for i := 1; i <= 2; i++ {
		if rec := serve(ctx, mux, http.MethodPost, "/ai/note/day/2026-10-09"); rec.Code != http.StatusOK {
			t.Fatalf("day analyze #%d = %d %q", i, rec.Code, rec.Body.String())
		}
		settle(t, h)
		if n := countReviews("day"); n != i {
			t.Errorf("after click %d the day note holds %d reviews", i, n)
		}
	}
	if !strings.Contains(fp.system, "WHOLE TRADING DAY") {
		t.Errorf("day note got the wrong brief")
	}

	// The existing-entry route re-analyzes too (the group page).
	var weekID int64
	_ = h.DB.QueryRow(`SELECT id FROM journal_entries WHERE scope = 'week'`).Scan(&weekID)
	rec = serve(ctx, mux, http.MethodPost, "/ai/entry/"+itoa64(weekID))
	settle(t, h)
	if rec.Code != http.StatusOK || countReviews("week") != 2 {
		t.Errorf("re-analyze by entry id = %d, reviews %d", rec.Code, countReviews("week"))
	}

	for _, bad := range []string{"/ai/note/week/2026-W99", "/ai/note/day/2026-13-40"} {
		if rec := serve(ctx, mux, http.MethodPost, bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", bad, rec.Code)
		}
	}
}

// A set review goes to the group note covering every account's leg (created
// on the first click), uses the group brief, and the set sheet shows it.
func TestAnalyzeSetReviewsItsGroupNote(t *testing.T) {
	h, ctx, uid := setsFixture(t)
	fp := useOwnProvider(t, h, uid, "- **Copy consistency:** bravo filled 2 ticks worse.\n\n<!-- tj-ai:verdict tag=neutral strategy=none mistakes=chased emotions=none -->")
	mux := aiButtonMux(h)
	var sid string
	if err := h.DB.QueryRow(`SELECT CAST(id AS TEXT) FROM trade_sets LIMIT 1`).Scan(&sid); err != nil {
		t.Fatal(err)
	}

	sheet := serve(ctx, mux, http.MethodGet, "/trades/sets/"+sid).Body.String()
	if !strings.Contains(sheet, `hx-post="/ai/set/`+sid+`"`) || !strings.Contains(sheet, "✨ Analyze") {
		t.Fatalf("set sheet lacks the Analyze button")
	}

	rec := serve(ctx, mux, http.MethodPost, "/ai/set/"+sid)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "AI review in progress") {
		t.Fatalf("set analyze = %d, not shown under review: %q", rec.Code, rec.Body.String())
	}
	settle(t, h)
	var gid int64
	if err := h.DB.QueryRow(`SELECT id FROM journal_entries WHERE scope = 'group'`).Scan(&gid); err != nil {
		t.Fatal(err)
	}
	rec = serve(ctx, mux, http.MethodGet, "/ai/review/"+itoa64(gid)+"?then=set&set="+sid)
	if rec.Header().Get("HX-Retarget") != "#trade-sheet-content" {
		t.Errorf("landed review does not redraw the sheet: %v", rec.Header())
	}
	sheet = rec.Body.String()
	for _, want := range []string{"✨ AI review added to the group note", "✨ Re-analyze", "bravo filled 2 ticks worse", "Open the group note", "Chased the entry", "gemini-pro via Google Gemini"} {
		if !strings.Contains(sheet, want) {
			t.Errorf("re-rendered set sheet lacks %q", want)
		}
	}
	if !strings.Contains(fp.system, "THIS ITEM IS A GROUP") {
		t.Errorf("set got the wrong brief")
	}
	var links int
	if err := h.DB.QueryRow(`SELECT COUNT(*) FROM journal_entry_trades jt JOIN journal_entries je ON je.id = jt.journal_entry_id WHERE je.scope = 'group' AND jt.trade_id IN (10, 11)`).Scan(&links); err != nil || links != 2 {
		t.Errorf("group note links %d of the set's 2 trades (%v)", links, err)
	}

	// The second click reviews the same note again rather than a new one.
	serve(ctx, mux, http.MethodPost, "/ai/set/"+sid)
	settle(t, h)
	var groups int
	_ = h.DB.QueryRow(`SELECT COUNT(*) FROM journal_entries WHERE scope = 'group'`).Scan(&groups)
	if groups != 1 {
		t.Errorf("group notes = %d, want 1", groups)
	}
	if rec := serve(ctx, mux, http.MethodPost, "/ai/set/99999"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown set = %d", rec.Code)
	}
}

// The trade journal page asks for a reload instead of the sheet swap.
func TestAnalyzeTradeFromPageReloads(t *testing.T) {
	h, ctx, uid := setsFixture(t)
	useOwnProvider(t, h, uid, "- **Exit:** fine.\n\n<!-- tj-ai:verdict tag=good strategy=none mistakes=none emotions=none -->")
	mux := aiButtonMux(h)
	rec := serve(ctx, mux, http.MethodPost, "/ai/trade/12?page=1")
	if rec.Code != http.StatusOK || rec.Header().Get("HX-Refresh") != "true" || rec.Body.Len() != 0 {
		t.Errorf("page analyze = %d refresh %q body %d", rec.Code, rec.Header().Get("HX-Refresh"), rec.Body.Len())
	}
	settle(t, h)
	if body := serve(ctx, mux, http.MethodGet, "/trades/12").Body.String(); !strings.Contains(body, "✨ Re-analyze") {
		t.Errorf("reviewed trade sheet lacks Re-analyze")
	}
	rec = serve(ctx, mux, http.MethodPost, "/ai/trade/12")
	if rec.Code != http.StatusOK || rec.Header().Get("HX-Refresh") != "" || !strings.Contains(rec.Body.String(), "AI review in progress") {
		t.Errorf("sheet analyze = %d refresh %q", rec.Code, rec.Header().Get("HX-Refresh"))
	}
	settle(t, h)
}

// A review runs on after the request that asked for it is gone; meanwhile
// the note is shown under review everywhere and its editor refuses saves;
// when it lands the sheet redraws with it, and a failure is shown once.
func TestReviewRunsInBackgroundAndLocksTheNote(t *testing.T) {
	h, ctx, uid := setsFixture(t)
	fp := useOwnProvider(t, h, uid, "- **Exit:** patient.\n\n<!-- tj-ai:verdict tag=good strategy=none mistakes=none emotions=none -->")
	gate := make(chan struct{})
	fp.mu.Lock()
	fp.gate = gate
	fp.mu.Unlock()
	mux := aiButtonMux(h)
	mux.HandleFunc("GET /trades", h.TradesPage)
	mux.HandleFunc("GET /journal", h.JournalFeed)

	// The click returns at once; the trader then leaves (the request's
	// context ends) and the review carries on.
	reqCtx, leave := context.WithCancel(ctx)
	rec := serve(reqCtx, mux, http.MethodPost, "/ai/trade/12")
	leave()
	sheet := rec.Body.String()
	var eid int64
	if err := h.DB.QueryRow(`SELECT id FROM journal_entries WHERE trade_id = 12`).Scan(&eid); err != nil {
		t.Fatal(err)
	}
	poll := "/ai/review/" + itoa64(eid) + "?then=trade&amp;trade=12"
	for _, want := range []string{"AI review in progress", "journal-entry--locked", `hx-get="` + poll + `"`} {
		if !strings.Contains(sheet, want) {
			t.Errorf("sheet under review lacks %q", want)
		}
	}
	if !h.AIReviews.TradePending(12) || !h.AIReviews.EntryPending(eid) {
		t.Fatal("review not pending")
	}
	if rec := serve(ctx, mux, http.MethodGet, "/ai/review/"+itoa64(eid)+"?then=trade&trade=12"); rec.Code != http.StatusNoContent {
		t.Errorf("poll while running = %d, want 204", rec.Code)
	}
	if body := serve(ctx, mux, http.MethodGet, "/trades?view=trades").Body.String(); !strings.Contains(body, `aria-label="AI review in progress"`) {
		t.Error("trades list shows no spinner on the trade under review")
	}
	if body := serve(ctx, mux, http.MethodGet, "/journal").Body.String(); !strings.Contains(body, "ai-pending-pill") {
		t.Error("journal feed shows no spinner on the note under review")
	}
	save := func() int {
		req := httptest.NewRequest(http.MethodPost, "/trades/12/journal", strings.NewReader(url.Values{"body": {"my edit"}}.Encode())).WithContext(ctx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := save(); code != http.StatusConflict {
		t.Errorf("manual save during the review = %d, want 409", code)
	}

	close(gate)
	settle(t, h)
	rec = serve(ctx, mux, http.MethodGet, "/ai/review/"+itoa64(eid)+"?then=trade&trade=12")
	if rec.Header().Get("HX-Retarget") != "#trade-sheet-content" || !strings.Contains(rec.Body.String(), "✨ AI review added.") ||
		!strings.Contains(rec.Body.String(), "patient.") || strings.Contains(rec.Body.String(), "journal-entry--locked") {
		t.Errorf("landed review: headers %v body %.300q", rec.Header(), rec.Body.String())
	}
	if code := save(); code != http.StatusOK {
		t.Errorf("manual save after the review = %d", code)
	}

	// A failing review: the sheet says so once.
	fp.mu.Lock()
	fp.gate, fp.status = nil, http.StatusServiceUnavailable
	fp.mu.Unlock()
	serve(ctx, mux, http.MethodPost, "/ai/trade/12")
	settle(t, h)
	if body := serve(ctx, mux, http.MethodGet, "/ai/review/"+itoa64(eid)+"?then=trade&trade=12").Body.String(); !strings.Contains(body, "AI review failed:") || !strings.Contains(body, "overloaded") || strings.Contains(body, "AI review added") {
		t.Errorf("failure not shown: %.300q", body)
	}
	if body := serve(ctx, mux, http.MethodGet, "/trades/12").Body.String(); strings.Contains(body, "AI review failed") {
		t.Error("failure shown twice")
	}
}

// A day run locks only the notes it writes, from its start until each one's
// review lands: other days stay editable and analyzable, the run's own notes
// refuse edits, a second full-day review (prepare_day) waits, and another
// day's page shows the running day with a link.
func TestDayRunLocksOnlyItsNotes(t *testing.T) {
	h, ctx, uid := setsFixture(t)
	fp := useOwnProvider(t, h, uid, "- **Result:** steady.\n\n<!-- tj-ai:verdict tag=good strategy=none mistakes=none emotions=none -->")
	gate := make(chan struct{})
	fp.mu.Lock()
	fp.gate = gate
	fp.mu.Unlock()
	mux := aiButtonMux(h)
	mux.HandleFunc("POST /ai/day/{date}", h.AIDayStart)
	mux.HandleFunc("GET /ai/day/{date}/status", h.AIDayStatus)
	mux.HandleFunc("POST /journal/{date}", h.JournalSave)
	mux.HandleFunc("POST /journal/week/{week}", h.WeekJournalSave)
	mux.HandleFunc("POST /api/v1/prepare-day", h.APIPrepareDay)
	form := func(path, body string) int {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(url.Values{"body": {body}}.Encode())).WithContext(ctx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}

	serve(ctx, mux, http.MethodPost, "/ai/day/2026-10-09")
	// prepare_day and the hold happen before the first review, which the
	// gate keeps waiting. The run holds its notes one after another, the day
	// note last, so that one says all are held.
	var dayID, groupID, tradeID int64
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		_ = h.DB.QueryRow(`SELECT id FROM journal_entries WHERE scope = 'day'`).Scan(&dayID)
		if dayID != 0 && h.AIReviews.EntryPending(dayID) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = h.DB.QueryRow(`SELECT id FROM journal_entries WHERE scope = 'group'`).Scan(&groupID)
	_ = h.DB.QueryRow(`SELECT id FROM journal_entries WHERE trade_id = 12`).Scan(&tradeID)
	for name, id := range map[string]int64{"day": dayID, "set group": groupID, "trade 12": tradeID} {
		if id == 0 || !h.AIReviews.EntryPending(id) {
			t.Errorf("%s note (%d) not held by the day run", name, id)
		}
	}
	if !h.AIReviews.TradePending(10) || !h.AIReviews.TradePending(11) {
		t.Error("the set's trades show no review")
	}

	// The run's own notes refuse edits ...
	if code := form("/journal/2026-10-09", "my edit"); code != http.StatusConflict {
		t.Errorf("editing the day under review = %d, want 409", code)
	}
	// ... while the rest of the journal stays open.
	if code := form("/journal/2026-10-08", "another day"); code != http.StatusSeeOther {
		t.Errorf("editing another day during the run = %d, want 303", code)
	}
	if code := form("/journal/week/2026-W40", "a week note"); code != http.StatusSeeOther {
		t.Errorf("editing a week during the run = %d, want 303", code)
	}
	if rec := serve(ctx, mux, http.MethodPost, "/ai/note/day/2026-10-08"); rec.Code != http.StatusOK {
		t.Errorf("analyzing another day's note during the run = %d %q", rec.Code, rec.Body.String())
	}
	// A note of the run asked for again is simply already under review.
	if rec := serve(ctx, mux, http.MethodPost, "/ai/trade/12"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "AI review in progress") {
		t.Errorf("analyze on a held note = %d", rec.Code)
	}
	// A second full-day review waits for this one.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/prepare-day", strings.NewReader(`{"date":"2026-10-08"}`)).WithContext(ctx)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "day review is running") {
		t.Errorf("prepare_day during the run = %d %q", rec.Code, rec.Body.String())
	}
	if body := serve(ctx, mux, http.MethodGet, "/ai/day/2026-10-08/status").Body.String(); !strings.Contains(body, "AI is reviewing") || !strings.Contains(body, `href="/journal/2026-10-09"`) {
		t.Errorf("another day's status does not point at the running day: %q", body)
	}

	close(gate)
	wctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.AIJobs.Wait(wctx); err != nil {
		t.Fatal(err)
	}
	settle(t, h)
	for _, id := range []int64{dayID, groupID, tradeID} {
		if h.AIReviews.EntryPending(id) {
			t.Errorf("note %d still held after the run", id)
		}
	}
	if st := h.AIJobs.Status(uid); st.State != "done" {
		t.Errorf("day run state = %q (%s)", st.State, st.Err)
	}
	if code := form("/journal/2026-10-09", "my edit"); code != http.StatusSeeOther {
		t.Errorf("editing the day after the run = %d", code)
	}
}

// A cancelled day run lets go of the notes it had not reached.
func TestDayRunCancelReleasesItsNotes(t *testing.T) {
	h, ctx, uid := setsFixture(t)
	fp := useOwnProvider(t, h, uid, "- fine.\n\n<!-- tj-ai:verdict tag=good -->")
	gate := make(chan struct{})
	fp.mu.Lock()
	fp.gate = gate
	fp.mu.Unlock()
	mux := aiButtonMux(h)
	mux.HandleFunc("POST /ai/day/{date}", h.AIDayStart)
	mux.HandleFunc("POST /ai/day/{date}/cancel", h.AIDayCancel)
	serve(ctx, mux, http.MethodPost, "/ai/day/2026-10-09")
	deadline := time.Now().Add(5 * time.Second)
	for !h.AIReviews.TradePending(12) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	serve(ctx, mux, http.MethodPost, "/ai/day/2026-10-09/cancel")
	close(gate)
	wctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.AIJobs.Wait(wctx); err != nil {
		t.Fatal(err)
	}
	for _, tid := range []int64{10, 11, 12} {
		if h.AIReviews.TradePending(tid) {
			t.Errorf("trade %d still shown under review after cancel", tid)
		}
	}
}

// The review's proposals show as pills on the note; accepting one from the
// sheet makes it the trader's and redraws the sheet; dismissing one drops it;
// a value written through the API shows marked until the note is saved.
func TestSuggestionPillsAcceptAndDismiss(t *testing.T) {
	h, ctx, uid := setsFixture(t)
	useOwnProvider(t, h, uid, "- **Exit:** late.\n\n<!-- tj-ai:verdict tag=bad strategy=none mistakes=chased,no-stop emotions=rushed -->")
	mux := aiButtonMux(h)
	mux.HandleFunc("POST /journal/suggestions/{id}", h.JournalSuggestion)
	mux.HandleFunc("GET /journal", h.JournalFeed)
	serve(ctx, mux, http.MethodPost, "/ai/trade/12")
	settle(t, h)
	var eid int64
	if err := h.DB.QueryRow(`SELECT id FROM journal_entries WHERE trade_id = 12`).Scan(&eid); err != nil {
		t.Fatal(err)
	}
	// An older review's no-stop: the data cannot show one, so it never shows.
	// And a strategy suggestion, which the editor offers as a chip.
	if _, err := h.DB.Exec(`INSERT INTO journal_suggestions (journal_entry_id, kind, value) VALUES (?, 'mistake', 'no-stop')`, eid); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.Exec(`INSERT INTO strategies (id, user_id, name, body) VALUES (77, ?, 'Power Hour', '')`, uid); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.Exec(`INSERT INTO journal_suggestions (journal_entry_id, kind, value) VALUES (?, 'strategy', '77')`, eid); err != nil {
		t.Fatal(err)
	}
	sheet := serve(ctx, mux, http.MethodGet, "/trades/12").Body.String()
	for _, want := range []string{"✨ Tag: bad", "✨ Chased the entry", "✨ Rushed", `hx-post="/journal/suggestions/` + itoa64(eid) + `?then=trade:12"`} {
		if !strings.Contains(sheet, want) {
			t.Errorf("sheet lacks %q", want)
		}
	}
	if strings.Contains(sheet, "✨ No stop") {
		t.Error("the sheet proposes no-stop")
	}
	// The editor marks the suggested choices in its pickers.
	for _, want := range []string{
		`chip tag-bad  chip--suggested" title="Suggested by the AI review"`,
		`label-chip--mistake chip--suggested" title="Suggested by the AI review"><input type="checkbox" name="mistake" value="chased">`,
		`label-chip--emotion chip--suggested" title="Suggested by the AI review"><input type="checkbox" name="emotion" value="rushed">`,
		`class="ai-suggest-hint"`,
		`<option value="77" >✨ Power Hour</option>`,
		`data-set-field="strategy_id" data-set-value="77" title="Suggested by the AI review: click to pick it">Power Hour</button>`,
	} {
		if !strings.Contains(sheet, want) {
			t.Errorf("sheet editor lacks %q", want)
		}
	}
	if strings.Contains(sheet, `chip--suggested" title="Suggested by the AI review"><input type="checkbox" name="mistake" value="no-stop">`) {
		t.Error("the editor marks no-stop")
	}
	// The feed row shows the same proposals as dashed pills tinted by kind.
	feed := serve(ctx, mux, http.MethodGet, "/journal").Body.String()
	for _, want := range []string{`pill--suggest pill--suggest-strategy" title="Suggested by the AI review (Strategy: Power Hour): open the note to accept or dismiss">✨ Power Hour<`, `pill--suggest pill--suggest-tag pill--suggest-tag-bad" title="Suggested by the AI review (Tag: bad): open the note to accept or dismiss">✨ bad<`, `pill--suggest-mistake" title="Suggested by the AI review (Chased the entry): open the note to accept or dismiss">✨ Chased the entry<`, "✨ Rushed<"} {
		if !strings.Contains(feed, want) {
			t.Errorf("feed lacks %q", want)
		}
	}
	if strings.Contains(feed, "✨ No stop") {
		t.Error("the feed proposes no-stop")
	}
	act := func(target, kind, value, do string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(url.Values{"kind": {kind}, "value": {value}, "do": {do}}.Encode())).WithContext(ctx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	rec := act("/journal/suggestions/"+itoa64(eid)+"?then=trade:12", "mistake", "chased", "accept")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `id="trow-jicon-12" hx-swap-oob="true"`) || strings.Contains(rec.Body.String(), "✨ Chased the entry") {
		t.Errorf("accept from the sheet = %d, body %.200q", rec.Code, rec.Body.String())
	}
	if src := h.labelSources(ctx, eid); src["mistake:chased"] != "trader" {
		t.Errorf("accepted label source = %v", src)
	}
	if rec := act("/journal/suggestions/"+itoa64(eid), "emotion", "rushed", "dismiss"); rec.Code != http.StatusOK || rec.Header().Get("HX-Refresh") != "true" {
		t.Errorf("dismiss from a page = %d %v", rec.Code, rec.Header())
	}
	if rec := act("/journal/suggestions/"+itoa64(eid), "emotion", "rushed", "accept"); rec.Code != http.StatusNotFound {
		t.Errorf("accepting a dismissed suggestion = %d", rec.Code)
	}
	// The feed follows: the accepted label is a plain pill, the dismissed one gone.
	feed = serve(ctx, mux, http.MethodGet, "/journal").Body.String()
	if !strings.Contains(feed, `label-pill--mistake" title="Mistake">Chased the entry<`) || strings.Contains(feed, "✨ Chased the entry") || strings.Contains(feed, "✨ Rushed") || !strings.Contains(feed, "✨ bad<") {
		t.Errorf("feed after accept / dismiss: %q", feed[strings.Index(feed, `<ul class="feed">`):])
	}
	if rec := act("/journal/suggestions/"+itoa64(eid), "tag", "bad", "maybe"); rec.Code != http.StatusBadRequest {
		t.Errorf("bad action = %d", rec.Code)
	}

	// An API-set label reads marked on the note.
	if err := h.journalSvc().SetLabels(ctx, uid, eid, "emotion", []string{"calm"}, false); err != nil {
		t.Fatal(err)
	}
	if sheet := serve(ctx, mux, http.MethodGet, "/trades/12").Body.String(); !strings.Contains(sheet, `label-pill--emotion pill--api`) {
		t.Error("an API-set label is not marked")
	}
}
