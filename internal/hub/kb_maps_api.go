package hub

import (
	"context"
	"net/http"
	"strconv"

	"github.com/kinginu/mado/internal/kb"
)

// Maps, placements, cross-links, layout, editions and hues (DESIGN §33.11). The
// person's changes through the browser apply directly; a model's go through
// kbProposeStructure and an approval (kb_maps_propose.go).

func (h *Hub) kbMapsRoutes(mux *http.ServeMux) {
	r := func(pattern string, f func(http.ResponseWriter, *http.Request, *WebSession)) {
		mux.HandleFunc(pattern, h.requireAPI(f))
	}
	r("GET /api/kb/maps", h.apiKBMaps)
	r("POST /api/kb/maps", h.apiKBCreateMap)
	r("GET /api/kb/maps/{id}", h.apiKBMap)
	r("GET /api/kb/maps/{id}/subtree/{item}", h.apiKBMapSubtree)
	r("PATCH /api/kb/maps/{id}", h.apiKBPatchMap)
	r("DELETE /api/kb/maps/{id}", h.apiKBDeleteMap)
	r("POST /api/kb/maps/{id}/freeze", h.apiKBFreeze)
	r("POST /api/kb/maps/{id}/unfreeze", h.apiKBUnfreeze)
	r("POST /api/kb/maps/{id}/placements", h.apiKBInsertPlacement)
	r("PATCH /api/kb/maps/{id}/placements/{item}", h.apiKBPatchPlacement)
	r("DELETE /api/kb/maps/{id}/placements/{item}", h.apiKBRemovePlacement)
	r("PUT /api/kb/maps/{id}/children/{parent}", h.apiKBReorder)
	r("POST /api/kb/maps/{id}/links", h.apiKBAddLink)
	r("DELETE /api/kb/maps/{id}/links", h.apiKBRemoveLink)
	r("POST /api/kb/maps/{id}/structure", h.apiKBStructure)
	r("POST /api/kb/maps/{id}/layout", h.apiKBRelayout)
	r("GET /api/kb/maps/{id}/editions", h.apiKBEditions)
	r("POST /api/kb/maps/{id}/editions", h.apiKBProposeEdition)
	r("GET /api/kb/maps/{id}/editions/{n}", h.apiKBEdition)
	r("POST /api/kb/maps/{id}/editions/{n}", h.apiKBDecideEdition)
	r("GET /api/kb/maps/{id}/hues", h.apiKBHues)
	r("POST /api/kb/maps/{id}/hues", h.apiKBRecolour)
	r("GET /api/kb/maps/{id}/status", h.apiKBStatuses)
	r("GET /api/kb/maps/{id}/status/{item}", h.apiKBStatus)
	r("PUT /api/kb/maps/{id}/status/{item}", h.apiKBSetStatus)
	r("GET /api/kb/maps/{id}/proposals", h.apiKBProposals)
}

var personAuthor = kb.Author{Kind: kb.ActorPerson}

func (h *Hub) apiKBMaps(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ms, err := h.kb.store.Maps(r.Context(), ws.User.Sub)
	if err != nil {
		kbError(w, err)
		return
	}
	kinds, err := h.kb.store.MapKinds(r.Context(), ws.User.Sub)
	if err != nil {
		kbError(w, err)
		return
	}
	places, err := h.mapFolders(r.Context(), ws.User.Sub) // DESIGN §41.3
	if err != nil {
		kbError(w, err)
		return
	}
	type mapWithKind struct {
		kb.Map
		Kind string `json:"kind"`
		mapPlace
	}
	out := make([]mapWithKind, len(ms))
	for i, m := range ms {
		out[i] = mapWithKind{m, kinds[m.ID], places[m.ID]}
	}
	writeJSON(w, http.StatusOK, map[string]any{"maps": out})
}

