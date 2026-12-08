package hub

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/kinginu/mado/internal/kb"
)

// Pages, sections, versions, provenance, attachments and search (DESIGN §33.11),
// owned by the pages-backend track. Saves through these routes are the person's.

func (h *Hub) kbPagesRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/kb/pages", h.requireAPI(h.apiKBPages))
	mux.HandleFunc("POST /api/kb/pages", h.requireAPI(h.apiKBCreatePage))
	mux.HandleFunc("GET /api/kb/folders", h.requireAPI(h.apiKBFolders))
	mux.HandleFunc("GET /api/kb/pages/{id}", h.requireAPI(h.apiKBPage))
	mux.HandleFunc("PATCH /api/kb/pages/{id}", h.requireAPI(h.apiKBPatchPage))
	mux.HandleFunc("PUT /api/kb/pages/{id}", h.requireAPI(h.apiKBReplacePage))
	mux.HandleFunc("PATCH /api/kb/pages/{id}/meta", h.requireAPI(h.apiKBPageMeta))
	mux.HandleFunc("DELETE /api/kb/pages/{id}", h.requireAPI(h.apiKBDeletePage))
	mux.HandleFunc("GET /api/kb/pages/{id}/sections/{sid}", h.requireAPI(h.apiKBSection))
	mux.HandleFunc("POST /api/kb/pages/{id}/sections/{sid}/text", h.requireAPI(h.apiKBCorrectText))
	mux.HandleFunc("GET /api/kb/pages/{id}/reader", h.requireAPI(h.apiKBReader))
	mux.HandleFunc("GET /api/kb/pages/{id}/versions", h.requireAPI(h.apiKBVersions))
	mux.HandleFunc("GET /api/kb/pages/{id}/versions/{v}", h.requireAPI(h.apiKBVersion))
	mux.HandleFunc("GET /api/kb/pages/{id}/diff", h.requireAPI(h.apiKBDiff))
	mux.HandleFunc("GET /api/kb/pages/{id}/label", h.requireAPI(h.apiKBPageLabel))
	mux.HandleFunc("GET /api/kb/pages/{id}/records", h.requireAPI(h.apiKBPageRecords))
	mux.HandleFunc("GET /api/kb/pages/{id}/provenance", h.requireAPI(h.apiKBProvenance))
	mux.HandleFunc("POST /api/kb/pages/{id}/events", h.requireAPI(h.apiKBPageEvent))
	h.kbAttachmentRoutes(mux) // kb_pages_files.go
	mux.HandleFunc("POST /api/kb/check", h.requireAPI(h.apiKBCheck))
	mux.HandleFunc("GET /api/kb/search", h.requireAPI(h.apiKBSearch))
	mux.HandleFunc("GET /api/kb/sessions", h.requireAPI(h.apiKBSessions))
	mux.HandleFunc("GET /api/kb/sessions/{id}", h.requireAPI(h.apiKBSession))
	mux.HandleFunc("GET /api/kb/page-types", h.requireAPI(h.apiKBPageTypes))
	h.kbPagesUIRoutes(mux) // kb_pages_ui.go
}

func person(summary string) kb.Author { return kb.Author{Kind: kb.ActorPerson, Summary: summary} }

func (h *Hub) apiKBPages(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	prefix := r.URL.Query().Get("prefix")
	ps, err := h.kb.store.Pages(r.Context(), ws.User.Sub, prefix)
	if err != nil {
		kbError(w, err)
		return
	}
	props, err := h.kb.store.PageProps(r.Context(), ws.User.Sub, prefix)
	if err != nil {
		kbError(w, err)
		return
	}
	for i := range ps {
		ps[i].Props = props[ps[i].ID]
	}
	// the home tree lists pages in this order: 2 before 10, as the folders
	slices.SortStableFunc(ps, func(a, b kb.Page) int { return kb.ComparePaths(a.Path, b.Path) })
	writeJSON(w, http.StatusOK, map[string]any{"pages": ps})
}

func (h *Hub) apiKBFolders(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	fs, err := h.kb.store.Folders(r.Context(), ws.User.Sub)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"folders": fs})
}

