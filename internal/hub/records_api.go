package hub

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/approval"
	"github.com/kinginu/mado/internal/records"
	"github.com/kinginu/mado/internal/toolname"
)

// The records API (DESIGN §29.6). Everything is the caller's own.

func (h *Hub) recordRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/record-types", h.requireAPI(h.recordsOn(h.apiRecordTypes)))
	mux.HandleFunc("POST /api/record-types", h.requireAPI(h.recordsOn(h.apiCreateRecordType)))
	mux.HandleFunc("GET /api/record-types/proposals", h.requireAPI(h.recordsOn(h.apiProposals)))
	mux.HandleFunc("POST /api/record-types/proposals/{id}", h.requireAPI(h.recordsOn(h.apiDecideProposal)))
	mux.HandleFunc("GET /api/record-types/{name}", h.requireAPI(h.recordsOn(h.apiRecordType)))
	mux.HandleFunc("PUT /api/record-types/{name}", h.requireAPI(h.recordsOn(h.apiPutRecordType)))
	mux.HandleFunc("DELETE /api/record-types/{name}", h.requireAPI(h.recordsOn(h.apiDeleteRecordType)))
	mux.HandleFunc("GET /api/records", h.requireAPI(h.recordsOn(h.apiRecords)))
	mux.HandleFunc("POST /api/records", h.requireAPI(h.recordsOn(h.apiCreateRecord)))
	mux.HandleFunc("GET /api/records/aggregate", h.requireAPI(h.recordsOn(h.apiAggregate)))
	mux.HandleFunc("GET /api/records/{id}", h.requireAPI(h.recordsOn(h.apiRecord)))
	mux.HandleFunc("PATCH /api/records/{id}", h.requireAPI(h.recordsOn(h.apiPatchRecord)))
	mux.HandleFunc("DELETE /api/records/{id}", h.requireAPI(h.recordsOn(h.apiDeleteRecord)))
	mux.HandleFunc("POST /api/records/{id}/restore", h.requireAPI(h.recordsOn(h.apiRestoreRecord)))
	mux.HandleFunc("GET /api/records/{id}/revisions", h.requireAPI(h.recordsOn(h.apiRevisions)))
	mux.HandleFunc("GET /api/days/{date}", h.requireAPI(h.recordsOn(h.apiDay)))
	mux.HandleFunc("PATCH /api/me", h.requireAPI(h.apiPatchMe))
}

func (h *Hub) recordsOn(next func(http.ResponseWriter, *http.Request, *WebSession)) func(http.ResponseWriter, *http.Request, *WebSession) {
	return func(w http.ResponseWriter, r *http.Request, ws *WebSession) {
		if h.records == nil {
			apiError(w, http.StatusNotFound, "records are disabled on this hub")
			return
		}
		next(w, r, ws)
	}
}

// recordsError answers a store error: not found 404, in use 409, validation 400.
func recordsError(w http.ResponseWriter, err error) {
	var e records.Error
	switch {
	case errors.Is(err, records.ErrNotFound):
		apiError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, records.ErrInUse), errors.Is(err, records.ErrDecided):
		apiError(w, http.StatusConflict, err.Error())
	case errors.As(err, &e):
		apiError(w, http.StatusBadRequest, e.Error())
	default:
		apiError(w, http.StatusInternalServerError, "internal error")
	}
}

// --- types

type apiRecordType struct {
	*records.Type
	Builtin   bool  `json:"builtin"`
	Count     int   `json:"count"`
	CreatedAt int64 `json:"created_at"`
	UpdatedAt int64 `json:"updated_at"`
}

func (h *Hub) typeViews(sub string) ([]apiRecordType, error) {
	counts, err := h.records.TypeCounts(sub)
	if err != nil {
		return nil, err
	}
	own, err := h.records.UserTypeRows(sub)
	if err != nil {
		return nil, err
	}
	out := []apiRecordType{}
	for _, t := range records.Builtins() {
		out = append(out, apiRecordType{Type: t, Builtin: true, Count: counts[t.Name]})
	}
	for _, r := range own {
		out = append(out, apiRecordType{Type: r.Type, Count: counts[r.Name], CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt})
	}
	return out, nil
}

func (h *Hub) typeView(w http.ResponseWriter, sub, name string) (apiRecordType, bool) {
	ts, err := h.typeViews(sub)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return apiRecordType{}, false
	}
	for _, t := range ts {
		if t.Name == name {
			return t, true
		}
	}
	apiError(w, http.StatusNotFound, "no record type "+strconv.Quote(name))
	return apiRecordType{}, false
}

func (h *Hub) apiRecordTypes(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ts, err := h.typeViews(ws.User.Sub)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"types": ts, "timezone": h.userTZ(ws.User.Sub)})
}

