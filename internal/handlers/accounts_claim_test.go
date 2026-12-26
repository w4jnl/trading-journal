package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/w4jnl/trading-journal/internal/importer"
	"github.com/w4jnl/trading-journal/internal/models"
	"github.com/w4jnl/trading-journal/internal/mwmail"
)

// A fill mail for a ref nobody owns, sent to a mailbox that is no user's
// address, cannot pick its owner; the admin claims it from the card. The
// click creates the account under them, flagged to confirm, with the firm
// guessed from the ref, and books the archived fills for that ref only.
func TestAccountsClaimEmailRef(t *testing.T) {
	fx := newPositionFixture(t)
	raw, err := os.ReadFile(filepath.Join("..", "mwmail", "testdata", "fill_real_mw.eml"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("20260727T071933.000000000Z_aaaaaaaaaaaa.eml", string(raw))
	write("20260727T071935.000000000Z_cccccccccccc.eml", strings.Replace(string(raw), "LFE050-EXAMPLE1-TEST018", "APEX-999-1", 1))
	write("replay-state.log", "aaaaaaaaaaaa skipped_unknown_account\ncccccccccccc skipped_unknown_account\n")
	fx.h.MWEmailArchiveDir = dir

	post := func(ref string) *httptest.ResponseRecorder {
		form := url.Values{"ref": {ref}}
		req := httptest.NewRequest(http.MethodPost, "/accounts/email-fills/claim", strings.NewReader(form.Encode())).WithContext(fx.ctx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		fx.h.AccountsClaimEmailRef(rec, req)
		return rec
	}

	rec := post("LFE050-EXAMPLE1-TEST018")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/accounts?flash=created&mwfills=1" {
		t.Fatalf("claim = %d %s", rec.Code, rec.Header().Get("Location"))
	}
	owners, err := fx.q.ListAccountsByRefAnyUser(fx.ctx, models.ListAccountsByRefAnyUserParams{ImportSource: "motivewave_csv", Ref: "LFE050-EXAMPLE1-TEST018"})
	if err != nil || len(owners) != 1 {
		t.Fatalf("owners = %v %v", owners, err)
	}
	a := owners[0]
	if a.UserID != fx.uid || a.NeedsSetup != 1 || a.Name != "LFE050-EXAMPLE1-TEST018" || a.Firm == nil || *a.Firm != "lucid" || a.Type == nil || *a.Type != "prop_eval" {
		t.Errorf("account = %+v", a)
	}
	execs, err := fx.q.ListExecutionsByAccount(fx.ctx, a.ID)
	if err != nil || len(execs) != 1 {
		t.Errorf("executions = %d %v, want the archived fill booked", len(execs), err)
	}
	// Opening balance 0 dated before the archived fill, so the row shows a
	// balance at once and the booked fill counts toward it.
	anchors, err := fx.q.ListBalanceAnchors(fx.ctx, fx.uid)
	var seeded bool
	for _, an := range anchors {
		if an.AccountID == a.ID && an.Balance == 0 && an.AnchorDate.Before(execs[0].ExecTime) {
			seeded = true
		}
	}
	if err != nil || !seeded {
		t.Errorf("opening balance not seeded: %+v %v", anchors, err)
	}
	// The other ref stays on the card, and a claimed ref cannot be claimed twice.
	var left []string
	for _, al := range fx.h.emailFillAlerts(fx.ctx) {
		left = append(left, al.Ref+":"+al.Status)
	}
	if strings.Join(left, ",") != "APEX-999-1:unknown" {
		t.Errorf("alerts after claim = %v", left)
	}
	if rec := post("LFE050-EXAMPLE1-TEST018"); !strings.Contains(rec.Header().Get("Location"), "createfail") {
		t.Errorf("second claim = %d %s, want createfail", rec.Code, rec.Header().Get("Location"))
	}
	if rec := post("NOPE-1"); !strings.Contains(rec.Header().Get("Location"), "createfail") {
		t.Errorf("unlisted claim = %d %s, want createfail", rec.Code, rec.Header().Get("Location"))
	}
}

// Strict addresses refused a capture sent to the second user's fill address
// for the fixture user's account: the card names both and lists the fills
// as "mismatch"; an accepted mismatch noted by the importer shows too.
func TestEmailFillAlertsMismatch(t *testing.T) {
	fx := newPositionFixture(t)
	raw, err := os.ReadFile(filepath.Join("..", "mwmail", "testdata", "fill_real_mw.eml"))
	if err != nil {
		t.Fatal(err)
	}
	to := mwmail.Parse(raw).To
	second, err := fx.q.CreateUser(fx.ctx, models.CreateUserParams{Username: "second", Email: nil, PasswordHash: nil, IsAdmin: 0, DisplayName: nil})
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.q.SetUserMWFillAddress(fx.ctx, models.SetUserMWFillAddressParams{MwFillAddress: &to, ID: second.ID}); err != nil {
		t.Fatal(err)
	}
	firm := "lucid"
	if _, err := fx.q.CreateAccount(fx.ctx, models.CreateAccountParams{UserID: fx.uid, Name: "lucid-18", Firm: &firm, ImportSource: "motivewave_csv",
		AccountRef: "LFE050-EXAMPLE1-TEST018", Currency: "USD", CommissionSource: "rate"}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "20260727T071933.000000000Z_aaaaaaaaaaaa.eml"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "replay-state.log"), []byte("aaaaaaaaaaaa skipped_address_mismatch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fx.h.MWEmailArchiveDir = dir

	alerts := fx.h.emailFillAlerts(fx.ctx)
	if len(alerts) != 1 {
		t.Fatalf("alerts = %+v", alerts)
	}
	a := alerts[0]
	if a.Status != "mismatch" || a.Count != 1 || a.OwnerName != "lucid-18" || a.OwnerUser != "test" || a.AddressedUser != "second" {
		t.Errorf("alert = %+v", a)
	}

	// An accepted mismatch for another ref the fixture user owns, booked by
	// the importer with strict addresses off and noted since start.
	if _, err := fx.q.CreateAccount(fx.ctx, models.CreateAccountParams{UserID: fx.uid, Name: "apex-1", Firm: &firm, ImportSource: "motivewave_csv",
		AccountRef: "APEX-999-1", Currency: "USD", CommissionSource: "rate"}); err != nil {
		t.Fatal(err)
	}
	f := importer.Fill{AccountRef: "APEX-999-1", BrokerExecID: "MWEMAIL-1", OrderID: "1", Symbol: "ESM6", SymbolRoot: "ES",
		Side: "buy", Qty: 1, Price: 7000, ExecTime: fx.t0, Recipient: to}
	if action, err := fx.svc.IngestEmailFill(fx.ctx, f); err != nil || action != importer.EmailInserted {
		t.Fatalf("ingest = %q %v", action, err)
	}
	alerts = fx.h.emailFillAlerts(fx.ctx)
	if len(alerts) != 2 || alerts[1].Status != "mismatch-accepted" || alerts[1].AddressedUser != "second" || alerts[1].OwnerUser != "test" {
		t.Errorf("alerts = %+v", alerts)
	}
}

// A fill the boot replay re-offers never creates its account, which the trader
// may have deleted since: it waits in the card until claimed. On an account
// that exists it books, and a mail that has just arrived creates its account.
func TestReplayedFillCreatesNoAccount(t *testing.T) {
	fx := newPositionFixture(t)
	raw, err := os.ReadFile(filepath.Join("..", "mwmail", "testdata", "fill_real_mw.eml"))
	if err != nil {
		t.Fatal(err)
	}
	ingest := mwmail.ImporterIngest(fx.svc)
	owners := func() int {
		t.Helper()
		got, err := fx.q.ListAccountsByRefAnyUser(fx.ctx, models.ListAccountsByRefAnyUserParams{ImportSource: "motivewave_csv", Ref: "LFE050-EXAMPLE1-TEST018"})
		if err != nil {
			t.Fatal(err)
		}
		return len(got)
	}

	replayed := mwmail.Parse(raw)
	replayed.Replayed = true
	if action, err := ingest(fx.ctx, replayed); err != nil || action != importer.EmailSkippedUnknownAcct || owners() != 0 {
		t.Fatalf("replayed fill for an unknown ref = %q %v, %d accounts; want it skipped and none", action, err, owners())
	}
	// The outcome the replay journals is the one the card lists as unknown.
	dir := t.TempDir()
	for name, body := range map[string]string{
		"20260727T071933.000000000Z_aaaaaaaaaaaa.eml": string(raw),
		"replay-state.log": "aaaaaaaaaaaa " + importer.EmailSkippedUnknownAcct + "\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fx.h.MWEmailArchiveDir = dir
	if alerts := fx.h.emailFillAlerts(fx.ctx); len(alerts) != 1 || alerts[0].Status != "unknown" || alerts[0].Count != 1 {
		t.Errorf("alerts = %+v, want the fill waiting", alerts)
	}

	if action, err := ingest(fx.ctx, mwmail.Parse(raw)); err != nil || action != importer.EmailInserted || owners() != 1 {
		t.Fatalf("delivered fill = %q %v, %d accounts; want it booked on a new one", action, err, owners())
	}
	replayed.OrderID = "172416727"
	if action, err := ingest(fx.ctx, replayed); err != nil || action != importer.EmailInserted {
		t.Errorf("replayed fill for a known ref = %q %v, want it booked", action, err)
	}
}

// Confirm on an auto-created row clears its flag in one click, only for the
// owner and only once firm and type are set.
func TestAccountsConfirm(t *testing.T) {
	fx := newPositionFixture(t)
	post := func(id int64) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/accounts/x/confirm", nil).WithContext(fx.ctx)
		req.SetPathValue("id", strconv.FormatInt(id, 10))
		rec := httptest.NewRecorder()
		fx.h.AccountsConfirm(rec, req)
		return rec
	}
	created, err := fx.q.CreateAccount(fx.ctx, importer.EmailAccountParams(fx.uid, "APEX-777-1", "Rithmic WS"))
	if err != nil {
		t.Fatal(err)
	}
	// No row anchor on the redirect: the confirmed row leaves the group at
	// the top, and scrolling to its new place is what the trader complained of.
	if rec := post(created.ID); rec.Header().Get("Location") != "/accounts?flash=confirmed" {
		t.Fatalf("confirm = %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if a, err := fx.q.GetAccountByID(fx.ctx, models.GetAccountByIDParams{ID: created.ID, UserID: fx.uid}); err != nil || a.NeedsSetup != 0 {
		t.Errorf("after confirm: %+v %v", a, err)
	}
	// No firm: refused, flag kept.
	bare, err := fx.q.CreateAccount(fx.ctx, models.CreateAccountParams{UserID: fx.uid, Name: "120099", ImportSource: "motivewave_csv", AccountRef: "120099", Currency: "USD", NeedsSetup: 1, CommissionSource: "rate"})
	if err != nil {
		t.Fatal(err)
	}
	if rec := post(bare.ID); !strings.Contains(rec.Header().Get("Location"), "createfail") {
		t.Errorf("bare confirm = %s", rec.Header().Get("Location"))
	}
	// Another user's account: not found, nothing changes.
	other, err := fx.q.CreateUser(fx.ctx, models.CreateUserParams{Username: "other"})
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := fx.q.CreateAccount(fx.ctx, importer.EmailAccountParams(other.ID, "APEX-777-2", "Rithmic WS"))
	if err != nil {
		t.Fatal(err)
	}
	post(theirs.ID)
	if a, err := fx.q.GetAccountByID(fx.ctx, models.GetAccountByIDParams{ID: theirs.ID, UserID: other.ID}); err != nil || a.NeedsSetup != 1 {
		t.Errorf("other user's account touched: %+v %v", a, err)
	}
}

// The accounts list shows each account's last fill and sorts by it, by
// balance or by name; accounts to confirm stay first whatever the sort.
func TestAccountsPageSort(t *testing.T) {
	fx := newPositionFixture(t)
	firm := "apex"
	if _, err := fx.q.CreateAccount(fx.ctx, models.CreateAccountParams{UserID: fx.uid, Name: "aaa-idle", Firm: &firm, ImportSource: "motivewave_csv",
		AccountRef: "APEX-1-1", Currency: "USD", CommissionSource: "rate"}); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.q.CreateAccount(fx.ctx, importer.EmailAccountParams(fx.uid, "ZZZ-NEW", "Rithmic WS")); err != nil {
		t.Fatal(err)
	}
	page := func(query string) string {
		req := httptest.NewRequest(http.MethodGet, "/accounts"+query, nil).WithContext(WithNonce(fx.ctx, "n"))
		rec := httptest.NewRecorder()
		fx.h.AccountsPage(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", query, rec.Code)
		}
		return rec.Body.String()
	}
	order := func(body string) []string {
		var out []string
		for _, n := range []string{"ZZZ-NEW", "aaa-idle", "pos-a"} {
			out = append(out, n)
		}
		sort.Slice(out, func(i, j int) bool { return strings.Index(body, ">"+out[i]+"<") < strings.Index(body, ">"+out[j]+"<") })
		return out
	}
	body := page("")
	if !strings.Contains(body, fx.t0.In(fx.h.localTZ()).Format("2006-01-02")) {
		t.Errorf("last fill date missing from the page")
	}
	if got := order(body); strings.Join(got, ",") != "ZZZ-NEW,aaa-idle,pos-a" {
		t.Errorf("name asc = %v", got)
	}
	if got := order(page("?sort=last&dir=desc")); strings.Join(got, ",") != "ZZZ-NEW,pos-a,aaa-idle" {
		t.Errorf("last desc = %v", got)
	}
	if got := order(page("?sort=name&dir=desc")); strings.Join(got, ",") != "ZZZ-NEW,pos-a,aaa-idle" {
		t.Errorf("name desc = %v", got)
	}
	if !strings.Contains(page("?sort=last"), `aria-sort="descending"`) {
		t.Errorf("active sort header not marked")
	}
}

// The page's script confirms in the background (Accept: application/json)
// and marks the row itself: 204 on success, 409 with the reason when the
// row still needs its firm and type.
func TestAccountsConfirmBackground(t *testing.T) {
	fx := newPositionFixture(t)
	post := func(id int64) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/accounts/x/confirm", nil).WithContext(fx.ctx)
		req.Header.Set("Accept", "application/json")
		req.SetPathValue("id", strconv.FormatInt(id, 10))
		rec := httptest.NewRecorder()
		fx.h.AccountsConfirm(rec, req)
		return rec
	}
	created, err := fx.q.CreateAccount(fx.ctx, importer.EmailAccountParams(fx.uid, "APEX-778-1", "Rithmic WS"))
	if err != nil {
		t.Fatal(err)
	}
	if rec := post(created.ID); rec.Code != http.StatusNoContent || rec.Header().Get("Location") != "" {
		t.Fatalf("background confirm = %d %s %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	if a, err := fx.q.GetAccountByID(fx.ctx, models.GetAccountByIDParams{ID: created.ID, UserID: fx.uid}); err != nil || a.NeedsSetup != 0 {
		t.Errorf("after confirm: %+v %v", a, err)
	}
	bare, err := fx.q.CreateAccount(fx.ctx, models.CreateAccountParams{UserID: fx.uid, Name: "120098", ImportSource: "motivewave_csv", AccountRef: "120098", Currency: "USD", NeedsSetup: 1, CommissionSource: "rate"})
	if err != nil {
		t.Fatal(err)
	}
	if rec := post(bare.ID); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "firm and type") {
		t.Errorf("bare background confirm = %d %s", rec.Code, rec.Body.String())
	}
}

// Confirm all clears every auto-created account of the user that has its
// firm and type, leaves the rest flagged, never touches another user's, and
// the page offers the button only while something is confirmable.
func TestAccountsConfirmAll(t *testing.T) {
	fx := newPositionFixture(t)
	page := func() string {
		req := httptest.NewRequest(http.MethodGet, "/accounts", nil).WithContext(WithNonce(fx.ctx, "n"))
		rec := httptest.NewRecorder()
		fx.h.AccountsPage(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("page: %d", rec.Code)
		}
		return rec.Body.String()
	}
	if body := page(); strings.Contains(body, "/accounts/confirm-all") {
		t.Errorf("confirm-all offered with nothing to confirm")
	}
	var ready []int64
	for _, ref := range []string{"APEX-779-1", "APEX-779-2"} {
		a, err := fx.q.CreateAccount(fx.ctx, importer.EmailAccountParams(fx.uid, ref, "Rithmic WS"))
		if err != nil {
			t.Fatal(err)
		}
		ready = append(ready, a.ID)
	}
	bare, err := fx.q.CreateAccount(fx.ctx, models.CreateAccountParams{UserID: fx.uid, Name: "120097", ImportSource: "motivewave_csv", AccountRef: "120097", Currency: "USD", NeedsSetup: 1, CommissionSource: "rate"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := fx.q.CreateUser(fx.ctx, models.CreateUserParams{Username: "other2"})
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := fx.q.CreateAccount(fx.ctx, importer.EmailAccountParams(other.ID, "APEX-779-9", "Rithmic WS"))
	if err != nil {
		t.Fatal(err)
	}
	// A retired row with firm and type is not in the "to confirm" group the
	// page lists, so Confirm all must leave it alone.
	retired, err := fx.q.CreateAccount(fx.ctx, importer.EmailAccountParams(fx.uid, "APEX-779-3", "Rithmic WS"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.h.DB.ExecContext(fx.ctx, `UPDATE accounts SET active = 0 WHERE id = ?`, retired.ID); err != nil {
		t.Fatal(err)
	}
	if body := page(); !strings.Contains(body, "/accounts/confirm-all") || !strings.Contains(body, "Confirm all (2)") {
		t.Errorf("page does not offer Confirm all (2): %v", strings.Contains(body, "Confirm all"))
	}
	req := httptest.NewRequest(http.MethodPost, "/accounts/confirm-all", nil).WithContext(fx.ctx)
	rec := httptest.NewRecorder()
	fx.h.AccountsConfirmAll(rec, req)
	if rec.Header().Get("Location") != "/accounts?flash=confirmed=2" {
		t.Fatalf("confirm all = %d %s", rec.Code, rec.Header().Get("Location"))
	}
	for _, id := range ready {
		if a, err := fx.q.GetAccountByID(fx.ctx, models.GetAccountByIDParams{ID: id, UserID: fx.uid}); err != nil || a.NeedsSetup != 0 {
			t.Errorf("account %d not confirmed: %+v %v", id, a, err)
		}
	}
	if a, err := fx.q.GetAccountByID(fx.ctx, models.GetAccountByIDParams{ID: bare.ID, UserID: fx.uid}); err != nil || a.NeedsSetup != 1 {
		t.Errorf("bare account confirmed without firm and type: %+v %v", a, err)
	}
	if a, err := fx.q.GetAccountByID(fx.ctx, models.GetAccountByIDParams{ID: theirs.ID, UserID: other.ID}); err != nil || a.NeedsSetup != 1 {
		t.Errorf("other user's account touched: %+v %v", a, err)
	}
	if a, err := fx.q.GetAccountByID(fx.ctx, models.GetAccountByIDParams{ID: retired.ID, UserID: fx.uid}); err != nil || a.NeedsSetup != 1 {
		t.Errorf("retired account confirmed unseen: %+v %v", a, err)
	}
	// The flash names the count; the banner still counts the bare row but
	// has nothing left to confirm in one go.
	req = httptest.NewRequest(http.MethodGet, "/accounts?flash=confirmed=2", nil).WithContext(WithNonce(fx.ctx, "n"))
	rec = httptest.NewRecorder()
	fx.h.AccountsPage(rec, req)
	if body := rec.Body.String(); !strings.Contains(body, "Confirmed <span class=\"num\">2</span> accounts.") || strings.Contains(body, "/accounts/confirm-all") {
		t.Errorf("flash or banner wrong after confirm all")
	}
}

// The default opening balance on Settings seeds every account an import, a
// fill mail or the form creates; the New account form's own value wins.
func TestOpeningBalanceDefault(t *testing.T) {
	fx := newPositionFixture(t)
	save := func(v string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/settings/opening-balance", strings.NewReader("balance="+v)).WithContext(fx.ctx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		fx.h.SettingsOpeningBalanceSave(rec, req)
		return rec
	}
	if got := importer.DefaultOpeningBalance(fx.ctx, fx.q, fx.uid); got != 0 {
		t.Fatalf("unset default = %v", got)
	}
	if rec := save("abc"); !strings.Contains(rec.Header().Get("Location"), "opening-balance-bad") {
		t.Errorf("bad value accepted: %s", rec.Header().Get("Location"))
	}
	if rec := save(" 50000 "); rec.Header().Get("Location") != "/settings?flash=opening-balance#new-accounts" {
		t.Fatalf("save = %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if got := importer.DefaultOpeningBalance(fx.ctx, fx.q, fx.uid); got != 50000 {
		t.Fatalf("default = %v", got)
	}
	anchorOf := func(id int64) models.ListBalanceAnchorsRow {
		anchors, err := fx.q.ListBalanceAnchors(fx.ctx, fx.uid)
		if err != nil {
			t.Fatal(err)
		}
		for _, an := range anchors {
			if an.AccountID == id {
				return an
			}
		}
		t.Fatalf("account %d has no anchor", id)
		return models.ListBalanceAnchorsRow{}
	}
	balanceOf := func(id int64) float64 { return anchorOf(id).Balance }
	const defaultNote = "your default for new accounts"
	y, m, d := time.Now().UTC().Date()
	yesterday := time.Date(y, m, d-1, 0, 0, 0, 0, time.UTC)
	// A fill mail's account takes the default.
	f := importer.Fill{AccountRef: "APEX-780-1", Source: "Rithmic WS", BrokerExecID: "E780", OrderID: "O780", Symbol: "ESH6", SymbolRoot: "ES",
		Side: "buy", Qty: 1, Price: 7000, ExecTime: fx.t0, Recipient: ""}
	if action, err := fx.svc.IngestEmailFill(fx.ctx, f); err != nil || action != importer.EmailInserted {
		t.Fatalf("ingest = %q %v", action, err)
	}
	mailed, err := fx.q.GetAccountByRef(fx.ctx, models.GetAccountByRefParams{UserID: fx.uid, ImportSource: "motivewave_csv", AccountRef: "APEX-780-1"})
	if err != nil {
		t.Fatal(err)
	}
	if got := balanceOf(mailed.ID); got != 50000 {
		t.Errorf("mail-created account opening balance = %v, want 50000", got)
	}
	// The form: typed value wins, blank takes the default.
	create := func(name, opening string) int64 {
		req := httptest.NewRequest(http.MethodPost, "/accounts/new", strings.NewReader("name="+name+"&firm=apex&type=prop_eval&opening_balance="+opening)).WithContext(fx.ctx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		fx.h.AccountsCreate(rec, req)
		if !strings.HasPrefix(rec.Header().Get("Location"), "/accounts?flash=created") {
			t.Fatalf("create %s = %d %s", name, rec.Code, rec.Header().Get("Location"))
		}
		a, err := fx.q.GetAccountByRef(fx.ctx, models.GetAccountByRefParams{UserID: fx.uid, ImportSource: "motivewave_csv", AccountRef: name})
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	if an := anchorOf(create("typed-780", "1,234.5")); an.Balance != 1234.5 || strings.Contains(an.Note, defaultNote) || !an.AnchorDate.Equal(yesterday) {
		t.Errorf("typed opening balance anchor = %+v", an)
	}
	if an := anchorOf(create("blank-780", "")); an.Balance != 50000 || !strings.Contains(an.Note, defaultNote) {
		t.Errorf("blank opening balance anchor = %+v, want the default", an)
	}
	for _, bad := range []string{"NaN", "Inf", "abc"} {
		req := httptest.NewRequest(http.MethodPost, "/accounts/new", strings.NewReader("name=bad-780&firm=apex&type=prop_eval&opening_balance="+bad)).WithContext(fx.ctx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		fx.h.AccountsCreate(rec, req)
		if loc := rec.Header().Get("Location"); !strings.Contains(loc, "createfail") {
			t.Errorf("opening balance %q accepted: %d %s", bad, rec.Code, loc)
		}
	}
	// Clone follows the same rule: typed value, else the default, booked on
	// the day before today with the matching note.
	clone := func(ref, balance string) int64 {
		req := httptest.NewRequest(http.MethodPost, "/accounts/"+strconv.FormatInt(mailed.ID, 10)+"/clone", strings.NewReader("account_ref="+ref+"&balance="+url.QueryEscape(balance))).WithContext(fx.ctx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetPathValue("id", strconv.FormatInt(mailed.ID, 10))
		rec := httptest.NewRecorder()
		fx.h.AccountsClone(rec, req)
		if !strings.HasPrefix(rec.Header().Get("Location"), "/accounts?flash=cloned") {
			t.Fatalf("clone %s = %d %s", ref, rec.Code, rec.Header().Get("Location"))
		}
		a, err := fx.q.GetAccountByRef(fx.ctx, models.GetAccountByRefParams{UserID: fx.uid, ImportSource: "motivewave_csv", AccountRef: ref})
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	if an := anchorOf(clone("APEX-780-2", "")); an.Balance != 50000 || !strings.Contains(an.Note, defaultNote) || !an.AnchorDate.Equal(yesterday) {
		t.Errorf("clone with the default: anchor = %+v", an)
	}
	if an := anchorOf(clone("APEX-780-3", "60,000")); an.Balance != 60000 || strings.Contains(an.Note, defaultNote) {
		t.Errorf("clone with a typed balance: anchor = %+v", an)
	}
	// The import picker's inline create (a TopstepX trades CSV for a new
	// account) seeds the default too.
	req := httptest.NewRequest(http.MethodPost, "/import/assign", strings.NewReader("new_name=picker-780&new_firm=topstep&new_type=prop_eval&new_account_ref=EXPRESS-780")).WithContext(fx.ctx)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if err := req.ParseForm(); err != nil {
		t.Fatal(err)
	}
	picked, err := fx.h.createAccountFromForm(fx.ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if got := balanceOf(picked); got != 50000 {
		t.Errorf("picker-created account opening balance = %v, want 50000", got)
	}
	// Back to none: new accounts start at 0 again.
	save("")
	if got := balanceOf(create("zero-780", "")); got != 0 {
		t.Errorf("opening balance after reset = %v", got)
	}
}

func TestParseBalanceInput(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want float64
		set  bool
		bad  bool
	}{
		{"", 0, false, false},
		{"   ", 0, false, false},
		{" 1234.5 ", 1234.5, true, false},
		{"50,000", 50000, true, false},
		{"-2,500.25", -2500.25, true, false},
		{"0", 0, true, false},
		{"abc", 0, false, true},
		{"NaN", 0, false, true},
		{"Inf", 0, false, true},
		{"-Inf", 0, false, true},
	} {
		v, set, err := parseBalanceInput(tc.in)
		if (err != nil) != tc.bad || v != tc.want || set != tc.set {
			t.Errorf("parseBalanceInput(%q) = %v %v %v, want %v %v bad=%v", tc.in, v, set, err, tc.want, tc.set, tc.bad)
		}
	}
}
