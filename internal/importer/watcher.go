package importer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Watcher watches an inbox directory and dispatches new CSV files to an
// ImportService. It debounces filesystem events so the import runs only after
// a file has been quiet for a configurable interval (the file may still be
// copying when the first event arrives).
//
// Per-user routing: each imports/inbox/<username>/ subdir is watched as its
// own user-scoped inbox. They are scanned at startup, when one is created and
// every RescanEvery, so a folder or a user added later needs no restart. A file in
// /path/inbox/alice/foo.csv is imported with alice's user_id and moves to
// /path/processed/alice/<ts>_foo.csv on success. Subdirs whose name doesn't
// resolve to an active user are logged and skipped until they do.
//
// The flat /path/inbox/foo.csv layout is still honored for backward compat:
// files directly under InboxDir are attributed to Service.UserID and move
// into the flat processed/failed dirs. We log this once at startup so users
// know to migrate to subdirs.
//
// On startup it sweeps each watched dir for files left from a previous run
// before the live event loop begins.
//
// Imports are serialized through a single processing goroutine — the FIFO
// position builder assumes one rebuild per (account, symbol) at a time.
type Watcher struct {
	InboxDir   string
	Service    *ImportService
	QuietDelay time.Duration // debounce window; defaults to 2s
	Logger     *slog.Logger
	// RescanEvery is how often unwatched subdirs are looked at again (a user
	// created after their folder); defaults to 1 minute.
	RescanEvery time.Duration

	// DB is consulted to resolve subdir names to user_ids.
	// If nil the watcher only honors the flat layout (legacy behavior).
	DB *sql.DB
}

// watchedDir is one (path, user) pair the watcher is tracking. Flat-layout
// drops have UserID = Service.UserID and Username = "" (move dirs are not
// per-user). Per-user subdirs carry both.
type watchedDir struct {
	Path     string
	UserID   int64
	Username string // "" = flat layout
}

// importJob pairs a file path with the user-scoped dir it came from. Used
// as the queue element between the event/sweep producers and the single
// processor goroutine.
type importJob struct {
	path string
	dir  watchedDir
}

// Run starts the boot sweep and the fsnotify event loop. It blocks until
// ctx is cancelled. Errors during individual imports are logged, not returned —
// only setup failures (creating the watcher, adding the inbox dir) cause Run
// to return an error.
func (w *Watcher) Run(ctx context.Context) error {
	if w.Service == nil {
		return errors.New("Watcher.Service is nil")
	}
	if w.InboxDir == "" {
		return errors.New("Watcher.InboxDir is empty")
	}
	if err := os.MkdirAll(w.InboxDir, 0o755); err != nil {
		return fmt.Errorf("ensure inbox: %w", err)
	}
	delay := w.QuietDelay
	if delay <= 0 {
		delay = 2 * time.Second
	}
	log := w.logger()

	importCh := make(chan importJob, 64)
	processorDone := make(chan struct{})
	stop := make(chan struct{}) // closed on return; see the deferred shutdown below
	var mu sync.Mutex
	timers := map[string]*time.Timer{}
	go func() {
		defer close(processorDone)
		for {
			select {
			case p := <-importCh:
				// Shutting down: leave the file for the next boot sweep. One
				// that has started runs to its end - cancelled half-way it
				// would be filed under failed/ although nothing is wrong
				// with it.
				if ctx.Err() != nil {
					continue
				}
				if _, err := os.Stat(p.path); err != nil {
					continue // queued twice and already moved
				}
				if _, err := w.Service.ImportFileForUser(context.WithoutCancel(ctx), p.path, p.dir.UserID, p.dir.Username); err != nil {
					log.Error("watcher import failed", "path", p.path, "err", err)
				}
			case <-stop:
				return
			}
		}
	}()
	// Shutdown order matters: a debounce timer that fires inside the quiet
	// window right as we leave would otherwise send on a channel this
	// function had just closed - a panic, not a dropped job. importCh is
	// therefore never closed; the processor and every pending timer select
	// on stop instead, and the timers are stopped under the lock first.
	// Anything still queued is re-imported by the next boot sweep.
	defer func() {
		mu.Lock()
		for path, t := range timers {
			t.Stop()
			delete(timers, path)
		}
		mu.Unlock()
		close(stop)
		<-processorDone
	}()

	fw, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("fsnotify: %w", err)
	}
	defer fw.Close()

	enqueueAfterQuiet := func(path string, d watchedDir) {
		mu.Lock()
		defer mu.Unlock()
		if t, ok := timers[path]; ok {
			t.Stop()
		}
		timers[path] = time.AfterFunc(delay, func() {
			mu.Lock()
			delete(timers, path)
			mu.Unlock()
			if _, err := os.Stat(path); err != nil {
				return
			}
			select {
			case importCh <- importJob{path: path, dir: d}:
			case <-ctx.Done():
			case <-stop:
			}
		})
	}

	// dirByPath tells an event's owner; only this goroutine touches it.
	dirByPath := map[string]watchedDir{}
	skipped := map[string]bool{} // unresolved subdirs already warned about
	// scan starts watching every inbox that is not watched yet and imports
	// what already lies in it. Watch first, sweep second: a file that lands
	// in between is seen twice at worst, and the second import finds it gone.
	// At boot the files are at rest; later (a folder just copied in) they may
	// still be growing, so they wait out the quiet delay like any drop.
	enqueueNow := func(path string, d watchedDir) {
		select {
		case importCh <- importJob{path: path, dir: d}:
		case <-ctx.Done():
		}
	}
	scan := func(enqueue func(string, watchedDir)) error {
		dirs, err := w.resolveWatchedDirs(skipped)
		if err != nil {
			return err
		}
		for _, d := range dirs {
			if _, ok := dirByPath[d.Path]; ok {
				continue
			}
			if err := fw.Add(d.Path); err != nil {
				log.Warn("add watch", "dir", d.Path, "err", err)
				continue
			}
			dirByPath[d.Path] = d
			if d.Username != "" {
				log.Info("watching user inbox", "dir", d.Path, "user", d.Username, "user_id", d.UserID)
			} else {
				log.Info("watching flat inbox", "dir", d.Path, "fallback_user_id", d.UserID)
			}
			w.sweep(d, enqueue)
		}
		return nil
	}
	if err := scan(enqueueNow); err != nil {
		return err
	}
	if len(dirByPath) == 0 {
		log.Warn("no watchable inbox dirs resolved; nothing will be auto-imported")
	}
	every := w.RescanEvery
	if every <= 0 {
		every = time.Minute
	}
	rescan := time.NewTicker(every)
	defer rescan.Stop()

	for {
		select {
		case ev, ok := <-fw.Events:
			if !ok {
				return nil
			}
			if ev.Op&(fsnotify.Remove|fsnotify.Rename) != 0 {
				// A user folder that went away took its watch with it; the
				// next scan picks it up again if it returns.
				if name := filepath.Clean(ev.Name); name != filepath.Clean(w.InboxDir) {
					delete(dirByPath, name)
				}
				continue
			}
			if ev.Op&(fsnotify.Create|fsnotify.Write) == 0 {
				continue
			}
			if ev.Op&fsnotify.Create != 0 && filepath.Dir(ev.Name) == filepath.Clean(w.InboxDir) {
				if fi, err := os.Stat(ev.Name); err == nil && fi.IsDir() {
					if err := scan(enqueueAfterQuiet); err != nil {
						log.Warn("rescan inbox", "err", err)
					}
					continue
				}
			}
			if !isImportable(ev.Name) {
				continue
			}
			// The event's parent dir tells us which user owns this drop.
			d, ok := dirByPath[filepath.Dir(ev.Name)]
			if !ok {
				log.Warn("event from unwatched dir; ignoring", "path", ev.Name)
				continue
			}
			enqueueAfterQuiet(ev.Name, d)
		case err, ok := <-fw.Errors:
			if !ok {
				return nil
			}
			log.Warn("fsnotify error", "err", err)
		case <-rescan.C:
			if err := scan(enqueueAfterQuiet); err != nil {
				log.Warn("rescan inbox", "err", err)
			}
		case <-ctx.Done():
			return nil
		}
	}
}

