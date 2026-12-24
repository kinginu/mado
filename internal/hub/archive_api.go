package hub

import (
	"errors"
	"net/http"
	"path/filepath"
	"strings"
)

// Archive, restore and delete a project (DESIGN §38.5): owner-only browser actions,
// never model tools.

func (h *Hub) setupArchiver() error {
	if h.cfg.Archive.Dir == "" { // a Config built in code rather than by LoadConfig
		h.cfg.Archive.Dir = filepath.Join(filepath.Dir(h.store.dbPath()), "archive")
	}
	a, err := NewArchiver(h.store, h.cfg.Chat.DataDir, h.cfg.Archive.Dir)
	if err != nil {
		return err
	}
	// A chat with a live browser is busy too: its browser rows move with the project.
	a.busy = func(id string) bool { return h.runner != nil && h.runner.Running(id) || h.browserLiveChat(id) }
	h.archiver = a
	return nil
}

func (h *Hub) archiveRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/kb/projects/{id}/archive", h.requireAPI(h.kbOn(h.apiArchivePlan)))
	mux.HandleFunc("POST /api/kb/projects/{id}/archive", h.requireAPI(h.kbOn(h.apiArchive)))
	mux.HandleFunc("POST /api/kb/projects/{id}/delete", h.requireAPI(h.kbOn(h.apiDeleteProject)))
	mux.HandleFunc("GET /api/kb/archives", h.requireAPI(h.kbOn(h.apiArchives)))
	mux.HandleFunc("POST /api/kb/archives/{id}/restore", h.requireAPI(h.kbOn(h.apiRestoreArchive)))
	mux.HandleFunc("GET /api/kb/archived/{kind}/{ref}", h.requireAPI(h.kbOn(h.apiArchivedRef)))
}

func archiveError(w http.ResponseWriter, err error) {
	var rc *RestoreConflict
	switch {
	case errors.As(err, &rc):
		writeJSON(w, http.StatusConflict, map[string]any{"error": rc.Error(), "problems": rc.Problems})
	case errors.Is(err, ErrBundleMissing):
		apiError(w, http.StatusNotFound, "bundle not found")
	case errors.Is(err, errNotFound):
		apiError(w, http.StatusNotFound, "no such archive")
	default:
		projectError(w, err)
	}
}

func (h *Hub) apiArchivePlan(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	scope := r.URL.Query().Get("scope")
	if scope == "" {
		scope = ArchiveAll
	}
	pl, err := h.archiver.Plan(r.Context(), ws.User.Sub, r.PathValue("id"), scope)
	if err != nil {
		archiveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pl)
}

func (h *Hub) apiArchive(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Scope string `json:"scope"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	h.archiveProject(w, r, ws, in.Scope, ArchiveOptions{})
}

func (h *Hub) apiDeleteProject(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Confirm string `json:"confirm"`
		Bundle  bool   `json:"bundle"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	p, err := h.projectPage(r.Context(), ws.User.Sub, r.PathValue("id"))
	if err != nil {
		projectError(w, err)
		return
	}
	if strings.TrimSpace(in.Confirm) != p.Title {
		apiError(w, http.StatusBadRequest, "type the project's title to confirm")
		return
	}
	h.archiveProject(w, r, ws, ArchiveAll, ArchiveOptions{Delete: true, NoBundle: !in.Bundle})
}

func (h *Hub) archiveProject(w http.ResponseWriter, r *http.Request, ws *WebSession, scope string, opt ArchiveOptions) {
	ctx, sub := r.Context(), ws.User.Sub
	pl, err := h.archiver.Plan(ctx, sub, r.PathValue("id"), scope)
	if err != nil {
		archiveError(w, err)
		return
	}
	row, err := h.archiver.Archive(ctx, pl, opt)
	if err != nil {
		h.log.Warn("archive project", "project", pl.Project, "err", err)
		archiveError(w, err)
		return
	}
	h.models.mu.Lock()
	for _, id := range pl.sessionIDs {
		delete(h.models.accs, id)
	}
	h.models.mu.Unlock()
	action := "project_archive"
	if opt.Delete {
		action = "project_delete"
	}
	h.store.Audit(sub, action, pl.Project+" "+row.ID+" "+row.Bundle)
	writeJSON(w, http.StatusOK, row)
}

func (h *Hub) apiArchives(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	rows, err := h.archiver.List(r.Context(), ws.User.Sub, archiveArchived)
	if err != nil {
		archiveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"archives": rows})
}

func (h *Hub) apiRestoreArchive(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	row, err := h.archiver.Restore(r.Context(), ws.User.Sub, r.PathValue("id"), "")
	if err != nil {
		archiveError(w, err)
		return
	}
	h.store.Audit(ws.User.Sub, "project_restore", row.Project+" "+row.ID)
	writeJSON(w, http.StatusOK, row)
}

func (h *Hub) apiArchivedRef(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	kind := r.PathValue("kind")
	if kind != "page" && kind != "session" {
		apiError(w, http.StatusNotFound, "no such kind")
		return
	}
	row, err := h.archiver.ArchivedRef(r.Context(), ws.User.Sub, kind, r.PathValue("ref"))
	if err != nil {
		archiveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, row)
}
