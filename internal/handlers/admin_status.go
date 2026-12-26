package handlers

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/w4jnl/trading-journal/internal/backup"
	"github.com/w4jnl/trading-journal/internal/mwmail"
)

// The admin status page: one row per background job, saying whether it does
// what it should. A row that needs a look is a problem, and the number of
// those is the badge on the sidebar link.

const (
	statusOK   = "ok"
	statusWarn = "warn" // needs a look; counts in the badge
	statusOff  = "off"  // not configured
)

const (
	// statusWindow is how long a one-time failure (an unreadable mail, a
	// failed import) stays a problem. After that it is history.
	statusWindow = 7 * 24 * time.Hour
	// backupMaxAge: the backup is daily, so past this one was missed.
	backupMaxAge = 36 * time.Hour
	// inboxMaxAge: the watcher takes a file seconds after it is complete.
	inboxMaxAge = 10 * time.Minute
	// mailSettle leaves a mail that just arrived the time to be booked.
	mailSettle = time.Minute
	// statusCacheFor bounds how often the badge on every page is recounted.
	statusCacheFor = time.Minute
	// statusListMax caps the lines listed under one row.
	statusListMax = 10
)

// BackupState is how the daily backup is set up and how it last ended.
type BackupState struct {
	Enabled bool
	Dir     string
	Last    func() (time.Time, error) // nil in tests: no run yet
}

// statusRow is one line of the page.
type statusRow struct {
	Name    string
	State   string // statusOK | statusWarn | statusOff
	Label   string // the pill: "OK", "Needs a login", ...
	Text    string // one sentence
	At      time.Time
	Details []statusDetail
	Link    string // where to act on it
	LinkTo  string
}

type statusDetail struct {
	At   time.Time
	Text string
}

// AdminStatusPage: GET /admin/status.
func (h *Handlers) AdminStatusPage(w http.ResponseWriter, r *http.Request) {
	rows := h.statusRows(r.Context())
	n := countProblems(rows)
	h.statusMu.Lock()
	h.statusAt, h.statusCount = time.Now(), n
	h.statusMu.Unlock()
	h.renderPage(w, r, "admin_status.html", map[string]any{
		"NavActive":      "admin_status",
		"BackHref":       validBackHref(r),
		"Rows":           rows,
		"StatusProblems": n,
	})
}

// statusProblems is the sidebar badge, recounted at most once a minute.
func (h *Handlers) statusProblems(ctx context.Context) int {
	h.statusMu.Lock()
	defer h.statusMu.Unlock()
	if h.statusAt.IsZero() || time.Since(h.statusAt) >= statusCacheFor {
		n := countProblems(h.statusRows(ctx))
		if ctx.Err() != nil {
			return h.statusCount // a page the reader left; do not keep its half answer
		}
		h.statusCount, h.statusAt = n, time.Now()
	}
	return h.statusCount
}

func countProblems(rows []statusRow) int {
	n := 0
	for _, r := range rows {
		if r.State == statusWarn {
			n++
		}
	}
	return n
}

func (h *Handlers) statusRows(ctx context.Context) []statusRow {
	now := h.now()
	rows := []statusRow{backupStatus(h.Backup, now), h.mailStatus(ctx, now)}
	rows = append(rows, h.brokerStatus(ctx)...)
	return append(rows, h.importStatus(ctx, now), h.aiStatus())
}

// unknownStatus is the row of a check that could not be made.
func (h *Handlers) unknownStatus(name string, err error) statusRow {
	h.logger().Warn("status page", "check", name, "err", err)
	return statusRow{Name: name, State: statusWarn, Label: "Unknown", Text: "This could not be checked: " + err.Error()}
}

func backupStatus(b BackupState, now time.Time) statusRow {
	row := statusRow{Name: "Backup", State: statusOK, Label: "OK"}
	if !b.Enabled {
		row.State, row.Label, row.Text = statusOff, "Off", "No daily backup is made (backup.enabled in config.yaml)."
		return row
	}
	newest, count, err := backup.Newest(b.Dir)
	if err != nil {
		row.State, row.Label, row.Text = statusWarn, "Failed", "The backup folder cannot be read: "+err.Error()
		return row
	}
	var ranAt time.Time
	var runErr error
	if b.Last != nil {
		ranAt, runErr = b.Last()
	}
	row.At = newest.Written
	if count > 0 {
		row.Text = fmt.Sprintf("Newest archive %s, %s; %s kept.", newest.Name, sizeLabel(newest.Size), countOf(count, "daily archive"))
	}
	switch {
	case runErr != nil:
		row.State, row.Label = statusWarn, "Failed"
		row.Details = []statusDetail{{At: ranAt, Text: "The last run failed: " + runErr.Error()}}
	case ranAt.IsZero() && (count == 0 || now.Sub(newest.Written) > backupMaxAge):
		row.Label = "Running" // the server just started and is making one
		if count == 0 {
			row.Text = "The first backup is being made."
		}
	case count == 0:
		row.State, row.Label, row.Text = statusWarn, "Missing", "There is no archive in the backup folder."
	case now.Sub(newest.Written) > backupMaxAge:
		row.State, row.Label = statusWarn, "Overdue"
	}
	return row
}

