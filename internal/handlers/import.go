package handlers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/w4jnl/trading-journal/internal/auth"
	"github.com/w4jnl/trading-journal/internal/importer"
	"github.com/w4jnl/trading-journal/internal/models"
)

// ImportPage renders the /import page: an upload form and the recent-imports
// list pulled from sync_log.
func (h *Handlers) ImportPage(w http.ResponseWriter, r *http.Request) {
	recent, err := h.Queries.ListSyncLogRecent(r.Context(), models.ListSyncLogRecentParams{UserID: userIDPtr(r.Context()), Limit: 20})
	if err != nil {
		h.serverError(w, fmt.Errorf("list sync_log: %w", err))
		return
	}
	h.renderPage(w, r, "import.html", map[string]any{
		"NavActive": "import",
		"BackHref":  validBackHref(r),
		"Recent":    recent,
	})
}

// uploadResult is one row in the multi-file import response: either a
// completed Outcome or a deferred account-picker. Exactly one of Outcome /
// Picker is non-nil. Name is the original (client) filename for display.
type uploadResult struct {
	Name    string
	Outcome *importer.Outcome
	Picker  map[string]any
}

// ImportUpload handles a multipart upload of one OR MORE CSV files. Each
// file is staged under imports/uploads/ (same filesystem as processed/
// failed/ so the eventual rename doesn't cross device boundaries), its
// format detected, and then either:
//   - imported immediately (normal path), or
//   - deferred to an "account picker" when the file is a TopstepX trades
//     CSV whose target account can't be inferred from the filename. The
//     staged file stays in place; the picker form re-posts to
//     /import/assign with the chosen account.
//
// Files are processed in filename order. Import order does NOT affect the
// final trade state — the FIFO position builder rebuilds each touched
// (account, symbol) from every execution sorted by exec_time, so a later
// file that contains earlier fills still lands correctly. We sort only so
// the TopStep orders-vs-trades claim lock (first file to touch an account
// wins) and the rendered output are deterministic.
//
// Response is the list of per-file outcome cards + any pickers, HTMX-
// swapped into the page's #outcome target.
func (h *Handlers) ImportUpload(w http.ResponseWriter, r *http.Request) {
	// Cap the request body. CSVs are text; even a year of fills per file
	// sits well under this. Bumped for the multi-file case.
	const maxImportBytes = 64 << 20
	r.Body = http.MaxBytesReader(w, r.Body, maxImportBytes)
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		http.Error(w, "bad multipart form: "+err.Error(), http.StatusBadRequest)
		return
	}

	var headers []*multipart.FileHeader
	if r.MultipartForm != nil {
		headers = r.MultipartForm.File["file"]
	}
	if len(headers) == 0 {
		http.Error(w, "missing file field", http.StatusBadRequest)
		return
	}

	// Deterministic order — see the doc comment for why correctness does
	// not depend on it.
	sort.SliceStable(headers, func(i, j int) bool {
		return headers[i].Filename < headers[j].Filename
	})

	ctx := context.WithoutCancel(r.Context())
	u := auth.MustUser(ctx)

	results := make([]uploadResult, 0, len(headers))
	for _, header := range headers {
		res, err := h.importOneUploaded(ctx, header, u)
		if err != nil {
			// Stage/IO error for this file: surface it inline as a failed
			// "outcome" rather than aborting the whole batch.
			msg := err.Error()
			results = append(results, uploadResult{
				Name:    header.Filename,
				Outcome: &importer.Outcome{SourcePath: header.Filename, ErrorMessage: msg},
			})
			continue
		}
		results = append(results, res)
	}

	h.renderPartial(w, "_import_outcome.html", "import_outcomes", map[string]any{
		"Results": results,
	})
}

// importOneUploaded stages a single uploaded file and either imports it or
// returns a picker descriptor. The staged temp dir is cleaned up on the
// import path; on the picker path it is intentionally left in place so the
// follow-up /import/assign POST can finish the ingest.
func (h *Handlers) importOneUploaded(ctx context.Context, header *multipart.FileHeader, u *auth.User) (uploadResult, error) {
	f, err := header.Open()
	if err != nil {
		return uploadResult{}, fmt.Errorf("open upload: %w", err)
	}
	defer f.Close()

	staged, cleanup, err := stageUpload(f, header.Filename, h.UploadsDir, u.ID)
	if err != nil {
		return uploadResult{}, fmt.Errorf("stage upload: %w", err)
	}

	needsPicker, topstepAccounts, err := h.detectNeedsAccountPicker(ctx, staged)
	if err != nil {
		cleanup()
		return uploadResult{}, fmt.Errorf("detect picker: %w", err)
	}
	if needsPicker {
		// Leave staged in place for the assign step.
		return uploadResult{
			Name: header.Filename,
			Picker: map[string]any{
				"StagedPath":      staged,
				"OriginalName":    header.Filename,
				"TopstepAccounts": topstepAccounts,
				"FirmOptions":     []string{"", "apex", "lucid", "topstep", "amp", "ibkr"},
				"TypeOptions":     accountTypeOptions(),
			},
		}, nil
	}

	defer cleanup()
	outcome, err := h.ImportSvc.ImportFileForUser(ctx, staged, u.ID, u.Username)
	if err != nil {
		return uploadResult{}, fmt.Errorf("import: %w", err)
	}
	return uploadResult{Name: header.Filename, Outcome: &outcome}, nil
}

