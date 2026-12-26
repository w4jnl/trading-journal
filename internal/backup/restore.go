package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/w4jnl/trading-journal/internal/db"
)

// Checked is what an archive holds, after its database passed the checks.
type Checked struct {
	Trades, Entries int64
	LastTrade       string // day of the newest trade, "" without trades
	Attachments     int
	Imports         int
}

// Restored is what Restore did.
type Restored struct {
	Checked
	Kept         string // folder with the state from before, "" when there was none
	ImportsAdded int    // import files that were missing on disk
	ConfigSaved  string // the archive's config.yaml, saved when it differs
}

// ErrInUse means something still has the live database open.
var ErrInUse = errors.New("the database is in use: stop the server first")

// swapHook lets a test fail the swap half-way.
var swapHook func() error

// Check unpacks the archive next to the live database, verifies the snapshot
// and removes the copy again. Nothing live is touched.
func Check(ctx context.Context, archive string, o Options) (Checked, error) {
	stage, c, err := unpackChecked(ctx, archive, o)
	if stage != "" {
		defer os.RemoveAll(stage)
	}
	return c, err
}

// Restore puts the archive's database and attachments in place of the live
// ones. The live ones are moved to a before-restore folder beside them, never
// deleted, and a failure half-way moves them back. Import files are only
// added where missing, and config.yaml is never replaced.
func Restore(ctx context.Context, archive string, o Options) (Restored, error) {
	var r Restored
	stage, c, err := unpackChecked(ctx, archive, o)
	if stage != "" {
		defer os.RemoveAll(stage)
	}
	if err != nil {
		return r, err
	}
	r.Checked = c
	// Last, so that a server started during the unpacking is seen too.
	if err := ensureUnused(ctx, o.DBPath); err != nil {
		return r, err
	}

	dataDir := filepath.Dir(o.DBPath)
	kept := filepath.Join(dataDir, "before-restore-"+time.Now().Format("20060102-150405"))
	if err := os.Mkdir(kept, 0o700); err != nil {
		return r, fmt.Errorf("make %s: %w", kept, err)
	}
	type move struct{ from, to string }
	var done []move
	undo := func(cause error) error {
		for i := len(done) - 1; i >= 0; i-- {
			if err := os.Rename(done[i].to, done[i].from); err != nil {
				return fmt.Errorf("%w; putting the old files back failed too (%v): they are in %s", cause, err, kept)
			}
		}
		_ = os.Remove(kept) // only goes when empty
		return cause
	}
	rename := func(from, to string) error {
		if _, err := os.Lstat(from); errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err := os.Rename(from, to); err != nil {
			return err
		}
		done = append(done, move{from, to})
		return nil
	}
	attachments := filepath.Join(dataDir, "attachments")
	for _, p := range []string{o.DBPath, o.DBPath + "-wal", o.DBPath + "-shm", attachments} {
		if err := rename(p, filepath.Join(kept, filepath.Base(p))); err != nil {
			return r, undo(fmt.Errorf("set the current files aside: %w", err))
		}
	}
	hadState := len(done) > 0
	if err := rename(filepath.Join(stage, "attachments"), attachments); err != nil {
		return r, undo(fmt.Errorf("restore the attachments: %w", err))
	}
	if swapHook != nil {
		if err := swapHook(); err != nil {
			return r, undo(err)
		}
	}
	if err := rename(filepath.Join(stage, "db", "trading.db"), o.DBPath); err != nil {
		return r, undo(fmt.Errorf("restore the database: %w", err))
	}

	// The journal is back; what follows only adds files.
	if r.ConfigSaved, err = saveConfig(stage, kept, o.ConfigPath); err != nil {
		return r, fmt.Errorf("the journal is restored (the files from before are in %s), but the archive's config.yaml could not be saved: %w", kept, err)
	}
	if hadState {
		r.Kept = kept
	} else {
		_ = os.Remove(kept) // stays when it holds the config
	}
	if r.ImportsAdded, err = addMissing(filepath.Join(stage, "imports"), o.ImportsRoot); err != nil {
		return r, fmt.Errorf("the journal is restored (the files from before are in %s), but not every import file: %w", kept, err)
	}
	return r, nil
}

// unpackChecked extracts the archive into a new folder on the database's own
// disk, so the swap is a rename, and verifies the snapshot. The caller
// removes the folder, also after an error.
func unpackChecked(ctx context.Context, archive string, o Options) (stage string, c Checked, err error) {
	dataDir := filepath.Dir(o.DBPath)
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return "", c, err
	}
	if stage, err = os.MkdirTemp(dataDir, ".restore-"); err != nil {
		return "", c, err
	}
	if c.Attachments, c.Imports, err = unpack(ctx, archive, stage); err != nil {
		return stage, c, fmt.Errorf("read %s: %w", archive, err)
	}
	err = checkSnapshot(ctx, filepath.Join(stage, "db", "trading.db"), &c)
	return stage, c, err
}

