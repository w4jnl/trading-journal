package importer

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/w4jnl/trading-journal/internal/models"
)

// countingBumper records the live-data bumps an import publishes.
type countingBumper struct{ n int }

func (c *countingBumper) Bump(int64) { c.n++ }

// stubCSV is a round trip on ZZ, an instrument the seed does not know.
const stubCSV = `Account,"Order ID",Underlying,Symbol,Action,Price,Time,Quantity,"Fill Id",Exchange,Ticket,Source,Connection
%[1]s,2,ZZ,ZZH6,BOT,100.25,11/16/2026 10:03:00.000+0100,1,1411725730,CME,1411725730,Rithmic,ApexBV
%[1]s,3,ZZ,ZZH6,SLD,101.25,11/16/2026 10:05:00.000+0100,1,1411725731,CME,1411725731,Rithmic,ApexBV
`

func writeStubCSV(t *testing.T, dir, name, ref string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(fmt.Sprintf(stubCSV, ref)), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// The broker polls re-send their overlap window every time; only an import
// that changed something may bump the data version.
func TestNoOpImportDoesNotBump(t *testing.T) {
	svc, _, tmp, _, _ := setupTestService(t)
	b := &countingBumper{}
	svc.Versions = b
	ctx := context.Background()
	inbox := filepath.Join(tmp, "inbox")
	if out, err := svc.ImportFile(ctx, writeStubCSV(t, inbox, "a.csv", "APEX-1-28")); err != nil || out.ExecsInserted != 2 {
		t.Fatalf("first import: %+v %v", out, err)
	}
	if b.n != 1 {
		t.Fatalf("bumps after the first import = %d, want 1", b.n)
	}
	out, err := svc.ImportFile(ctx, writeStubCSV(t, inbox, "b.csv", "APEX-1-28"))
	if err != nil || out.ExecsInserted != 0 {
		t.Fatalf("second import: %+v %v", out, err)
	}
	f, err := os.Open(out.DestinationPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fills, _, err := dispatchParse(FormatMotiveWave, f)
	if err != nil || len(fills) != 2 {
		t.Fatalf("parse: %d %v", len(fills), err)
	}
	if out, err := svc.ImportAPIFills(ctx, svc.UserID, "", fills, FormatMotiveWave); err != nil || out.ExecsInserted != 0 {
		t.Fatalf("api re-send: %+v %v", out, err)
	}
	if b.n != 1 {
		t.Errorf("bumps after two no-op imports = %d, want still 1", b.n)
	}
}

// Tick specs and commission rates are shared reference data: changing them
// recomputes every user's trades, not only the watch-folder owner's; and an
// account rebuild works for whoever owns the account.
func TestRebuildCoversEveryUser(t *testing.T) {
	svc, conn, tmp, _, _ := setupTestService(t)
	ctx := context.Background()
	alice, err := models.New(conn).CreateUser(ctx, models.CreateUserParams{Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	inbox := filepath.Join(tmp, "inbox")
	if _, err := svc.ImportFile(ctx, writeStubCSV(t, inbox, "boot.csv", "APEX-1-28")); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ImportFileForUser(ctx, writeStubCSV(t, inbox, "alice.csv", "APEX-2-28"), alice.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	trade := func(ref string) (id int64, gross, comm sql.NullFloat64) {
		t.Helper()
		if err := conn.QueryRow(`SELECT a.id, t.gross_pnl, t.commission FROM trades t JOIN accounts a ON a.id = t.account_id WHERE a.account_ref = ?`, ref).Scan(&id, &gross, &comm); err != nil {
			t.Fatal(err)
		}
		return id, gross, comm
	}
	if _, err := conn.Exec(`UPDATE instruments SET tick_size = 0.25, tick_value = 12.5, asset_class = 'equity_futures', size_class = 'standard', needs_setup = 0 WHERE symbol_root = 'ZZ'`); err != nil {
		t.Fatal(err)
	}
	if err := svc.RebuildTradesForSymbol(ctx, "ZZ"); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"APEX-1-28", "APEX-2-28"} {
		if _, gross, _ := trade(ref); gross.Float64 != 50 {
			t.Errorf("%s gross after the ticks were filled in = %v, want 50", ref, gross)
		}
	}
	if _, err := conn.Exec(`DELETE FROM commission_rates WHERE firm = 'apex'`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO commission_rates (asset_class, firm, size_class, effective_from, per_contract_per_side) VALUES ('equity_futures', 'apex', 'standard', '1970-01-01 00:00:00', 3)`); err != nil {
		t.Fatal(err)
	}
	if err := svc.RebuildTradesForCommissionCell(ctx, "apex", "equity_futures", "standard"); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"APEX-1-28", "APEX-2-28"} {
		if _, _, comm := trade(ref); comm.Float64 != 6 {
			t.Errorf("%s commission after the rate changed = %v, want 6", ref, comm)
		}
	}
	aliceAcct, _, _ := trade("APEX-2-28")
	if err := svc.RebuildTradesForAccount(ctx, alice.ID, aliceAcct); err != nil {
		t.Errorf("rebuild alice's account: %v", err)
	}
	if err := svc.RebuildTradesForAccount(ctx, svc.UserID, aliceAcct); err == nil {
		t.Error("another user's account must not be rebuilt")
	}
}

// An export without the Order ID column cannot supersede e-mail fills, so it
// is refused where the two overlap and accepted elsewhere; every new account
// waits for a confirm, and a broker account starts as live.
func TestCSVWithoutOrderIDAndEmailFills(t *testing.T) {
	svc, conn, tmp, _, _ := setupTestService(t)
	ctx := context.Background()
	q := models.New(conn)
	const ref = "120042"
	csv := func(name, day string) string {
		body := "Account,Ticket,Underlying,Symbol,Exchange,Time,Action,Quantity,Price,Source\n" +
			ref + ",9" + day + "1,MES,MESU6,CME,07/" + day + "/2026 09:19:31.000+0000,SLD,1,7516.25,AMP Global Clearing - CQG\n" +
			ref + ",9" + day + "2,MES,MESU6,CME,07/" + day + "/2026 09:25:00.000+0000,BOT,1,7510.25,AMP Global Clearing - CQG\n"
		p := filepath.Join(tmp, "inbox", name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if _, err := svc.ImportFile(ctx, csv("before.csv", "20")); err != nil {
		t.Fatal(err)
	}
	acct, err := q.GetAccountByRef(ctx, models.GetAccountByRefParams{UserID: svc.UserID, ImportSource: "motivewave_csv", AccountRef: ref})
	if err != nil || acct.NeedsSetup != 1 || acct.Firm == nil || *acct.Firm != "amp" || acct.Type == nil || *acct.Type != "live" {
		t.Fatalf("account = %+v %v, want amp, live, to confirm", acct, err)
	}
	f := emailFill("500100", 1, 7516.25, time.Date(2026, 7, 27, 9, 19, 31, 0, time.UTC))
	f.AccountRef = ref
	if a, err := svc.IngestEmailFill(ctx, f); err != nil || a != EmailInserted {
		t.Fatalf("mail fill = %q %v", a, err)
	}
	count := func() (n int) {
		if err := conn.QueryRow(`SELECT COUNT(*) FROM executions`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := count()
	if out, err := svc.ImportFile(ctx, csv("overlap.csv", "27")); err != nil || !strings.Contains(out.ErrorMessage, "Order ID") || count() != before {
		t.Errorf("overlapping file: err=%v msg=%q fills %d -> %d, want refused and nothing written", err, out.ErrorMessage, before, count())
	}
	if _, err := svc.ImportFile(ctx, csv("other-day.csv", "28")); err != nil || count() != before+2 {
		t.Errorf("a day without mails: err=%v fills %d -> %d, want imported", err, before, count())
	}
}
