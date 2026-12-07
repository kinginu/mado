package hub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/records"
)

// The work views of the browser (DESIGN §39.6): a project's items, one item with its
// attempts, the start form's prefilled brief, a start by the owner, adopt and drop.
// Edits of items and summaries go through the records API as a person's revisions.

func (h *Hub) workRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/kb/projects/{id}/work", h.requireAPI(h.recordsOn(h.kbOn(h.apiProjectWork))))
	mux.HandleFunc("GET /api/inbox/work", h.requireAPI(h.recordsOn(h.apiInboxWork)))
	mux.HandleFunc("GET /api/work/{id}", h.requireAPI(h.recordsOn(h.apiWorkItem)))
	mux.HandleFunc("GET /api/work/{id}/brief", h.requireAPI(h.recordsOn(h.apiWorkBrief)))
	mux.HandleFunc("POST /api/work/{id}/start", h.requireAPI(h.recordsOn(h.apiWorkStart)))
	mux.HandleFunc("POST /api/attempts/{id}/decide", h.requireAPI(h.recordsOn(h.apiAttemptDecide)))
}

func (h *Hub) apiProjectWork(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	sub, project := ws.User.Sub, r.PathValue("id")
	if _, err := h.projectPage(r.Context(), sub, project); err != nil {
		projectError(w, err)
		return
	}
	h.writeWork(w, sub, project)
}

// apiInboxWork is the work items without a project: the inbox's tasks (DESIGN §39.12).
func (h *Hub) apiInboxWork(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	h.writeWork(w, ws.User.Sub, "")
}

