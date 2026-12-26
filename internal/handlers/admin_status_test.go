package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/w4jnl/trading-journal/internal/auth"
	"github.com/w4jnl/trading-journal/internal/mwmail"
	"github.com/w4jnl/trading-journal/internal/topstepx"
)

func TestBackupStatus(t *testing.T) {
	now := time.Now()
	at := func(age time.Duration) string {
		dir := t.TempDir()
		p := filepath.Join(dir, "backup-2026-12-20.tar.gz")
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	ran := func(err error) func() (time.Time, error) {
		return func() (time.Time, error) { return now, err }
	}
	starting := func() (time.Time, error) { return time.Time{}, nil }
	for name, tc := range map[string]struct {
		b            BackupState
		state, label string
	}{
		"off":           {BackupState{}, statusOff, "Off"},
		"fresh":         {BackupState{Enabled: true, Dir: at(time.Hour), Last: ran(nil)}, statusOK, "OK"},
		"overdue":       {BackupState{Enabled: true, Dir: at(48 * time.Hour), Last: ran(nil)}, statusWarn, "Overdue"},
		"last failed":   {BackupState{Enabled: true, Dir: at(time.Hour), Last: ran(errors.New("disk full"))}, statusWarn, "Failed"},
		"none written":  {BackupState{Enabled: true, Dir: t.TempDir(), Last: ran(nil)}, statusWarn, "Missing"},
		"just started":  {BackupState{Enabled: true, Dir: at(48 * time.Hour), Last: starting}, statusOK, "Running"},
		"no folder yet": {BackupState{Enabled: true, Dir: filepath.Join(t.TempDir(), "x"), Last: starting}, statusOK, "Running"},
	} {
		if row := backupStatus(tc.b, now); row.State != tc.state || row.Label != tc.label {
			t.Errorf("%s: %s %q, want %s %q", name, row.State, row.Label, tc.state, tc.label)
		}
	}
}

func TestMailStatus(t *testing.T) {
	fx := newPositionFixture(t)
	now := time.Now()
	dir := t.TempDir()
	fx.h.MWEmailArchiveDir, fx.h.MWIngest = dir, true
	state := mwmail.State{Listening: true}
	fx.h.MWEmailState = func() mwmail.State { return state }
	if row := fx.h.mailStatus(fx.ctx, now); row.State != statusOK {
		t.Errorf("empty archive = %+v", row)
	}
	name := now.Add(-time.Hour).UTC().Format("20060102T150405.000000000Z") + "_aaaaaaaaaaaa.eml"
	if err := os.WriteFile(filepath.Join(dir, name), []byte("Subject: Order Filled odd\r\n\r\nx"), 0o644); err != nil {
		t.Fatal(err)
	}
	if row := fx.h.mailStatus(fx.ctx, now); row.State != statusWarn || !strings.Contains(row.Details[0].Text, "Booking failed") {
		t.Errorf("mail without an outcome = %+v", row)
	}
	if err := os.WriteFile(filepath.Join(dir, "replay-state.log"), []byte("aaaaaaaaaaaa not_ingestable\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	row := fx.h.mailStatus(fx.ctx, now)
	if row.State != statusWarn || row.Link != "/import" || !strings.Contains(row.Details[0].Text, "Order Filled odd") {
		t.Errorf("unreadable mail = %+v", row)
	}
	if row := fx.h.mailStatus(fx.ctx, now.Add(statusWindow)); row.State != statusOK {
		t.Errorf("a week later = %+v, want history", row)
	}
	// An export imported after the mail covers it.
	if _, err := fx.h.DB.Exec(`INSERT INTO sync_log (user_id, sync_type, status) VALUES (?, 'motivewave_csv', 'success')`, fx.uid); err != nil {
		t.Fatal(err)
	}
	if row := fx.h.mailStatus(fx.ctx, now); row.State != statusOK {
		t.Errorf("after an export = %+v", row)
	}
	state = mwmail.State{Err: "port in use"}
	if row := fx.h.mailStatus(fx.ctx, now); row.Label != "Not listening" || !strings.Contains(row.Details[0].Text, "port in use") {
		t.Errorf("stopped listener = %+v", row)
	}
}

func TestBrokerStatus(t *testing.T) {
	fx := newPositionFixture(t)
	fx.h.TopstepxSync = &topstepx.SyncService{}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := fx.h.DB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	if rows := fx.h.brokerStatus(fx.ctx); len(rows) != 1 || rows[0].State != statusOff {
		t.Errorf("nobody connected = %+v", rows)
	}
	exec(`INSERT INTO topstepx_credentials (user_id, username, api_key_enc, api_key_nonce) VALUES (?, 'x', x'00', x'00')`, fx.uid)
	var acct int64
	if err := fx.h.DB.QueryRow(`SELECT id FROM accounts WHERE user_id = ? AND active = 1 LIMIT 1`, fx.uid).Scan(&acct); err != nil {
		t.Fatal(err)
	}
	log := func(at string, account any, status, msg string) {
		exec(`INSERT INTO sync_log (user_id, account_id, sync_type, status, message, synced_at) VALUES (?, ?, 'topstepx_api', ?, ?, ?)`, fx.uid, account, status, msg, at)
	}
	check := func(what, state string) {
		t.Helper()
		if rows := fx.h.brokerStatus(fx.ctx); len(rows) != 1 || rows[0].State != state {
			t.Errorf("%s = %+v, want %s", what, rows, state)
		}
	}
	log("2026-12-01 10:00:00", acct, "success", "ok")
	check("synced", statusOK)
	log("2026-12-01 11:00:00", nil, "error", "auth: refused")
	check("sign-in refused", statusWarn)
	log("2026-12-01 12:00:00", acct, "success", "ok")
	check("signed in again", statusOK)
	log("2026-12-01 13:00:00", acct, "error", "timeout")
	check("account failing", statusWarn)
	exec(`UPDATE accounts SET active = 0 WHERE id = ?`, acct)
	check("failing account retired", statusOK)
}

func TestImportStatusFindsWaitingFiles(t *testing.T) {
	fx := newPositionFixture(t)
	now := time.Now()
	fx.h.InboxDir = t.TempDir()
	sub := filepath.Join(fx.h.InboxDir, "nobody")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"fills.csv", "notes.txt", ".hidden.csv"} {
		if err := os.WriteFile(filepath.Join(sub, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if row := fx.h.importStatus(fx.ctx, now); row.State != statusOK {
		t.Errorf("fresh file = %+v", row)
	}
	row := fx.h.importStatus(fx.ctx, now.Add(time.Hour))
	if row.State != statusWarn || len(row.Details) != 2 || !strings.Contains(row.Details[0].Text, filepath.Join("nobody", "fills.csv")) {
		t.Errorf("left file = %+v", row)
	}
}

// Every page of an admin carries the number of problems; other users get no
// badge, and the page itself is refused to them.
func TestStatusBadgeForAdminsOnly(t *testing.T) {
	fx := newPositionFixture(t)
	fx.h.Backup = BackupState{Enabled: true, Dir: t.TempDir(), Last: func() (time.Time, error) { return time.Now(), errors.New("disk full") }}
	mux := http.NewServeMux()
	fx.h.registerAdmin(mux)
	mux.HandleFunc("GET /import", fx.h.ImportPage)
	get := func(path string, isAdmin bool) *httptest.ResponseRecorder {
		ctx := auth.WithUser(context.Background(), &auth.User{ID: fx.uid, Username: "u", DisplayName: "U", IsAdmin: isAdmin})
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx))
		return rec
	}
	if rec := get("/import", true); !strings.Contains(rec.Body.String(), `aria-label="1 problem"`) {
		t.Error("no badge on an admin's page")
	}
	if rec := get("/import", false); strings.Contains(rec.Body.String(), "nav-badge--warn") {
		t.Error("badge on another user's page")
	}
	if rec := get("/admin/status", true); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "disk full") {
		t.Errorf("page = %d", rec.Code)
	}
	if rec := get("/admin/status", false); rec.Code != http.StatusForbidden {
		t.Errorf("another user = %d, want 403", rec.Code)
	}
}
