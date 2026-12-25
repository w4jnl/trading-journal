package importer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/w4jnl/trading-journal/internal/models"
)

// eventually waits for the watcher's own goroutines; the deadline only
// matters when the test fails.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func csvCount(dir string) int {
	m, _ := filepath.Glob(filepath.Join(dir, "*.csv"))
	return len(m)
}

// One watcher through its life: the boot sweep, a live drop, a user folder
// made at runtime, and a user created after their folder.
func TestWatcher(t *testing.T) {
	svc, conn, tmp, processed, failed := setupTestService(t)
	q := models.New(conn)
	ctx := context.Background()
	alice, err := q.CreateUser(ctx, models.CreateUserParams{Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	inbox := filepath.Join(tmp, "inbox")
	writeStubCSV(t, inbox, "swept.csv", "APEX-1-28")
	writeStubCSV(t, inbox, ".hidden.csv", "APEX-9-28")
	if err := os.WriteFile(filepath.Join(inbox, "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	w := &Watcher{InboxDir: inbox, Service: svc, DB: conn, QuietDelay: 30 * time.Millisecond, RescanEvery: 50 * time.Millisecond}
	go func() { done <- w.Run(runCtx) }()

	eventually(t, "the boot sweep", func() bool { return csvCount(processed) == 1 })

	writeStubCSV(t, inbox, "live.csv", "APEX-3-28")
	eventually(t, "a live drop", func() bool { return csvCount(processed) == 2 })

	writeStubCSV(t, filepath.Join(inbox, "alice"), "late.csv", "APEX-2-28")
	eventually(t, "a folder made at runtime", func() bool { return csvCount(filepath.Join(processed, "alice")) == 1 })
	var owner int64
	if err := conn.QueryRow(`SELECT user_id FROM accounts WHERE account_ref = 'APEX-2-28'`).Scan(&owner); err != nil || owner != alice.ID {
		t.Errorf("owner = %d %v, want alice (%d)", owner, err, alice.ID)
	}

	writeStubCSV(t, filepath.Join(inbox, "bob"), "early.csv", "APEX-4-28")
	if _, err := q.CreateUser(ctx, models.CreateUserParams{Username: "bob"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a user created after their folder", func() bool { return csvCount(filepath.Join(processed, "bob")) == 1 })

	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run = %v", err)
	}
	if n := csvCount(failed); n != 0 {
		t.Errorf("%d files in failed/, want none", n)
	}
	if _, err := os.Stat(filepath.Join(inbox, ".hidden.csv")); err != nil {
		t.Errorf("a hidden file must stay: %v", err)
	}
}

// A file still waiting when the server stops stays in the inbox for the next
// boot sweep; it must not be filed as failed with "context canceled".
func TestWatcherLeavesQueuedFilesAtShutdown(t *testing.T) {
	svc, conn, tmp, processed, failed := setupTestService(t)
	inbox := filepath.Join(tmp, "inbox")
	p := writeStubCSV(t, inbox, "shutdown.csv", "APEX-1-28")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := (&Watcher{InboxDir: inbox, Service: svc, DB: conn}).Run(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Errorf("the file left the inbox: %v", err)
	}
	if csvCount(processed)+csvCount(failed) != 0 {
		t.Error("nothing should have been moved")
	}
}
