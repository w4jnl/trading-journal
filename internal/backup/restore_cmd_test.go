package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/w4jnl/trading-journal/internal/db"
)

// restoreSite is an installation with one user "first", backed up, then
// changed: the user renamed, one attachment replaced, one import file lost.
func restoreSite(t *testing.T) (o Options, archive string, conn *sql.DB) {
	t.Helper()
	root := t.TempDir()
	o = Options{
		Dir: filepath.Join(root, "backups"), DBPath: filepath.Join(root, "data", "journal.db"),
		ConfigPath: filepath.Join(root, "config.yaml"), ImportsRoot: filepath.Join(root, "imports"), Loc: time.UTC,
	}
	put(t, o.ConfigPath, "old config")
	put(t, filepath.Join(root, "data", "attachments", "a.png"), "old picture")
	put(t, filepath.Join(o.ImportsRoot, "processed", "x", "1.csv"), "first")
	put(t, filepath.Join(o.ImportsRoot, "processed", "x", "2.csv"), "second")
	conn, err := db.Open(o.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := db.RunMigrations(conn, db.MigrationVars{BootstrapUsername: "first"}); err != nil {
		t.Fatal(err)
	}
	o.DB = conn
	if err := RunOnce(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`UPDATE users SET username = 'second'`); err != nil {
		t.Fatal(err)
	}
	put(t, o.ConfigPath, "new config")
	put(t, filepath.Join(root, "data", "attachments", "a.png"), "new picture")
	put(t, filepath.Join(o.ImportsRoot, "processed", "x", "1.csv"), "changed since")
	if err := os.Remove(filepath.Join(o.ImportsRoot, "processed", "x", "2.csv")); err != nil {
		t.Fatal(err)
	}
	return o, filepath.Join(o.Dir, listArchives(t, o.Dir)[0]), conn
}

func put(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func contents(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func username(t *testing.T, path string) string {
	t.Helper()
	conn, err := db.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var name string
	if err := conn.QueryRow(`SELECT username FROM users`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	return name
}

// noLeftovers: neither the unpacked copy nor an empty before-restore folder.
func noLeftovers(t *testing.T, o Options) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(o.DBPath))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".restore-") || strings.HasPrefix(e.Name(), "before-restore-") {
			t.Errorf("%s was left behind", e.Name())
		}
	}
}

func TestRestoreRoundTrip(t *testing.T) {
	o, archive, conn := restoreSite(t)
	ctx := context.Background()

	// A running server keeps its files.
	if _, err := Restore(ctx, archive, o); !errors.Is(err, ErrInUse) {
		t.Fatalf("restore under an open database = %v, want ErrInUse", err)
	}
	noLeftovers(t, o)
	c, err := Check(ctx, archive, o)
	if err != nil || c.Attachments != 1 || c.Imports != 2 {
		t.Fatalf("check = %+v %v", c, err)
	}
	noLeftovers(t, o)
	if _, err := conn.Exec(`UPDATE users SET username = 'third'`); err != nil {
		t.Fatalf("the refused restore broke the open database: %v", err)
	}
	conn.Close()

	r, err := Restore(ctx, archive, o)
	if err != nil {
		t.Fatal(err)
	}
	data := filepath.Dir(o.DBPath)
	if got := username(t, o.DBPath); got != "first" {
		t.Errorf("restored user = %q", got)
	}
	if got := username(t, filepath.Join(r.Kept, "journal.db")); got != "third" {
		t.Errorf("set-aside user = %q", got)
	}
	if got := contents(t, filepath.Join(data, "attachments", "a.png")); got != "old picture" {
		t.Errorf("attachment = %q", got)
	}
	if got := contents(t, filepath.Join(r.Kept, "attachments", "a.png")); got != "new picture" {
		t.Errorf("set-aside attachment = %q", got)
	}
	if r.ImportsAdded != 1 || contents(t, filepath.Join(o.ImportsRoot, "processed", "x", "2.csv")) != "second" ||
		contents(t, filepath.Join(o.ImportsRoot, "processed", "x", "1.csv")) != "changed since" {
		t.Errorf("imports added = %d, want the missing one only", r.ImportsAdded)
	}
	if contents(t, o.ConfigPath) != "new config" || contents(t, r.ConfigSaved) != "old config" {
		t.Errorf("config was not left alone and saved: %q", r.ConfigSaved)
	}
	// The server opens it as its own.
	live, err := db.Open(o.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	if err := db.RunMigrations(live, db.MigrationVars{BootstrapUsername: "first"}); err != nil {
		t.Error(err)
	}
}

// Nothing on the new machine yet, or only a ruined database: both are what a
// restore is for.
func TestRestoreOntoNothingOrRuins(t *testing.T) {
	for name, ruin := range map[string]string{"nothing": "", "ruins": "this is no database at all, only text"} {
		t.Run(name, func(t *testing.T) {
			o, archive, conn := restoreSite(t)
			conn.Close()
			if err := os.RemoveAll(filepath.Dir(o.DBPath)); err != nil {
				t.Fatal(err)
			}
			if ruin != "" {
				put(t, o.DBPath, ruin)
			}
			r, err := Restore(context.Background(), archive, o)
			if err != nil {
				t.Fatal(err)
			}
			if got := username(t, o.DBPath); got != "first" || (r.Kept != "") != (ruin != "") {
				t.Errorf("user %q, kept %q", got, r.Kept)
			}
		})
	}
}

// An archive that is damaged, foreign or unsafe changes nothing.
func TestRestoreRefusesBadArchives(t *testing.T) {
	o, good, conn := restoreSite(t)
	conn.Close()
	whole := contents(t, good)
	tarOf := func(files map[string]string) string {
		p := filepath.Join(t.TempDir(), "a.tar.gz")
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		gz := gzip.NewWriter(f)
		tw := tar.NewWriter(gz)
		for name, body := range files {
			if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(body))}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write([]byte(body)); err != nil {
				t.Fatal(err)
			}
		}
		for _, c := range []interface{ Close() error }{tw, gz, f} {
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}
	cut := filepath.Join(t.TempDir(), "cut.tar.gz")
	put(t, cut, whole[:len(whole)/2])
	for name, archive := range map[string]string{
		"missing":     filepath.Join(t.TempDir(), "none.tar.gz"),
		"cut off":     cut,
		"no database": tarOf(map[string]string{"config.yaml": "x"}),
		"not sqlite":  tarOf(map[string]string{"db/trading.db": "just text"}),
		"escapes":     tarOf(map[string]string{"attachments/../../../evil": "x"}),
		"foreign":     tarOf(map[string]string{"etc/passwd": "x"}),
	} {
		if _, err := Restore(context.Background(), archive, o); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if got := username(t, o.DBPath); got != "second" {
			t.Errorf("%s: live user = %q", name, got)
		}
		noLeftovers(t, o)
	}
}

// A failure half-way puts the old files back.
func TestRestoreUndoesAHalfSwap(t *testing.T) {
	o, archive, conn := restoreSite(t)
	conn.Close()
	swapHook = func() error { return errors.New("disk gone") }
	defer func() { swapHook = nil }()
	if _, err := Restore(context.Background(), archive, o); err == nil || !strings.Contains(err.Error(), "disk gone") {
		t.Fatalf("err = %v", err)
	}
	if got := username(t, o.DBPath); got != "second" {
		t.Errorf("live user = %q", got)
	}
	if got := contents(t, filepath.Join(filepath.Dir(o.DBPath), "attachments", "a.png")); got != "new picture" {
		t.Errorf("attachment = %q", got)
	}
	noLeftovers(t, o)
}