func sizeLabel(n int64) string {
	if n < 1<<20 {
		return fmt.Sprintf("%d kB", (n+1023)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

func (h *Handlers) mailStatus(ctx context.Context, now time.Time) statusRow {
	row := statusRow{Name: "Fill mail", State: statusOK, Label: "OK"}
	if h.MWEmailArchiveDir == "" {
		row.State, row.Label, row.Text = statusOff, "Off", "MotiveWave fill mails are not received (mw_email.enabled in config.yaml)."
		return row
	}
	sum, err := mwmail.Summarize(h.MWEmailArchiveDir, now.Add(-statusWindow), now.Add(-mailSettle))
	if err != nil {
		return h.unknownStatus("Fill mail", err)
	}
	// Fills nobody could read arrive with the next export instead.
	if at, err := h.rq().LastMotiveWaveImportAt(ctx); err == nil {
		sum.Unread = slices.DeleteFunc(sum.Unread, func(c mwmail.Capture) bool { return c.At.Before(at) })
	}
	row.At = sum.Newest
	row.Text = "Newest mail received."
	if sum.Newest.IsZero() {
		row.Text = "No mail received yet."
	}
	warn := func(label string) {
		if row.State != statusWarn {
			row.State, row.Label = statusWarn, label
		}
	}
	if h.MWEmailState != nil {
		if st := h.MWEmailState(); !st.Listening {
			warn("Not listening")
			text := "The mail listener is not running."
			if st.Err != "" {
				text = "The mail listener stopped: " + st.Err
			}
			row.Details = append(row.Details, statusDetail{Text: text})
		}
	}
	list := func(what string, mails []mwmail.Capture) {
		for i, c := range mails {
			if i == statusListMax {
				row.Details = append(row.Details, statusDetail{Text: fmt.Sprintf("and %d more", len(mails)-i)})
				return
			}
			row.Details = append(row.Details, statusDetail{At: c.At, Text: what + ": " + c.Subject})
		}
	}
	if len(sum.Unread) > 0 {
		warn("Mail not booked")
		list("No fill could be read", sum.Unread)
	}
	if h.MWIngest && len(sum.Unbooked) > 0 {
		warn("Mail not booked")
		list("Booking failed, tried again at the next start", sum.Unbooked)
	}
	for _, a := range h.emailFillAlerts(ctx) {
		if a.Status == "mismatch-accepted" || now.Sub(a.LastSeen) > statusWindow {
			continue
		}
		warn("Mail not booked")
		row.Details = append(row.Details, statusDetail{At: a.LastSeen,
			Text: fmt.Sprintf("%s for %s waiting on Accounts", countOf(a.Count, "fill"), a.Ref)})
		row.Link, row.LinkTo = "/accounts", "Open Accounts"
	}
	if row.State == statusWarn && row.Link == "" && len(sum.Unread)+len(sum.Unbooked) > 0 {
		row.Details = append(row.Details, statusDetail{Text: "Import the MotiveWave export for those days to book what is missing."})
		row.Link, row.LinkTo = "/import", "Open Import"
	}
	return row
}

// countOf words a count: 1 fill, 2 fills.
func countOf(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// brokerStatus has a row per user for each broker connection that is set up.
func (h *Handlers) brokerStatus(ctx context.Context) []statusRow {
	latest, err := h.rq().ListLatestAPISyncs(ctx)
	if err != nil {
		return []statusRow{h.unknownStatus("Broker syncs", err)}
	}
	var out []statusRow
	if h.TopstepxSync != nil {
		users, err := h.rq().ListTopstepxSyncUsers(ctx)
		if err != nil {
			return []statusRow{h.unknownStatus("TopstepX", err)}
		}
		for _, uid := range users {
			row := statusRow{Name: "TopstepX", State: statusOK, Label: "OK", Text: "No sync yet."}
			var signIn statusDetail
			for _, s := range latest {
				if s.UserID == nil || *s.UserID != uid || s.SyncType != "topstepx_api" {
					continue
				}
				if s.AccountID == nil {
					if s.Status == "error" {
						signIn = statusDetail{At: s.SyncedAt, Text: derefStr(s.Message)}
					}
					continue
				}
				if s.SyncedAt.After(row.At) {
					row.At, row.Text = s.SyncedAt, "Last sync for "+s.Username+"."
				}
				if s.Status == "error" && s.Active != nil && *s.Active == 1 {
					row.State, row.Label = statusWarn, "Failing"
					row.Details = append(row.Details, statusDetail{At: s.SyncedAt, Text: derefStr(s.AccountName) + ": " + derefStr(s.Message)})
				}
			}
			// A failed sign-in counts until an account synced after it.
			if signIn.At.After(row.At) {
				row.State, row.Label = statusWarn, "Failing"
				row.Details = append(row.Details, signIn)
			}
			if row.State == statusWarn {
				row.Link, row.LinkTo = "/settings", "Open Settings"
			}
			out = append(out, row)
		}
	}
	if h.IbkrSync != nil {
		gateways, err := h.rq().ListEnabledIbkrGateways(ctx)
		if err != nil {
			return append(out, h.unknownStatus("IBKR", err))
		}
		for _, gw := range gateways {
			st := h.IbkrSync.GatewayStates(gw.UserID)[gw.ID]
			row := statusRow{Name: "IBKR", State: statusOK, Label: "Connected", At: st.LastPoll, Text: "Gateway " + gw.Name + "."}
			switch st.State {
			case "connected":
			case "needs-login":
				row.State, row.Label = statusWarn, "Needs a login"
				row.Details = []statusDetail{{Text: "Open " + gw.Url + " in a browser and log in."}}
			case "unreachable":
				row.State, row.Label = statusWarn, "Unreachable"
				row.Details = []statusDetail{{Text: st.LastErr}}
			default:
				row.Label = "Not polled yet"
			}
			out = append(out, row)
		}
	}
	if len(out) == 0 {
		out = append(out, statusRow{Name: "Broker syncs", State: statusOff, Label: "Off", Text: "Nobody has connected TopstepX or IBKR."})
	}
	return out
}

func (h *Handlers) importStatus(ctx context.Context, now time.Time) statusRow {
	row := statusRow{Name: "File imports", State: statusOK, Label: "OK", Text: "No file imported yet."}
	last, err := h.rq().ListLatestFileImports(ctx)
	if err != nil {
		return h.unknownStatus(row.Name, err)
	}
	for _, s := range last {
		if s.SyncedAt.After(row.At) {
			row.At, row.Text = s.SyncedAt, "Last import, by "+s.Username+"."
		}
		if s.Status == "error" && now.Sub(s.SyncedAt) <= statusWindow {
			row.State, row.Label = statusWarn, "Import failed"
			row.Details = append(row.Details, statusDetail{At: s.SyncedAt,
				Text: s.Username + ", " + filepath.Base(derefStr(s.SourceFile)) + ": " + humanizeImportMessage(s.Message).Summary})
			row.Link, row.LinkTo = "/import", "Open Import"
		}
	}
	if h.InboxDir == "" {
		return row
	}
	stuck := 0
	err = filepath.WalkDir(h.InboxDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasPrefix(d.Name(), ".") || !strings.EqualFold(filepath.Ext(d.Name()), ".csv") {
			return nil // unreadable or not an import: not this check's business
		}
		info, err := d.Info()
		if err != nil || now.Sub(info.ModTime()) < inboxMaxAge {
			return nil
		}
		stuck++
		if stuck <= statusListMax {
			rel, _ := filepath.Rel(h.InboxDir, p)
			row.Details = append(row.Details, statusDetail{At: info.ModTime(), Text: "Not picked up: " + rel})
		}
		return nil
	})
	if err != nil {
		return h.unknownStatus(row.Name, err)
	}
	if stuck > 0 {
		row.State, row.Label = statusWarn, "Files waiting"
		row.Details = append(row.Details, statusDetail{Text: "A folder in the inbox must carry the name of an active user."})
	}
	return row
}

func (h *Handlers) aiStatus() statusRow {
	row := statusRow{Name: "AI jobs", State: statusOK, Label: "OK"}
	if h.AIJobs == nil {
		row.State, row.Label, row.Text = statusOff, "Off", "AI is not set up on this server."
		return row
	}
	reviews, failedReviews := h.AIReviews.Counts()
	tasks, failedTasks := h.AITasks.Counts()
	row.Text = "Nothing is running."
	if n := reviews + tasks; n > 0 {
		row.Label, row.Text = "Running", countOf(n, "job")+" running or waiting."
	}
	if n := failedReviews + failedTasks; n > 0 {
		// The note or page it was for shows the error to whoever asked for it.
		row.Text += " " + countOf(n, "failed job") + " not looked at yet."
	}
	return row
}