// ImportAssign handles POST /import/assign — the second step of the upload
// flow when the user has picked an existing account from the picker.
// Honors a `new_*` field set instead of `account_id` to create-and-assign.
func (h *Handlers) ImportAssign(w http.ResponseWriter, r *http.Request) {
	ctx := context.WithoutCancel(r.Context())
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	staged := r.FormValue("staged_path")
	if !h.stagedPathSafe(staged, auth.MustUser(ctx).ID) {
		http.Error(w, "invalid staged_path", http.StatusBadRequest)
		return
	}
	if _, err := os.Stat(staged); errors.Is(err, os.ErrNotExist) {
		http.Error(w, "this file was imported already; see Recent imports below", http.StatusConflict)
		return
	}

	var accountID int64
	if v := strings.TrimSpace(r.FormValue("account_id")); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			http.Error(w, "bad account_id", http.StatusBadRequest)
			return
		}
		accountID = id
	} else if r.FormValue("new_name") != "" {
		// Create-then-assign branch.
		newID, err := h.createAccountFromForm(ctx, r)
		if err != nil {
			h.removeStagedDir(staged)
			h.serverError(w, fmt.Errorf("create account: %w", err))
			return
		}
		accountID = newID
	} else {
		http.Error(w, "must pick an account or create a new one", http.StatusBadRequest)
		return
	}

	u := auth.MustUser(ctx)
	outcome, err := h.ImportSvc.ImportFileToAccountForUser(ctx, staged, accountID, u.ID, u.Username)
	if err != nil {
		h.serverError(w, fmt.Errorf("import: %w", err))
		return
	}
	// Best-effort cleanup of the now-empty staged tempdir.
	h.removeStagedDir(staged)
	h.renderPartial(w, "_import_outcome.html", "import_outcome", outcome)
}

// detectNeedsAccountPicker reads the first line of the staged file and
// decides whether the UI needs to prompt the user for an account. Returns
// the list of existing TopStep-flavored accounts so the picker can render
// the dropdown without doing the query a second time.
//
// Fires for any TopstepX trades CSV whose target account can't be inferred
// from the filename. Even when there are zero or one existing TopStep
// accounts the picker still appears — with zero, only the "Create new"
// branch is offered; with one, the user can pick that account or create a
// new one — so we never silently route into a phantom TOPSTEP-DEFAULT
// bucket the way the importer's auto-create path used to.
func (h *Handlers) detectNeedsAccountPicker(ctx context.Context, stagedPath string) (bool, []models.Account, error) {
	// Read just enough to detect format — first KB is plenty (header row).
	f, err := os.Open(stagedPath)
	if err != nil {
		return false, nil, err
	}
	defer f.Close()
	buf := make([]byte, 4096)
	n, _ := io.ReadFull(f, buf)
	format := importer.DetectFormat(buf[:n])

	if format != importer.FormatTopstepXTrades {
		return false, nil, nil
	}
	if importer.ExtractTopstepAccountRef(stagedPath) != "" {
		return false, nil, nil
	}

	all, err := h.Queries.ListAccounts(ctx, auth.MustUser(ctx).ID)
	if err != nil {
		return false, nil, err
	}
	var topstep []models.Account
	for _, a := range all {
		if a.ImportSource == string(importer.FormatTopstepX) ||
			(a.Firm != nil && *a.Firm == "topstep") {
			topstep = append(topstep, a)
		}
	}
	return true, topstep, nil
}

// stagedDirPrefix is the staging directory name prefix stageUpload uses;
// the uploader's id is baked in so the follow-up /import/assign can prove
// the staged file is the caller's own.
func stagedDirPrefix(uid int64) string { return fmt.Sprintf("upload-u%d-", uid) }

// stagedPathSafe ensures a client-supplied staged path is exactly what
// stageUpload produced for THIS user: <uploads root>/upload-u<uid>-*/<file>,
// one directory deep. A bare prefix check used to be enough against
// traversal, but it also accepted "<root>/anything", which let a user import
// another user's staged CSV or hand removeStagedDir the uploads root itself.
func (h *Handlers) stagedPathSafe(p string, uid int64) bool {
	if p == "" || h.UploadsDir == "" {
		return false
	}
	root, err := filepath.Abs(h.UploadsDir)
	if err != nil {
		return false
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return false
	}
	dir := filepath.Dir(abs)
	if filepath.Dir(dir) != root || abs == dir {
		return false
	}
	return strings.HasPrefix(filepath.Base(dir), stagedDirPrefix(uid))
}

