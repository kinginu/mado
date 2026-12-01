package hub

import (
	"errors"
	"net/http"

	"github.com/kinginu/mado/internal/kb"
)

// The knowledge base in the hub (DESIGN §33): the store, the seams the tracks fill in,
// the route registration and the error mapping. Each track's routes live in its own
// kb_*_api.go file (DESIGN §33.12).

type kbState struct {
	store    *kb.Store
	reader   kb.ReaderView
	layouter kb.Layouter
	hues     kb.HueAssigner
	access   kb.Access
	outline  kb.Outliner
}

// kbSetups run at the end of setupKB; a track appends to it from an init function in
// its own file (to register approval handlers, for example).
var kbSetups []func(*Hub)

func (h *Hub) setupKB() {
	st := &kb.Store{DB: h.store.db}
	acc := kb.NewAccess(st)
	h.kb = &kbState{store: st, reader: kb.DefaultReader, layouter: kb.DefaultLayouter, hues: kb.DefaultHues,
		access: acc, outline: kb.NewOutliner(st, acc)}
	for _, f := range kbSetups {
		f(h)
	}
}

// KBStore is the knowledge store over the hub database (fixtures, tests).
func (s *Store) KBStore() *kb.Store { return &kb.Store{DB: s.db} }

func (h *Hub) kbRoutes(mux *http.ServeMux) {
	h.kbItemsRoutes(mux)     // kb_items_api.go
	h.kbMarksRoutes(mux)     // kb_marks_api.go
	h.kbAggregateRoutes(mux) // kb_aggregate_api.go
	h.kbPagesRoutes(mux)     // kb_pages_api.go: pages-backend
	h.kbMapsRoutes(mux)      // kb_maps_api.go: maps-backend
	h.kbAccessRoutes(mux)    // kb_access_api.go: ai-tools
	h.kbImportRoutes(mux)    // kb_import_api.go: offline and import
}

// kbError answers a store error (DESIGN §33.11): not found 404, exists, in use and
// stale 409, a rejected page 422 with its problems, validation 400.
func kbError(w http.ResponseWriter, err error) {
	var e kb.Error
	var stale *kb.StaleError
	var check *kb.CheckError
	switch {
	case errors.Is(err, kb.ErrNotFound):
		apiError(w, http.StatusNotFound, err.Error())
	case errors.As(err, &stale):
		writeJSON(w, http.StatusConflict, map[string]any{"error": stale.Error(), "current": stale.Current})
	case errors.Is(err, kb.ErrExists), errors.Is(err, kb.ErrInUse):
		apiError(w, http.StatusConflict, err.Error())
	case errors.As(err, &check):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "the page does not follow the vocabulary", "problems": check.Problems})
	case errors.As(err, &e):
		apiError(w, http.StatusBadRequest, e.Error())
	default:
		apiError(w, http.StatusInternalServerError, "internal error")
	}
}