func (h *Hub) apiRecordType(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	if v, ok := h.typeView(w, ws.User.Sub, r.PathValue("name")); ok {
		writeJSON(w, http.StatusOK, v)
	}
}

func readTypeBody(w http.ResponseWriter, r *http.Request) (*records.Type, bool) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		apiError(w, http.StatusBadRequest, "the body is too large")
		return nil, false
	}
	t, err := records.ParseType(b)
	if err != nil {
		recordsError(w, err)
		return nil, false
	}
	return t, true
}

func (h *Hub) apiCreateRecordType(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	t, ok := readTypeBody(w, r)
	if !ok {
		return
	}
	if err := h.records.PutUserType(ws.User.Sub, t, true); err != nil {
		recordsError(w, err)
		return
	}
	h.store.Audit(ws.User.Sub, "record_type_create", t.Name)
	if v, ok := h.typeView(w, ws.User.Sub, t.Name); ok {
		writeJSON(w, http.StatusCreated, v)
	}
}

func (h *Hub) apiPutRecordType(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	t, ok := readTypeBody(w, r)
	if !ok {
		return
	}
	if t.Name != r.PathValue("name") {
		apiError(w, http.StatusBadRequest, "the definition's name differs from the URL; renames are not supported")
		return
	}
	if err := h.records.PutUserType(ws.User.Sub, t, false); err != nil {
		recordsError(w, err)
		return
	}
	h.store.Audit(ws.User.Sub, "record_type_update", t.Name)
	if v, ok := h.typeView(w, ws.User.Sub, t.Name); ok {
		writeJSON(w, http.StatusOK, v)
	}
}

func (h *Hub) apiDeleteRecordType(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	name := r.PathValue("name")
	if err := h.records.DeleteUserType(ws.User.Sub, name); err != nil {
		recordsError(w, err)
		return
	}
	h.store.Audit(ws.User.Sub, "record_type_delete", name)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Hub) apiProposals(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	state := r.URL.Query().Get("state")
	switch state {
	case "":
		state = records.ProposalProposed
	case "all":
		state = ""
	case records.ProposalProposed, records.ProposalApproved, records.ProposalRejected:
	default:
		apiError(w, http.StatusBadRequest, "state: proposed, approved, rejected or all")
		return
	}
	ps, err := h.records.Proposals(ws.User.Sub, state)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if ps == nil {
		ps = []*records.Proposal{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"proposals": ps})
}

