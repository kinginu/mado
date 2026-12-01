package hub

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kinginu/mado/internal/kbimport"
)

// Imports of Markdown vaults and LaTeX lecture notes (DESIGN §33.20). An import runs in
// the background, one at a time per user; its progress and report are stored in
// kbimport_runs, and an interrupted run can be resumed (re-running skips the pages
// already imported unchanged).

func init() {
	kbSetups = append(kbSetups, func(h *Hub) {
		if err := h.store.kbImportInterrupt(); err != nil {
			h.log.Warn("kb import: marking interrupted runs", "err", err)
		}
	})
}

// kbImports tracks the running import of each user.
var kbImports = struct {
	sync.Mutex
	running map[string]string // user -> run id
}{running: map[string]string{}}

func (h *Hub) kbImportRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/kb/import/markdown", h.requireAPI(h.apiKBImportMarkdown))
	mux.HandleFunc("POST /api/kb/import/latex", h.requireAPI(h.apiKBImportLatex))
	mux.HandleFunc("GET /api/kb/import/runs", h.requireAPI(h.apiKBImportRuns))
	mux.HandleFunc("GET /api/kb/import/runs/{id}", h.requireAPI(h.apiKBImportRun))
	mux.HandleFunc("GET /api/kb/import/runs/{id}/report", h.requireAPI(h.apiKBImportReport))
	mux.HandleFunc("POST /api/kb/import/runs/{id}/resume", h.requireAPI(h.apiKBImportResume))
}

// kbImportPathAllowed resolves p and checks it lies under an allowed directory.
func (h *Hub) kbImportPathAllowed(p string) (string, error) {
	if !filepath.IsAbs(p) {
		return "", userError("the path must be absolute")
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(p))
	if err != nil {
		return "", userError("no such directory")
	}
	for _, a := range h.cfg.KBImport.Allow {
		ra, err := filepath.EvalSymlinks(filepath.Clean(expandHome(a)))
		if err != nil {
			continue
		}
		if real == ra || strings.HasPrefix(real, ra+string(filepath.Separator)) {
			return real, nil
		}
	}
	return "", userError("the path is not under a directory [kb_import] allow lists")
}

func (h *Hub) apiKBImportMarkdown(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var req KBImportRequest
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		dir, opts, err := h.kbImportUpload(w, r)
		if err != nil {
			apiError(w, http.StatusBadRequest, userMessage(err, "could not read the upload"))
			return
		}
		req = opts
		req.Path, req.Upload = "", dir
		if req.Source == "" {
			req.Source = "vault:upload"
		}
	} else if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		apiError(w, http.StatusBadRequest, "bad JSON")
		return
	}
	req.Kind = "vault"
	h.kbStartImport(w, ws.User.Sub, req)
}

func (h *Hub) apiKBImportLatex(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var req KBImportRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		apiError(w, http.StatusBadRequest, "bad JSON")
		return
	}
	req.Kind, req.Upload = "latex", ""
	h.kbStartImport(w, ws.User.Sub, req)
}

