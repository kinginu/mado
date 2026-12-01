package hub

import (
	"net/http"
	"strconv"
)

// Aggregation (DESIGN §33.11): the queries behind the links view and the map tallies.

func (h *Hub) kbAggregateRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/kb/aggregate/shared", h.requireAPI(h.apiKBShared))
	mux.HandleFunc("GET /api/kb/aggregate/no-page", h.requireAPI(h.apiKBNoPage))
	mux.HandleFunc("GET /api/kb/aggregate/no-map", h.requireAPI(h.apiKBNoMap))
	mux.HandleFunc("GET /api/kb/aggregate/relations", h.requireAPI(h.apiKBRelations))
	mux.HandleFunc("GET /api/kb/aggregate/maps/{id}", h.requireAPI(h.apiKBMapCounts))
}

func intParam(r *http.Request, name string, def, lo, hi int) int {
	n, err := strconv.Atoi(r.URL.Query().Get(name))
	if err != nil || n < lo || n > hi {
		return def
	}
	return n
}

func (h *Hub) apiKBShared(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	its, err := h.kb.store.ItemsOnMaps(r.Context(), ws.User.Sub, intParam(r, "min", 2, 1, 1000))
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": its})
}

func (h *Hub) apiKBNoPage(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	its, err := h.kb.store.ItemsWithoutPage(r.Context(), ws.User.Sub)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": its})
}

func (h *Hub) apiKBNoMap(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ps, err := h.kb.store.PagesOnNoMap(r.Context(), ws.User.Sub)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pages": ps})
}

func (h *Hub) apiKBRelations(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	its, err := h.kb.store.ItemsByRelations(r.Context(), ws.User.Sub, intParam(r, "limit", 100, 1, 1000))
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": its})
}

// apiKBMapCounts answers a map's tallies and the display state of every node.
func (h *Hub) apiKBMapCounts(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	c, err := h.kb.store.Counts(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	ns, err := h.kb.store.NodeStates(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"counts": c, "nodes": ns})
}