// resolveWatchedDirs scans InboxDir for per-user subdirs and resolves each
// to a user_id. The flat InboxDir itself is always included as a fallback
// (attributed to Service.UserID) so a single-user deploy keeps working
// without restructuring its filesystem. An unresolved subdir is warned about
// once, remembered in skipped.
func (w *Watcher) resolveWatchedDirs(skipped map[string]bool) ([]watchedDir, error) {
	log := w.logger()
	out := []watchedDir{{
		Path:     filepath.Clean(w.InboxDir),
		UserID:   w.Service.UserID, // bootstrap fallback
		Username: "",
	}}
	entries, err := os.ReadDir(w.InboxDir)
	if err != nil {
		return out, fmt.Errorf("read inbox: %w", err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		sub := filepath.Join(w.InboxDir, name)
		uid, ok := w.resolveUser(name)
		if !ok {
			if !skipped[sub] {
				skipped[sub] = true
				log.Warn("inbox subdir does not match an active user; skipping",
					"dir", sub, "username", name,
					"hint", "run `./trading-journal users add "+name+"` or rename the directory")
			}
			continue
		}
		delete(skipped, sub)
		out = append(out, watchedDir{Path: sub, UserID: uid, Username: name})
	}
	return out, nil
}

// resolveUser maps a subdir name to a user_id. Empty / missing DB returns
// (0, false). Inactive users count as missing — we don't import files into
// a disabled account.
func (w *Watcher) resolveUser(username string) (int64, bool) {
	if w.DB == nil || username == "" {
		return 0, false
	}
	var (
		id     int64
		active int64
	)
	row := w.DB.QueryRow(`SELECT id, is_active FROM users WHERE username = ?`, username)
	if err := row.Scan(&id, &active); err != nil {
		return 0, false
	}
	if active == 0 {
		return 0, false
	}
	return id, true
}

// sweep queues any non-hidden CSV files already sitting in d.Path when
// it is first watched, attributed to d's user.
func (w *Watcher) sweep(d watchedDir, enqueue func(string, watchedDir)) {
	entries, err := os.ReadDir(d.Path)
	if err != nil {
		w.logger().Warn("sweep readdir", "dir", d.Path, "err", err)
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		path := filepath.Join(d.Path, e.Name())
		if !isImportable(path) {
			continue
		}
		enqueue(path, d)
	}
}

func (w *Watcher) logger() *slog.Logger {
	if w.Logger != nil {
		return w.Logger
	}
	return slog.Default()
}

// isImportable filters out hidden files (.gitkeep, .DS_Store) and non-CSV files.
func isImportable(path string) bool {
	base := filepath.Base(path)
	if strings.HasPrefix(base, ".") {
		return false
	}
	return strings.EqualFold(filepath.Ext(base), ".csv")
}