func (h *Hub) kbStartImport(w http.ResponseWriter, user string, req KBImportRequest) {
	if req.Upload == "" {
		p, err := h.kbImportPathAllowed(req.Path)
		if err != nil {
			apiError(w, http.StatusBadRequest, userMessage(err, "path not allowed"))
			return
		}
		req.Path = p
	}
	if req.Mapping != "" {
		if _, err := kbimport.ParseMapping(req.Mapping); err != nil {
			apiError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	run, err := h.kbLaunchImport(user, req, "")
	if err != nil {
		if req.Upload != "" {
			os.RemoveAll(req.Upload)
		}
		apiError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"run": run})
}

// kbLaunchImport starts a run in the background (resume reuses an id).
func (h *Hub) kbLaunchImport(user string, req KBImportRequest, resumeID string) (*KBImportRun, error) {
	kbImports.Lock()
	if id, busy := kbImports.running[user]; busy {
		kbImports.Unlock()
		return nil, fmt.Errorf("import %s is still running", id)
	}
	run := &KBImportRun{ID: resumeID, Kind: req.Kind, Source: req.Source, State: "running", DryRun: req.DryRun,
		StartedAt: time.Now().UnixMilli(), request: req}
	if run.Source == "" {
		run.Source = req.Path
	}
	if resumeID == "" {
		run.ID = newRunID()
		if err := h.store.kbImportInsert(user, run); err != nil {
			kbImports.Unlock()
			return nil, err
		}
	} else {
		_ = h.store.kbImportUpdate(user, run.ID, "running", &KBImportProgress{Phase: "convert"}, nil, "")
	}
	kbImports.running[user] = run.ID
	kbImports.Unlock()
	req.TeXImage, req.Scratch = h.cfg.KBImport.TeXImage, h.cfg.KBImport.Scratch
	h.planWG.Add(1)
	go func() {
		defer h.planWG.Done()
		defer func() {
			kbImports.Lock()
			delete(kbImports.running, user)
			kbImports.Unlock()
		}()
		var last time.Time
		progress := func(p KBImportProgress) {
			if time.Since(last) < time.Second && p.Phase == "store" && p.Done < p.Total {
				return
			}
			last = time.Now()
			_ = h.store.kbImportUpdate(user, run.ID, "running", &p, nil, "")
		}
		rep, err := RunKBImport(h.planCtx, h.cfg, h.store, h.kb.store, user, req, progress)
		state := "done"
		switch {
		case errors.Is(err, context.Canceled) || h.planCtx.Err() != nil:
			state = "interrupted"
		case err != nil:
			state = "failed"
			h.log.Warn("kb import failed", "run", run.ID, "err", err)
		}
		_ = h.store.kbImportUpdate(user, run.ID, state, nil, rep, userMessage(err, describeErr(err)))
		if state != "interrupted" && req.Upload != "" {
			os.RemoveAll(req.Upload)
		}
		h.store.Audit(user, "kb_import", run.ID+" "+req.Kind+" "+state)
	}()
	return run, nil
}

func (h *Hub) apiKBImportRuns(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	runs, err := h.store.kbImportRuns(ws.User.Sub, "")
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (h *Hub) apiKBImportRun(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	runs, err := h.store.kbImportRuns(ws.User.Sub, r.PathValue("id"))
	if err != nil || len(runs) == 0 {
		apiError(w, http.StatusNotFound, "no such import")
		return
	}
	writeJSON(w, http.StatusOK, runs[0])
}

// apiKBImportReport answers the JSON report, or its text with format=text.
func (h *Hub) apiKBImportReport(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	rep, err := h.store.kbImportReport(ws.User.Sub, r.PathValue("id"))
	if err != nil {
		apiError(w, http.StatusNotFound, "no such import")
		return
	}
	if rep == "" {
		apiError(w, http.StatusConflict, "the import has no report yet")
		return
	}
	if r.URL.Query().Get("format") == "text" {
		var parsed kbimport.Report
		if err := json.Unmarshal([]byte(rep), &parsed); err != nil {
			apiError(w, http.StatusInternalServerError, "internal error")
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, parsed.Text())
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, rep)
}

// apiKBImportResume runs an interrupted or failed import again with its request.
func (h *Hub) apiKBImportResume(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	runs, err := h.store.kbImportRuns(ws.User.Sub, r.PathValue("id"))
	if err != nil || len(runs) == 0 {
		apiError(w, http.StatusNotFound, "no such import")
		return
	}
	run := runs[0]
	if run.State != "interrupted" && run.State != "failed" {
		apiError(w, http.StatusConflict, "only an interrupted or failed import can be resumed")
		return
	}
	req := run.request
	if req.Upload != "" {
		if _, err := os.Stat(req.Upload); err != nil {
			apiError(w, http.StatusConflict, "the uploaded files are gone; upload the vault again")
			return
		}
	} else if _, err := h.kbImportPathAllowed(req.Path); err != nil {
		apiError(w, http.StatusBadRequest, userMessage(err, "path not allowed"))
		return
	}
	started, err := h.kbLaunchImport(ws.User.Sub, req, run.ID)
	if err != nil {
		apiError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"run": started})
}

// kbImportUpload unpacks a zipped vault (multipart field file, optional field options
// with the request JSON) into a scratch directory.
func (h *Hub) kbImportUpload(w http.ResponseWriter, r *http.Request) (string, KBImportRequest, error) {
	var opts KBImportRequest
	limit := int64(h.cfg.KBImport.MaxUploadMB) << 20
	if limit <= 0 {
		limit = 200 << 20
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit+1<<20)
	mr, err := r.MultipartReader()
	if err != nil {
		return "", opts, userError("expected multipart/form-data")
	}
	var tmp *os.File
	defer func() {
		if tmp != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", opts, userError("the upload is too large or malformed")
		}
		switch part.FormName() {
		case "options":
			if err := json.NewDecoder(io.LimitReader(part, 1<<20)).Decode(&opts); err != nil {
				return "", opts, userError("options: bad JSON")
			}
		case "file":
			if tmp != nil {
				return "", opts, userError("one file per upload")
			}
			if tmp, err = os.CreateTemp(h.cfg.KBImport.Scratch, "kbimport-*.zip"); err != nil {
				return "", opts, err
			}
			if _, err := io.Copy(tmp, io.LimitReader(part, limit+1)); err != nil {
				return "", opts, userError("could not read the file")
			}
		}
		part.Close()
	}
	if tmp == nil {
		return "", opts, userError("no file")
	}
	fi, _ := tmp.Stat()
	if fi.Size() > limit {
		return "", opts, userError(fmt.Sprintf("uploads are limited to %d MB", limit>>20))
	}
	zr, err := zip.NewReader(tmp, fi.Size())
	if err != nil {
		return "", opts, userError("not a zip file")
	}
	dir, err := os.MkdirTemp(h.cfg.KBImport.Scratch, "kbimport-upload-*")
	if err != nil {
		return "", opts, err
	}
	if err := unzipVault(zr, dir, 4*limit); err != nil {
		os.RemoveAll(dir)
		return "", opts, err
	}
	return dir, opts, nil
}

// unzipVault extracts regular files only, refusing paths that leave dir.
func unzipVault(zr *zip.Reader, dir string, maxBytes int64) error {
	var total int64
	if len(zr.File) > 50000 {
		return userError("too many files in the zip")
	}
	for _, f := range zr.File {
		name := filepath.FromSlash(f.Name)
		if f.FileInfo().IsDir() || !f.Mode().IsRegular() {
			continue
		}
		if filepath.IsAbs(name) || strings.HasPrefix(filepath.Clean(name), "..") || strings.Contains(f.Name, `\`) {
			return userError("unsafe path in the zip: " + f.Name)
		}
		dst := filepath.Join(dir, filepath.Clean(name))
		if !strings.HasPrefix(dst, dir+string(filepath.Separator)) {
			return userError("unsafe path in the zip: " + f.Name)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return userError("unreadable zip entry: " + f.Name)
		}
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
		if err != nil {
			rc.Close()
			return err
		}
		n, err := io.Copy(out, io.LimitReader(rc, maxBytes-total+1))
		rc.Close()
		out.Close()
		if err != nil {
			return err
		}
		if total += n; total > maxBytes {
			return userError("the zip unpacks to too much data")
		}
	}
	return nil
}