// removeStagedDir cleans up the temp directory holding a staged upload.
// Best-effort: failure to remove is logged but doesn't fail the request. It
// refuses anything that is not a staging directory one level under the
// uploads root, so a bad path can never take the root (and everyone's
// in-flight uploads) with it.
func (h *Handlers) removeStagedDir(stagedFile string) {
	if stagedFile == "" || h.UploadsDir == "" {
		return
	}
	root, err := filepath.Abs(h.UploadsDir)
	if err != nil {
		return
	}
	abs, err := filepath.Abs(stagedFile)
	if err != nil {
		return
	}
	dir := filepath.Dir(abs)
	if filepath.Dir(dir) != root || !strings.HasPrefix(filepath.Base(dir), "upload-") {
		h.logger().Warn("cleanup staged dir: refusing non-staging path", "path", stagedFile)
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		h.logger().Warn("cleanup staged dir", "path", stagedFile, "err", err)
	}
}

// createAccountFromForm runs the same create logic AccountsCreate uses but
// returns the new account ID directly so the upload flow can chain into the
// import without a round-trip through /accounts.
func (h *Handlers) createAccountFromForm(ctx context.Context, r *http.Request) (int64, error) {
	name := strings.TrimSpace(r.FormValue("new_name"))
	firm := strings.TrimSpace(r.FormValue("new_firm"))
	typ := strings.TrimSpace(r.FormValue("new_type"))
	currency := strings.TrimSpace(r.FormValue("new_currency"))
	ref := strings.TrimSpace(r.FormValue("new_account_ref"))
	if name == "" {
		return 0, fmt.Errorf("name is required")
	}
	if !validFirms[firm] {
		return 0, fmt.Errorf("invalid firm: %q", firm)
	}
	if !validTypes[typ] {
		return 0, fmt.Errorf("invalid type: %q", typ)
	}
	if currency == "" {
		currency = "USD"
	}
	if ref == "" {
		ref = name
	}
	// The picker only fires for TopstepX trades CSVs, so this account is
	// going to receive that import next. Force import_source to topstepx_csv
	// so the (import_source, account_ref) pair stays consistent across the
	// manual-create + immediate-import cycle.
	importSrc := string(importer.FormatTopstepX)
	needsSetup := int64(0)
	if firm == "" || typ == "" {
		needsSetup = 1
	}
	created, err := h.Queries.CreateAccount(ctx, models.CreateAccountParams{
		UserID:           auth.MustUser(ctx).ID,
		Name:             name,
		Firm:             strPtrOrNil(firm),
		ImportSource:     importSrc,
		AccountRef:       ref,
		Type:             strPtrOrNil(typ),
		Currency:         currency,
		NeedsSetup:       needsSetup,
		CommissionSource: "inline", // picker only fires for TopstepX trades CSV
	})
	if err != nil {
		return 0, err
	}
	// The trader's default opening balance, as on the New account form.
	if err := importer.SeedOpeningBalance(ctx, h.Queries, h.localTZ(), created, time.Now()); err != nil {
		return 0, fmt.Errorf("opening balance: %w", err)
	}
	return created.ID, nil
}

// stageUpload copies the multipart upload into a fresh temp dir under
// uploadsRoot — kept on the same filesystem as the processed/failed dirs so
// the eventual os.Rename in ImportService doesn't fail with EXDEV (macOS in
// particular puts os.MkdirTemp("", …) on /private/var which is a different
// mount than project directories under /Volumes).
func stageUpload(src io.Reader, originalName, uploadsRoot string, uid int64) (string, func(), error) {
	if uploadsRoot == "" {
		return "", func() {}, fmt.Errorf("uploads root not configured")
	}
	if err := os.MkdirAll(uploadsRoot, 0o755); err != nil {
		return "", func() {}, fmt.Errorf("ensure uploads root: %w", err)
	}
	dir, err := os.MkdirTemp(uploadsRoot, stagedDirPrefix(uid)+"*")
	if err != nil {
		return "", func() {}, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }

	dest := filepath.Join(dir, sanitizeFilename(originalName))
	out, err := os.Create(dest)
	if err != nil {
		cleanup()
		return "", func() {}, err
	}
	if _, err := io.Copy(out, src); err != nil {
		_ = out.Close()
		cleanup()
		return "", func() {}, err
	}
	if err := out.Close(); err != nil {
		cleanup()
		return "", func() {}, err
	}
	return dest, cleanup, nil
}

// sanitizeFilename strips path separators from a user-supplied filename so the
// upload can't write anywhere outside the staging dir.
func sanitizeFilename(name string) string {
	name = filepath.Base(name)
	if name == "." || name == "/" || name == "" {
		return "upload.csv"
	}
	return name
}