// unpack writes the archive's files under dir. Only the paths writeArchive
// produces are accepted; anything else is no backup of ours.
func unpack(ctx context.Context, archive, dir string) (attachments, imports int, err error) {
	f, err := os.Open(archive)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return 0, 0, err
	}
	tr := tar.NewReader(gz)
	for {
		if err := ctx.Err(); err != nil {
			return 0, 0, err
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return attachments, imports, nil
		}
		if err != nil {
			return 0, 0, err
		}
		if h.Typeflag != tar.TypeReg || !filepath.IsLocal(h.Name) {
			return 0, 0, fmt.Errorf("unexpected entry %q", h.Name)
		}
		switch {
		case h.Name == "db/trading.db", h.Name == "config.yaml":
		case strings.HasPrefix(h.Name, "attachments/"):
			attachments++
		case strings.HasPrefix(h.Name, "imports/processed/"), strings.HasPrefix(h.Name, "imports/failed/"):
			imports++
		default:
			return 0, 0, fmt.Errorf("unexpected entry %q", h.Name)
		}
		if err := writeNew(filepath.Join(dir, filepath.FromSlash(h.Name)), tr, h.FileInfo()); err != nil {
			return 0, 0, err
		}
	}
}

// writeNew writes a file that must not exist yet, with the mode and time of
// info.
func writeNew(path string, src io.Reader, info fs.FileInfo) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(out, src)
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
		return err
	}
	return os.Chtimes(path, info.ModTime(), info.ModTime())
}

func checkSnapshot(ctx context.Context, path string, c *Checked) error {
	if _, err := os.Stat(path); err != nil {
		return errors.New("the archive has no database")
	}
	conn, err := db.OpenReader(path)
	if err != nil {
		return fmt.Errorf("the archive's database does not open: %w", err)
	}
	defer conn.Close()
	var verdict string
	if err := conn.QueryRowContext(ctx, `PRAGMA integrity_check(1)`).Scan(&verdict); err != nil {
		return fmt.Errorf("check the archive's database: %w", err)
	}
	if verdict != "ok" {
		return fmt.Errorf("the archive's database is damaged: %s", verdict)
	}
	if err := db.CheckSchema(conn); err != nil {
		return err
	}
	return conn.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM trades), (SELECT count(*) FROM journal_entries),
		COALESCE((SELECT substr(max(entry_time), 1, 10) FROM trades), '')`).Scan(&c.Trades, &c.Entries, &c.LastTrade)
}

// ensureUnused fails with ErrInUse while another process has the database
// open. Leaving WAL mode needs every other connection gone, and it folds the
// WAL into the main file, so the copy set aside is complete on its own. A
// database too damaged to answer is no reason to stop: it is why one restores.
func ensureUnused(ctx context.Context, path string) error {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	conn, err := db.OpenReader(path)
	if err != nil {
		return inUse(err)
	}
	defer conn.Close()
	var mode string
	if err := conn.QueryRowContext(ctx, `PRAGMA journal_mode = DELETE`).Scan(&mode); err != nil {
		return inUse(err)
	}
	if mode == "wal" {
		return ErrInUse
	}
	return nil
}

func inUse(err error) error {
	if msg := err.Error(); strings.Contains(msg, "SQLITE_BUSY") || strings.Contains(msg, "locked") {
		return ErrInUse
	}
	return nil
}

// saveConfig keeps the archive's config.yaml when it differs from the one in
// use: the journal's stored credentials open only with its encryption key.
func saveConfig(stage, kept, current string) (string, error) {
	old, err := os.ReadFile(filepath.Join(stage, "config.yaml"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if cur, err := os.ReadFile(current); err == nil && bytes.Equal(cur, old) {
		return "", nil
	}
	to := filepath.Join(kept, "config-from-backup.yaml")
	return to, os.WriteFile(to, old, 0o600)
}

// addMissing copies the files under from that do not exist under to.
func addMissing(from, to string) (int, error) {
	n := 0
	err := filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && p == from {
			return filepath.SkipAll // no import files in the archive
		}
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		target := filepath.Join(to, rel)
		if _, err := os.Lstat(target); err == nil {
			return nil
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		info, err := in.Stat()
		if err != nil {
			return err
		}
		if err := writeNew(target, in, info); err != nil {
			return err
		}
		n++
		return nil
	})
	return n, err
}
