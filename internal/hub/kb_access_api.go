package hub

import (
	"net/http"
	"strconv"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/proto"
)

// Access labels, provider rules, decisions explained and the read audit (DESIGN §33.9,
// §33.19). Page labels are the pages routes' (PATCH /api/kb/pages/{id}/meta); session
// scopes are the sessions routes' (PATCH /api/sessions/{id} {"scope"}). Every route
// works on the signed-in owner's data only.

// The settings view's page (ui/views/kb_access.js); ui/app.js routes the same path.
func init() { shellRoutes = append(shellRoutes, "GET /kb/access") }

func (h *Hub) kbAccessRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/kb/access", h.requireAPI(h.apiKBAccess))
	mux.HandleFunc("PUT /api/kb/access/types/{type}", h.requireAPI(h.apiKBSetTypeLabel))
	mux.HandleFunc("GET /api/kb/access/maps/{map}/branches", h.requireAPI(h.apiKBBranches))
	mux.HandleFunc("PUT /api/kb/access/maps/{map}/branches/{item}", h.requireAPI(h.apiKBSetBranchLabel))
	mux.HandleFunc("PUT /api/kb/access/providers", h.requireAPI(h.apiKBSetProviderRule))
	mux.HandleFunc("GET /api/kb/access/explain", h.requireAPI(h.apiKBExplain))
	mux.HandleFunc("GET /api/kb/access/sessions/{id}", h.requireAPI(h.apiKBSessionAccess))
	mux.HandleFunc("GET /api/kb/access/audit", h.requireAPI(h.apiKBAudit))
	mux.HandleFunc("GET /api/kb/access/audit/sessions/{id}", h.requireAPI(h.apiKBAudit))
	mux.HandleFunc("GET /api/kb/access/audit/pages/{id}", h.requireAPI(h.apiKBAudit))
}

type typeLabelView struct {
	Type    string `json:"type"`
	Title   string `json:"title"`
	Label   string `json:"label"`
	Default string `json:"default"`
	Stored  bool   `json:"stored"`
}

func (h *Hub) apiKBAccess(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, sub := r.Context(), ws.User.Sub
	stored, err := h.kb.store.TypeLabels(ctx, sub)
	if err != nil {
		kbError(w, err)
		return
	}
	types := []typeLabelView{}
	seen := map[string]bool{}
	if h.records != nil {
		if ts, err := h.records.Types(sub); err == nil {
			for _, t := range ts {
				seen[t.Name] = true
				l, ok := stored[t.Name]
				if !ok {
					l = kb.DefaultTypeLabel(t.Name)
				}
				types = append(types, typeLabelView{Type: t.Name, Title: t.Title, Label: l, Default: kb.DefaultTypeLabel(t.Name), Stored: ok})
			}
		}
	}
	for name, l := range stored { // labels of types that no longer exist
		if !seen[name] {
			types = append(types, typeLabelView{Type: name, Label: l, Default: kb.DefaultTypeLabel(name), Stored: true})
		}
	}
	rules, err := h.kb.store.ProviderRules(ctx, sub, "")
	if err != nil {
		kbError(w, err)
		return
	}
	maps, err := h.kb.store.Maps(ctx, sub)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"labels": kb.Labels(), "type_labels": types, "provider_rules": rules,
		"providers": h.knownProviders(), "maps": maps})
}

type labelBody struct {
	Label string `json:"label"`
}

func (h *Hub) apiKBSetTypeLabel(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in labelBody
	if !decodeBody(w, r, &in) {
		return
	}
	typ := r.PathValue("type")
	if !validTypeName(typ) {
		apiError(w, http.StatusBadRequest, "type: a record type name")
		return
	}
	var err error
	if in.Label == "" {
		err = h.kb.store.ClearTypeLabel(r.Context(), ws.User.Sub, typ)
	} else {
		err = h.kb.store.SetTypeLabel(r.Context(), ws.User.Sub, typ, in.Label)
	}
	if err != nil {
		kbError(w, err)
		return
	}
	h.store.Audit(ws.User.Sub, "kb_type_label", typ+" "+in.Label)
	h.kbRefreshTools(ws.User.Sub)
	writeJSON(w, http.StatusOK, map[string]any{"type": typ, "label": in.Label})
}

type branchView struct {
	Item      string `json:"item"`
	Ja        string `json:"ja"`
	En        string `json:"en"`
	Parent    string `json:"parent"`
	Depth     int    `json:"depth"`
	Own       string `json:"own"`
	Effective string `json:"effective"`
}

func (h *Hub) apiKBBranches(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, sub := r.Context(), ws.User.Sub
	t, err := h.kb.store.Tree(ctx, sub, r.PathValue("map"))
	if err != nil {
		kbError(w, err)
		return
	}
	own, err := h.kb.store.BranchLabels(ctx, sub, t.Map.ID)
	if err != nil {
		kbError(w, err)
		return
	}
	items, err := h.kb.store.MapItems(ctx, sub, t.Map.ID)
	if err != nil {
		kbError(w, err)
		return
	}
	eff := map[string]string{}
	depth := map[string]int{}
	out := []branchView{}
	for _, p := range t.Placements {
		l := kb.LabelNormal
		if p.Parent != "" {
			l, depth[p.ItemID] = eff[p.Parent], depth[p.Parent]+1
		}
		if o, ok := own[p.ItemID]; ok {
			l = kb.Stricter(l, o)
		}
		eff[p.ItemID] = l
		it := items[p.ItemID]
		out = append(out, branchView{Item: p.ItemID, Ja: it.Ja, En: it.En, Parent: p.Parent, Depth: depth[p.ItemID], Own: own[p.ItemID], Effective: l})
	}
	writeJSON(w, http.StatusOK, map[string]any{"map": t.Map, "branches": out})
}