func (h *Hub) apiKBCreatePage(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		kb.NewPage
		Item    string `json:"item"`
		Summary string `json:"summary"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	res, err := h.kbCreatePage(r.Context(), ws.User.Sub, in.NewPage, in.Item, person(in.Summary))
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

// apiKBPage answers a page with everything its view needs.
func (h *Hub) apiKBPage(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	p, err := h.kb.store.Page(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	secs, err := h.kb.store.Sections(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	links, err := h.kb.store.PageItemLinks(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	refs, err := h.kb.store.Refs(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	atts, err := h.kb.store.Attachments(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	label, reason, err := h.kb.store.EffectivePageLabel(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	items := []kb.Item{}
	placements := []kb.Placement{}
	seen := map[string]bool{}
	for _, l := range links {
		if seen[l.ItemID] {
			continue
		}
		seen[l.ItemID] = true
		it, err := h.kb.store.Item(ctx, sub, l.ItemID)
		if errors.Is(err, kb.ErrNotFound) {
			continue
		} else if err != nil {
			kbError(w, err)
			return
		}
		items = append(items, *it)
		ps, err := h.kb.store.ItemPlacements(ctx, sub, l.ItemID)
		if err != nil {
			kbError(w, err)
			return
		}
		placements = append(placements, ps...)
	}
	project, kinds, err := h.kbProjectStatuses(ctx, sub, placements)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"page": p, "sections": secs, "links": links, "refs": refs, "attachments": atts,
		"label": map[string]string{"own": p.Label, "effective": label, "reason": reason, "reason_ja": h.kbLabelReasonJa(ctx, sub, label, reason)}, "items": items, "placements": placements,
		"map_kinds": kinds, "project": project})
}

// kbPageStatus is a project node's status for the page view's read-only chip.
type kbPageStatus struct {
	MapID   string `json:"map_id"`
	TitleJa string `json:"title_ja"`
	ItemID  string `json:"item_id"`
	Status  string `json:"status"`
	At      int64  `json:"at,omitempty"`
}

// kbProjectStatuses gives the kind of every map a placement is on and the statuses of
// the placements on project maps.
func (h *Hub) kbProjectStatuses(ctx context.Context, user string, ps []kb.Placement) ([]kbPageStatus, map[string]string, error) {
	kinds := map[string]string{}
	out := []kbPageStatus{}
	statuses := map[string]map[string]kb.NodeStatus{}
	for _, pl := range ps {
		m, err := h.kb.store.Map(ctx, user, pl.MapID)
		if err != nil {
			return nil, nil, err
		}
		kind, err := h.kb.store.MapKind(ctx, user, m.ID)
		if err != nil {
			return nil, nil, err
		}
		kinds[m.ID] = kind
		if kind != kb.MapProject {
			continue
		}
		st, ok := statuses[m.ID]
		if !ok {
			if st, err = h.kb.store.NodeStatuses(ctx, user, m.ID); err != nil {
				return nil, nil, err
			}
			statuses[m.ID] = st
		}
		ns := st[pl.ItemID]
		out = append(out, kbPageStatus{MapID: m.ID, TitleJa: m.TitleJa, ItemID: pl.ItemID, Status: ns.Status, At: ns.At})
	}
	return out, kinds, nil
}

func (h *Hub) apiKBPatchPage(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Patches []kb.SectionPatch `json:"patches"`
		Summary string            `json:"summary"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	res, err := h.kbPatchPage(r.Context(), ws.User.Sub, r.PathValue("id"), in.Patches, person(in.Summary))
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Hub) apiKBReplacePage(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Version int64  `json:"version"`
		HTML    string `json:"html"`
		Summary string `json:"summary"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	res, err := h.kbReplacePage(r.Context(), ws.User.Sub, r.PathValue("id"), in.Version, in.HTML, person(in.Summary))
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Hub) apiKBCorrectText(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Version int64  `json:"version"`
		Old     string `json:"old"`
		New     string `json:"new"`
		Summary string `json:"summary"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if in.Summary == "" {
		in.Summary = "誤字の修正"
	}
	res, err := h.kbCorrectText(r.Context(), ws.User.Sub, r.PathValue("id"), r.PathValue("sid"), in.Version, in.Old, in.New, person(in.Summary))
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Hub) apiKBPageMeta(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Path  *string `json:"path"`
		Label *string `json:"label"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	if in.Path != nil {
		if err := h.kb.store.MovePage(ctx, sub, id, *in.Path); err != nil {
			kbError(w, err)
			return
		}
	}
	if in.Label != nil {
		if err := h.kb.store.SetPageLabel(ctx, sub, id, *in.Label); err != nil {
			kbError(w, err)
			return
		}
	}
	p, err := h.kb.store.Page(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	p.HTML = ""
	writeJSON(w, http.StatusOK, p)
}

func (h *Hub) apiKBDeletePage(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	atts, err := h.kb.store.Attachments(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	if err := h.kb.store.DeletePage(ctx, sub, id); err != nil {
		kbError(w, err)
		return
	}
	for _, a := range atts {
		h.kbDropFile(sub, a.FileID)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Hub) apiKBSection(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	sec, err := h.kb.store.GetSection(r.Context(), ws.User.Sub, r.PathValue("id"), r.PathValue("sid"))
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sec)
}

// kbReaderDefault caps one reader response as the tools do (DESIGN §33.10).
const kbReaderDefault = 16 << 10

func (h *Hub) apiKBReader(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	q := r.URL.Query()
	cursor, max := 0, kbReaderDefault
	for k, dst := range map[string]*int{"cursor": &cursor, "max": &max} {
		if v := q.Get(k); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				apiError(w, http.StatusBadRequest, k+": expected a non-negative integer")
				return
			}
			*dst = n
		}
	}
	p, err := h.kb.store.Page(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	opt := h.kbPersonReader(sub, id)
	opt.Tags = h.basisTags(ctx, sub, p) // what a model reads (DESIGN §39.7)
	if q.Get("versions") == "1" {
		secs, err := h.kb.store.Sections(ctx, sub, id)
		if err != nil {
			kbError(w, err)
			return
		}
		opt.Versions = map[string]int64{}
		for _, s := range secs {
			opt.Versions[s.ID] = s.Version
		}
	}
	var text string
	if sid := q.Get("section"); sid != "" {
		text, err = h.kb.reader.Section(ctx, p, sid, opt)
	} else {
		text, err = h.kb.reader.Page(ctx, p, opt)
	}
	if err != nil {
		kbError(w, err)
		return
	}
	part, next := kb.Paginate(text, cursor, max)
	writeJSON(w, http.StatusOK, map[string]any{"text": part, "next_cursor": next})
}

func (h *Hub) apiKBVersions(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	if _, err := h.kb.store.Page(ctx, sub, id); err != nil {
		kbError(w, err)
		return
	}
	vs, err := h.kb.store.Versions(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"versions": vs})
}

func (h *Hub) apiKBVersion(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	v, err := strconv.ParseInt(r.PathValue("v"), 10, 64)
	if err != nil {
		apiError(w, http.StatusBadRequest, "version: expected an integer")
		return
	}
	pv, err := h.kb.store.Version(r.Context(), ws.User.Sub, r.PathValue("id"), v)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pv)
}

// apiKBDiff compares two versions per section (from default to-1, to default current).
func (h *Hub) apiKBDiff(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	p, err := h.kb.store.Page(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	to, from := p.Version, int64(0)
	for k, dst := range map[string]*int64{"to": &to, "from": &from} {
		if v := r.URL.Query().Get(k); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 1 {
				apiError(w, http.StatusBadRequest, k+": expected a version number")
				return
			}
			*dst = n
		}
	}
	if from == 0 {
		from = to - 1
	}
	newer, err := h.kb.store.Version(ctx, sub, id, to)
	if err != nil {
		kbError(w, err)
		return
	}
	oldHTML := ""
	if from >= 1 {
		older, err := h.kb.store.Version(ctx, sub, id, from)
		if err != nil {
			kbError(w, err)
			return
		}
		oldHTML = older.HTML
	} else {
		oldHTML = "<article></article>"
	}
	d, err := kb.DiffSections(oldHTML, newer.HTML)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"page_id": id, "from": from, "to": to, "sections": d})
}

func (h *Hub) apiKBPageLabel(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	p, err := h.kb.store.Page(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	label, reason, err := h.kb.store.EffectivePageLabel(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"own": p.Label, "effective": label, "reason": reason, "reason_ja": h.kbLabelReasonJa(ctx, sub, label, reason)})
}

// apiKBPageRecords resolves every record and page list embed of a page for the person;
// a page list's key is "pages:" and its reference, so both are cached together offline.
func (h *Hub) apiKBPageRecords(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	p, err := h.kb.store.Page(r.Context(), ws.User.Sub, r.PathValue("id"))
	if err != nil {
		kbError(w, err)
		return
	}
	out := map[string]any{}
	t := kb.CollectTargets(p.HTML)
	for _, ref := range t.Records {
		out[ref] = h.kbRecordTable(ws.User.Sub, p.ID, ref)
	}
	for _, ref := range t.Lists {
		out["pages:"+ref], _ = h.kbPageList(r.Context(), ws.User.Sub, p, ref, nil)
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": out})
}

// kbSessionsOf names the sessions of events.
func (h *Hub) kbSessionsOf(ctx context.Context, user string, evs []kb.Event) map[string]kb.SessionInfo {
	out := map[string]kb.SessionInfo{}
	for _, e := range evs {
		if e.SessionID == "" {
			continue
		}
		if _, ok := out[e.SessionID]; ok {
			continue
		}
		if si, err := h.kb.store.Session(ctx, user, e.SessionID); err == nil {
			out[e.SessionID] = *si
		} else {
			out[e.SessionID] = kb.SessionInfo{SessionID: e.SessionID}
		}
	}
	return out
}

func (h *Hub) apiKBProvenance(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	if _, err := h.kb.store.Page(ctx, sub, id); err != nil {
		kbError(w, err)
		return
	}
	var evs []kb.Event
	var err error
	if sid := r.URL.Query().Get("section"); sid != "" {
		evs, err = h.kb.store.SectionEvents(ctx, sub, id, sid)
	} else {
		evs, err = h.kb.store.PageEvents(ctx, sub, id)
	}
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": evs, "sessions": h.kbSessionsOf(ctx, sub, evs)})
}

// apiKBPageEvent records the person's review of sections, which also marks them read.
func (h *Hub) apiKBPageEvent(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Kind     string   `json:"kind"`
		Sections []string `json:"sections"`
		Summary  string   `json:"summary"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if in.Kind != kb.EventReviewed {
		apiError(w, http.StatusBadRequest, "kind: the person records reviewed events")
		return
	}
	id, err := h.kb.store.ReviewSections(r.Context(), ws.User.Sub, r.PathValue("id"), in.Sections, in.Summary)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id})
}

