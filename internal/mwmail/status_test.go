package mwmail

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSummarize(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("20260701T100000.000000000Z_111111111111.eml", "Subject: too old\r\n\r\nx")
	write("20260727T100000.000000000Z_222222222222.eml", "Subject: unreadable\r\n\r\nx")
	write("20260727T110000.000000000Z_333333333333.eml", "Subject: booked\r\n\r\nx")
	write("20260727T120000.000000000Z_444444444444.eml", "Subject: failed\r\n\r\nx")
	write("20260727T130000.000000000Z_555555555555.eml", "Subject: retried\r\n\r\nx")
	write("20260727T235959.000000000Z_666666666666.eml", "Subject: just in\r\n\r\nx")
	write(replayJournalName, "111111111111 not_ingestable\n222222222222 not_ingestable\n333333333333 inserted\n"+
		"555555555555 not_ingestable\n555555555555 inserted\n")
	day := time.Date(2026, 7, 27, 0, 0, 0, 0, time.UTC)

	sum, err := Summarize(dir, day, day.Add(23*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 7, 27, 23, 59, 59, 0, time.UTC); !sum.Newest.Equal(want) {
		t.Errorf("newest = %v, want %v", sum.Newest, want)
	}
	if len(sum.Unread) != 1 || sum.Unread[0].Subject != "unreadable" {
		t.Errorf("unread = %+v, want only the unreadable one in the window", sum.Unread)
	}
	if len(sum.Unbooked) != 1 || sum.Unbooked[0].Subject != "failed" {
		t.Errorf("unbooked = %+v, want only the one without an outcome", sum.Unbooked)
	}

	if sum, err := Summarize(filepath.Join(dir, "none"), day, day); err != nil || !sum.Newest.IsZero() {
		t.Errorf("missing archive = %+v %v, want empty", sum, err)
	}
}
