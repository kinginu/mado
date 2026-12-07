package hub

import (
	"encoding/json"
	"net/http"

	"github.com/kinginu/mado/internal/kb"
)

// Items (DESIGN §33.11): plain CRUD. Placing items on maps is the maps routes' job.

func (h *Hub) kbItemsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/kb/items", h.requireAPI(h.apiKBItems))
	mux.HandleFunc("POST /api/kb/items", h.requireAPI(h.apiKBCreateItem))
	mux.HandleFunc("GET /api/kb/items/{id}", h.requireAPI(h.apiKBItem))
	mux.HandleFunc("PATCH /api/kb/items/{id}", h.requireAPI(h.apiKBPatchItem))
	mux.HandleFunc("DELETE /api/kb/items/{id}", h.requireAPI(h.apiKBDeleteItem))
	mux.HandleFunc("POST /api/kb/items/{id}/merge", h.requireAPI(h.apiKBMergeItem))
}

func (h *Hub) apiKBItems(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	its, err := h.kb.store.Items(r.Context(), ws.User.Sub, r.URL.Query().Get("q"))
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": its})
}

func (h *Hub) apiKBCreateItem(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in kb.Item
	if !decodeBody(w, r, &in) {
		return
	}
	in.HomeMap = "" // set by the first placement
	it, err := h.kb.store.CreateItem(r.Context(), ws.User.Sub, in)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, it)
}

// apiKBItem answers the item with its placements, the pages that describe it and the
// person's understanding.
func (h *Hub) apiKBItem(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	it, err := h.kb.store.Item(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	ps, err := h.kb.store.ItemPlacements(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	ls, err := h.kb.store.ItemLinks(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	u, err := h.kb.store.ItemUnderstanding(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	cs, err := h.kb.store.ItemContexts(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	es, err := h.kb.store.ItemEdits(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": it, "placements": ps, "contexts": cs, "links": ls, "understanding": u, "edits": es})
}

func (h *Hub) apiKBPatchItem(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Ja, En  *string
		GlossJa *string `json:"gloss_ja"`
		GlossEn *string `json:"gloss_en"`
		HomeMap *string `json:"home_map"`
		Meta    json.RawMessage
	}
	if !decodeBody(w, r, &in) {
		return
	}
	ctx, sub := r.Context(), ws.User.Sub
	it, err := h.kb.store.Item(ctx, sub, r.PathValue("id"))
	if err != nil {
		kbError(w, err)
		return
	}
	for _, f := range []struct{ dst, src *string }{{&it.Ja, in.Ja}, {&it.En, in.En}, {&it.GlossJa, in.GlossJa}, {&it.GlossEn, in.GlossEn}} {
		if f.src != nil {
			*f.dst = *f.src
		}
	}
	if in.Meta != nil {
		it.Meta = in.Meta
	}
	if it, err = h.kb.store.UpdateItem(ctx, sub, *it, kb.Author{Kind: kb.ActorPerson}); err != nil {
		kbError(w, err)
		return
	}
	if in.Ja != nil || in.En != nil {
		if err := h.kb.store.RefreshWidths(ctx, sub, it.ID); err != nil {
			kbError(w, err)
			return
		}
	}
	if in.HomeMap != nil && *in.HomeMap != it.HomeMap {
		if err := h.kb.store.SetHomeMap(ctx, sub, it.ID, *in.HomeMap); err != nil {
			kbError(w, err)
			return
		}
		if it, err = h.kb.store.Item(ctx, sub, it.ID); err != nil {
			kbError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, it)
}

// apiKBMergeItem folds the item into another one ({"into": id}) and answers that one.
func (h *Hub) apiKBMergeItem(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Into string `json:"into"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	it, err := h.kb.store.MergeItems(r.Context(), ws.User.Sub, r.PathValue("id"), in.Into)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, it)
}

func (h *Hub) apiKBDeleteItem(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	if err := h.kb.store.DeleteItem(r.Context(), ws.User.Sub, r.PathValue("id")); err != nil {
		kbError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