// apiKBCheck runs the checker without saving (the editor's live validation).
func (h *Hub) apiKBCheck(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Type string `json:"type"`
		HTML string `json:"html"`
		Page string `json:"page"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	ctx, err := h.kbKnown(r.Context(), ws.User.Sub, in.Page, in.HTML)
	if err != nil {
		kbError(w, err)
		return
	}
	parsed, err := kb.Checker{}.Check(ctx, in.Type, in.HTML)
	var ce *kb.CheckError
	switch {
	case errors.As(err, &ce):
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "problems": ce.Problems})
	case err != nil:
		kbError(w, err)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "problems": nonNil(parsed.Warnings), "html": parsed.HTML,
			"sections": parsed.Sections, "lead": parsed.Lead, "title": parsed.Title})
	}
}

func nonNil(ps []kb.Problem) []kb.Problem {
	if ps == nil {
		return []kb.Problem{}
	}
	return ps
}

func (h *Hub) apiKBSearch(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	hits, err := h.kb.store.SearchSnippets(r.Context(), ws.User.Sub, q.Get("q"), q.Get("prefix"), limit)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": hits})
}

func (h *Hub) apiKBSessions(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var ss []kb.SessionInfo
	var err error
	if prefix := r.URL.Query().Get("prefix"); prefix != "" {
		ss, err = h.kb.store.SessionsUnder(r.Context(), ws.User.Sub, prefix)
	} else {
		ss, err = h.kb.store.Sessions(r.Context(), ws.User.Sub)
	}
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": ss})
}

// apiKBSession answers a session with what it did: its events and the pages they touch.
func (h *Hub) apiKBSession(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, sub, id := r.Context(), ws.User.Sub, r.PathValue("id")
	evs, err := h.kb.store.SessionEvents(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	si, err := h.kb.store.Session(ctx, sub, id)
	if errors.Is(err, kb.ErrNotFound) && len(evs) > 0 {
		si, err = &kb.SessionInfo{SessionID: id}, nil
	}
	if err != nil {
		kbError(w, err)
		return
	}
	pages, err := h.kb.store.SessionPages(ctx, sub, id)
	if err != nil {
		kbError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": si, "events": evs, "pages": pages})
}

// kbPageType is a page type as the UI and the tools see it.
type kbPageType struct {
	*kb.PageType
	HTML string `json:"html"` // a ready-to-fill empty page
}

func (h *Hub) apiKBPageTypes(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	out := []kbPageType{}
	for _, t := range kb.PageTypes() {
		out = append(out, kbPageType{PageType: t, HTML: t.SkeletonHTML("", "")})
	}
	writeJSON(w, http.StatusOK, map[string]any{"types": out})
}

// cleanAttachmentName keeps a name usable in attachment:NAME links.
func cleanAttachmentName(name string) string {
	name = cleanFileName(name)
	name = strings.Map(func(r rune) rune {
		if slices.Contains([]rune{'/', '\\', ':', '#', '?'}, r) {
			return '-'
		}
		return r
	}, name)
	return strings.TrimSpace(name)
}

var branchReasonRe = regexp.MustCompile(`^branch (\S+) on map (\S+)$`)

// kbLabelReasonJa says in Japanese, with titles, where a page's effective label comes from.
func (h *Hub) kbLabelReasonJa(ctx context.Context, user, label, reason string) string {
	l := map[string]string{kb.LabelNormal: "通常", kb.LabelAsk: "要承認", kb.LabelNever: "AI 不可"}[label]
	m := branchReasonRe.FindStringSubmatch(reason)
	if m == nil {
		return "このページ自身の指定「" + l + "」による"
	}
	item, title := m[1], m[2]
	if it, err := h.kb.store.Item(ctx, user, m[1]); err == nil && it.Ja != "" {
		item = it.Ja
	} else if err == nil && it.En != "" {
		item = it.En
	}
	if mp, err := h.kb.store.Map(ctx, user, m[2]); err == nil && mp.TitleJa != "" {
		title = mp.TitleJa
	}
	return "地図「" + title + "」の枝「" + item + "」に「" + l + "」が指定されている（その下の項目にも及ぶ）"
}

var ruleReasonRe = regexp.MustCompile(`^provider rule (\S+) / (\S+) (\S+)$`)

// kbWhyAskedJa says in Japanese why a model's read waits for the owner.
func (h *Hub) kbWhyAskedJa(ctx context.Context, user string, d kb.Decision) string {
	r := d.Reason
	switch {
	case r == "":
		return ""
	case r == "page label":
		return "このページに「要承認」が指定されている"
	case strings.HasPrefix(r, "record type "):
		return "記録の種類「" + strings.TrimPrefix(r, "record type ") + "」は「要承認」"
	case branchReasonRe.MatchString(r):
		return h.kbLabelReasonJa(ctx, user, kb.LabelAsk, r)
	}
	if m := ruleReasonRe.FindStringSubmatch(r); m != nil {
		kind := map[string]string{"label": "ラベル", "record_type": "記録の種類", "map": "地図", "page": "ページ"}[m[2]]
		prov := m[1]
		if prov == kb.AnyProvider {
			prov = "すべての提供元"
		}
		return "提供元の規則（" + prov + "，" + kind + "「" + m[3] + "」）"
	}
	return r
}