// apiKBCreateMap creates a draft map: empty, with a root item, or from an outline.
func (h *Hub) apiKBCreateMap(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		ID          string          `json:"id"`
		TitleJa     string          `json:"title_ja"`
		TitleEn     string          `json:"title_en"`
		Arrangement string          `json:"arrangement"`
		Root        string          `json:"root"`
		Outline     *kb.OutlineNode `json:"outline"`
		Kind        string          `json:"kind"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if in.Kind == "" {
		in.Kind = kb.MapSubject
	}
	if in.Kind != kb.MapSubject && in.Kind != kb.MapProject {
		apiError(w, http.StatusBadRequest, "kind: expected subject or project")
		return
	}
	ctx, sub := r.Context(), ws.User.Sub
	m := kb.Map{ID: in.ID, TitleJa: in.TitleJa, TitleEn: in.TitleEn, Arrangement: in.Arrangement}
	var err error
	switch {
	case in.Outline != nil:
		_, err = h.kb.store.CreateMapFromOutline(ctx, sub, m, *in.Outline, personAuthor)
	default:
		if _, err = h.kb.store.CreateMap(ctx, sub, m); err == nil && in.Root != "" {
			if _, err = h.kb.store.ApplyStructure(ctx, sub, in.ID, []kb.StructureOp{{Op: kb.OpInsert, Item: in.Root}}, personAuthor); err != nil {
				_ = h.kb.store.DeleteMap(ctx, sub, in.ID)
			}
		}
	}
	if err == nil && in.Kind != kb.MapSubject {
		err = h.kb.store.SetMapKind(ctx, sub, in.ID, in.Kind)
	}
	if err != nil {
		kbError(w, err)
		return
	}
	if err := h.kbFillHues(ctx, sub, in.ID); err != nil {
		kbError(w, err)
		return
	}
	h.writeMapView(w, r, ws, in.ID, http.StatusCreated)
}

func (h *Hub) writeMapView(w http.ResponseWriter, r *http.Request, ws *WebSession, id string, status int) {
	v, err := h.kb.store.MapView(r.Context(), ws.User.Sub, id, "", 0)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, status, v)
}

func (h *Hub) apiKBMap(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	depth, _ := strconv.Atoi(r.URL.Query().Get("depth"))
	v, err := h.kb.store.MapView(r.Context(), ws.User.Sub, r.PathValue("id"), r.URL.Query().Get("root"), depth)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (h *Hub) apiKBMapSubtree(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	depth, _ := strconv.Atoi(r.URL.Query().Get("depth"))
	v, err := h.kb.store.MapView(r.Context(), ws.User.Sub, r.PathValue("id"), r.PathValue("item"), depth)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// apiKBPatchMap changes titles and the state. Freezing records the layout as an
// edition; back to draft needs "confirm": true.
func (h *Hub) apiKBPatchMap(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		TitleJa *string `json:"title_ja"`
		TitleEn *string `json:"title_en"`
		State   string  `json:"state"`
		Confirm bool    `json:"confirm"`
		Kind    string  `json:"kind"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	m, err := h.kb.store.Map(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	if in.Kind != "" {
		if err := h.kb.store.SetMapKind(ctx, sub, id, in.Kind); err != nil {
			kbError(w, err)
			return
		}
	}
	if in.TitleJa != nil || in.TitleEn != nil {
		ja, en := m.TitleJa, m.TitleEn
		if in.TitleJa != nil {
			ja = *in.TitleJa
		}
		if in.TitleEn != nil {
			en = *in.TitleEn
		}
		if err := h.kb.store.UpdateMapTitles(ctx, sub, id, ja, en); err != nil {
			kbError(w, err)
			return
		}
	}
	if in.State != "" && in.State != m.State {
		if err := h.kbSetState(ctx, sub, id, in.State, in.Confirm); err != nil {
			kbError(w, err)
			return
		}
	}
	if m, err = h.kb.store.Map(ctx, sub, id); err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (h *Hub) kbSetState(ctx context.Context, sub, id, state string, confirm bool) error {
	switch state {
	case kb.MapFrozen:
		if err := h.kb.store.Freeze(ctx, sub, id); err != nil {
			return err
		}
		return h.kbFillHues(ctx, sub, id)
	case kb.MapDraft:
		if !confirm {
			return kb.Error(`returning a frozen map to draft lets every change lay it out afresh; send "confirm": true`)
		}
		return h.kb.store.Unfreeze(ctx, sub, id)
	}
	return kb.Error("state: expected draft or frozen")
}

func (h *Hub) apiKBFreeze(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	if err := h.kbSetState(r.Context(), ws.User.Sub, r.PathValue("id"), kb.MapFrozen, false); err != nil {
		kbError(w, err)
		return
	}
	h.writeMapView(w, r, ws, r.PathValue("id"), http.StatusOK)
}

func (h *Hub) apiKBUnfreeze(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Confirm bool `json:"confirm"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if err := h.kbSetState(r.Context(), ws.User.Sub, r.PathValue("id"), kb.MapDraft, in.Confirm); err != nil {
		kbError(w, err)
		return
	}
	h.writeMapView(w, r, ws, r.PathValue("id"), http.StatusOK)
}

func (h *Hub) apiKBDeleteMap(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	if err := h.kb.store.DeleteMap(r.Context(), ws.User.Sub, r.PathValue("id")); err != nil {
		kbError(w, err)
		return
	}
	if err := h.kb.store.DeleteNodeStatuses(r.Context(), ws.User.Sub, r.PathValue("id")); err != nil {
		kbError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// placementBody is what the placement routes take.
type placementBody struct {
	ItemID  string   `json:"item_id"`
	Parent  *string  `json:"parent"`
	At      *int     `json:"at"`
	Group   *string  `json:"group"`
	AxisJa  *string  `json:"axis_ja"`
	AxisEn  *string  `json:"axis_en"`
	TraitJa *string  `json:"trait_ja"`
	TraitEn *string  `json:"trait_en"`
	Expect  *int     `json:"expect"`
	New     *kb.Item `json:"new"`
}

// applyOps runs the person's changes and answers the change: the placement named,
// the positions that changed, the overflowing regions and the metrics.
func (h *Hub) applyOps(w http.ResponseWriter, r *http.Request, ws *WebSession, ops []kb.StructureOp, item string) {
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	res, err := h.kb.store.ApplyStructure(ctx, sub, id, ops, personAuthor)
	if err != nil {
		kbError(w, err)
		return
	}
	if err := h.kbFillHues(ctx, sub, id); err != nil {
		kbError(w, err)
		return
	}
	out := map[string]any{"positions": res.Changed, "overflow": res.Overflow, "metrics": res.Metrics, "events": res.Events}
	if item != "" {
		if p, err := h.kb.store.Placement(ctx, sub, id, item); err == nil {
			out["placement"] = p
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Hub) apiKBInsertPlacement(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in placementBody
	if !decodeBody(w, r, &in) {
		return
	}
	op := kb.StructureOp{Op: kb.OpInsert, Item: in.ItemID, At: in.At, New: in.New, Group: in.Group, AxisJa: in.AxisJa, AxisEn: in.AxisEn,
		TraitJa: in.TraitJa, TraitEn: in.TraitEn, Expect: in.Expect}
	if in.Parent != nil {
		op.Parent = *in.Parent
	}
	h.applyOps(w, r, ws, []kb.StructureOp{op}, in.ItemID)
}

func (h *Hub) apiKBPatchPlacement(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in placementBody
	if !decodeBody(w, r, &in) {
		return
	}
	item := r.PathValue("item")
	var ops []kb.StructureOp
	if in.Parent != nil || in.At != nil {
		p, err := h.kb.store.Placement(r.Context(), ws.User.Sub, r.PathValue("id"), item)
		if err != nil {
			kbError(w, err)
			return
		}
		par := p.Parent
		if in.Parent != nil {
			par = *in.Parent
		}
		ops = append(ops, kb.StructureOp{Op: kb.OpMove, Item: item, Parent: par, At: in.At})
	}
	if in.Group != nil || in.AxisJa != nil || in.AxisEn != nil || in.TraitJa != nil || in.TraitEn != nil || in.Expect != nil {
		ops = append(ops, kb.StructureOp{Op: kb.OpGroup, Item: item, Group: in.Group, AxisJa: in.AxisJa, AxisEn: in.AxisEn,
			TraitJa: in.TraitJa, TraitEn: in.TraitEn, Expect: in.Expect})
	}
	h.applyOps(w, r, ws, ops, item)
}

func (h *Hub) apiKBRemovePlacement(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	op := kb.StructureOp{Op: kb.OpRemove, Item: r.PathValue("item"), Subtree: r.URL.Query().Get("subtree") == "1"}
	if _, err := h.kb.store.ApplyStructure(r.Context(), ws.User.Sub, r.PathValue("id"), []kb.StructureOp{op}, personAuthor); err != nil {
		kbError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Hub) apiKBReorder(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Order []string `json:"order"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	h.applyOps(w, r, ws, []kb.StructureOp{{Op: kb.OpReorder, Parent: r.PathValue("parent"), Order: in.Order}}, "")
}

func (h *Hub) apiKBAddLink(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct{ From, To, Ja, En string }
	if !decodeBody(w, r, &in) {
		return
	}
	op := kb.StructureOp{Op: kb.OpLink, Item: in.From, To: in.To, Ja: in.Ja, En: in.En}
	if _, err := h.kb.store.ApplyStructure(r.Context(), ws.User.Sub, r.PathValue("id"), []kb.StructureOp{op}, personAuthor); err != nil {
		kbError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Hub) apiKBRemoveLink(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	q := r.URL.Query()
	op := kb.StructureOp{Op: kb.OpUnlink, Item: q.Get("from"), To: q.Get("to")}
	if _, err := h.kb.store.ApplyStructure(r.Context(), ws.User.Sub, r.PathValue("id"), []kb.StructureOp{op}, personAuthor); err != nil {
		kbError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// apiKBStructure applies (or with "preview": true only lays out) a list of changes.
func (h *Hub) apiKBStructure(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Changes []kb.StructureOp `json:"changes"`
		Preview bool             `json:"preview"`
		Summary string           `json:"summary"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	var res *kb.StructureResult
	var err error
	if in.Preview {
		res, err = h.kb.store.PreviewStructure(ctx, sub, id, in.Changes)
	} else {
		a := personAuthor
		a.Summary = in.Summary
		if res, err = h.kb.store.ApplyStructure(ctx, sub, id, in.Changes, a); err == nil {
			err = h.kbFillHues(ctx, sub, id)
		}
	}
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Hub) apiKBRelayout(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	l, err := h.kb.store.Relayout(r.Context(), ws.User.Sub, r.PathValue("id"))
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func (h *Hub) apiKBEditions(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	es, err := h.kb.store.EditionViews(r.Context(), ws.User.Sub, r.PathValue("id"))
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"editions": es})
}

func (h *Hub) apiKBProposeEdition(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Arrangement string `json:"arrangement"`
		Kind        string `json:"kind"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	e, err := h.kb.store.ProposeLayoutEdition(r.Context(), ws.User.Sub, r.PathValue("id"), in.Arrangement, in.Kind)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, e)
}

func editionNumber(w http.ResponseWriter, r *http.Request) (int, bool) {
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 1 {
		apiError(w, http.StatusBadRequest, "edition: expected a number")
		return 0, false
	}
	return n, true
}

func (h *Hub) apiKBEdition(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	n, ok := editionNumber(w, r)
	if !ok {
		return
	}
	e, err := h.kb.store.EditionView(r.Context(), ws.User.Sub, r.PathValue("id"), n)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (h *Hub) apiKBDecideEdition(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	n, ok := editionNumber(w, r)
	if !ok {
		return
	}
	var in struct {
		Decision string `json:"decision"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if in.Decision != "adopt" && in.Decision != "discard" {
		apiError(w, http.StatusBadRequest, `decision: expected "adopt" or "discard"`)
		return
	}
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	if err := h.kb.store.DecideLayoutEdition(ctx, sub, id, n, in.Decision == "adopt"); err != nil {
		kbError(w, err)
		return
	}
	m, err := h.kb.store.Map(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// otherTrees are the user's maps other than id, for hue votes.
func (h *Hub) otherTrees(ctx context.Context, sub, id string) ([]*kb.MapTree, error) {
	ms, err := h.kb.store.Maps(ctx, sub)
	if err != nil {
		return nil, err
	}
	var out []*kb.MapTree
	for _, m := range ms {
		if m.ID == id {
			continue
		}
		t, err := h.kb.store.Tree(ctx, sub, m.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// kbFillHues gives every region without a hue one: all regions by vote when the map
// has none yet, else only the new regions; stored hues never change here.
func (h *Hub) kbFillHues(ctx context.Context, sub, id string) error {
	t, err := h.kb.store.Tree(ctx, sub, id)
	if err != nil {
		return err
	}
	others, err := h.otherTrees(ctx, sub, id)
	if err != nil {
		return err
	}
	hues, changed := kb.FillHues(ctx, h.kb.hues, t, others)
	if !changed {
		return nil
	}
	return h.kb.store.SetHues(ctx, sub, id, hues)
}

func (h *Hub) apiKBHues(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	t, err := h.kb.store.Tree(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	others, err := h.otherTrees(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"hues": t.Map.Hues, "report": kb.HueReport(t, others)})
}

// apiKBRecolour assigns hues: the person's explicit recolour replaces them all,
// otherwise only regions without one get a hue.
func (h *Hub) apiKBRecolour(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Recolour bool `json:"recolour"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	t, err := h.kb.store.Tree(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	others, err := h.otherTrees(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	if in.Recolour {
		hues, err := h.kb.hues.Assign(ctx, t, others)
		if err != nil {
			kbError(w, err)
			return
		}
		if err := h.kb.store.SetHues(ctx, sub, id, hues); err != nil {
			kbError(w, err)
			return
		}
	} else if err := h.kbFillHues(ctx, sub, id); err != nil {
		kbError(w, err)
		return
	}
	if t, err = h.kb.store.Tree(ctx, sub, id); err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"hues": t.Map.Hues, "report": kb.HueReport(t, others)})
}