// writeWork answers a project's work items ("" = those without a project) with their
// attempt counts.
func (h *Hub) writeWork(w http.ResponseWriter, sub, project string) {
	items, _, err := h.records.Find(sub, records.Query{Types: []string{workType}, Project: project, NoProject: project == "", Limit: 5000})
	if err != nil {
		recordsError(w, err)
		return
	}
	atts, _, err := h.records.Find(sub, records.Query{Types: []string{attemptType}, Project: project, NoProject: project == "", Limit: 5000})
	if err != nil {
		recordsError(w, err)
		return
	}
	type counts struct {
		N       int `json:"attempts"`
		Ongoing int `json:"ongoing"`
	}
	per := map[int64]*counts{}
	for _, a := range atts {
		id := iOf(dataOf(a), "item")
		if per[id] == nil {
			per[id] = &counts{}
		}
		per[id].N++
		if sOf(dataOf(a), "status") == attemptOngoing {
			per[id].Ongoing++
		}
	}
	type row struct {
		apiRecord
		counts
	}
	out := []row{}
	for _, v := range h.recordViews(sub, items) {
		x := row{apiRecord: v}
		if c := per[v.ID]; c != nil {
			x.counts = *c
		}
		out = append(out, x)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// workItemOf answers 404 for anything but the caller's live work record.
func (h *Hub) workItemOf(w http.ResponseWriter, r *http.Request, ws *WebSession) *records.Record {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	it, err := h.workItem(ws.User.Sub, id)
	if err != nil {
		apiError(w, http.StatusNotFound, "no such work item")
		return nil
	}
	return it
}

func (h *Hub) apiWorkItem(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	it := h.workItemOf(w, r, ws)
	if it == nil {
		return
	}
	atts, err := h.itemAttempts(ws.User.Sub, it)
	if err != nil {
		recordsError(w, err)
		return
	}
	sessions := map[string]any{}
	for _, a := range atts {
		sid := sOf(dataOf(a), "session_id")
		if sid == "" {
			continue
		}
		if s, err := h.store.Session(sid); err == nil && s.OwnerSub == ws.User.Sub {
			state := s.State
			if s.IsChat() && h.runner != nil && h.runner.Running(s.ID) {
				state = "running"
			}
			sessions[sid] = map[string]any{"title": s.Title, "state": state, "kind": s.Kind, "machine": s.MachineName}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": h.recordViews(ws.User.Sub, []*records.Record{it})[0],
		"attempts": h.recordViews(ws.User.Sub, atts), "sessions": sessions})
}

// workBrief is the start form's text: the item, its earlier attempts, the template and
// the worktree line, all plain text the owner edits.
func (h *Hub) workBrief(owner string, it *records.Record) string {
	d := dataOf(it)
	var b strings.Builder
	fmt.Fprintf(&b, "Work item #%d (%s): %s\n", it.ID, sOf(d, "kind"), sOf(d, "title"))
	for _, k := range []struct{ key, label string }{{"summary", "Summary"}, {"next_step", "Next step"}, {"blocker", "Blocker"}} {
		if v := sOf(d, k.key); v != "" {
			b.WriteString(k.label + ": " + v + "\n")
		}
	}
	if atts, _ := h.itemAttempts(owner, it); len(atts) > 0 {
		b.WriteString("Earlier attempts (read them with work_item):\n")
		for _, a := range atts {
			ad := dataOf(a)
			line := fmt.Sprintf("- #%d %s (%s)", a.ID, sOf(ad, "approach"), sOf(ad, "status"))
			if o := sOf(ad, "outcome"); o != "" {
				line += ": " + o
			}
			b.WriteString(line + "\n")
		}
	}
	b.WriteString("\n" + prompts.BriefTemplate + "\n" + prompts.BriefWorktreeLine + "\n")
	return b.String()
}

func (h *Hub) apiWorkBrief(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	it := h.workItemOf(w, r, ws)
	if it == nil {
		return
	}
	ps := h.store.ProjectSettings(ws.User.Sub, it.Project)
	writeJSON(w, http.StatusOK, map[string]any{"brief": h.workBrief(ws.User.Sub, it), "machine": ps.Machine, "cwd": ps.CWD,
		"chat_backend": ps.ChatBackend, "chat_profile": ps.ChatProfile, "chat_model": ps.ChatModel})
}

// apiWorkStart is the owner's own start from the form: the owner is the one who would
// approve it, so it runs at once.
func (h *Hub) apiWorkStart(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	it := h.workItemOf(w, r, ws)
	if it == nil {
		return
	}
	var q startReq
	if !decodeBody(w, r, &q) {
		return
	}
	q.Item, q.Caller = it.ID, ""
	sid, aid, err := h.startWorkSession(r.Context(), ws.User.Sub, q)
	if err != nil && sid == "" {
		apiError(w, errStatus(err, http.StatusBadRequest), userMessage(err, "could not start the session"))
		return
	}
	out := map[string]any{"session_id": sid, "attempt_id": aid}
	if err != nil {
		out["error"] = userMessage(err, "the session started with a problem")
	}
	writeJSON(w, http.StatusCreated, out)
}

// apiAttemptDecide is the person's adopt or drop; adopting names the attempt on its item.
func (h *Hub) apiAttemptDecide(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	sub := ws.User.Sub
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	a, err := h.records.Get(sub, id)
	if err != nil || a.Type != attemptType || a.DeletedAt != 0 {
		apiError(w, http.StatusNotFound, "no such attempt")
		return
	}
	var q struct {
		Decision string `json:"decision"`
		Note     string `json:"note"`
	}
	if !decodeBody(w, r, &q) {
		return
	}
	st := map[string]string{"adopt": attemptAdopted, "drop": attemptDropped, "reopen": attemptOngoing}[q.Decision]
	if st == "" || utf8.RuneCountInString(q.Note) > 1000 {
		apiError(w, http.StatusBadRequest, `decision: adopt, drop or reopen; note at most 1000 characters`)
		return
	}
	patch := map[string]any{"status": st}
	if q.Note = strings.TrimSpace(q.Note); q.Note != "" {
		patch["decision_note"] = q.Note
	}
	b, _ := json.Marshal(patch)
	ed := records.Editor{Kind: records.EditorUser}
	rec, err := h.records.Update(sub, id, records.Patch{Data: b}, ed)
	if err != nil {
		recordsError(w, err)
		return
	}
	if item := iOf(dataOf(a), "item"); st == attemptAdopted && item != 0 {
		ib, _ := json.Marshal(map[string]any{"adopted": id, "updated": h.today(sub)})
		if _, err := h.records.Update(sub, item, records.Patch{Data: ib}, ed); err != nil {
			h.log.Warn("adopt", "item", item, "err", err)
		}
	}
	h.store.Audit(sub, "attempt_"+q.Decision, strconv.FormatInt(id, 10))
	h.writeRecord(w, http.StatusOK, sub, rec)
}