// apiDecideProposal is POST /api/record-types/proposals/{id} {"decision"}.
func (h *Hub) apiDecideProposal(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var q struct {
		Decision string `json:"decision"`
	}
	if !decodeBody(w, r, &q) {
		return
	}
	if q.Decision != "approve" && q.Decision != "reject" {
		apiError(w, http.StatusBadRequest, `decision must be "approve" or "reject"`)
		return
	}
	// The proposal's approval request decides it (DESIGN §31.6); the answer stays the
	// proposal view P.
	sub := ws.User.Sub
	id := r.PathValue("id")
	p, err := h.records.Proposal(sub, id)
	if err != nil {
		apiError(w, http.StatusNotFound, "no such proposal")
		return
	}
	a, err := h.store.ToolApprovalByRef(toolname.Propose, id)
	if err != nil { // a proposal made before propose took the name
		a, err = h.store.ToolApprovalByRef(toolname.ProposeRecordType, id)
	}
	if err != nil || a.Owner != sub {
		if p.State != records.ProposalProposed {
			apiError(w, http.StatusConflict, records.ErrDecided.Error())
			return
		}
		apiError(w, http.StatusInternalServerError, "the proposal has no approval request")
		return
	}
	a, err = h.decideToolApproval(sub, a.ID, q.Decision, approval.Once, "")
	if errors.Is(err, errApprovalDecided) {
		apiError(w, http.StatusConflict, records.ErrDecided.Error())
		return
	}
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	p, err = h.records.Proposal(sub, id)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if a.State == apFailed && p.State == records.ProposalRejected {
		apiError(w, http.StatusConflict, "the definition is no longer valid: "+p.Error)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// --- records

type apiRecord struct {
	ID              int64           `json:"id"`
	Type            string          `json:"type"`
	TS              int64           `json:"ts"`
	Time            string          `json:"time"`
	TZ              string          `json:"tz"`
	Date            string          `json:"date"`
	Data            json.RawMessage `json:"data"`
	Summary         string          `json:"summary"`
	SourceKind      string          `json:"source_kind"`
	SourceSessionID string          `json:"source_session_id"`
	SourceRef       string          `json:"source_ref"`
	Project         string          `json:"project"`
	CreatedAt       int64           `json:"created_at"`
	UpdatedAt       int64           `json:"updated_at"`
	DeletedAt       int64           `json:"deleted_at"`
	Rev             int             `json:"rev"`
	EditorKind      string          `json:"editor_kind"`
}

// recordViews renders records, looking each type up once.
func (h *Hub) recordViews(sub string, rs []*records.Record) []apiRecord {
	types := map[string]*records.Type{}
	out := make([]apiRecord, 0, len(rs))
	for _, r := range rs {
		t, ok := types[r.Type]
		if !ok {
			t, _ = h.records.Type(sub, r.Type)
			types[r.Type] = t
		}
		v := apiRecord{ID: r.ID, Type: r.Type, TS: r.TS, Time: r.Time().Format(time.RFC3339), TZ: r.TZ, Date: r.Date, Data: r.Data,
			SourceKind: r.SourceKind, SourceSessionID: r.SourceSessionID, SourceRef: r.SourceRef, Project: r.Project, CreatedAt: r.CreatedAt,
			UpdatedAt: r.UpdatedAt, DeletedAt: r.DeletedAt, Rev: r.Rev, EditorKind: r.EditorKind}
		if t != nil {
			v.Summary = t.RenderSummary(r.Data)
		}
		out = append(out, v)
	}
	return out
}

func (h *Hub) writeRecord(w http.ResponseWriter, status int, sub string, rec *records.Record) {
	writeJSON(w, status, h.recordViews(sub, []*records.Record{rec})[0])
}

func recordID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		apiError(w, http.StatusNotFound, "no such record")
		return 0, false
	}
	return id, true
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (h *Hub) apiRecords(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	q := r.URL.Query()
	lim, _ := strconv.Atoi(q.Get("limit"))
	if lim <= 0 {
		lim = 100
	}
	off, _ := strconv.Atoi(q.Get("offset"))
	query := records.Query{Types: splitList(q.Get("type")), From: q.Get("from"), To: q.Get("to"), Q: q.Get("q"),
		Limit: min(lim, 500), Offset: max(off, 0), Asc: q.Get("order") == "asc", Deleted: q.Get("deleted") == "1", Project: q.Get("project")}
	rs, more, err := h.records.Find(ws.User.Sub, query)
	if err != nil {
		recordsError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": h.recordViews(ws.User.Sub, rs), "more": more})
}

func (h *Hub) apiCreateRecord(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Type       string          `json:"type"`
		Data       json.RawMessage `json:"data"`
		SourceKind string          `json:"source_kind"`
		SourceRef  string          `json:"source_ref"`
		Project    string          `json:"project"`
		records.When
	}
	if !decodeBody(w, r, &in) {
		return
	}
	ed := records.Editor{Kind: records.EditorUser}
	switch in.SourceKind {
	case "":
		in.SourceKind = records.SourceUI
	case records.SourceImport:
		ed.Kind = records.EditorImport
	case records.SourceUI, records.SourceAPI:
	default:
		apiError(w, http.StatusBadRequest, "source_kind: ui, api or import")
		return
	}
	rec, err := h.records.Add(ws.User.Sub, h.userTZ(ws.User.Sub), records.NewRecord{Type: in.Type, Data: in.Data, When: in.When,
		SourceKind: in.SourceKind, SourceRef: in.SourceRef, Project: in.Project}, ed)
	if err != nil {
		recordsError(w, err)
		return
	}
	h.writeRecord(w, http.StatusCreated, ws.User.Sub, rec)
}

func (h *Hub) apiRecord(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	id, ok := recordID(w, r)
	if !ok {
		return
	}
	rec, err := h.records.Get(ws.User.Sub, id)
	if err != nil {
		recordsError(w, err)
		return
	}
	h.writeRecord(w, http.StatusOK, ws.User.Sub, rec)
}

func (h *Hub) apiPatchRecord(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	id, ok := recordID(w, r)
	if !ok {
		return
	}
	var in struct {
		Data    json.RawMessage `json:"data"`
		Project *string         `json:"project"`
		records.When
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if string(in.Data) == "null" {
		in.Data = nil
	}
	rec, err := h.records.Update(ws.User.Sub, id, records.Patch{Data: in.Data, When: in.When, Project: in.Project}, records.Editor{Kind: records.EditorUser})
	if err != nil {
		recordsError(w, err)
		return
	}
	h.writeRecord(w, http.StatusOK, ws.User.Sub, rec)
}

func (h *Hub) apiDeleteRecord(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	h.setRecordDeleted(w, r, ws, true)
}

func (h *Hub) apiRestoreRecord(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	h.setRecordDeleted(w, r, ws, false)
}

func (h *Hub) setRecordDeleted(w http.ResponseWriter, r *http.Request, ws *WebSession, del bool) {
	id, ok := recordID(w, r)
	if !ok {
		return
	}
	ed := records.Editor{Kind: records.EditorUser}
	var rec *records.Record
	var err error
	if del {
		rec, err = h.records.Delete(ws.User.Sub, id, ed)
	} else {
		rec, err = h.records.Restore(ws.User.Sub, id, ed)
	}
	if err != nil {
		recordsError(w, err)
		return
	}
	h.writeRecord(w, http.StatusOK, ws.User.Sub, rec)
}

func (h *Hub) apiRevisions(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	id, ok := recordID(w, r)
	if !ok {
		return
	}
	vs, err := h.records.Revisions(ws.User.Sub, id)
	if err != nil {
		recordsError(w, err)
		return
	}
	type view struct {
		Rev             int             `json:"rev"`
		Op              string          `json:"op"`
		Data            json.RawMessage `json:"data"`
		TS              int64           `json:"ts"`
		Time            string          `json:"time"`
		TZ              string          `json:"tz"`
		Date            string          `json:"date"`
		EditorKind      string          `json:"editor_kind"`
		EditorSessionID string          `json:"editor_session_id"`
		At              int64           `json:"at"`
	}
	out := []view{}
	for _, v := range vs {
		t := time.UnixMilli(v.TS).UTC()
		if loc, err := records.LoadZone(v.TZ); err == nil {
			t = t.In(loc)
		}
		out = append(out, view{v.Rev, v.Op, v.Data, v.TS, t.Format(time.RFC3339), v.TZ, v.Date, v.EditorKind, v.EditorSessionID, v.At})
	}
	writeJSON(w, http.StatusOK, map[string]any{"revisions": out})
}

func (h *Hub) apiAggregate(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	q := r.URL.Query()
	res, err := h.records.Aggregate(ws.User.Sub, records.AggQuery{Type: q.Get("type"), Fn: q.Get("fn"), Field: q.Get("field"),
		Group: q.Get("group"), From: q.Get("from"), To: q.Get("to")})
	if err != nil {
		recordsError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Hub) apiDay(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	date := r.PathValue("date")
	rs, prev, next, err := h.records.Day(ws.User.Sub, date)
	if err != nil {
		recordsError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"date": date, "records": h.recordViews(ws.User.Sub, rs), "prev": prev, "next": next})
}

// apiPatchMe is PATCH /api/me: the user's own settings (time zone, language, theme).
func (h *Hub) apiPatchMe(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Timezone *string `json:"timezone"`
		Locale   *string `json:"locale"` // the UI language (DESIGN §37.1)
		Theme    *string `json:"theme"`  // the colour theme (DESIGN §40)
		// Mounts (DESIGN §41.3): view → folder path, "" hides the view.
		Mounts map[string]string `json:"mounts"`
		// FolderOrder (DESIGN §41.3): top-level folder names, first to last; [] is the default.
		FolderOrder *[]string `json:"folder_order"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if in.Timezone != nil {
		tz := strings.TrimSpace(*in.Timezone)
		if tz != "" {
			if _, err := records.LoadZone(tz); err != nil {
				apiError(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		if err := h.store.SetUserTimezone(ws.User.Sub, tz); err != nil {
			apiError(w, http.StatusInternalServerError, "internal error")
			return
		}
		h.store.Audit(ws.User.Sub, "timezone_set", tz)
	}
	if in.Locale != nil {
		l := strings.TrimSpace(*in.Locale)
		if l != "" && !slices.Contains(uiLocales, l) {
			apiError(w, http.StatusBadRequest, "locale must be one of "+strings.Join(uiLocales, ", "))
			return
		}
		if err := h.store.SetUserLocale(ws.User.Sub, l); err != nil {
			apiError(w, http.StatusInternalServerError, "internal error")
			return
		}
	}
	if in.Theme != nil {
		if !slices.Contains(uiThemes, *in.Theme) {
			apiError(w, http.StatusBadRequest, "theme must be one of "+strings.Join(uiThemes, ", "))
			return
		}
		if err := h.store.SetUserTheme(ws.User.Sub, *in.Theme); err != nil {
			apiError(w, http.StatusInternalServerError, "internal error")
			return
		}
	}
	if in.Mounts != nil {
		if err := h.setMounts(ws.User.Sub, in.Mounts); err != nil {
			apiError(w, errStatus(err, http.StatusBadRequest), userMessage(err, "internal error"))
			return
		}
	}
	if in.FolderOrder != nil {
		if err := h.setFolderOrder(ws.User.Sub, *in.FolderOrder); err != nil {
			apiError(w, errStatus(err, http.StatusBadRequest), userMessage(err, "internal error"))
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"timezone": h.userTZ(ws.User.Sub), "timezone_default": h.cfg.Records.Timezone,
		"locale": h.store.UserLocale(ws.User.Sub), "theme": h.store.UserTheme(ws.User.Sub), "mounts": h.mounts(ws.User.Sub),
		"folder_order": h.folderOrder(ws.User.Sub)})
}