func (h *Hub) apiKBSetBranchLabel(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in labelBody
	if !decodeBody(w, r, &in) {
		return
	}
	m, item := r.PathValue("map"), r.PathValue("item")
	if err := h.kb.store.SetBranchLabel(r.Context(), ws.User.Sub, m, item, in.Label); err != nil {
		kbError(w, err)
		return
	}
	h.store.Audit(ws.User.Sub, "kb_branch_label", m+"/"+item+" "+in.Label)
	writeJSON(w, http.StatusOK, map[string]any{"map": m, "item": item, "label": in.Label})
}

func (h *Hub) apiKBSetProviderRule(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in kb.ProviderRule
	if !decodeBody(w, r, &in) {
		return
	}
	if in.SubjectKind == "label" && in.Subject != kb.LabelAsk && in.Subject != kb.LabelNormal {
		apiError(w, http.StatusBadRequest, "a label rule names normal or ask")
		return
	}
	if err := h.kb.store.SetProviderRule(r.Context(), ws.User.Sub, in); err != nil {
		kbError(w, err)
		return
	}
	h.store.Audit(ws.User.Sub, "kb_provider_rule", in.Provider+" "+in.SubjectKind+" "+in.Subject+" "+in.Effect)
	h.kbRefreshTools(ws.User.Sub)
	writeJSON(w, http.StatusOK, in)
}

// apiKBExplain explains one decision: ?kind=page|record_type|map|branch&id=&map=&item=
// &provider= (or &session= to take the session's provider, model and scope).
func (h *Hub) apiKBExplain(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	q := r.URL.Query()
	ctx, sub := r.Context(), ws.User.Sub
	reader := kb.Reader{UserID: sub, Provider: q.Get("provider"), Scope: kb.ReaderScope{Mode: kb.ScopeNormal}}
	if sid := q.Get("session"); sid != "" {
		s, err := h.store.Session(sid)
		if err != nil || s.OwnerSub != sub {
			apiError(w, http.StatusNotFound, "no such session")
			return
		}
		reader = h.kbReader(toolCtx{S: s, Scope: h.store.SessionScope(s.ID)})
	}
	sj := kb.Subject{Kind: q.Get("kind"), PageID: q.Get("id"), RecordType: q.Get("id"), MapID: q.Get("map"), ItemID: q.Get("item")}
	f, ferr := h.kb.store.AccessFacts(ctx, sub, sj)
	d, err := h.kb.access.Check(ctx, reader, sj)
	if err != nil {
		kbError(w, err)
		return
	}
	out := map[string]any{"decision": d, "provider": reader.Provider, "model": reader.Model, "scope": reader.Scope}
	if ferr == nil {
		out["facts"] = f
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Hub) apiKBSessionAccess(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s, err := h.store.Session(r.PathValue("id"))
	if err != nil || s.OwnerSub != ws.User.Sub {
		apiError(w, http.StatusNotFound, "no such session")
		return
	}
	prov, model := h.sessionModel(s)
	writeJSON(w, http.StatusOK, map[string]any{"session_id": s.ID, "scope": h.store.SessionScope(s.ID), "provider": prov, "model": model,
		"edit": "PATCH /api/sessions/" + s.ID + ` {"scope": {...}}`})
}

// apiKBAudit lists model reads: all, of one session (what it read) or of one page
// (which sessions read it).
func (h *Hub) apiKBAudit(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	sessionID, pageID := r.URL.Query().Get("session"), r.URL.Query().Get("page")
	if r.Pattern == "GET /api/kb/access/audit/sessions/{id}" {
		sessionID = r.PathValue("id")
	}
	if r.Pattern == "GET /api/kb/access/audit/pages/{id}" {
		pageID = r.PathValue("id")
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	rows, err := h.kb.store.ReadAudit(r.Context(), ws.User.Sub, sessionID, pageID, limit)
	if err != nil {
		kbError(w, err)
		return
	}
	titles := map[string]string{}
	for _, x := range rows {
		if _, ok := titles[x.SessionID]; !ok && x.SessionID != "" {
			titles[x.SessionID] = h.sessionTitle(x.SessionID)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"reads": rows, "sessions": titles})
}

// kbRefreshTools sends live Claude Code sessions of the owner their list again when a
// label change altered it (the record types a session may see).
func (h *Hub) kbRefreshTools(owner string) {
	rows, err := h.store.db.Query(`SELECT id FROM sessions WHERE owner_sub=? AND COALESCE(machine_id,'')!='' AND state NOT IN (?,?)`,
		owner, proto.StateExited, proto.StateDetached)
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		if s, err := h.store.Session(id); err == nil {
			h.refreshSessionTools(h.planCtx, s)
		}
	}
}
