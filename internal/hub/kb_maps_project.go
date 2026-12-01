package hub

import (
	"net/http"
	"slices"

	"github.com/kinginu/mado/internal/kb"
)

// Node statuses of project maps (DESIGN §33.17): read them all, read one with its
// history, set one as the person.

func (h *Hub) apiKBStatuses(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	if _, err := h.kb.store.MapKind(ctx, sub, id); err != nil {
		kbError(w, err)
		return
	}
	sts, err := h.kb.store.NodeStatuses(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	out := make([]kb.NodeStatus, 0, len(sts))
	for _, s := range sts {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b kb.NodeStatus) int {
		if a.ItemID < b.ItemID {
			return -1
		}
		if a.ItemID > b.ItemID {
			return 1
		}
		return 0
	})
	writeJSON(w, http.StatusOK, map[string]any{"statuses": out})
}

func (h *Hub) apiKBStatus(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, sub, id, item := r.Context(), ws.User.Sub, r.PathValue("id"), r.PathValue("item")
	if _, err := h.kb.store.Placement(ctx, sub, id, item); err != nil {
		kbError(w, err)
		return
	}
	sts, err := h.kb.store.NodeStatuses(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	hist, err := h.kb.store.StatusHistory(ctx, sub, id, item)
	if err != nil {
		kbError(w, err)
		return
	}
	var cur any
	if s, ok := sts[item]; ok {
		cur = s
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": cur, "history": hist})
}

func (h *Hub) apiKBSetStatus(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Status string `json:"status"`
		Note   string `json:"note"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	s, err := h.kb.store.SetNodeStatus(r.Context(), ws.User.Sub, r.PathValue("id"), r.PathValue("item"), in.Status, in.Note, personAuthor)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s)
}
