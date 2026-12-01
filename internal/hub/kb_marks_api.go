package hub

import (
	"net/http"
	"strconv"

	"github.com/kinginu/mado/internal/kb"
)

// Marks (DESIGN §33.7): per-user state synced by every client, also offline ones.
// Last write wins per key by the client's timestamp.

func (h *Hub) kbMarksRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/kb/marks", h.requireAPI(h.apiKBMarks))
	mux.HandleFunc("POST /api/kb/marks", h.requireAPI(h.apiKBSetMarks))
	mux.HandleFunc("GET /api/kb/marks/pages/{id}", h.requireAPI(h.apiKBPageMarks))
	mux.HandleFunc("GET /api/kb/bookmarks", h.requireAPI(h.apiKBBookmarks))
}

func (h *Hub) apiKBMarks(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var since int64
	if v := r.URL.Query().Get("since"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			apiError(w, http.StatusBadRequest, "since: expected Unix milliseconds")
			return
		}
		since = n
	}
	m, cursor, err := h.kb.store.MarksSince(r.Context(), ws.User.Sub, since)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"marks": m, "cursor": cursor})
}

// maxMarkBatch caps one POST (an offline phone flushes its queue in batches).
const maxMarkBatch = 1000

func (h *Hub) apiKBSetMarks(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in kb.Marks
	if !decodeBody(w, r, &in) {
		return
	}
	if len(in.Read)+len(in.Understanding)+len(in.Positions)+len(in.Bookmarks) > maxMarkBatch {
		apiError(w, http.StatusRequestEntityTooLarge, "at most 1000 marks per request")
		return
	}
	res, err := h.kb.store.SetMarks(r.Context(), ws.User.Sub, in)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// apiKBPageMarks answers one page's read marks, position and bookmarks, and its
// unread sections.
func (h *Hub) apiKBPageMarks(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	if _, err := h.kb.store.Page(ctx, sub, id); err != nil {
		kbError(w, err)
		return
	}
	m, err := h.kb.store.PageMarks(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	unread, err := h.kb.store.UnreadSections(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"marks": m, "unread": unread})
}

func (h *Hub) apiKBBookmarks(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	bs, err := h.kb.store.Bookmarks(r.Context(), ws.User.Sub)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"bookmarks": bs})
}
